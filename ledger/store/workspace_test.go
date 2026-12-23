package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stellar/go-stellar-sdk/keypair"

	"github.com/stelfin/stelfin/chat"
	"github.com/stelfin/stelfin/internal/money"
	"github.com/stelfin/stelfin/ledger"
)

// propose writes a proposal of amount against a treasury of its own, since a
// treasury holds only one open proposal at a time, and then moves it to status.
func propose(t *testing.T, s *Store, tn *tenant, amount money.Stroops, status string) {
	t.Helper()
	ctx := context.Background()
	tr, err := s.LinkTreasury(ctx, LinkTreasuryParams{
		Org: tn.org.ID, Kind: TreasuryClassic, Address: keypair.MustRandom().Address(),
		Label: keypair.MustRandom().Address()[:12], Low: 1, Medium: 1, High: 1,
	})
	must(t, err, "link treasury")
	p := newProposal(t, s, tn, tr, time.Hour)
	_, err = testPool.Exec(ctx, `UPDATE proposals SET amount_stroops = $2 WHERE id = $1`,
		int64(p.ID), int64(amount))
	if err != nil {
		t.Fatalf("set amount: %v", err)
	}
	if status != ProposalOpen {
		must(t, s.ResolveProposal(ctx, tn.org.ID, p.ID, status, "", "", 0), "resolve "+status)
	}
}

func TestProposedSinceCountsOpenAndExecutedOnly(t *testing.T) {
	s := New(testPool)
	ctx := context.Background()
	tn := newTenant(t, s, "ws-since")
	other := newTenant(t, s, "ws-since-other")

	before := time.Now().Add(-time.Hour)
	everyoneBefore, err := s.ProposedSince(ctx, 0, before)
	must(t, err, "sum every org")

	propose(t, s, tn, 1, ProposalOpen)
	propose(t, s, tn, 10, ProposalExecuted)
	propose(t, s, tn, 100, ProposalCancelled)
	propose(t, s, tn, 1000, ProposalFailed)
	propose(t, s, tn, 10000, ProposalExpired)
	propose(t, s, other, 100000, ProposalOpen)

	got, err := s.ProposedSince(ctx, tn.org.ID, before)
	must(t, err, "sum")
	if got != 11 {
		t.Errorf("one org = %d stroops, want 11", got)
	}
	everyone, err := s.ProposedSince(ctx, 0, before)
	must(t, err, "sum every org")
	if everyone-everyoneBefore != 100011 {
		t.Errorf("every org added %d stroops, want 100011", everyone-everyoneBefore)
	}
	later, err := s.ProposedSince(ctx, tn.org.ID, time.Now().Add(time.Hour))
	must(t, err, "sum outside the window")
	if later != 0 {
		t.Errorf("outside the window = %d, want 0", later)
	}
}

func TestSpendPolicyRoundTrip(t *testing.T) {
	s := New(testPool)
	ctx := context.Background()
	tn := newTenant(t, s, "ws-policy")
	want := SpendPolicy{PerPayment: 5, Daily: 50}

	must(t, s.SetSpendPolicy(ctx, tn.org.ID, want), "set")
	got, err := s.SpendPolicyOf(ctx, tn.org.ID)
	must(t, err, "read")
	if got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}

	for _, bad := range []SpendPolicy{{PerPayment: -1}, {Daily: -1}} {
		if err := s.SetSpendPolicy(ctx, tn.org.ID, bad); err == nil {
			t.Errorf("%+v was accepted", bad)
		}
	}
	const missing = ledger.OrgID(1 << 40)
	if err := s.SetSpendPolicy(ctx, missing, want); !errors.Is(err, ErrOrgNotFound) {
		t.Errorf("set on an unknown org: %v", err)
	}
	if _, err := s.SpendPolicyOf(ctx, missing); !errors.Is(err, ErrOrgNotFound) {
		t.Errorf("read of an unknown org: %v", err)
	}
}

func TestSpaceCodes(t *testing.T) {
	s := New(testPool)
	ctx := context.Background()
	tn := newTenant(t, s, "ws-codes")
	other := newTenant(t, s, "ws-codes-other")

	code, err := s.IssueSpaceCode(ctx, tn.org.ID, tn.member.ID, time.Minute)
	must(t, err, "issue")
	org, err := s.ClaimSpaceCode(ctx, " "+code+" ", chat.Discord, "ws-second", "discord:1")
	must(t, err, "claim")
	if org.ID != tn.org.ID {
		t.Fatalf("claimed into org %d, want %d and never %d", org.ID, tn.org.ID, other.org.ID)
	}
	spaces, err := s.Spaces(ctx, tn.org.ID)
	must(t, err, "spaces")
	if len(spaces) != 2 {
		t.Errorf("spaces = %+v, want two", spaces)
	}
	if _, err := s.ClaimSpaceCode(ctx, code, chat.Discord, "ws-third", "discord:1"); !errors.Is(err, ErrNoSpaceCode) {
		t.Errorf("a spent code: %v", err)
	}

	expired, err := s.IssueSpaceCode(ctx, tn.org.ID, tn.member.ID, time.Millisecond)
	must(t, err, "issue expired")
	time.Sleep(20 * time.Millisecond)
	if _, err := s.ClaimSpaceCode(ctx, expired, chat.Discord, "ws-fourth", "discord:1"); !errors.Is(err, ErrNoSpaceCode) {
		t.Errorf("an expired code: %v", err)
	}

	// A space that already belongs to a workspace is not moved, and the code
	// is not used up by the attempt.
	taken, err := s.IssueSpaceCode(ctx, tn.org.ID, tn.member.ID, time.Minute)
	must(t, err, "issue for a taken space")
	if _, err := s.ClaimSpaceCode(ctx, taken, chat.Telegram, "ws-codes-other", "telegram:1"); !errors.Is(err, ErrSpaceRegistered) {
		t.Errorf("another org's space: %v", err)
	}
	_, err = s.ClaimSpaceCode(ctx, taken, chat.Discord, "ws-fifth", "discord:1")
	must(t, err, "claim after a refused attempt")

	if _, err := s.ClaimSpaceCode(ctx, "x", chat.Channel("pigeon"), "ws", "x"); err == nil {
		t.Error("an unknown channel was accepted")
	}
}

