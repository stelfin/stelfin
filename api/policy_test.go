package api

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stellar/go-stellar-sdk/keypair"

	"github.com/stelfin/stelfin/chat"
	"github.com/stelfin/stelfin/internal/money"
	"github.com/stelfin/stelfin/ledger/store"
)

func TestEvaluatePolicy(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	acme := store.PolicyPayee{Name: "acme", Address: keypair.MustRandom().Address()}
	fresh := store.PolicyPayee{Name: "fresh", Address: keypair.MustRandom().Address()}
	lost := store.PolicyPayee{Name: "lost", Address: keypair.MustRandom().Address()}
	stranger := keypair.MustRandom().Address()
	muxed := func(p string) string { return muxedAddress(t, p, 7) }
	payable := map[string]time.Time{acme.Address: now.Add(-time.Hour), fresh.Address: now.Add(time.Hour)}
	tiers := []store.PolicyTier{
		{Above: money.MustParse("1000"), Signers: 2},
		{Above: money.MustParse("10000"), Signers: 3},
		{Above: money.MustParse("50000"), Role: chat.RoleAdmin},
	}
	rules := func(outside string) store.ApprovalRules {
		return store.ApprovalRules{Tiers: tiers, Payees: []store.PolicyPayee{acme, fresh, lost}, Outside: outside}
	}

	for _, tc := range []struct {
		name     string
		rules    store.ApprovalRules
		amount   string
		to       []string
		signers  int
		role     chat.Role
		blocked  error
		unlisted int
	}{
		{"under every tier", rules(store.OutsideRefuse), "999", []string{acme.Address}, 0, chat.RoleNone, nil, 0},
		// "Over" means over: a tier does not apply at its own amount.
		{"at a tier's amount", rules(store.OutsideRefuse), "1000", []string{acme.Address}, 0, chat.RoleNone, nil, 0},
		{"over the first tier", rules(store.OutsideRefuse), "1000.0000001", []string{acme.Address}, 2, chat.RoleNone, nil, 0},
		{"over two tiers takes the larger", rules(store.OutsideRefuse), "20000", []string{acme.Address}, 3, chat.RoleNone, nil, 0},
		{"a role tier keeps the signer tiers below it", rules(store.OutsideRefuse), "60000", []string{acme.Address}, 3, chat.RoleAdmin, nil, 0},
		{"off the list, refused", rules(store.OutsideRefuse), "10", []string{stranger}, 0, chat.RoleNone, ErrPayeeNotListed, 0},
		{"off the list, one more signer, at least two", rules(store.OutsideExtra), "10", []string{stranger}, 2, chat.RoleNone, nil, 1},
		{"off the list, one more than the tier", rules(store.OutsideExtra), "20000", []string{stranger}, 4, chat.RoleNone, nil, 1},
		{"off the list, allowed", rules(store.OutsideAllow), "10", []string{stranger}, 0, chat.RoleNone, nil, 0},
		{"on the list, still on hold", rules(store.OutsideAllow), "10", []string{fresh.Address}, 0, chat.RoleNone, &PayeeOnHoldError{}, 0},
		// Listed, with no date: never put in force here, so never payable.
		{"on the list, with no date", rules(store.OutsideAllow), "10", []string{lost.Address}, 0, chat.RoleNone, &PayeeOnHoldError{}, 0},
		{"one bad payee in a batch is enough", rules(store.OutsideRefuse), "10", []string{acme.Address, stranger}, 0, chat.RoleNone, ErrPayeeNotListed, 0},
		// A muxed address is the account it belongs to, in every one of those.
		{"muxed, on the list", rules(store.OutsideRefuse), "10", []string{muxed(acme.Address)}, 0, chat.RoleNone, nil, 0},
		{"muxed, still on hold", rules(store.OutsideAllow), "10", []string{muxed(fresh.Address)}, 0, chat.RoleNone, &PayeeOnHoldError{}, 0},
		{"muxed, off the list", rules(store.OutsideRefuse), "10", []string{muxed(stranger)}, 0, chat.RoleNone, ErrPayeeNotListed, 0},
		{"no policy asks nothing", store.ApprovalRules{}, "1000000", []string{stranger}, 0, chat.RoleNone, nil, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := evaluatePolicy(tc.rules, money.MustParse(tc.amount), tc.to, payable, now)
			if c.Signers != tc.signers || c.Role != tc.role || len(c.Unlisted) != tc.unlisted {
				t.Errorf("needs %d signers, role %s, %d unlisted; want %d, %s, %d",
					c.Signers, c.Role, len(c.Unlisted), tc.signers, tc.role, tc.unlisted)
			}
			switch want := tc.blocked.(type) {
			case nil:
				if c.Blocked != nil {
					t.Errorf("blocked: %v", c.Blocked)
				}
			case *PayeeOnHoldError:
				if !errors.As(c.Blocked, new(*PayeeOnHoldError)) {
					t.Errorf("blocked by %v, want a hold", c.Blocked)
				}
			default:
				if !errors.Is(c.Blocked, want) {
					t.Errorf("blocked by %v, want %v", c.Blocked, want)
				}
			}
		})
	}
}

