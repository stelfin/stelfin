package settlement

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/creachadair/jrpc2"
	"github.com/stellar/go-stellar-sdk/clients/rpcclient"
	protocol "github.com/stellar/go-stellar-sdk/protocols/rpc"
	"github.com/stellar/go-stellar-sdk/protocols/stellarcore"
	"github.com/stellar/go-stellar-sdk/txnbuild"
	"github.com/stellar/go-stellar-sdk/xdr"

	"github.com/stelfin/stelfin/internal/money"
)

// Soroban submission is a different protocol from a classic payment, and
// pretending otherwise is how a contract call quietly costs a treasury money.
//
// A classic transaction is built, signed and submitted. A Soroban one has a
// step in the middle that changes the envelope: simulation returns the
// footprint, the resource fee and — depending on how it was built — the
// authorisation entries, and all of that has to be written into the transaction
// before anybody signs it. Sign first and the signature covers a transaction
// with no footprint, which the network rejects.
//
// The rules in assemble.go are what the SDK does not enforce, and each of them
// is a way to lose money or authority that nothing downstream would catch.

// MaxResourceFee caps what a single contract call may bid for resources.
//
// Nothing in the protocol caps this, and simulation reports whatever the
// contract's execution happened to cost. A contract designed to be hostile —
// or merely one with a loop whose bound is attacker-controlled — can make
// simulation report a resource fee of hundreds of XLM, and a client that
// trusted it would sign that bid.
//
// 5 XLM is far above any honest call and far below an amount worth stealing.
// It is a ceiling rather than a target: the fee actually paid is what execution
// uses, so a generous ceiling costs nothing on the normal path.
const MaxResourceFee = money.Stroops(50_000_000)

// SorobanTimeout is how long a contract call's envelope stays valid.
const SorobanTimeout = 5 * time.Minute

var (
	// ErrNoSoroban reports a deployment with no RPC endpoint configured.
	ErrNoSoroban = errors.New("settlement: no Soroban RPC endpoint is configured")

	// ErrSimulationFailed reports a contract call that would not succeed.
	//
	// Worth its own error because it is the good case: the call was tried
	// against current ledger state and refused, at no cost and with no
	// signature. The alternative is finding out on chain, having paid.
	ErrSimulationFailed = errors.New("settlement: the contract call would fail")

	// ErrResourceFeeTooHigh reports a simulation bidding more than the ceiling.
	ErrResourceFeeTooHigh = errors.New("settlement: this call bids more for resources than allowed")

	// ErrArchivedState reports ledger entries that must be restored first.
	//
	// Deliberately not handled automatically. Restoring costs money, changes
	// what the transaction does, and produces a different envelope from the one
	// a person was shown — so it is surfaced and left to a human.
	ErrArchivedState = errors.New("settlement: this call needs archived ledger state restored first")

	// ErrNotSoroban reports a transaction that is not a single contract call.
	ErrNotSoroban = errors.New("settlement: not a single Soroban operation")

	// ErrTryAgainLater reports an RPC that declined to queue the transaction.
	//
	// Backpressure, and it says nothing about the transaction: it was not
	// queued, so there is nothing on chain and nothing to reconcile.
	ErrTryAgainLater = errors.New("settlement: the network asked us to try again later")

	// ErrRejected reports a transaction refused before inclusion.
	//
	// The only submission outcome where nothing happened. Everything else —
	// including a FAILED transaction — consumed a fee and a sequence number.
	ErrRejected = errors.New("settlement: the network rejected this transaction")
)

// SorobanAPI is the slice of rpcclient.Client this package uses.
//
// Narrowed for the same reason HorizonAPI is: the four submission statuses and
// the two kinds of NOT_FOUND are testable against a fake, and standing up an
// RPC node to prove that a DUPLICATE is not a failure would mean never proving
// it.
type SorobanAPI interface {
	SimulateTransaction(
		ctx context.Context, req protocol.SimulateTransactionRequest,
	) (protocol.SimulateTransactionResponse, error)
	SendTransaction(
		ctx context.Context, req protocol.SendTransactionRequest,
	) (protocol.SendTransactionResponse, error)
	GetTransaction(
		ctx context.Context, req protocol.GetTransactionRequest,
	) (protocol.GetTransactionResponse, error)
}