func TestBeneficiaries(t *testing.T) {
	s := New(testPool)
	ctx := context.Background()
	tn := newTenant(t, s, "ws-ben")
	other := newTenant(t, s, "ws-ben-other")
	address := keypair.MustRandom().Address()

	must(t, s.SaveBeneficiary(ctx, tn.org.ID, "telegram:a", "Mum", address), "save")
	if err := s.SaveBeneficiary(ctx, tn.org.ID, "telegram:a", "mum", address); !errors.Is(err, ErrBeneficiaryExists) {
		t.Errorf("same name in another case: %v", err)
	}
	must(t, s.SaveBeneficiary(ctx, tn.org.ID, "telegram:b", "mum", address), "another owner")
	must(t, s.SaveBeneficiary(ctx, other.org.ID, "telegram:a", "mum", address), "another org")

	list, err := s.Beneficiaries(ctx, tn.org.ID, "telegram:a")
	must(t, err, "list")
	if len(list) != 1 || list[0] != (Beneficiary{Label: "Mum", Address: address}) {
		t.Errorf("list = %+v", list)
	}

	must(t, s.ForgetBeneficiary(ctx, tn.org.ID, "telegram:a", "MUM"), "forget")
	list, err = s.Beneficiaries(ctx, tn.org.ID, "telegram:a")
	must(t, err, "list after forget")
	if len(list) != 0 {
		t.Errorf("still listed: %+v", list)
	}
	if err := s.ForgetBeneficiary(ctx, tn.org.ID, "telegram:a", "mum"); !errors.Is(err, ErrNoBeneficiary) {
		t.Errorf("forgetting it twice: %v", err)
	}
	kept, err := s.Beneficiaries(ctx, tn.org.ID, "telegram:b")
	must(t, err, "other owner")
	if len(kept) != 1 {
		t.Errorf("the other owner lost theirs: %+v", kept)
	}
}

func TestOrgStatusAndListing(t *testing.T) {
	s := New(testPool)
	ctx := context.Background()
	tn := newTenant(t, s, "ws-status")

	if err := s.SetOrgStatus(ctx, tn.org.ID, "deleted"); err == nil {
		t.Error("an unknown status was accepted")
	}
	if err := s.SetOrgStatus(ctx, ledger.OrgID(1<<40), OrgSuspended); !errors.Is(err, ErrOrgNotFound) {
		t.Errorf("unknown org: %v", err)
	}
	must(t, s.SetOrgStatus(ctx, tn.org.ID, OrgSuspended), "suspend")

	orgs, err := s.Orgs(ctx)
	must(t, err, "list orgs")
	found := false
	for _, o := range orgs {
		if o.ID == tn.org.ID {
			found = o.Status == OrgSuspended
		}
	}
	if !found {
		t.Error("the suspended org is not listed as suspended")
	}

	off, err := s.OrgsOffNetwork(ctx, "testnet")
	must(t, err, "off network")
	onPublic, err := s.OrgsOffNetwork(ctx, "public")
	must(t, err, "off network")
	if onPublic <= off {
		t.Errorf("off testnet = %d, off public = %d", off, onPublic)
	}
}

// A database that cannot be reached is an error, never an empty answer: an
// unreadable ceiling or sum must not read as "none".
func TestWorkspaceReadsAndWritesReportAFailedDatabase(t *testing.T) {
	s := New(testPool)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	for name, call := range map[string]func() error{
		"issue code": func() error { _, err := s.IssueSpaceCode(ctx, 1, 1, time.Minute); return err },
		"claim code": func() error { _, err := s.ClaimSpaceCode(ctx, "x", chat.Telegram, "a", "b"); return err },
		"spaces":     func() error { _, err := s.Spaces(ctx, 1); return err },
		"save":       func() error { return s.SaveBeneficiary(ctx, 1, "o", "l", "a") },
		"list":       func() error { _, err := s.Beneficiaries(ctx, 1, "o"); return err },
		"forget":     func() error { return s.ForgetBeneficiary(ctx, 1, "o", "l") },
		"policy":     func() error { _, err := s.SpendPolicyOf(ctx, 1); return err },
		"set policy": func() error { return s.SetSpendPolicy(ctx, 1, SpendPolicy{}) },
		"sum":        func() error { _, err := s.ProposedSince(ctx, 1, time.Now()); return err },
		"status":     func() error { return s.SetOrgStatus(ctx, 1, OrgActive) },
		"orgs":       func() error { _, err := s.Orgs(ctx); return err },
		"off":        func() error { _, err := s.OrgsOffNetwork(ctx, "testnet"); return err },
	} {
		if err := call(); !errors.Is(err, context.Canceled) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
