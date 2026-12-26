//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"os"
	"regexp"
	"slices"
	"testing"
	"time"

	"github.com/stellar/go-stellar-sdk/clients/horizonclient"
	"github.com/stellar/go-stellar-sdk/keypair"
	"github.com/stellar/go-stellar-sdk/network"
	"github.com/stellar/go-stellar-sdk/strkey"
	"github.com/stellar/go-stellar-sdk/txnbuild"
	"github.com/stellar/go-stellar-sdk/xdr"

	"github.com/stelfin/stelfin/contracts"
	"github.com/stelfin/stelfin/contracts/treasuryabi"
	"github.com/stelfin/stelfin/internal/pgtest"
	"github.com/stelfin/stelfin/settlement"
)

// recordEnv names a file to write what happened to, with every transaction's
// hash. `make demo-treasury` sets it.
const recordEnv = "STELFIN_DEMO_RECORD"

// TestGuardedTreasuryEndToEnd creates a guarded treasury from a chat, on
// testnet, pays from it, and then tries to break its rules.
//
// The first half is the bot, as somebody in the chat meets it. The second half
// leaves the bot out. It takes the server's own key, and then a member's, and
// builds the payments stelfin would never build, and sends them to the network
// anyway. Each lands in a ledger as a failed transaction: it was the network
// that refused it, and not a check in this repository.
//
// Then two members sign one of the refused payments together, and it is paid.
func TestGuardedTreasuryEndToEnd(t *testing.T) {
	horizon := &horizonclient.Client{HorizonURL: horizonURL, HTTP: &http.Client{Timeout: 60 * time.Second}}
	for _, name := range []string{
		contracts.TreasuryAccount, contracts.PayeePolicy, contracts.SpendingPolicy, contracts.ThresholdPolicy,
	} {
		if _, err := contracts.Lookup(name, contracts.Testnet); err != nil {
			t.Fatalf("%s is not pinned for testnet: %v", name, err)
		}
	}

	w := newGuardedWorkspace(t, horizon, keypair.MustRandom().Address(), nil)
	chat, base, operator, ada, ben := w.chat, w.base, w.operator, w.ada, w.ben
	payee := funded(t, horizon, "payee")
	stranger := funded(t, horizon, "stranger")
	rec := &record{t: t, horizon: horizon}

	// ---- The rules, in one line of chat.

	const asked = "/create-treasury ops alone:20 together:2 asset:XLM recipients:"
	reply := chat.ask(adaID, "ada", asked+payee.Address())
	mustContain(t, reply, "ops is created, at")
	mustContain(t, reply, "Any one of them alone may pay up to 20.00 XLM in all, over about a day, and only to:")
	mustContain(t, reply, "Anything else, a change to these rules included, takes 2 of them signing together.")
	mustContain(t, reply, "stelfin is not one of the signers")
	treasury := regexp.MustCompile(`\bC[A-Z2-7]{55}\b`).FindString(reply)
	if treasury == "" {
		t.Fatalf("the reply does not say where the treasury is:\n%s", reply)
	}
	rec.Asked, rec.Treasury, rec.Rules = asked+payee.Address(), treasury, reply
	mustContain(t, chat.ask(carolID, "carol", "/treasuries"), "under rules the network checks")

	reply = chat.ask(adaID, "ada", "/deposit 60 XLM")
	mustContain(t, reply, "leaves only as its rules allow")
	sent := memberCall(t, base, linkToken(t, reply, base, "call")).send(t, base, ada)
	rec.add("Ada puts 60 XLM in", "paid", sent.Hash, "")

	// ---- One member, one signature, inside the rules.

	before := native(t, horizon, payee.Address())
	reply = chat.ask(adaID, "ada", "/pay 12 to "+payee.Address()+" asset:XLM")
	mustContain(t, reply, "Its rules let you make this one alone")
	pay := memberCall(t, base, linkToken(t, reply, base, "call"))
	mustContain(t, pay.Says, "Pay 12.00 XLM to "+payee.Address())
	pay.refuse(t, base, ben, http.StatusBadRequest)
	sent = pay.send(t, base, ada)
	rec.add("Ada alone pays 12 XLM to the listed payee", "paid", sent.Hash, "")
	if got, want := native(t, horizon, payee.Address()), plus(t, before, 12); got != want {
		t.Fatalf("the payee holds %s, want %s", got, want)
	}

	// The limit is the treasury's and not each member's, so Ben has what Ada
	// left of it. All of this is refused before anybody signs.
	mustContain(t, chat.ask(benID, "ben", "/rules"), "Left of that now: 8.00 XLM.")
	mustContain(t, chat.ask(benID, "ben", "/pay 9 to "+payee.Address()+" asset:XLM"), "more than ops lets one member pay alone")
	mustContain(t, chat.ask(benID, "ben", "/pay 5 to "+stranger.Address()+" asset:XLM"), "isn't one a member of ops may pay alone")
	grant(t, chat, carolID, "carol", "proposer")
	mustContain(t, chat.ask(carolID, "carol", "/pay 1 to "+payee.Address()+" asset:XLM"), "isn't one of the signers of ops")

	// ---- Now without the bot. The same calls, built by hand and sent.

	b := newBreaker(t, treasury)
	pays := func(to string, xlm int64) attempt {
		return attempt{Contract: b.xlm, Function: "transfer", Args: []xdr.ScVal{
			b.address(treasury), b.address(to), b.amount(xlm * 10_000_000),
		}, Rule: 1}
	}
	members := []string{ada.Address(), ben.Address()}

	// A payment the rules allow, simulated and never sent. What it reads and
	// writes is what the refused ones below need too, so each of those is sent
	// with it: they fail on the rules, and not for want of something to read.
	allowed := b.simulate(pays(payee.Address(), 1), ada, members)

	broken := func(what string, a attempt, sender *keypair.Full, signers []string, with *settlement.Simulation, code uint32) {
		t.Helper()
		hash := b.send(a, sender, signers, with, code)
		rec.add(what, "refused", hash, fmt.Sprint(code))
	}
	broken("stelfin's own server key signs a payment to itself",
		pays(operator.Address(), 5), operator, []string{operator.Address()}, allowed, notASigner)
	forged := pays(operator.Address(), 5)
	forged.Unsigned = ada.Address()
	broken("stelfin's own server says Ada signed, and she did not",
		forged, operator, members, allowed, 0)
	broken("Ada alone pays a stranger", pays(stranger.Address(), 5), ada, members, allowed, 4005)
	broken("Ada alone pays the listed payee more than is left of the day's limit",
		pays(payee.Address(), 9), ada, members, allowed, 3221)

	loosen := attempt{
		Contract: treasury, Function: "remove_context_rule", Args: []xdr.ScVal{treasuryabi.U32(1)}, Rule: 0,
	}
	both := loosen
	both.With = ben
	broken("Ada alone removes the rule", loosen, ada, members, b.simulate(both, ada, members), 3202)

	// ---- And the same stranger, with two of them agreeing.

	before = native(t, horizon, stranger.Address())
	together := pays(stranger.Address(), 5)
	together.Rule, together.With = 0, ben
	hash := b.send(together, ada, members, b.simulate(together, ada, members), accepted)
	rec.add("Ada and Ben together pay the stranger 5 XLM", "paid", hash, "")
	if got, want := native(t, horizon, stranger.Address()), plus(t, before, 5); got != want {
		t.Fatalf("the stranger holds %s, want %s", got, want)
	}

	// Nothing that was refused moved anything: sixty in, twelve and five out.
	mustContain(t, chat.ask(carolID, "carol", "/balance"), "43.00 XLM")
	mustContain(t, chat.ask(carolID, "carol", "/rules"), "Left of that now: 8.00 XLM.")
	rec.write()
}

