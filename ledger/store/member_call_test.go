package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stellar/go-stellar-sdk/keypair"
	"github.com/stellar/go-stellar-sdk/strkey"
)

var callSeq int

func contractAddress(t *testing.T) string {
	t.Helper()
	raw := strkey.MustDecode(strkey.VersionByteAccountID, keypair.MustRandom().Address())
	address, err := strkey.Encode(strkey.VersionByteContract, raw)
	must(t, err, "encode contract address")
	return address
}

func newCall(t *testing.T, s *Store, tn *tenant, treasury Treasury, ttl time.Duration) MemberCall {
	t.Helper()
	callSeq++
	c := MemberCall{
		Hash: fmt.Sprintf("%064x", 0xca11+callSeq), Org: tn.org.ID, OwnerRef: "telegram:owner",
		Member: tn.member.ID, Treasury: treasury.ID,
		Source: keypair.MustRandom().Address(), Contract: treasury.Address, Function: "vote",
		XDR: "AAAA", Says: "vote yes", Note: "rent", Memo: make([]byte, 32),
		ExpiresAt: time.Now().Add(ttl).Truncate(time.Microsecond),
	}
	must(t, s.SaveMemberCall(context.Background(), c), "save call")
	return c
}

func TestMemberCalls(t *testing.T) {
	s := New(testPool)
	ctx := context.Background()
	tn := newTenant(t, s, "call-a")
	other := newTenant(t, s, "call-b")
	address := contractAddress(t)
	treasury, err := s.AddContractTreasury(ctx, tn.org.ID, address, "dao", 0)
	must(t, err, "add contract treasury")
	all, err := s.ContractTreasuryAddresses(ctx)
	must(t, err, "addresses")
	if !slices.Contains(all, address) {
		t.Errorf("%s is not listed in %v", address, all)
	}

	c := newCall(t, s, tn, treasury, time.Hour)
	must(t, s.SaveMemberCall(ctx, c), "save the same envelope again")

	got, err := s.MemberCall(ctx, tn.org.ID, c.OwnerRef, c.Hash)
	must(t, err, "read")
	if got.Says != c.Says || got.Note != c.Note || got.XDR != c.XDR || got.SubmittedAt != nil ||
		!got.ExpiresAt.Equal(c.ExpiresAt) {
		t.Errorf("read back %+v", got)
	}

	// Somebody else, and another workspace.
	if _, err := s.MemberCall(ctx, tn.org.ID, "telegram:other", c.Hash); !errors.Is(err, ErrNoMemberCall) {
		t.Errorf("another member read it: %v", err)
	}
	if _, err := s.MemberCall(ctx, other.org.ID, c.OwnerRef, c.Hash); !errors.Is(err, ErrNoMemberCall) {
		t.Errorf("another org read it: %v", err)
	}
	if _, err := s.ClaimMemberCall(ctx, tn.org.ID, "telegram:other", c.Hash); !errors.Is(err, ErrCallNotYours) {
		t.Errorf("another member claimed it: %v", err)
	}
	if _, err := s.ClaimMemberCall(ctx, other.org.ID, c.OwnerRef, c.Hash); !errors.Is(err, ErrNoMemberCall) {
		t.Errorf("another org claimed it: %v", err)
	}

	waiting := func(want int) {
		t.Helper()
		n, err := s.WaitingMemberCalls(ctx, tn.org.ID, c.OwnerRef)
		must(t, err, "waiting")
		if n != want {
			t.Errorf("waiting = %d, want %d", n, want)
		}
	}
	waiting(1)

	claimed, err := s.ClaimMemberCall(ctx, tn.org.ID, c.OwnerRef, c.Hash)
	must(t, err, "claim")
	if claimed.SubmittedAt == nil {
		t.Error("a claimed call has no submission time")
	}
	waiting(0)
	if _, err := s.ClaimMemberCall(ctx, tn.org.ID, c.OwnerRef, c.Hash); !errors.Is(err, ErrCallSubmitted) {
		t.Errorf("claimed twice: %v", err)
	}

	// Another org cannot release it.
	must(t, s.ReleaseMemberCall(ctx, other.org.ID, c.Hash), "release from another org")
	waiting(0)
	must(t, s.ReleaseMemberCall(ctx, tn.org.ID, c.Hash), "release")
	waiting(1)

	_, err = s.ClaimMemberCall(ctx, tn.org.ID, c.OwnerRef, c.Hash)
	must(t, err, "claim again")
	must(t, s.LandMemberCall(ctx, tn.org.ID, c.Hash, strings.Repeat("cd", 32), 42, false, 7), "land")
	got, err = s.MemberCall(ctx, tn.org.ID, c.OwnerRef, c.Hash)
	must(t, err, "read landed")
	if got.LandedHash != strings.Repeat("cd", 32) || got.LandedLedger != 42 || got.Failed || got.Proposal != 7 {
		t.Errorf("landed = %+v", got)
	}
	// A call that landed stays claimed.
	must(t, s.ReleaseMemberCall(ctx, tn.org.ID, c.Hash), "release after landing")
	waiting(0)

	notes, err := s.ProposalNotes(ctx, tn.org.ID, treasury.ID)
	must(t, err, "notes")
	if notes[7].Note != "rent" || notes[7].By != tn.member.ID {
		t.Errorf("notes = %+v", notes)
	}

	expired := newCall(t, s, tn, treasury, 5*time.Millisecond)
	time.Sleep(30 * time.Millisecond)
	if _, err := s.ClaimMemberCall(ctx, tn.org.ID, expired.OwnerRef, expired.Hash); !errors.Is(err, ErrCallExpired) {
		t.Errorf("claimed an expired call: %v", err)
	}
	waiting(0)
}

func TestMemberCallStoreReportsAFailedDatabase(t *testing.T) {
	s := New(testPool)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	for name, call := range map[string]func() error{
		"save":      func() error { return s.SaveMemberCall(ctx, MemberCall{Hash: "h"}) },
		"read":      func() error { _, err := s.MemberCall(ctx, 1, "o", "h"); return err },
		"claim":     func() error { _, err := s.ClaimMemberCall(ctx, 1, "o", "h"); return err },
		"waiting":   func() error { _, err := s.WaitingMemberCalls(ctx, 1, "o"); return err },
		"release":   func() error { return s.ReleaseMemberCall(ctx, 1, "h") },
		"land":      func() error { return s.LandMemberCall(ctx, 1, "h", "l", 1, false, 0) },
		"notes":     func() error { _, err := s.ProposalNotes(ctx, 1, 1); return err },
		"treasury":  func() error { _, err := s.AddContractTreasury(ctx, 1, "a", "l", 0); return err },
		"addresses": func() error { _, err := s.ContractTreasuryAddresses(ctx); return err },
	} {
		if err := call(); !errors.Is(err, context.Canceled) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