// WithSoroban returns a copy of c that can also talk to a Soroban RPC endpoint.
func (c *Client) WithSoroban(rpc SorobanAPI) *Client {
	out := *c
	out.soroban = rpc
	return &out
}

// DialSoroban returns a copy of c wired to the RPC endpoint at url.
func (c *Client) DialSoroban(url string, httpClient *http.Client) (*Client, error) {
	if url == "" {
		return nil, ErrNoSoroban
	}
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 30 * time.Second}
	}
	return c.WithSoroban(rpcclient.NewClient(url, httpClient)), nil
}

// HasSoroban reports whether contract calls are available at all.
func (c *Client) HasSoroban() bool { return c.soroban != nil }

// Simulation is what simulation said, in the terms a caller acts on.
type Simulation struct {
	// TransactionData is the footprint and resource limits, as XDR, which the
	// assembled envelope must carry.
	TransactionData string
	// MinResourceFee is what the network says this call costs in resources, on
	// top of the ordinary per-operation fee.
	MinResourceFee money.Stroops
	// Auth is the authorisation entries simulation recorded, if any.
	//
	// Only meaningful when the call was simulated with no auth supplied. A call
	// that arrived already carrying auth must keep its own — see assemble.
	Auth []string
	// ReturnValue is what the function returned, as XDR. Empty for a call that
	// returns void.
	ReturnValue string
	// LatestLedger is the ledger the call was simulated against.
	LatestLedger uint32
	// EventBytes is what the call's events and its return value come to, which
	// the network caps at MaxEventBytes and simulation does not.
	EventBytes int
}

// MaxEventBytes is the network's cap on the events of one transaction and what
// it returns: tx_max_contract_events_size_bytes, 16 KiB on testnet and mainnet
// in December 2026. Validators can raise it.
const MaxEventBytes = 16_384

// eventBytes adds up what counts towards MaxEventBytes. Simulation also lists
// events that are only there to debug with, and those do not count.
func eventBytes(resp protocol.SimulateTransactionResponse) int {
	total := 0
	for _, encoded := range resp.EventsXDR {
		var event xdr.DiagnosticEvent
		if err := xdr.SafeUnmarshalBase64(encoded, &event); err != nil || event.Event.Type != xdr.ContractEventTypeContract {
			continue
		}
		if raw, err := event.Event.MarshalBinary(); err == nil {
			total += len(raw)
		}
	}
	if len(resp.Results) > 0 && resp.Results[0].ReturnValueXDR != nil {
		raw, _ := base64.StdEncoding.DecodeString(*resp.Results[0].ReturnValueXDR)
		total += len(raw)
	}
	return total
}

// rpcBusy is the code an RPC endpoint answers a simulation with when its queue
// is full. Its message is "preflight queue full; retry later".
const rpcBusy = jrpc2.Code(-32004)

// simulateWaits is how long to wait before each further try at a simulation the
// endpoint was too busy to run.
var simulateWaits = []time.Duration{time.Second, 2 * time.Second, 4 * time.Second}

// simulateWhenFree simulates, trying again while the endpoint says it is busy.
//
// The public testnet endpoint is shared, and refuses in bursts. Asking again is
// safe because a simulation changes nothing; only that one refusal is retried,
// since any other error is an answer. When every try is refused, the refusal is
// also an ErrTryAgainLater.
func (c *Client) simulateWhenFree(
	ctx context.Context, req protocol.SimulateTransactionRequest,
) (protocol.SimulateTransactionResponse, error) {
	for try := 0; ; try++ {
		resp, err := c.soroban.SimulateTransaction(ctx, req)
		if err == nil || jrpc2.ErrorCode(err) != rpcBusy {
			return resp, err
		}
		if try == len(simulateWaits) {
			return resp, fmt.Errorf("%w: %w", ErrTryAgainLater, err)
		}
		select {
		case <-ctx.Done():
			return resp, ctx.Err()
		case <-time.After(simulateWaits[try]):
		}
	}
}