// guardedWorkspace is a running server and a chat with two approvers in it,
// Ada and Ben, who have wallets, and Carol, who has one and may not approve.
type guardedWorkspace struct {
	chat                      *group
	base                      string
	operator, ada, ben, carol *keypair.Full
}

func newGuardedWorkspace(
	t *testing.T, horizon *horizonclient.Client, issuer string, extra map[string]string,
) guardedWorkspace {
	t.Helper()
	operator := funded(t, horizon, "operator")
	ada := funded(t, horizon, "ada")
	ben := funded(t, horizon, "ben")
	carol := funded(t, horizon, "carol") // has a wallet, and is not a signer

	db, err := pgtest.Start(freePort(t), func(string) error { return nil })
	if err != nil {
		t.Fatalf("start postgres: %v", err)
	}
	t.Cleanup(func() { _ = db.Stop() })
	telegram := newFakeTelegram(t)
	port := freePort(t)
	base := fmt.Sprintf("http://localhost:%d", port)
	root, err := horizon.Root()
	if err != nil {
		t.Fatalf("read the network's latest ledger: %v", err)
	}
	env := map[string]string{
		"STELFIN_HTTP_ADDR":               fmt.Sprintf("127.0.0.1:%d", port),
		"STELFIN_BASE_URL":                base,
		"STELFIN_DATABASE_URL":            db.DSN,
		"STELFIN_NETWORK":                 "testnet",
		"STELFIN_HORIZON_URL":             horizonURL,
		"STELFIN_SOROBAN_RPC_URL":         sorobanURL,
		"STELFIN_SOROBAN_START_LEDGER":    fmt.Sprint(root.HorizonSequence),
		"STELFIN_WEBAUTH_SEED":            keypair.MustRandom().Seed(),
		"STELFIN_ASSET_CODE":              "USDC",
		"STELFIN_ASSET_ISSUER":            issuer,
		"STELFIN_CONFIRM_TOKEN_SECRET":    confirmSecret,
		"STELFIN_TELEGRAM_BOT_TOKEN":      botToken,
		"STELFIN_TELEGRAM_WEBHOOK_SECRET": webhookSecret,
		"STELFIN_TELEGRAM_API_URL":        telegram.URL,
		"STELFIN_SHUTDOWN_GRACE":          "5s",
	}
	for name, value := range extra {
		env[name] = value
	}
	operatorKey(t, env, operator)
	startServer(t, base, env)

	chat := &group{t: t, base: base, telegram: telegram}

	mustContain(t, chat.ask(adaID, "ada", "/setup Guarded DAO"), "Guarded DAO")
	linkWallet(t, chat, base, adaID, "ada", ada)
	linkWallet(t, chat, base, benID, "ben", ben)
	linkWallet(t, chat, base, carolID, "carol", carol)
	grant(t, chat, benID, "ben", "approver")
	grant(t, chat, carolID, "carol", "observer")
	return guardedWorkspace{chat: chat, base: base, operator: operator, ada: ada, ben: ben, carol: carol}
}

