package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stellar/go-stellar-sdk/keypair"

	"github.com/stelfin/stelfin/chat"
	"github.com/stelfin/stelfin/internal/money"
)

// askPolicy records a version of a policy waiting on its signers, as the api
// would, and returns its challenge hash.
func askPolicy(t *testing.T, db *Store, tn *tenant, tr Treasury, version int, rules ApprovalRules) string {
	t.Helper()
	ctx := context.Background()
	hash := randomHash(t)
	must(t, db.SaveChallenge(ctx, Challenge{
		Hash: hash, Org: tn.org.ID, Identity: identityOf(t, tn), Purpose: PurposeSetPolicy,
		Address: tr.Address, XDR: "AAAA", ExpiresAt: time.Now().Add(time.Hour),
	}), "save challenge")
	must(t, db.RequestPolicy(ctx, RequestPolicyParams{
		Org: tn.org.ID, Treasury: tr.ID, Version: version, Rules: rules,
		Statement: "s", StatementDigest: randomHash(t), ChallengeHash: hash, RequestedBy: tn.member.ID,
	}), "request policy")
	return hash
}

func signPolicy(t *testing.T, db *Store, tn *tenant, tr Treasury, hash string) ApprovalPolicy {
	t.Helper()
	p, err := db.ConsumePolicyChallenge(context.Background(), tn.org.ID, hash, tr.Address, "SIGNED", []string{"GA"})
	must(t, err, "consume policy challenge")
	return p
}

func TestAPolicyIsInForceOnlyWithSignatures(t *testing.T) {
	ctx := context.Background()
	db := New(testPool)
	tn := newTenant(t, db, "-771001")
	tr := linkTreasury(t, db, tn, 2)
	rules := ApprovalRules{
		Tiers:   []PolicyTier{{Above: money.Stroops(10_000_0000000), Signers: 3}, {Above: money.Stroops(50_000_0000000), Role: chat.RoleAdmin}},
		Payees:  []PolicyPayee{{Name: "acme", Address: keypair.MustRandom().Address()}},
		Outside: OutsideRefuse,
		Hold:    48 * time.Hour,
	}
	hash := askPolicy(t, db, tn, tr, 1, rules)

	if _, err := db.PolicyInForce(ctx, tn.org.ID, tr.ID); !errors.Is(err, ErrNoPolicy) {
		t.Fatalf("a request with no signatures is in force: %v", err)
	}
	if _, err := db.ConsumePolicyChallenge(ctx, tn.org.ID, hash, tr.Address, "", nil); err == nil {
		t.Fatal("a policy was put in force with no signatures")
	}
	// Not through the store's own checks either: the table refuses.
	if _, err := testPool.Exec(ctx,
		`UPDATE approval_policies SET in_force_at = now() WHERE challenge_hash = $1`, hash); err == nil {
		t.Fatal("the table accepted a policy in force with no signed envelope")
	}

	got := signPolicy(t, db, tn, tr, hash)
	if got.InForceAt.IsZero() || got.Version != 1 || len(got.SignedBy) != 1 {
		t.Fatalf("policy = %+v", got)
	}
	read, err := db.PolicyInForce(ctx, tn.org.ID, tr.ID)
	must(t, err, "policy in force")
	if len(read.Rules.Tiers) != 2 || read.Rules.Tiers[1].Role != chat.RoleAdmin ||
		read.Rules.Tiers[0].Signers != 3 || read.Rules.Tiers[0].Above != rules.Tiers[0].Above ||
		read.Rules.Outside != OutsideRefuse || read.Rules.Hold != 48*time.Hour ||
		read.Rules.Payees[0] != rules.Payees[0] {
		t.Fatalf("rules read back as %+v, wrote %+v", read.Rules, rules)
	}

	// The challenge is spent.
	if _, err := db.ConsumePolicyChallenge(ctx, tn.org.ID, hash, tr.Address, "SIGNED", []string{"GA"}); !errors.Is(err, ErrNoChallenge) {
		t.Fatalf("a spent challenge put a policy in force again: %v", err)
	}
}

// TestAPolicyAskedForAgainstAnOldVersionIsRefused: signing the whole of a
// policy that has since changed would quietly undo the change.
func TestAPolicyAskedForAgainstAnOldVersionIsRefused(t *testing.T) {
	ctx := context.Background()
	db := New(testPool)
	tn := newTenant(t, db, "-771002")
	tr := linkTreasury(t, db, tn, 2)

	// Two admins ask at once. One person asking twice replaces their own
	// request, which is SaveChallenge's to decide; two people cannot.
	first := askPolicy(t, db, tn, tr, 1, ApprovalRules{Outside: OutsideRefuse})
	colleague, err := db.EnsureMember(ctx, tn.org.ID, chat.Telegram, "u-771002-b", "bo")
	must(t, err, "ensure colleague")
	second := askPolicy(t, db, &tenant{org: tn.org, member: colleague}, tr, 1, ApprovalRules{Outside: OutsideExtra})
	signPolicy(t, db, tn, tr, first)

	if _, err = db.ConsumePolicyChallenge(ctx, tn.org.ID, second, tr.Address, "SIGNED", []string{"GA"}); !errors.Is(err, ErrPolicyChanged) {
		t.Fatalf("a request made against version 0 went in over version 1: %v", err)
	}
	p, err := db.PolicyInForce(ctx, tn.org.ID, tr.ID)
	must(t, err, "policy in force")
	if p.Rules.Outside != OutsideRefuse {
		t.Fatalf("the refused request changed the policy: %+v", p.Rules)
	}

	third := askPolicy(t, db, tn, tr, 2, ApprovalRules{Outside: OutsideExtra})
	if got := signPolicy(t, db, tn, tr, third); got.Version != 2 {
		t.Fatalf("version = %d, want 2", got.Version)
	}
}