// Simulate runs a contract call against current ledger state without submitting
// it.
//
// This is the step that makes contract calls safe to offer at all: the call is
// tried, the failure modes surface before anybody signs, and the cost is known
// rather than guessed.
func (c *Client) Simulate(ctx context.Context, tx *txnbuild.Transaction) (*Simulation, error) {
	if c.soroban == nil {
		return nil, ErrNoSoroban
	}
	if _, err := sorobanOp(tx); err != nil {
		return nil, err
	}

	envelope, err := tx.Base64()
	if err != nil {
		return nil, fmt.Errorf("settlement: encode for simulation: %w", err)
	}

	resp, err := c.simulateWhenFree(ctx, protocol.SimulateTransactionRequest{
		Transaction: envelope,
	})
	if err != nil {
		return nil, fmt.Errorf("settlement: simulate: %w", err)
	}
	if resp.Error != "" {
		return nil, fmt.Errorf("%w: %s%s", ErrSimulationFailed, resp.Error, accountRefusal(resp))
	}

	// Archived state. Restoring it is a separate transaction with its own cost
	// and its own description, so this refuses rather than quietly doing it —
	// a caller who wanted a restore can ask for one.
	if resp.RestorePreamble != nil {
		return nil, &ArchivedStateError{
			TransactionData: resp.RestorePreamble.TransactionDataXDR,
			MinResourceFee:  money.Stroops(resp.RestorePreamble.MinResourceFee),
		}
	}

	fee := money.Stroops(resp.MinResourceFee)
	if fee > MaxResourceFee {
		return nil, fmt.Errorf("%w: %s, the ceiling is %s",
			ErrResourceFeeTooHigh, fee, MaxResourceFee)
	}
	if resp.TransactionDataXDR == "" {
		return nil, errors.New("settlement: simulation returned no transaction data")
	}

	out := &Simulation{
		TransactionData: resp.TransactionDataXDR, MinResourceFee: fee, LatestLedger: resp.LatestLedger,
		EventBytes: eventBytes(resp),
	}
	if len(resp.Results) > 0 {
		if auth := resp.Results[0].AuthXDR; auth != nil {
			out.Auth = *auth
		}
		if ret := resp.Results[0].ReturnValueXDR; ret != nil {
			out.ReturnValue = *ret
		}
	}
	return out, nil
}

// SubmitSoroban sends an assembled, signed contract call and waits for it to
// land.
//
// The four statuses are four different facts and are treated as such. PENDING
// is queued. DUPLICATE means the network already has this exact transaction,
// which on a retry is the expected answer and not a failure. TRY_AGAIN_LATER is
// backpressure and says nothing about the transaction. ERROR is a definite
// rejection before inclusion, and the only one where nothing happened.
func (c *Client) SubmitSoroban(
	ctx context.Context, tx *txnbuild.Transaction,
) (Result, error) {
	if c.soroban == nil {
		return Result{}, ErrNoSoroban
	}

	hash, err := tx.HashHex(c.network)
	if err != nil {
		return Result{}, fmt.Errorf("settlement: hash transaction: %w", err)
	}
	envelope, err := tx.Base64()
	if err != nil {
		return Result{}, fmt.Errorf("settlement: encode transaction: %w", err)
	}

	// The envelope's own expiry, kept because it is what makes one kind of
	// NOT_FOUND definite: past this, the transaction can never be included.
	return c.sendSoroban(ctx, hash, envelope, tx.Timebounds().MaxTime)
}

