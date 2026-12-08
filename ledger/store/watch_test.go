package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"testing"

	"github.com/stellar/go-stellar-sdk/keypair"
	"github.com/stellar/go-stellar-sdk/strkey"

	"github.com/stelfin/stelfin/ledger"
)

// randomHash is a challenge hash no other test can have used.
func randomHash(t *testing.T) string {
	t.Helper()
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b)
}

// watchedAs reports the role and the account an address is followed under, and
// the account's kind and name.
func watchedAs(t *testing.T, s *Store, address string) (TrackedAddress, string, string) {
	t.Helper()
	tracked, ok, err := s.TrackedAddress(context.Background(), address)
	if err != nil || !ok {
		t.Fatalf("%s is not watched: %v (found %v)", address, err, ok)
	}
	var kind, name string
	must(t, testPool.QueryRow(context.Background(),
		`SELECT kind, name FROM ledger_accounts WHERE id = $1 AND org_id = $2`,
		int64(tracked.Account), int64(tracked.Org)).Scan(&kind, &name), "its account")
	return tracked, kind, name
}

func linkClassic(t *testing.T, s *Store, tn *tenant, address, label string) Treasury {
	t.Helper()
	c := treasuryChallengeFor(t, s, tn, randomHash(t), address)
	p := treasuryParams(tn, address)
	p.Label = label
	tr, err := s.ConsumeTreasuryChallenge(context.Background(), c.Hash, p)
	must(t, err, "link classic treasury")
	return tr
}

// A classic treasury is followed by the books from the moment it is linked.
// Before this, only a treasury held by a contract was: a multisig account was
// recorded, its payments were read off the network, and every one of them was
// skipped as nobody's.
func TestALinkedClassicTreasuryIsWatched(t *testing.T) {
	s := New(testPool)
	tn := newTenant(t, s, "watch-classic")
	address := keypair.MustRandom().Address()

	linkClassic(t, s, tn, address, "payroll")

	tracked, kind, name := watchedAs(t, s, address)
	if tracked.Org != tn.org.ID || tracked.Role != RoleTreasury {
		t.Errorf("watched as %+v", tracked)
	}
	if kind != "treasury" || name != "payroll" {
		t.Errorf("booked to a %s account called %q", kind, name)
	}

	// Proving control again under a new name is the same treasury in the same
	// place in the books, not a second account beside it.
	linkClassic(t, s, tn, address, "ops-renamed")
	again, _, _ := watchedAs(t, s, address)
	if again.Account != tracked.Account {
		t.Errorf("relinking moved the treasury from account %d to %d", tracked.Account, again.Account)
	}
	var orphans int
	must(t, testPool.QueryRow(context.Background(), `
		SELECT count(*) FROM ledger_accounts a
		 WHERE a.org_id = $1 AND a.kind = 'treasury' AND lower(a.name) = 'ops-renamed'`,
		int64(tn.org.ID)).Scan(&orphans), "count accounts")
	if orphans != 0 {
		t.Errorf("relinking left %d account(s) named after the new label", orphans)
	}
}

// Two treasuries a workspace calls by one name are still two treasuries. The
// second used to be booked to the first one's account, find that account
// already watched, and be left unwatched without a word.
func TestTwoTreasuriesWithOneNameAreBothWatched(t *testing.T) {
	s := New(testPool)
	ctx := context.Background()
	tn := newTenant(t, s, "watch-same-name")

	first := keypair.MustRandom().Address()
	linkClassic(t, s, tn, first, "main")

	raw, _ := strkey.Decode(strkey.VersionByteAccountID, keypair.MustRandom().Address())
	second, _ := strkey.Encode(strkey.VersionByteContract, raw)
	if _, err := s.AddContractTreasury(ctx, tn.org.ID, second, "main", 0); err != nil {
		t.Fatalf("AddContractTreasury: %v", err)
	}

	a, _, nameA := watchedAs(t, s, first)
	b, _, nameB := watchedAs(t, s, second)
	if a.Account == b.Account {
		t.Fatalf("both treasuries are booked to account %d", a.Account)
	}
	if nameA != "main" || nameB != second {
		t.Errorf("accounts called %q and %q; the second should be told apart by its address", nameA, nameB)
	}
}

// An address somebody linked as their own wallet first is booked as theirs.
// Linking it as a treasury afterwards does not take those books away from the
// wallet, and does not fail.
func TestATreasuryAlreadyWatchedAsAWalletStaysWhereItIs(t *testing.T) {
	s := New(testPool)
	tn := newTenant(t, s, "watch-wallet-first")

	linkClassic(t, s, tn, tn.address, "main")

	tracked, kind, _ := watchedAs(t, s, tn.address)
	if tracked.Role != RoleMember || tracked.Account != tn.account || kind != string(ledger.AccountMember) {
		t.Errorf("the wallet's books moved: %+v, a %s account", tracked, kind)
	}
}

// Treasuries linked before the books followed them are picked up by
// WatchLinkedTreasuries, once, and asking again changes nothing.
func TestWatchLinkedTreasuriesCatchesUp(t *testing.T) {
	s := New(testPool)
	ctx := context.Background()
	tn := newTenant(t, s, "watch-catch-up")

	// Linked the way it was before: a row, and nothing in the books.
	address := keypair.MustRandom().Address()
	if _, err := s.LinkTreasury(ctx, LinkTreasuryParams{
		Org: tn.org.ID, Kind: TreasuryClassic, Address: address, Label: "legacy",
		Low: 1, Medium: 2, High: 2, VerifiedBy: identityOf(t, tn),
	}); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := s.TrackedAddress(ctx, address); ok {
		t.Fatal("LinkTreasury alone watches the address; this test no longer describes the old state")
	}

	n, err := s.WatchLinkedTreasuries(ctx)
	must(t, err, "catch up")
	if n < 1 {
		t.Errorf("caught up %d treasuries, want at least this one", n)
	}
	tracked, _, name := watchedAs(t, s, address)
	if tracked.Role != RoleTreasury || name != "legacy" {
		t.Errorf("watched as %+v under %q", tracked, name)
	}

	again, err := s.WatchLinkedTreasuries(ctx)
	must(t, err, "catch up again")
	if again != 0 {
		t.Errorf("a second pass watched %d more", again)
	}
}