func TestNormaliseRules(t *testing.T) {
	a, b := keypair.MustRandom().Address(), keypair.MustRandom().Address()
	one := store.ApprovalRules{
		Tiers:  []store.PolicyTier{{Above: money.MustParse("5000"), Signers: 3}, {Above: money.MustParse("100"), Signers: 2}},
		Payees: []store.PolicyPayee{{Name: "Zeta", Address: a}, {Name: "alpha", Address: b}},
		Hold:   48*time.Hour + 30*time.Second,
	}
	got, err := NormaliseRules(one)
	if err != nil {
		t.Fatalf("NormaliseRules: %v", err)
	}
	if got.Tiers[0].Above != money.MustParse("100") || got.Payees[0].Name != "alpha" ||
		got.Payees[1].Name != "zeta" || got.Outside != store.OutsideAllow || got.Hold != 48*time.Hour {
		t.Errorf("normalised to %+v", got)
	}

	// The same policy, written in another order, is the same statement.
	reordered := one
	reordered.Tiers = []store.PolicyTier{one.Tiers[1], one.Tiers[0]}
	reordered.Payees = []store.PolicyPayee{one.Payees[1], one.Payees[0]}
	again, err := NormaliseRules(reordered)
	if err != nil {
		t.Fatalf("NormaliseRules: %v", err)
	}
	org, tr := store.Org{ID: 7, DisplayName: "Acme", Network: "testnet"}, store.Treasury{Address: a}
	if policyStatement(org, tr, 1, got, "USDC") != policyStatement(org, tr, 1, again, "USDC") {
		t.Error("one policy written two ways is two statements")
	}

	for name, bad := range map[string]store.ApprovalRules{
		"two tiers at one amount": {Tiers: []store.PolicyTier{{Above: 1, Signers: 2}, {Above: 1, Signers: 3}}},
		"a tier asking nothing":   {Tiers: []store.PolicyTier{{Above: 1}}},
		"a proposer as a tier":    {Tiers: []store.PolicyTier{{Above: 1, Role: chat.RoleProposer}}},
		"too many signers":        {Tiers: []store.PolicyTier{{Above: 1, Signers: 21}}},
		"a negative amount":       {Tiers: []store.PolicyTier{{Above: -1, Signers: 2}}},
		"not an address":          {Payees: []store.PolicyPayee{{Name: "acme", Address: "GABC"}}},
		"a muxed address":         {Payees: []store.PolicyPayee{{Name: "acme", Address: muxedAddress(t, a, 7)}}},
		"a contract address":      {Payees: []store.PolicyPayee{{Name: "acme", Address: "CAAQCAIBAEAQCAIBAEAQCAIBAEAQCAIBAEAQCAIBAEAQCAIBAEAQC526"}}},
		"two names alike":         {Payees: []store.PolicyPayee{{Name: "acme", Address: a}, {Name: "ACME", Address: b}}},
		"one address twice":       {Payees: []store.PolicyPayee{{Name: "acme", Address: a}, {Name: "bolt", Address: a}}},
		"a name with a space":     {Payees: []store.PolicyPayee{{Name: "ac me", Address: a}}},
		"a hold too long":         {Hold: MaxPayeeHold + time.Hour},
		"an unknown outside rule": {Outside: "sometimes"},
	} {
		if _, err := NormaliseRules(bad); !errors.Is(err, ErrBadPolicy) {
			t.Errorf("%s: %v, want ErrBadPolicy", name, err)
		}
	}
}