// SubmitSorobanFeeBump sends a contract call somebody else signed, inside the
// envelope that pays for it, and waits for it to land.
//
// Through the RPC rather than Horizon, which is where the classic fee bump
// goes. Horizon would carry it, and would answer for a call that trapped with
// a refusal indistinguishable from one that never reached a ledger — and for a
// contract call those are different facts: the second cost nothing and may be
// tried again, the first spent the signer's sequence number and cannot.
//
// The hash looked up is the outer one. It is what lands, and what an explorer
// finds.
func (c *Client) SubmitSorobanFeeBump(
	ctx context.Context, bump *txnbuild.FeeBumpTransaction,
) (Result, error) {
	if c.soroban == nil {
		return Result{}, ErrNoSoroban
	}
	inner := bump.InnerTransaction()
	if inner == nil {
		return Result{}, errors.New("settlement: a fee bump with nothing inside it")
	}
	if _, err := sorobanOp(inner); err != nil {
		return Result{}, err
	}

	hash, err := bump.HashHex(c.network)
	if err != nil {
		return Result{}, fmt.Errorf("settlement: hash fee-bump transaction: %w", err)
	}
	envelope, err := bump.Base64()
	if err != nil {
		return Result{}, fmt.Errorf("settlement: encode fee-bump transaction: %w", err)
	}
	// The inner transaction's bounds are the ones that apply: a fee bump has
	// none of its own.
	return c.sendSoroban(ctx, hash, envelope, inner.Timebounds().MaxTime)
}

// sendSoroban sends one encoded envelope and waits for the hash it lands under.
func (c *Client) sendSoroban(
	ctx context.Context, hash, envelope string, maxTime int64,
) (Result, error) {
	resp, err := c.soroban.SendTransaction(ctx,
		protocol.SendTransactionRequest{Transaction: envelope})
	if err != nil {
		// The request failed, which says nothing about whether the transaction
		// reached the network. Look it up rather than concluding.
		//
		// No send ledger to anchor retention against, because the send is what
		// failed — so a later NOT_FOUND here is judged on time bounds alone.
		return c.awaitSoroban(ctx, hash, maxTime, 0)
	}

	switch resp.Status {
	case stellarcore.TXStatusPending, stellarcore.TXStatusDuplicate:
		// DUPLICATE is not an error. It is what a correct retry looks like
		// after an ambiguous first attempt, and treating it as a failure is how
		// a payment gets sent twice.
		return c.awaitSoroban(ctx, hash, maxTime, resp.LatestLedger)

	case stellarcore.TXStatusTryAgainLater:
		return Result{}, fmt.Errorf("%w (hash %s)", ErrTryAgainLater, hash)

	case stellarcore.TXStatusError:
		code := describeCoreError(resp.ErrorResultXDR)
		if badSequence(resp.ErrorResultXDR) {
			return Result{}, fmt.Errorf("%w: %w: %s", ErrRejected, ErrBadSequence, code)
		}
		return Result{}, fmt.Errorf("%w: %s", ErrRejected, code)

	default:
		return Result{}, fmt.Errorf("settlement: unrecognised submission status %q", resp.Status)
	}
}

// ErrRetentionGap reports an RPC that can no longer answer for the window a
// transaction was submitted in.
//
// The RPC keeps a bounded history. Once it has forgotten the ledgers around a
// submission, its NOT_FOUND stops meaning "this did not happen" and starts
// meaning "I cannot say" — and the two look identical. Reported rather than
// resolved, because concluding "did not happen" here is how a transaction that
// landed gets submitted a second time.
var ErrRetentionGap = errors.New("settlement: the RPC no longer covers this transaction's window")

