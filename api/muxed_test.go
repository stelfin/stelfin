package api

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stellar/go-stellar-sdk/keypair"
	"github.com/stellar/go-stellar-sdk/strkey"
	"github.com/stellar/go-stellar-sdk/txnbuild"

	"github.com/stelfin/stelfin/connector"
	"github.com/stelfin/stelfin/ledger/store"
)

// muxedAddress is the M… address of an account with an id.
func muxedAddress(t *testing.T, account string, id uint64) string {
	t.Helper()
	var m strkey.MuxedAccount
	if err := m.SetAccountID(account); err != nil {
		t.Fatalf("muxed account: %v", err)
	}
	m.SetID(id)
	address, err := m.Address()
	if err != nil {
		t.Fatalf("muxed address: %v", err)
	}
	return address
}

// paidBy returns the destinations a proposal's stored envelope pays.
func paidBy(t *testing.T, view *ProposalView) []string {
	t.Helper()
	parsed, err := txnbuild.TransactionFromXDR(view.Proposal.XDR)
	if err != nil {
		t.Fatalf("parse envelope: %v", err)
	}
	tx, ok := parsed.Transaction()
	if !ok {
		t.Fatal("not a simple transaction")
	}
	var out []string
	for _, op := range tx.Operations() {
		out = append(out, op.(*txnbuild.Payment).Destination)
	}
	return out
}

// TestAMuxedPayeeIsItsAccountToThePolicy: the policy is about the account, and
// the envelope still carries the whole address — without the id an exchange
// receives a deposit it cannot give to anybody.
func TestAMuxedPayeeIsItsAccountToThePolicy(t *testing.T) {
	f := newProposalFixture(t, "muxed-policy")
	ctx := context.Background()
	acme := store.PolicyPayee{Name: "acme", Address: keypair.MustRandom().Address()}
	bolt := store.PolicyPayee{Name: "bolt", Address: keypair.MustRandom().Address()}
	f.putInForce(t, store.ApprovalRules{Payees: []store.PolicyPayee{acme}, Outside: store.OutsideRefuse})
	f.putInForce(t, store.ApprovalRules{
		Payees: []store.PolicyPayee{acme, bolt}, Outside: store.OutsideRefuse, Hold: 24 * time.Hour,
	})
	backdate(t, f, acme.Address)

	if _, err := f.proposeTo(muxedAddress(t, keypair.MustRandom().Address(), 7), "10"); !errors.Is(err, ErrPayeeNotListed) {
		t.Fatalf("a muxed address of an unlisted account: %v, want ErrPayeeNotListed", err)
	}
	var hold *PayeeOnHoldError
	if _, err := f.proposeTo(muxedAddress(t, bolt.Address, 7), "10"); !errors.As(err, &hold) || hold.Payee.Name != "bolt" {
		t.Fatalf("a muxed address of a payee on hold: %v", err)
	}

	to := muxedAddress(t, acme.Address, 7)
	view, err := f.proposeTo(to, "10")
	if err != nil {
		t.Fatalf("a muxed address of a listed payee: %v", err)
	}
	if got := paidBy(t, view); len(got) != 1 || got[0] != to {
		t.Errorf("the envelope pays %v, want %s", got, to)
	}
	for _, want := range []string{to, acme.Address} {
		if !strings.Contains(view.Description.Canonical(), want) {
			t.Errorf("the description does not name %s", want)
		}
	}

	// And again when it is submitted, read back out of the envelope.
	f.signBoth(t, view)
	if _, err := f.svc.ExecuteProposal(ctx, f.scope, view.Proposal.ID, f.identity); err != nil {
		t.Fatalf("execute: %v", err)
	}
}

// backdate moves a payee's date into the past. The date is the database's
// clock and the check is this process's, and the two can differ by enough to
// hold a payee who has no hold.
func backdate(t *testing.T, f *proposalFixture, address string) {
	t.Helper()
	if _, err := testPool.Exec(context.Background(), `
		UPDATE policy_payees SET payable_from = payable_from - interval '1 hour'
		 WHERE treasury_id = $1 AND address = $2`, int64(f.treasuryRow.ID), address); err != nil {
		t.Fatalf("backdate payee: %v", err)
	}
}

// TestAMuxedDestinationIsCheckedAsItsAccount: Horizon knows no M… address, so
// asking it about one would refuse every one of them.
func TestAMuxedDestinationIsCheckedAsItsAccount(t *testing.T) {
	f := newProposalFixture(t, "muxed-preflight")
	missing, bare := keypair.MustRandom().Address(), keypair.MustRandom().Address()
	f.horizon.absent = map[string]bool{missing: true}
	f.horizon.bare = map[string]bool{bare: true}

	for account, reason := range map[string]string{missing: "does not exist", bare: "trustline"} {
		to := muxedAddress(t, account, 7)
		_, err := f.proposeTo(to, "10")
		var notReady *DestinationError
		if !errors.As(err, &notReady) || notReady.Address != to || !strings.Contains(notReady.Reason, reason) {
			t.Errorf("error = %v, want that %s %s", err, to, reason)
		}
	}
}

func TestAPayrollRowCanBeAMuxedAddress(t *testing.T) {
	f := newProposalFixture(t, "muxed-payroll")
	ctx := context.Background()
	// One account, two customers: two different payments.
	exchange := keypair.MustRandom().Address()
	first, second := muxedAddress(t, exchange, 1), muxedAddress(t, exchange, 2)

	view, err := f.svc.ProposeBatch(ctx, f.scope, ProposeBatchParams{
		Treasury: f.treasuryRow.ID, CreatedBy: f.member,
		Draft: connector.Draft{Rows: []connector.DraftRow{
			draftRow(2, "250", first, ""), draftRow(3, "100", second, ""),
		}},
	})
	if err != nil {
		t.Fatalf("ProposeBatch: %v", err)
	}
	if got := paidBy(t, view); len(got) != 2 || got[0] != first || got[1] != second {
		t.Errorf("the envelope pays %v, want %s and %s", got, first, second)
	}

	// Mistyped, it is said to be a bad address; a name with an M is a name.
	last := "A"
	if strings.HasSuffix(first, last) {
		last = "B"
	}
	for text, want := range map[string]string{
		first[:len(first)-1] + last: "checksum",
		"Mary":                      "not a saved recipient",
	} {
		_, err := f.svc.ResolveBatch(ctx, f.scope, connector.Draft{Rows: []connector.DraftRow{draftRow(2, "1", text, "")}})
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: error = %v, want %q", text, err, want)
		}
	}
}