// putInForce puts rules in force on the fixture's 2-of-2 treasury, signed by
// both of its signers.
func (f *proposalFixture) putInForce(t *testing.T, rules store.ApprovalRules) *PolicyResult {
	t.Helper()
	ctx := context.Background()
	request, err := f.svc.PreparePolicy(ctx, f.scope, f.identity, f.member, f.treasuryRow.ID, rules)
	if err != nil {
		t.Fatalf("PreparePolicy: %v", err)
	}
	done, err := f.svc.SubmitPolicy(ctx, f.scope, request.Challenge.Hash,
		signChallengeWith(t, request.Challenge.XDR, f.treasury, f.co))
	if err != nil {
		t.Fatalf("SubmitPolicy: %v", err)
	}
	return done
}

func (f *proposalFixture) signBoth(t *testing.T, view *ProposalView) *ProposalView {
	t.Helper()
	got, err := f.svc.Approve(context.Background(), f.scope, view.Proposal.ID,
		signEnvelope(t, view.Proposal.XDR, f.treasury, f.co), f.identity)
	if err != nil {
		t.Fatalf("Approve: %v", err)
	}
	return got
}

// TestAPolicyIsPutInForceOnlyByTheSigners: an admin can ask; the weight a
// payment takes decides. One signature of two changes nothing.
func TestAPolicyIsPutInForceOnlyByTheSigners(t *testing.T) {
	f := newProposalFixture(t, "policy-signers")
	ctx := context.Background()
	request, err := f.svc.PreparePolicy(ctx, f.scope, f.identity, f.member, f.treasuryRow.ID,
		store.ApprovalRules{Outside: store.OutsideRefuse})
	if err != nil {
		t.Fatalf("PreparePolicy: %v", err)
	}
	for _, want := range []string{
		"stelfin-approval-policy-1\n", "version\t1\n", f.treasury.Address(),
		"a payment to anyone not listed is refused", "a signer using another tool is not bound by it",
	} {
		if !strings.Contains(request.Statement, want) {
			t.Errorf("statement lacks %q:\n%s", want, request.Statement)
		}
	}

	if _, err := f.svc.SubmitPolicy(ctx, f.scope, request.Challenge.Hash,
		signChallengeWith(t, request.Challenge.XDR, f.treasury)); err == nil {
		t.Fatal("one signature of two put a policy in force")
	}
	if state, err := f.svc.Policy(ctx, f.scope, f.treasuryRow.ID); err != nil || state.Policy != nil {
		t.Fatalf("after one signature: %+v, %v", state, err)
	}
	// Nothing in force, so nothing is refused yet.
	if _, err := f.proposeTo(keypair.MustRandom().Address(), "10"); err != nil {
		t.Fatalf("a payment with no policy in force: %v", err)
	}

	done, err := f.svc.SubmitPolicy(ctx, f.scope, request.Challenge.Hash,
		signChallengeWith(t, request.Challenge.XDR, f.treasury, f.co))
	if err != nil {
		t.Fatalf("SubmitPolicy: %v", err)
	}
	if done.Policy.Version != 1 || len(done.Policy.SignedBy) != 2 {
		t.Fatalf("in force as %+v", done.Policy)
	}
}