// awaitSoroban polls until the transaction is in a ledger, or until it can no
// longer be.
//
// NOT_FOUND is the whole difficulty. It has three meanings and they are not
// interchangeable: not included yet, never going to be included, and outside
// the history this RPC keeps. Each is decided here from something other than
// the status itself, because the status cannot tell them apart.
func (c *Client) awaitSoroban(
	ctx context.Context, hash string, maxTime int64, sentAtLedger uint32,
) (Result, error) {
	const interval = time.Second

	for {
		resp, err := c.soroban.GetTransaction(ctx, protocol.GetTransactionRequest{Hash: hash})
		if err != nil {
			return Result{}, fmt.Errorf("settlement: look up %s: %w", hash, err)
		}

		switch resp.Status {
		case protocol.TransactionStatusSuccess:
			return Result{
				Hash:     hash,
				Ledger:   int32(resp.Ledger),
				ClosedAt: time.Unix(resp.LedgerCloseTime, 0).UTC(),
				// Best effort, and said to be: the transaction succeeded
				// whether or not what it returned can be read back, and a
				// caller that needs the value has to cope with its absence.
				ReturnValue: returnValueOf(resp.ResultMetaXDR),
			}, nil

		case protocol.TransactionStatusFailed:
			// A FAILED Soroban transaction is on chain. It consumed the fee and
			// the sequence number and changed nothing else, so it is neither a
			// success nor a non-event — a caller that retried it would build
			// against a sequence that has already moved.
			return Result{
				Hash:     hash,
				Ledger:   int32(resp.Ledger),
				ClosedAt: time.Unix(resp.LedgerCloseTime, 0).UTC(),
				Failed:   true,
			}, nil

		case protocol.TransactionStatusNotFound:
			// The history no longer covers when this was sent, so this RPC's
			// "not found" is about its own retention rather than about the
			// transaction. Horizon keeps full history, so ask it — this is the
			// one place the two data sources are not interchangeable, and
			// concluding "did not happen" from the RPC alone is how a landed
			// transaction gets submitted a second time.
			if sentAtLedger > 0 && resp.OldestLedger > sentAtLedger {
				found, lookupErr := c.LookupTransaction(ctx, hash)
				switch {
				case lookupErr == nil:
					found.AlreadyKnown = true
					return found, nil
				case errors.Is(lookupErr, ErrNotFound):
					// Both sources agree it is not there, and Horizon's history
					// is complete. Now it is a definite answer.
					return Result{}, fmt.Errorf("%w: %s", ErrNotFound, hash)
				default:
					// Neither can say. The hash is the handle for resolving
					// this later; a retry now could pay twice.
					return Result{}, fmt.Errorf(
						"%w: sent at ledger %d, its history now starts at %d, and Horizon "+
							"could not be reached either (hash %s): %w",
						ErrRetentionGap, sentAtLedger, resp.OldestLedger, hash, lookupErr)
				}
			}
			// Past its own time bounds and still not included, so it never can
			// be. Definite, and the only NOT_FOUND that is.
			if maxTime > 0 && resp.LatestLedgerCloseTime > maxTime {
				return Result{}, fmt.Errorf("%w: %s expired without being included",
					ErrNotFound, hash)
			}

		default:
			return Result{}, fmt.Errorf("settlement: unrecognised transaction status %q", resp.Status)
		}

		select {
		case <-ctx.Done():
			return Result{}, fmt.Errorf("settlement: gave up waiting for %s: %w", hash, ctx.Err())
		case <-time.After(interval):
		}
	}
}

// returnValueOf reads what a contract call returned out of the transaction's
// metadata, as XDR. Empty when there is nothing to read, or nothing readable.
func returnValueOf(metaXDR string) string {
	if metaXDR == "" {
		return ""
	}
	var meta xdr.TransactionMeta
	if err := xdr.SafeUnmarshalBase64(metaXDR, &meta); err != nil {
		return ""
	}
	var value *xdr.ScVal
	switch meta.V {
	case 3:
		if meta.V3 != nil && meta.V3.SorobanMeta != nil {
			value = &meta.V3.SorobanMeta.ReturnValue
		}
	case 4:
		if meta.V4 != nil && meta.V4.SorobanMeta != nil {
			value = meta.V4.SorobanMeta.ReturnValue
		}
	}
	if value == nil {
		return ""
	}
	encoded, err := xdr.MarshalBase64(*value)
	if err != nil {
		return ""
	}
	return encoded
}

// ErrBadSequence reports a transaction rejected because its source account
// has moved on: something else from that account was included first.
//
// Always alongside ErrRejected, and worth telling apart from the rest of what
// that covers. A bad signature can be put right and the same envelope offered
// again. An envelope built for a sequence number that has been used cannot be
// made valid by anybody, ever — so "try again" is the wrong thing to tell
// whoever signed it.
var ErrBadSequence = errors.New("settlement: the transaction's sequence number has been used")

