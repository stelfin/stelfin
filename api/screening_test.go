package api

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stellar/go-stellar-sdk/keypair"
	"github.com/stellar/go-stellar-sdk/xdr"

	"github.com/stelfin/stelfin/connector"
	"github.com/stelfin/stelfin/internal/money"
)

func listFile(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "list.txt")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestScreeningMatchesAndNearMisses(t *testing.T) {
	listed := keypair.MustRandom().Address()
	wrapped, err := xdr.MuxedAccountFromAccountId(listed, 7)
	if err != nil {
		t.Fatal(err)
	}
	l, err := NewScreeningList(listFile(t, "# test list\n\n"+listed+"  # Example entry\n"), 0)
	if err != nil {
		t.Fatal(err)
	}

	var hit *PayeeScreenedError
	for _, a := range []string{listed, wrapped.Address()} {
		if err := l.Screen(keypair.MustRandom().Address(), a); !errors.As(err, &hit) || hit.Label != "Example entry" {
			t.Errorf("%s: err = %v, want a match", a, err)
		}
	}

	// One character from a listed address, and the same first and last four.
	near := []byte(listed)
	near[20] = map[bool]byte{true: 'B', false: 'A'}[near[20] == 'A']
	for _, a := range []string{string(near), listed[:4] + keypair.MustRandom().Address()[4:52] + listed[52:]} {
		if err := l.Screen(a); err != nil {
			t.Errorf("near miss %s: %v", a, err)
		}
	}
}

func TestScreeningFailsClosed(t *testing.T) {
	good := keypair.MustRandom().Address()
	if _, err := NewScreeningList(filepath.Join(t.TempDir(), "absent"), 0); !errors.Is(err, ErrScreeningUnavailable) {
		t.Errorf("missing file: %v", err)
	}
	if _, err := NewScreeningList(listFile(t, good+"\nGNOTANADDRESS\n"), 0); !errors.Is(err, ErrScreeningUnavailable) {
		t.Errorf("bad line: %v", err)
	}

	path := listFile(t, good+"\n")
	l, err := NewScreeningList(path, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	if err := l.Screen(keypair.MustRandom().Address()); !errors.Is(err, ErrScreeningUnavailable) {
		t.Errorf("stale list: %v", err)
	}
}

// An update to the file takes effect without a restart.
func TestScreeningRereadsAChangedList(t *testing.T) {
	later := keypair.MustRandom().Address()
	path := listFile(t, "")
	l, err := NewScreeningList(path, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Screen(later); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(later+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var hit *PayeeScreenedError
	if err := l.Screen(later); !errors.As(err, &hit) {
		t.Errorf("after the update: %v", err)
	}
}

// A listed payee is refused before a proposal exists, and one listed after it
// was proposed gets no signature and is not executed.
func TestAListedPayeeNeverGetsSigned(t *testing.T) {
	ctx := context.Background()
	f := newProposalFixture(t, "screened payee")
	payee := keypair.MustRandom().Address()
	path := listFile(t, payee+" # listed from the start\n")
	list, err := NewScreeningList(path, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.svc.cfg.Screening = list

	propose := func(to string) (*ProposalView, error) {
		return f.svc.ProposePayment(ctx, f.scope, ProposePaymentParams{
			Treasury: f.treasuryRow.ID, Destination: to,
			Amount: money.MustParse("250"), CreatedBy: f.member,
		})
	}
	var hit *PayeeScreenedError
	if _, err := propose(payee); !errors.As(err, &hit) {
		t.Fatalf("proposing to a listed payee: %v", err)
	}

	later := keypair.MustRandom().Address()
	view, err := propose(later)
	if err != nil {
		t.Fatalf("proposing to an unlisted payee: %v", err)
	}
	if err := os.WriteFile(path, []byte(payee+"\n"+later+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Approve(ctx, f.scope, view.Proposal.ID,
		signEnvelope(t, view.Proposal.XDR, f.treasury), f.identity); !errors.As(err, &hit) {
		t.Errorf("signing after the payee was listed: %v", err)
	}
	if _, err := f.svc.ExecuteProposal(ctx, f.scope, view.Proposal.ID, f.identity); err == nil {
		t.Error("executed a payment to a listed payee")
	}
}

// TestAListedPayeeStopsAPayroll: a batch is stored without passing the path a
// single payment takes, so it is screened on its own. A muxed address of a
// listed account is that account.
func TestAListedPayeeStopsAPayroll(t *testing.T) {
	ctx := context.Background()
	f := newProposalFixture(t, "screened payroll")
	listed := keypair.MustRandom().Address()
	list, err := NewScreeningList(listFile(t, listed+"\n"), 0)
	if err != nil {
		t.Fatal(err)
	}
	f.svc.cfg.Screening = list

	for _, to := range []string{listed, muxedAddress(t, listed, 7)} {
		_, err := f.svc.ProposeBatch(ctx, f.scope, ProposeBatchParams{
			Treasury: f.treasuryRow.ID, CreatedBy: f.member,
			Draft: connector.Draft{Rows: []connector.DraftRow{
				draftRow(2, "1", keypair.MustRandom().Address(), ""), draftRow(3, "1", to, ""),
			}},
		})
		var hit *PayeeScreenedError
		if !errors.As(err, &hit) {
			t.Errorf("a payroll with %s in it: %v, want it screened", to, err)
		}
	}
	if n := f.openProposals(t); n != 0 {
		t.Errorf("%d proposals were opened", n)
	}
}

func TestAnAddressOnAnotherChainIsScreened(t *testing.T) {
	const listed = "0x9F1b2c3d4e5f60718293a4b5c6d7e8f901234567"
	l, err := NewScreeningList(listFile(t, listed+" # Example\n"), 0)
	if err != nil {
		t.Fatal(err)
	}
	var hit *PayeeScreenedError
	if err := l.Screen(strings.ToLower(listed)); !errors.As(err, &hit) || hit.Label != "Example" {
		t.Errorf("in other letters: %v", err)
	}
	if err := l.Screen(listed[:41] + "8"); err != nil {
		t.Errorf("another: %v", err)
	}
}