// TestAPayeeWaitsFromWhenTheyWereListed: a payee's wait starts when the
// policy listing them is put in force, survives unrelated changes, and starts
// again if they are taken off and put back.
func TestAPayeeWaitsFromWhenTheyWereListed(t *testing.T) {
	ctx := context.Background()
	db := New(testPool)
	tn := newTenant(t, db, "-771003")
	tr := linkTreasury(t, db, tn, 2)
	acme := PolicyPayee{Name: "acme", Address: keypair.MustRandom().Address()}
	bolt := PolicyPayee{Name: "bolt", Address: keypair.MustRandom().Address()}

	v1 := signPolicy(t, db, tn, tr, askPolicy(t, db, tn, tr, 1, ApprovalRules{
		Payees: []PolicyPayee{acme}, Outside: OutsideRefuse, Hold: 24 * time.Hour,
	}))
	from, err := db.PayableFrom(ctx, tr.ID)
	must(t, err, "payable from")
	if want := v1.InForceAt.Add(24 * time.Hour); !from[acme.Address].Equal(want) {
		t.Fatalf("acme payable from %s, want %s", from[acme.Address], want)
	}

	// Another payee added, and the hold changed: acme keeps its date.
	v2 := signPolicy(t, db, tn, tr, askPolicy(t, db, tn, tr, 2, ApprovalRules{
		Payees: []PolicyPayee{acme, bolt}, Outside: OutsideRefuse, Hold: 72 * time.Hour,
	}))
	from, err = db.PayableFrom(ctx, tr.ID)
	must(t, err, "payable from")
	if want := v1.InForceAt.Add(24 * time.Hour); !from[acme.Address].Equal(want) {
		t.Fatalf("an unrelated change moved acme to %s, want %s", from[acme.Address], want)
	}
	if want := v2.InForceAt.Add(72 * time.Hour); !from[bolt.Address].Equal(want) {
		t.Fatalf("bolt payable from %s, want %s", from[bolt.Address], want)
	}

	// Taken off: no longer payable as a payee.
	signPolicy(t, db, tn, tr, askPolicy(t, db, tn, tr, 3, ApprovalRules{
		Payees: []PolicyPayee{bolt}, Outside: OutsideRefuse, Hold: 72 * time.Hour,
	}))
	from, err = db.PayableFrom(ctx, tr.ID)
	must(t, err, "payable from")
	if _, listed := from[acme.Address]; listed {
		t.Fatalf("acme is still listed after being taken off: %v", from)
	}

	// Put back: the wait starts again.
	v4 := signPolicy(t, db, tn, tr, askPolicy(t, db, tn, tr, 4, ApprovalRules{
		Payees: []PolicyPayee{acme, bolt}, Outside: OutsideRefuse, Hold: 72 * time.Hour,
	}))
	from, err = db.PayableFrom(ctx, tr.ID)
	must(t, err, "payable from")
	if want := v4.InForceAt.Add(72 * time.Hour); !from[acme.Address].Equal(want) {
		t.Fatalf("acme put back is payable from %s, want %s", from[acme.Address], want)
	}
}

func TestRolesOfAddressesReadsRolesGrantedHere(t *testing.T) {
	ctx := context.Background()
	db := New(testPool)
	tn := newTenant(t, db, "-771004")
	other := newTenant(t, db, "-771005")

	admin := keypair.MustRandom().Address()
	must(t, db.SetMemberAddress(ctx, tn.org.ID, tn.member.ID, admin, AddressLinked), "set address")
	must(t, db.GrantRole(ctx, tn.org.ID, tn.member.ID, chat.RoleApprover, tn.member.ID), "grant approver")
	must(t, db.GrantRole(ctx, tn.org.ID, tn.member.ID, chat.RoleAdmin, tn.member.ID), "grant admin")

	// The same person's role in another workspace counts for nothing here.
	elsewhere := keypair.MustRandom().Address()
	must(t, db.SetMemberAddress(ctx, other.org.ID, other.member.ID, elsewhere, AddressLinked), "set address")
	must(t, db.GrantRole(ctx, other.org.ID, other.member.ID, chat.RoleAdmin, other.member.ID), "grant admin")

	stranger := keypair.MustRandom().Address()
	roles, err := db.RolesOfAddresses(ctx, tn.org.ID, []string{admin, elsewhere, stranger})
	must(t, err, "roles of addresses")
	if roles[admin] != chat.RoleAdmin || len(roles) != 1 {
		t.Fatalf("roles = %v, want only %s as admin", roles, admin)
	}
}
