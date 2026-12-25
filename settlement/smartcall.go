package settlement

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"fmt"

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
}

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
	nonce, err := newNonce()
	if err != nil {
		return nil, err
	}
	auth, err := c.BuildDelegatedAuth(DelegatedRequest{
		Simulation: asked, Account: req.Account, ContextRuleIDs: []uint32{req.Rule},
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
	assembled, err := c.Assemble(withAuth, sim)
	if err != nil {
		return nil, err
	}
	if _, err := c.DescribeTx(assembled); err != nil {
		return nil, err
	}
	return &PreparedCall{Transaction: assembled, Simulation: sim}, nil
}

// newNonce is a number no other authorisation from the same address has used.
func newNonce() (int64, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return 0, fmt.Errorf("settlement: nonce: %w", err)
	}
	return int64(binary.BigEndian.Uint64(b[:]) >> 1), nil
}