// What a refused attempt is expected to say. A contract's own code where it
// has one, and these where not.
const (
	accepted   = ^uint32(0)
	notASigner = 3016
)

// attempt is a call a treasury is asked to make.
type attempt struct {
	Contract, Function string
	Args               []xdr.ScVal
	// Rule is the context rule it claims.
	Rule uint32
	// With signs as well as the sender.
	With *keypair.Full
	// Unsigned is a member it says signed, who did not.
	Unsigned string
}

// breaker sends calls to a treasury without asking stelfin.
type breaker struct {
	t        *testing.T
	client   *settlement.Client
	treasury string
	xlm      string
	// nonce is every attempt's. One that fails does not use it up, and a call
	// can only be sent with what another one reads if they share it.
	nonce int64
}

func newBreaker(t *testing.T, treasury string) *breaker {
	t.Helper()
	client, err := settlement.New(settlement.Config{
		HorizonURL: horizonURL, NetworkPassphrase: network.TestNetworkPassphrase,
	})
	if err != nil {
		t.Fatal(err)
	}
	if client, err = client.DialSoroban(sorobanURL, nil); err != nil {
		t.Fatal(err)
	}
	xlm, err := client.AssetContract(txnbuild.NativeAsset{})
	if err != nil {
		t.Fatal(err)
	}
	return &breaker{t: t, client: client, treasury: treasury, xlm: xlm, nonce: time.Now().UnixNano()}
}

func (b *breaker) address(a string) xdr.ScVal {
	b.t.Helper()
	v, err := treasuryabi.Address(a)
	if err != nil {
		b.t.Fatal(err)
	}
	return v
}

func (b *breaker) amount(stroops int64) xdr.ScVal {
	b.t.Helper()
	v, err := treasuryabi.Amount(big.NewInt(stroops))
	if err != nil {
		b.t.Fatal(err)
	}
	return v
}

