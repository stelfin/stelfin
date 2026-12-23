package api

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stellar/go-stellar-sdk/keypair"

	"github.com/stelfin/stelfin/internal/money"
	"github.com/stelfin/stelfin/ledger/store"
)

// proposalPolicyJSON is the policy object GET /v1/proposal sends, read back
// the way the approve page reads it.
type proposalPolicyJSON struct {
	Version     int      `json:"version"`
	Signers     int      `json:"signers"`
	HaveSigners int      `json:"have_signers"`
	Role        string   `json:"role"`
	HaveRole    bool     `json:"have_role"`
	Unlisted    []string `json:"unlisted"`
	Met         bool     `json:"met"`
	Blocked     string   `json:"blocked"`
}

type proposalJSON struct {
	Have   int32               `json:"have"`
	Need   int32               `json:"need"`
	Ready  bool                `json:"ready"`
	Policy *proposalPolicyJSON `json:"policy"`
}

// sentBody is what GET /v1/proposal would send for the proposal as it stands
// now, encoded and decoded as JSON.
func (f *proposalFixture) sentBody(t *testing.T, id store.ProposalID) (*ProposalView, proposalJSON, map[string]json.RawMessage) {
	t.Helper()
	view, err := f.svc.LoadProposal(context.Background(), f.scope, id)
	if err != nil {
		t.Fatalf("LoadProposal: %v", err)
	}
	raw, err := json.Marshal(proposalBody(view, "Test SDF Network ; September 2015"))
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	var body proposalJSON
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if err := json.Unmarshal(raw, &keys); err != nil {
		t.Fatalf("decode: %v", err)
	}
	// ready is what it was before the policy object existed, and agrees with it.
	if body.Ready != view.Ready() {
		t.Errorf("ready %v, but the view is ready %v", body.Ready, view.Ready())
	}
	if body.Policy != nil && body.Ready != (body.Have >= body.Need && body.Policy.Met) {
		t.Errorf("ready %v disagrees with weight %d/%d and policy met %v", body.Ready, body.Have, body.Need, body.Policy.Met)
	}
	return view, body, keys
}

func TestTheProposalSaysNothingOfAPolicyWhenThereIsNone(t *testing.T) {
	f := newProposalFixture(t, "proposal-body-no-policy")
	view, err := f.proposeTo(keypair.MustRandom().Address(), "10")
	if err != nil {
		t.Fatalf("propose: %v", err)
	}
	f.signBoth(t, view)

	_, body, keys := f.sentBody(t, view.Proposal.ID)
	if _, there := keys["policy"]; there {
		t.Errorf("a treasury with no policy was sent a policy: %s", keys["policy"])
	}
	if !body.Ready {
		t.Error("a fully signed proposal with no policy is not ready")
	}
}

func TestTheProposalSaysWhenItsPolicyIsMet(t *testing.T) {
	f := newProposalFixture(t, "proposal-body-policy-met")
	f.putInForce(t, store.ApprovalRules{Tiers: []store.PolicyTier{{Above: money.MustParse("100"), Signers: 3}}})
	view, err := f.proposeTo(keypair.MustRandom().Address(), "50")
	if err != nil {
		t.Fatalf("propose: %v", err)
	}
	f.signBoth(t, view)

	loaded, body, _ := f.sentBody(t, view.Proposal.ID)
	p := body.Policy
	if p == nil {
		t.Fatal("a treasury with a policy was sent none")
	}
	if p.Version != loaded.Policy.Version || p.Version < 1 {
		t.Errorf("version %d, want the policy in force (%d)", p.Version, loaded.Policy.Version)
	}
	if !p.Met || p.Blocked != "" || p.Signers != 0 || p.HaveSigners != 2 || p.Role != "" || p.HaveRole {
		t.Errorf("policy = %+v, want met with nothing more asked", p)
	}
	if p.Unlisted == nil || len(p.Unlisted) != 0 {
		t.Errorf("unlisted = %#v, want an empty list", p.Unlisted)
	}
	if !body.Ready {
		t.Error("a proposal meeting its weight and its policy is not ready")
	}
}

