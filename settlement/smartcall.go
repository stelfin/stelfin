package settlement

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"

	"github.com/stellar/go-stellar-sdk/txnbuild"
)

// smartAuthLedgers is how long a smart account's own entry is good for, past
// the ledger it was simulated against: about an hour. The transaction carrying
// it has time bounds that end sooner.
const smartAuthLedgers = 720

// SmartCallRequest is a call a smart account makes, approved by the member who
// sends it.
type SmartCallRequest struct {
	CallRequest
	// Account is the smart account's C-address.
	Account string
	// Rule is the context rule the call is checked against, and RuleSigners the
	// members it lists. The account's own policies decide whether one is enough.
	Rule        uint32
	RuleSigners []string
	// MaxCalls is the most calls the account may be asked to authorise: the one
	// it makes, and those made under it in its name. All are checked against
	// Rule. Zero is one.
	MaxCalls int
}

// ErrTooManyCalls reports a call that does more in the account's name than
// whoever asked for it expected.
var ErrTooManyCalls = errors.New("settlement: the call does more in the account's name than was expected")

// ErrTooManyEvents reports a call that simulates and that the network would then
// refuse, for publishing more than one transaction may.
var ErrTooManyEvents = errors.New("settlement: the call publishes more than one transaction may")

// PrepareSmartCall builds a call that a smart account makes on the authority of
// the member who sends it, who signs an ordinary transaction and nothing else.
//
// Simulated twice. The first asks what the account would have to authorise and
// runs none of its rules. The second carries the authorisation, and so runs
// them: a call the rules refuse fails here, before anybody is asked to sign.
func (c *Client) PrepareSmartCall(ctx context.Context, req SmartCallRequest) (*PreparedCall, error) {
	if c.soroban == nil {
		return nil, ErrNoSoroban
	}
	if len(req.Auth) > 0 {
		return nil, ErrAuthSupplied
	}
	invoke, err := invocation(req.CallRequest)
	if err != nil {
		return nil, err
	}
	timeout := req.Timeout
	if timeout == 0 {
		timeout = SorobanTimeout
	}
	built, err := c.Build(ctx, BuildRequest{
		Source: req.Source, Operations: []txnbuild.Operation{invoke}, Timeout: timeout,
	})
	if err != nil {
		return nil, err
	}
	asked, err := c.Simulate(ctx, built)
	if err != nil {
		return nil, err
	}
	asks, err := CallsAsked(asked, req.Account)
	if err != nil {
		return nil, err
	}
	if asks > max(req.MaxCalls, 1) {
		return nil, fmt.Errorf("%w: %d", ErrTooManyCalls, asks)
	}
	nonce, err := newNonce()
	if err != nil {
		return nil, err
	}
	auth, err := c.BuildDelegatedAuth(DelegatedRequest{
		Simulation: asked, Account: req.Account, ContextRuleIDs: slices.Repeat([]uint32{req.Rule}, asks),
		RuleSigners: req.RuleSigners, Members: []string{req.Source}, Source: req.Source,
		Nonce: nonce, CurrentLedger: asked.LatestLedger, ExpirationLedger: asked.LatestLedger + smartAuthLedgers,
	})
	if err != nil {
		return nil, err
	}
	withAuth, sim, err := c.SimulateWithAuth(ctx, built, auth)
	if err != nil {
		return nil, err
	}
	if sim.EventBytes > MaxEventBytes {
		return nil, fmt.Errorf("%w: %d bytes", ErrTooManyEvents, sim.EventBytes)
	}
	assembled, err := c.Assemble(withAuth, sim)
	if err != nil {
		return nil, err
	}
	if _, err := c.DescribeTx(assembled); err != nil {
		return nil, err
	}
	return &PreparedCall{Transaction: assembled, Simulation: sim}, nil
}

// CallsAsked counts the calls a simulation says an account would authorise. None is
// left for BuildDelegatedAuth to say.
func CallsAsked(sim *Simulation, account string) (int, error) {
	entries, err := decodeAuth(sim.Auth)
	if err != nil {
		return 0, err
	}
	for _, entry := range entries {
		if isFor(entry, account) {
			return invocations(entry.RootInvocation), nil
		}
	}
	return 0, nil
}

// newNonce is a number no other authorisation from the same address has used.
func newNonce() (int64, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return 0, fmt.Errorf("settlement: nonce: %w", err)
	}
	return int64(binary.BigEndian.Uint64(b[:]) >> 1), nil
}