// rejection reads the result of a transaction refused before inclusion, and
// what was inside it if it was a fee bump. Either is the zero value when the
// result cannot be read.
func rejection(resultXDR string) (outer xdr.TransactionResultCode, inner *xdr.TransactionResultCode, ok bool) {
	if resultXDR == "" {
		return 0, nil, false
	}
	var result xdr.TransactionResult
	if err := xdr.SafeUnmarshalBase64(resultXDR, &result); err != nil {
		return 0, nil, false
	}
	if pair := result.Result.InnerResultPair; pair != nil {
		code := pair.Result.Result.Code
		inner = &code
	}
	return result.Result.Code, inner, true
}

// badSequence reports whether a rejection was for a used sequence number, on
// the transaction itself or on the one a fee bump carried.
func badSequence(resultXDR string) bool {
	outer, inner, ok := rejection(resultXDR)
	if !ok {
		return false
	}
	if outer == xdr.TransactionResultCodeTxBadSeq {
		return true
	}
	return inner != nil && *inner == xdr.TransactionResultCodeTxBadSeq
}

// describeCoreError turns a TransactionResult XDR into something a log can
// carry. Best effort: a garbled result should not replace the failure with a
// decoding failure.
func describeCoreError(resultXDR string) string {
	if resultXDR == "" {
		return "no result returned"
	}
	outer, inner, ok := rejection(resultXDR)
	if !ok {
		return "undecodable result"
	}
	if inner != nil {
		// A fee bump's own code says only that what it carried was refused.
		// Why is one level down, and is the part anybody can act on.
		return outer.String() + " (" + inner.String() + ")"
	}
	return outer.String()
}

// ArchivedStateError reports a call that needs archived state restored first,
// and carries what simulation said the restore would take.
//
// It is an error and not a step taken quietly: restoring costs money and is a
// transaction of its own, which somebody has to decide to propose and the
// treasury's signers have to sign. BuildRestore turns it into that transaction.
type ArchivedStateError struct {
	// TransactionData is the footprint and resources of the restore, as XDR.
	TransactionData string
	// MinResourceFee is what the restore bids for resources.
	MinResourceFee money.Stroops
}

func (e *ArchivedStateError) Error() string {
	return fmt.Sprintf("%s (restoring would cost %s)", ErrArchivedState, e.MinResourceFee)
}

func (e *ArchivedStateError) Unwrap() error { return ErrArchivedState }

// BuildRestore builds the transaction that restores what a call found
// archived, from source, with the footprint simulation gave for it.
func (c *Client) BuildRestore(
	ctx context.Context, source string, archived *ArchivedStateError, timeout time.Duration,
) (*txnbuild.Transaction, error) {
	if archived == nil || archived.TransactionData == "" {
		return nil, errors.New("settlement: nothing to restore")
	}
	built, err := c.Build(ctx, BuildRequest{
		Source:     source,
		Operations: []txnbuild.Operation{&txnbuild.RestoreFootprint{}},
		Timeout:    timeout,
	})
	if err != nil {
		return nil, err
	}
	// The footprint the failed simulation reported is the restore's own, and
	// Assemble writes it in under the same ceiling as any other.
	return c.Assemble(built, &Simulation{TransactionData: archived.TransactionData})
}