func TestThePayeeListAndItsHold(t *testing.T) {
	f := newProposalFixture(t, "policy-payees")
	acme := store.PolicyPayee{Name: "acme", Address: keypair.MustRandom().Address()}
	bolt := store.PolicyPayee{Name: "bolt", Address: keypair.MustRandom().Address()}
	f.putInForce(t, store.ApprovalRules{Payees: []store.PolicyPayee{acme}, Outside: store.OutsideRefuse})

	// Lets through: a listed payee, no hold.
	view, err := f.proposeTo(acme.Address, "10")
	if err != nil {
		t.Fatalf("a listed payee: %v", err)
	}
	if _, err := f.svc.CancelProposal(context.Background(), f.scope, view.Proposal.ID, f.member, true); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	// Stops: anybody else.
	if _, err := f.proposeTo(keypair.MustRandom().Address(), "10"); !errors.Is(err, ErrPayeeNotListed) {
		t.Fatalf("an unlisted payee: %v, want ErrPayeeNotListed", err)
	}

	// A new payee, with a day's hold: stopped until it has passed.
	f.putInForce(t, store.ApprovalRules{Payees: []store.PolicyPayee{acme, bolt}, Outside: store.OutsideRefuse, Hold: 24 * time.Hour})
	var hold *PayeeOnHoldError
	if _, err := f.proposeTo(bolt.Address, "10"); !errors.As(err, &hold) || hold.Payee.Name != "bolt" {
		t.Fatalf("a payee on hold: %v", err)
	}
	if until := time.Until(hold.Until); until < 23*time.Hour || until > 25*time.Hour {
		t.Errorf("held until %s, want a day from now", hold.Until)
	}
	// The hold is the new payee's, not everyone's. (Another amount: the same
	// envelope as the cancelled one would be refused as proposed before.)
	if _, err := f.proposeTo(acme.Address, "11"); err != nil {
		t.Fatalf("a payee listed before the hold: %v", err)
	}
}

// TestThePolicyIsCheckedAgainBeforeSubmitting: a payee taken off the list
// after a payment to them was proposed is not paid.
func TestThePolicyIsCheckedAgainBeforeSubmitting(t *testing.T) {
	f := newProposalFixture(t, "policy-recheck")
	acme := store.PolicyPayee{Name: "acme", Address: keypair.MustRandom().Address()}
	f.putInForce(t, store.ApprovalRules{Payees: []store.PolicyPayee{acme}, Outside: store.OutsideRefuse})
	view, err := f.proposeTo(acme.Address, "10")
	if err != nil {
		t.Fatalf("propose: %v", err)
	}
	f.signBoth(t, view)

	f.putInForce(t, store.ApprovalRules{Outside: store.OutsideRefuse})
	if _, err := f.svc.ExecuteProposal(context.Background(), f.scope, view.Proposal.ID, f.identity); !errors.Is(err, ErrPayeeNotListed) {
		t.Fatalf("executed a payment to a payee taken off the list: %v", err)
	}
}

func TestATierAsksForMoreSigners(t *testing.T) {
	f := newProposalFixture(t, "policy-tier")
	ctx := context.Background()
	f.putInForce(t, store.ApprovalRules{Tiers: []store.PolicyTier{{Above: money.MustParse("100"), Signers: 3}}})

	// Stops: over the tier, with the two signers the network asks for.
	big, err := f.proposeTo(keypair.MustRandom().Address(), "250")
	if err != nil {
		t.Fatalf("propose: %v", err)
	}
	signed := f.signBoth(t, big)
	if !signed.Weighed() || signed.Ready() {
		t.Fatalf("weighed %v, ready %v: want weight met and policy not", signed.Weighed(), signed.Ready())
	}
	if signed.Policy == nil || signed.Policy.Signers != 3 || signed.Policy.HaveSigners != 2 {
		t.Fatalf("policy check = %+v", signed.Policy)
	}
	_, err = f.svc.ExecuteProposal(ctx, f.scope, big.Proposal.ID, f.identity)
	var short *PolicyError
	if !errors.As(err, &short) || !errors.Is(err, ErrPolicyNotMet) || !strings.Contains(err.Error(), "3 different signers, and has 2") {
		t.Fatalf("execute over the tier: %v", err)
	}
	if after, _ := f.store.Proposal(ctx, f.scope.Org, big.Proposal.ID); after.Status != store.ProposalOpen {
		t.Fatalf("a proposal short of its policy was closed: %s", after.Status)
	}
	if _, err := f.svc.CancelProposal(ctx, f.scope, big.Proposal.ID, f.member, true); err != nil {
		t.Fatalf("cancel: %v", err)
	}

	// Lets through: at the tier's amount, it does not apply.
	small, err := f.proposeTo(keypair.MustRandom().Address(), "100")
	if err != nil {
		t.Fatalf("propose: %v", err)
	}
	f.signBoth(t, small)
	if _, err := f.svc.ExecuteProposal(ctx, f.scope, small.Proposal.ID, f.identity); err != nil {
		t.Fatalf("execute at the tier's amount: %v", err)
	}
}