// build is the call, and what authorises it.
func (b *breaker) build(
	ctx context.Context, a attempt, sender *keypair.Full, signers []string,
) (*txnbuild.Transaction, *settlement.DelegatedAuth) {
	b.t.Helper()
	raw, err := strkey.Decode(strkey.VersionByteContract, a.Contract)
	if err != nil {
		b.t.Fatal(err)
	}
	var id xdr.ContractId
	copy(id[:], raw)
	req := settlement.BuildRequest{
		Source: sender.Address(), Timeout: 5 * time.Minute,
		Operations: []txnbuild.Operation{&txnbuild.InvokeHostFunction{HostFunction: xdr.HostFunction{
			Type: xdr.HostFunctionTypeHostFunctionTypeInvokeContract,
			InvokeContract: &xdr.InvokeContractArgs{
				ContractAddress: xdr.ScAddress{Type: xdr.ScAddressTypeScAddressTypeContract, ContractId: &id},
				FunctionName:    xdr.ScSymbol(a.Function), Args: a.Args,
			},
		}}},
	}
	// Testnet leaves a read unanswered now and then, and asking again is all it
	// takes. Nothing has been sent.
	var tx *txnbuild.Transaction
	var asked *settlement.Simulation
	for try := 1; ; try++ {
		short, cancel := context.WithTimeout(ctx, 15*time.Second)
		if tx, err = b.client.Build(short, req); err == nil {
			asked, err = b.client.Simulate(short, tx)
		}
		cancel()
		if err == nil {
			break
		}
		if try == 3 || !errors.Is(err, context.DeadlineExceeded) {
			b.t.Fatalf("build %s: %v", a.Function, err)
		}
	}
	calls, err := settlement.CallsAsked(asked, b.treasury)
	if err != nil {
		b.t.Fatal(err)
	}
	delegated := settlement.DelegatedRequest{
		Simulation: asked, Account: b.treasury, ContextRuleIDs: slices.Repeat([]uint32{a.Rule}, calls), RuleSigners: signers,
		Members: []string{sender.Address()}, Source: sender.Address(),
		Nonce: b.nonce, CurrentLedger: asked.LatestLedger, ExpirationLedger: asked.LatestLedger + 100,
	}
	if a.Unsigned != "" {
		delegated.Members, delegated.Source = []string{a.Unsigned}, ""
	}
	if a.With != nil {
		delegated.Members = append(delegated.Members, a.With.Address())
	}
	auth, err := b.client.BuildDelegatedAuth(delegated)
	if err != nil {
		b.t.Fatalf("authorise %s: %v", a.Function, err)
	}
	if a.With != nil {
		signature, err := a.With.Sign(auth.Members[0].Hash[:])
		if err != nil {
			b.t.Fatal(err)
		}
		if err := auth.Attach(a.With.Address(), signature); err != nil {
			b.t.Fatal(err)
		}
	}
	if a.Unsigned != "" {
		// Their entry is the part that would need their key. It is left out.
		auth.Entries, auth.Members = auth.Entries[:1], nil
	}
	return tx, auth
}

func (b *breaker) simulate(a attempt, sender *keypair.Full, signers []string) *settlement.Simulation {
	b.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	tx, auth := b.build(ctx, a, sender, signers)
	_, sim, err := b.client.SimulateWithAuth(ctx, tx, auth)
	if err != nil {
		b.t.Fatalf("%s should have been allowed: %v", a.Function, err)
	}
	return sim
}

// send puts an attempt on the ledger with the footprint of one the treasury
// allows, and says which transaction it was. The code is what the network gives
// as its reason, and accepted for a call it should make.
func (b *breaker) send(
	a attempt, sender *keypair.Full, signers []string, with *settlement.Simulation, code uint32,
) string {
	b.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	tx, auth := b.build(ctx, a, sender, signers)

	_, _, err := b.client.SimulateWithAuth(ctx, tx, auth)
	got, coded := settlement.ContractErrorCode(err)
	switch {
	case code == accepted && err != nil:
		b.t.Fatalf("%s should have been allowed: %v", a.Function, err)
	case code != accepted && err == nil:
		b.t.Fatalf("%s should have been refused with %d", a.Function, code)
	case code != accepted && code != 0 && (!coded || got != code):
		b.t.Fatalf("%s was refused with %d, want %d: %v", a.Function, got, code, err)
	}

	// Sent whatever simulation said, which no wallet and no server would do.
	op := *tx.Operations()[0].(*txnbuild.InvokeHostFunction)
	op.Auth = auth.Entries
	source := tx.SourceAccount()
	rebuilt, err := txnbuild.NewTransaction(txnbuild.TransactionParams{
		SourceAccount: &source, BaseFee: txnbuild.MinBaseFee * 10,
		Preconditions: txnbuild.Preconditions{TimeBounds: tx.Timebounds()},
		Operations:    []txnbuild.Operation{&op},
	})
	if err != nil {
		b.t.Fatal(err)
	}
	assembled, err := b.client.Assemble(rebuilt, with)
	if err != nil {
		b.t.Fatalf("assemble %s: %v", a.Function, err)
	}
	signed, err := assembled.Sign(network.TestNetworkPassphrase, sender)
	if err != nil {
		b.t.Fatal(err)
	}
	res, err := b.client.SubmitSoroban(ctx, signed)
	if err != nil {
		b.t.Fatalf("send %s: %v", a.Function, err)
	}
	if res.Failed != (code != accepted) {
		b.t.Fatalf("%s in transaction %s: failed is %v", a.Function, res.Hash, res.Failed)
	}
	return res.Hash
}