// FeeBumpSoroban wraps a signed contract call so that feeAccount pays for it.
//
// Built by hand, and that is not a preference. The SDK's builder compares the
// bump's base fee with the inner transaction's, and for a transaction read
// back from XDR — which a call signed in somebody's browser always is — it
// works the inner one out as the whole fee divided by the operations, resource
// fee included. A contract call's resource fee is hundreds of times its
// inclusion fee, so the comparison fails for every call there is, or is
// satisfied only by bidding several times the resource fee for inclusion.
//
// What the network actually requires is narrower and is what is computed here:
// the resource fee exactly as the inner transaction declares it, plus an
// inclusion bid per operation — the bump counts as one more — no lower than the
// inner transaction's own. Nothing about the inner transaction is touched, so
// the signature on it still covers exactly what its signer saw.
func (c *Client) FeeBumpSoroban(
	inner *txnbuild.Transaction, feeAccount string,
) (*txnbuild.FeeBumpTransaction, error) {
	if _, err := sorobanOp(inner); err != nil {
		return nil, err
	}
	envelope := inner.ToXDR()
	if envelope.Type != xdr.EnvelopeTypeEnvelopeTypeTx || envelope.V1 == nil ||
		envelope.V1.Tx.Ext.SorobanData == nil {
		return nil, fmt.Errorf("%w: it carries no footprint", ErrNotSoroban)
	}

	resource := int64(envelope.V1.Tx.Ext.SorobanData.ResourceFee)
	// The ceiling again, on the number that will be paid by an account that is
	// not the signer's. A call built here was held to it when it was built;
	// this is what stops that being the only place it is checked.
	if resource < 0 || resource > int64(MaxResourceFee) {
		return nil, fmt.Errorf("%w: the call bids %d stroops", ErrResourceFeeTooHigh, resource)
	}
	inclusion := int64(envelope.V1.Tx.Fee) - resource
	if inclusion < int64(c.baseFee) {
		inclusion = int64(c.baseFee)
	}
	operations := int64(len(envelope.V1.Tx.Operations)) + 1
	if inclusion > (math.MaxInt64-resource)/operations {
		return nil, errors.New("settlement: that fee does not fit")
	}

	var source xdr.MuxedAccount
	if err := source.SetAddress(feeAccount); err != nil {
		return nil, fmt.Errorf("settlement: build fee-bump for %s: %w", feeAccount, err)
	}
	bump := xdr.TransactionEnvelope{
		Type: xdr.EnvelopeTypeEnvelopeTypeTxFeeBump,
		FeeBump: &xdr.FeeBumpTransactionEnvelope{
			Tx: xdr.FeeBumpTransaction{
				FeeSource: source,
				Fee:       xdr.Int64(resource + inclusion*operations),
				InnerTx: xdr.FeeBumpTransactionInnerTx{
					Type: xdr.EnvelopeTypeEnvelopeTypeTx,
					V1:   envelope.V1,
				},
			},
		},
	}
	encoded, err := xdr.MarshalBase64(bump)
	if err != nil {
		return nil, fmt.Errorf("settlement: encode fee-bump: %w", err)
	}
	parsed, err := txnbuild.TransactionFromXDR(encoded)
	if err != nil {
		return nil, fmt.Errorf("settlement: read back fee-bump: %w", err)
	}
	out, ok := parsed.FeeBump()
	if !ok {
		return nil, errors.New("settlement: the fee-bump did not come back as one")
	}
	return out, nil
}

// accountRefusal is the code a smart account refused to authorise a call with,
// as the host renders one, or nothing.
//
// A contract's error comes back as itself when the contract was called, and
// ContractErrorCode reads it from the message. When it was asked to authorise
// something, the host reports only that authorisation failed, and what the
// account or its policy said is in the diagnostic events. The first is the one
// nearest the refusal; the rest are it being passed up.
func accountRefusal(resp protocol.SimulateTransactionResponse) string {
	if !strings.Contains(resp.Error, "Error(Auth,") || contractErrorPattern.MatchString(resp.Error) {
		return ""
	}
	for _, encoded := range resp.EventsXDR {
		var event xdr.DiagnosticEvent
		if err := xdr.SafeUnmarshalBase64(encoded, &event); err != nil || event.Event.Body.V0 == nil {
			continue
		}
		for _, topic := range event.Event.Body.V0.Topics {
			if topic.Type == xdr.ScValTypeScvError && topic.Error != nil &&
				topic.Error.Type == xdr.ScErrorTypeSceContract && topic.Error.ContractCode != nil {
				return fmt.Sprintf(": the account said Error(Contract, #%d)", *topic.Error.ContractCode)
			}
		}
	}
	return ""
}