func TestATierAsksForASignerWithARole(t *testing.T) {
	f := newProposalFixture(t, "policy-role")
	ctx := context.Background()
	f.putInForce(t, store.ApprovalRules{Tiers: []store.PolicyTier{{Above: money.MustParse("100"), Role: chat.RoleAdmin}}})

	view, err := f.proposeTo(keypair.MustRandom().Address(), "250")
	if err != nil {
		t.Fatalf("propose: %v", err)
	}
	f.signBoth(t, view)

	// Stops: neither signer is anybody's proved wallet here.
	if _, err := f.svc.ExecuteProposal(ctx, f.scope, view.Proposal.ID, f.identity); !errors.Is(err, ErrPolicyNotMet) ||
		!strings.Contains(err.Error(), "the admin role") {
		t.Fatalf("execute with no admin among the signers: %v", err)
	}

	// An approver is not enough for a tier that asks for an admin.
	bo, err := f.store.EnsureMember(ctx, f.scope.Org, chat.Telegram, "bo-"+f.user, "bo")
	if err != nil {
		t.Fatalf("ensure member: %v", err)
	}
	if err := f.store.SetMemberAddress(ctx, f.scope.Org, bo.ID, f.co.Address(), store.AddressLinked); err != nil {
		t.Fatalf("set address: %v", err)
	}
	if err := f.store.GrantRole(ctx, f.scope.Org, bo.ID, chat.RoleApprover, f.member); err != nil {
		t.Fatalf("grant: %v", err)
	}
	if _, err := f.svc.ExecuteProposal(ctx, f.scope, view.Proposal.ID, f.identity); !errors.Is(err, ErrPolicyNotMet) {
		t.Fatalf("execute with an approver among the signers: %v", err)
	}

	// Lets through: one of its signers is an admin.
	if err := f.store.GrantRole(ctx, f.scope.Org, bo.ID, chat.RoleAdmin, f.member); err != nil {
		t.Fatalf("grant: %v", err)
	}
	if _, err := f.svc.ExecuteProposal(ctx, f.scope, view.Proposal.ID, f.identity); err != nil {
		t.Fatalf("execute with an admin among the signers: %v", err)
	}
}

// TestAnUnlistedPayeeCanCostOneMoreSigner: with "extra", a payment off the
// list is let through with one signer more than it would need.
func TestAnUnlistedPayeeCanCostOneMoreSigner(t *testing.T) {
	f := newProposalFixture(t, "policy-extra")
	ctx := context.Background()
	acme := store.PolicyPayee{Name: "acme", Address: keypair.MustRandom().Address()}
	f.putInForce(t, store.ApprovalRules{
		Tiers:   []store.PolicyTier{{Above: 0, Signers: 2}},
		Payees:  []store.PolicyPayee{acme},
		Outside: store.OutsideExtra,
	})

	// Stops: off the list, it needs three, and the treasury has two signers.
	off, err := f.proposeTo(keypair.MustRandom().Address(), "10")
	if err != nil {
		t.Fatalf("an unlisted payee was refused outright under extra: %v", err)
	}
	f.signBoth(t, off)
	if _, err := f.svc.ExecuteProposal(ctx, f.scope, off.Proposal.ID, f.identity); !errors.Is(err, ErrPolicyNotMet) {
		t.Fatalf("execute off the list: %v", err)
	}
	if _, err := f.svc.CancelProposal(ctx, f.scope, off.Proposal.ID, f.member, true); err != nil {
		t.Fatalf("cancel: %v", err)
	}

	// Lets through: on the list, two is enough.
	on, err := f.proposeTo(acme.Address, "10")
	if err != nil {
		t.Fatalf("propose: %v", err)
	}
	f.signBoth(t, on)
	if _, err := f.svc.ExecuteProposal(ctx, f.scope, on.Proposal.ID, f.identity); err != nil {
		t.Fatalf("execute on the list: %v", err)
	}
}