func TestTheProposalSaysWhenItsPolicyIsShortOfASigner(t *testing.T) {
	f := newProposalFixture(t, "proposal-body-policy-short")
	f.putInForce(t, store.ApprovalRules{Tiers: []store.PolicyTier{{Above: money.MustParse("100"), Signers: 3}}})
	view, err := f.proposeTo(keypair.MustRandom().Address(), "250")
	if err != nil {
		t.Fatalf("propose: %v", err)
	}
	f.signBoth(t, view)

	_, body, _ := f.sentBody(t, view.Proposal.ID)
	p := body.Policy
	if p == nil {
		t.Fatal("a treasury with a policy was sent none")
	}
	if p.Met || p.Signers != 3 || p.HaveSigners != 2 || p.Blocked != "" {
		t.Errorf("policy = %+v, want 3 signers asked, 2 had, not met, nothing blocked", p)
	}
	// The network's weight is met; the policy is what holds it back.
	if body.Have < body.Need || body.Ready {
		t.Errorf("have %d of %d, ready %v: want the weight met and not ready", body.Have, body.Need, body.Ready)
	}
}

func TestTheProposalSaysAPayeeIsOnHoldAndUntilWhen(t *testing.T) {
	f := newProposalFixture(t, "proposal-body-policy-hold")
	bolt := store.PolicyPayee{Name: "bolt", Address: keypair.MustRandom().Address()}
	view, err := f.proposeTo(bolt.Address, "10")
	if err != nil {
		t.Fatalf("propose: %v", err)
	}
	f.signBoth(t, view)
	// bolt is listed after the payment was proposed, as a new payee with a
	// day's hold.
	f.putInForce(t, store.ApprovalRules{Payees: []store.PolicyPayee{bolt}, Outside: store.OutsideRefuse, Hold: 24 * time.Hour})

	loaded, body, _ := f.sentBody(t, view.Proposal.ID)
	p := body.Policy
	if p == nil {
		t.Fatal("a treasury with a policy was sent none")
	}
	if p.Met || body.Ready {
		t.Errorf("met %v, ready %v: a payee on hold is paid by neither", p.Met, body.Ready)
	}
	var hold *PayeeOnHoldError
	if !errors.As(loaded.Policy.Blocked, &hold) {
		t.Fatalf("blocked by %v, want a payee on hold", loaded.Policy.Blocked)
	}
	until := hold.Until.UTC().Format(time.RFC3339)
	if !strings.Contains(p.Blocked, "bolt") || !strings.Contains(p.Blocked, bolt.Address) || !strings.Contains(p.Blocked, until) {
		t.Errorf("blocked = %q, want bolt's name, address and %s", p.Blocked, until)
	}
	if strings.Contains(p.Blocked, "api:") {
		t.Errorf("blocked = %q reads like a log line, not a sentence", p.Blocked)
	}
}

func TestTheProposalSaysAPayeeIsOffTheList(t *testing.T) {
	f := newProposalFixture(t, "proposal-body-policy-unlisted")
	acme := store.PolicyPayee{Name: "acme", Address: keypair.MustRandom().Address()}
	f.putInForce(t, store.ApprovalRules{Payees: []store.PolicyPayee{acme}, Outside: store.OutsideRefuse})
	view, err := f.proposeTo(acme.Address, "10")
	if err != nil {
		t.Fatalf("propose: %v", err)
	}
	f.signBoth(t, view)
	f.putInForce(t, store.ApprovalRules{Outside: store.OutsideRefuse})

	_, body, _ := f.sentBody(t, view.Proposal.ID)
	if p := body.Policy; p == nil || p.Met || !strings.Contains(p.Blocked, acme.Address) || strings.Contains(p.Blocked, "api:") {
		t.Errorf("policy = %+v, want acme's address blocked in a sentence", p)
	}
}

func TestBlockedIsWordedFromTheErrorNotItsMessage(t *testing.T) {
	payee := store.PolicyPayee{Name: "acme", Address: keypair.MustRandom().Address()}
	for name, c := range map[string]struct {
		err  error
		want string
	}{
		"nothing":         {nil, ""},
		"on hold":         {&PayeeOnHoldError{Payee: payee, Until: time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)}, "acme (" + payee.Address + ") is a new payee on hold, and can be paid from 2027-01-02T03:04:05Z."},
		"on hold, no day": {&PayeeOnHoldError{Payee: payee}, "acme (" + payee.Address + ") is a new payee on hold, with no date it can be paid from yet."},
		"off the list":    {&PayeeNotListedError{Address: payee.Address}, payee.Address + " is not on this treasury's payee list, and the policy refuses payments to anyone who is not."},
		"anything else":   {ErrPolicyNotMet, "The treasury's approval policy refuses this payment."},
	} {
		if got := blockedSentence(c.err); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}