// record is what happened, for somebody to look up.
type record struct {
	t       *testing.T
	horizon *horizonclient.Client

	Network  string `json:"network"`
	At       string `json:"at"`
	Asked    string `json:"asked"`
	Treasury string `json:"treasury"`
	Rules    string `json:"rules"`
	Steps    []step `json:"steps"`
}

type step struct {
	What    string `json:"what"`
	Outcome string `json:"outcome"`
	Tx      string `json:"tx"`
	Ledger  int32  `json:"ledger"`
	// Code is the reason the treasury's contracts gave. Zero is the network
	// itself refusing a signature that is not there.
	Code string `json:"code,omitempty"`
	// Arrived is where each payment to another chain was paid out.
	Arrived []arrival `json:"arrived,omitempty"`
}

type arrival struct {
	Chain   string `json:"chain"`
	Address string `json:"address"`
	Link    string `json:"link"`
}

// add reads the transaction back from the network, so that what is recorded is
// the ledger's account of it.
func (r *record) add(what, outcome, hash, code string) {
	r.t.Helper()
	tx, err := r.horizon.TransactionDetail(hash)
	for attempt := 0; err != nil && attempt < 10; attempt++ {
		time.Sleep(2 * time.Second)
		tx, err = r.horizon.TransactionDetail(hash)
	}
	if err != nil {
		r.t.Fatalf("read transaction %s: %v", hash, err)
	}
	if tx.Successful != (outcome == "paid") {
		r.t.Fatalf("%s: transaction %s has successful=%v", what, hash, tx.Successful)
	}
	if outcome == "refused" {
		// Refused by what ran, and not because it ran out of something.
		var result xdr.TransactionResult
		if err := xdr.SafeUnmarshalBase64(tx.ResultXdr, &result); err != nil {
			r.t.Fatal(err)
		}
		ops, ok := result.OperationResults()
		if !ok || len(ops) != 1 || ops[0].Tr == nil || ops[0].Tr.InvokeHostFunctionResult == nil ||
			ops[0].Tr.InvokeHostFunctionResult.Code != xdr.InvokeHostFunctionResultCodeInvokeHostFunctionTrapped {
			r.t.Fatalf("%s: transaction %s failed for some other reason: %s", what, hash, tx.ResultXdr)
		}
	}
	r.Steps = append(r.Steps, step{What: what, Outcome: outcome, Tx: hash, Ledger: tx.Ledger, Code: code})
	r.t.Logf("%-8s %s\n         https://stellar.expert/explorer/testnet/tx/%s", outcome, what, hash)
}

func (r *record) write() {
	r.t.Helper()
	path := os.Getenv(recordEnv)
	if path == "" {
		return
	}
	r.Network, r.At = "testnet", time.Now().UTC().Format(time.RFC3339)
	raw, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(path, append(raw, '\n'), 0o644); err != nil {
		r.t.Fatal(err)
	}
	r.t.Logf("written to %s", path)
}

// holdAGuardedTreasury leaves a guarded treasury with money in it, and a payment
// its rules allow waiting for a browser to sign it. The payer is somebody with
// nothing else waiting, for the reason holdAContractTreasury gives.
func holdAGuardedTreasury(
	t *testing.T, chat *group, base string, w world, note func(format string, args ...any),
) {
	t.Helper()
	hal := funded(t, w.horizon, "hal")
	chat.ask(halID, "hal", "/whoami")
	linkWallet(t, chat, base, halID, "hal", hal)
	grant(t, chat, halID, "hal", "approver")

	reply := chat.ask(adaID, "ada", "/create-treasury till alone:20 together:2 asset:XLM recipients:"+w.recipient)
	mustContain(t, reply, "till is created, at")
	treasury := regexp.MustCompile(`\bC[A-Z2-7]{55}\b`).FindString(reply)
	memberCall(t, base, linkToken(t, chat.ask(halID, "hal", "/deposit 30 XLM treasury:till"), base, "call")).
		send(t, base, hal)
	note("guarded treasury: %s", treasury)
	note("hal seed:       %s", hal.Seed())
	note("call pay (hal): %s/call#%s", base,
		linkToken(t, chat.ask(halID, "hal", "/pay 12 to "+w.recipient+" asset:XLM treasury:till"), base, "call"))
}
