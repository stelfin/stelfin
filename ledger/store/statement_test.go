package store

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"testing"
	"time"

	"github.com/stellar/go-stellar-sdk/keypair"

	"github.com/stelfin/stelfin/internal/money"
	"github.com/stelfin/stelfin/ledger"
)

// statementFixture is a workspace with one watched multisig treasury.
type statementFixture struct {
	s        *Store
	tn       *tenant
	treasury Treasury
	account  ledger.AccountID
	keys     int
}

func newStatementFixture(t *testing.T, space string) *statementFixture {
	t.Helper()
	s := New(testPool)
	tn := newTenant(t, s, space)
	tr := linkClassic(t, s, tn, keypair.MustRandom().Address(), "ops-treasury")
	tracked, _, _ := watchedAs(t, s, tr.Address)
	return &statementFixture{s: s, tn: tn, treasury: tr, account: tracked.Account}
}

// move posts amount from one account to another, at a given time, under a
// given transaction hash.
func (f *statementFixture) move(
	t *testing.T, kind ledger.TxKind, at time.Time, ref string,
	from, to ledger.AccountID, asset ledger.AssetID, amount money.Stroops,
) {
	t.Helper()
	f.keys++
	_, err := f.s.Post(context.Background(), ledger.PostRequest{
		Org:            f.tn.org.ID,
		IdempotencyKey: fmt.Sprintf("statement-%d-%d", f.tn.org.ID, f.keys),
		Kind:           kind,
		ExternalRef:    ref,
		OccurredAt:     at,
		Postings: []ledger.Posting{
			{Account: from, Asset: asset, Amount: -amount},
			{Account: to, Asset: asset, Amount: amount},
		},
	})
	must(t, err, "post")
}

var november = time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)

func TestAStatementShowsThePeriodBetweenItsBalances(t *testing.T) {
	f := newStatementFixture(t, "statement-basic")
	ctx := context.Background()
	usdc := f.tn.usdc
	until := november.AddDate(0, 1, 0)

	// Before the period: what it opens with.
	f.move(t, ledger.TxDeposit, november.Add(-time.Hour), randomHash(t),
		f.tn.external, f.account, usdc, money.MustParse("1000"))
	// In it: a deposit at the first instant, and a payment to a member that a
	// proposal carried.
	f.move(t, ledger.TxDeposit, november, randomHash(t),
		f.tn.external, f.account, usdc, money.MustParse("250.5"))
	paid := randomHash(t)
	f.move(t, ledger.TxSend, november.AddDate(0, 0, 14), paid,
		f.account, f.tn.account, usdc, money.MustParse("400"))
	// At the closing instant, which belongs to the next period.
	f.move(t, ledger.TxDeposit, until, randomHash(t),
		f.tn.external, f.account, usdc, money.MustParse("7"))

	p := newProposal(t, f.s, f.tn, f.treasury, time.Hour)
	must(t, f.s.ResolveProposal(ctx, f.tn.org.ID, p.ID, ProposalExecuted, paid, "", 0), "resolve")

	st, err := f.s.Statement(ctx, f.tn.org.ID, f.treasury.ID, november, until)
	must(t, err, "statement")

	if st.Treasury.ID != f.treasury.ID || !st.From.Equal(november) || !st.Until.Equal(until) {
		t.Fatalf("statement is for %+v from %s until %s", st.Treasury, st.From, st.Until)
	}
	if len(st.Assets) != 1 {
		t.Fatalf("%d assets, want 1", len(st.Assets))
	}
	a := st.Assets[0]
	if a.Code != "USDC" || a.Opening != money.MustParse("1000") || a.Closing != money.MustParse("850.5") {
		t.Errorf("USDC opens at %s and closes at %s", a.Opening, a.Closing)
	}
	if len(a.Lines) != 2 {
		t.Fatalf("%d lines, want 2", len(a.Lines))
	}

	in, out := a.Lines[0], a.Lines[1]
	if in.Amount != money.MustParse("250.5") || in.Balance != money.MustParse("1250.5") ||
		in.Counterparty != "outside this workspace" || in.Proposal != 0 || !in.OccurredAt.Equal(november) {
		t.Errorf("deposit line: %+v", in)
	}
	if out.Amount != money.MustParse("-400") || out.Balance != money.MustParse("850.5") ||
		out.Counterparty != "ada" || out.Proposal != p.ID || out.ExternalRef != paid || out.Kind != ledger.TxSend {
		t.Errorf("payment line: %+v", out)
	}
}

// A period with no movement still says what was held: the reader of a
// statement is reconciling a balance, and "nothing happened" is an answer.
func TestAQuietPeriodStillShowsItsBalance(t *testing.T) {
	f := newStatementFixture(t, "statement-quiet")
	f.move(t, ledger.TxDeposit, november.Add(-time.Hour), randomHash(t),
		f.tn.external, f.account, f.tn.usdc, money.MustParse("42"))

	st, err := f.s.Statement(context.Background(), f.tn.org.ID, f.treasury.ID, november, november.AddDate(0, 1, 0))
	must(t, err, "statement")
	if len(st.Assets) != 1 || st.Assets[0].Opening != st.Assets[0].Closing ||
		st.Assets[0].Closing != money.MustParse("42") || len(st.Assets[0].Lines) != 0 {
		t.Errorf("quiet period: %+v", st.Assets)
	}
}

// Every line's balance is the one before it plus the line, every asset closes
// at its opening plus its lines, and one period's close is the next one's
// opening. Checked over random histories in two assets.
func TestStatementBalancesAddUp(t *testing.T) {
	f := newStatementFixture(t, "statement-property")
	ctx := context.Background()
	xlm, err := f.s.Ledger().EnsureAsset(ctx, "XLM", "")
	must(t, err, "ensure XLM")
	assets := []ledger.AssetID{f.tn.usdc, xlm}

	rng := rand.New(rand.NewSource(7))
	start := november.AddDate(0, -2, 0)
	held := map[ledger.AssetID]money.Stroops{}
	for i := 0; i < 120; i++ {
		asset := assets[rng.Intn(len(assets))]
		at := start.Add(time.Duration(rng.Int63n(int64(90 * 24 * time.Hour))))
		amount := money.Stroops(1 + rng.Int63n(5_000_0000000))
		// Only pay out what is there, so the ledger, which refuses to let a
		// treasury go negative, accepts every movement whatever order the
		// times come out in. Order of posting is not order of occurrence.
		if rng.Intn(3) == 0 && held[asset] >= amount {
			f.move(t, ledger.TxSend, at, randomHash(t), f.account, f.tn.external, asset, amount)
			held[asset] -= amount
			continue
		}
		f.move(t, ledger.TxDeposit, at, randomHash(t), f.tn.external, f.account, asset, amount)
		held[asset] += amount
	}

	months := []time.Time{start, start.AddDate(0, 1, 0), start.AddDate(0, 2, 0), start.AddDate(0, 3, 0)}
	closed := map[ledger.AssetID]money.Stroops{}
	for m := 0; m+1 < len(months); m++ {
		st, err := f.s.Statement(ctx, f.tn.org.ID, f.treasury.ID, months[m], months[m+1])
		must(t, err, "statement")
		for _, a := range st.Assets {
			if a.Opening != closed[a.Asset] {
				t.Errorf("%s month %d opens at %s, the month before closed at %s", a.Code, m, a.Opening, closed[a.Asset])
			}
			running := a.Opening
			for i, l := range a.Lines {
				running += l.Amount
				if l.Balance != running {
					t.Fatalf("%s month %d line %d: balance %s, want %s", a.Code, m, i, l.Balance, running)
				}
				if i > 0 && l.OccurredAt.Before(a.Lines[i-1].OccurredAt) {
					t.Fatalf("%s month %d: lines out of order at %d", a.Code, m, i)
				}
			}
			if a.Closing != running {
				t.Errorf("%s month %d closes at %s, its lines add up to %s", a.Code, m, a.Closing, running)
			}
			closed[a.Asset] = a.Closing
		}
	}

	// After the last month, the books and the statements agree.
	for _, asset := range assets {
		balance, err := f.s.Balance(ctx, f.tn.org.ID, f.account, asset)
		must(t, err, "balance")
		if balance != closed[asset] || balance != held[asset] {
			t.Errorf("asset %d: books %s, statements %s, posted %s", asset, balance, closed[asset], held[asset])
		}
	}
}

func TestAStatementIsRefusedWhereItCannotBeTrue(t *testing.T) {
	f := newStatementFixture(t, "statement-refusals")
	ctx := context.Background()
	until := november.AddDate(0, 1, 0)

	// Another workspace's treasury is not one this workspace has.
	other := newStatementFixture(t, "statement-refusals-other")
	if _, err := f.s.Statement(ctx, f.tn.org.ID, other.treasury.ID, november, until); !errors.Is(err, ErrNoTreasury) {
		t.Errorf("another workspace's treasury: %v", err)
	}

	// A period that ends before it starts.
	if _, err := f.s.Statement(ctx, f.tn.org.ID, f.treasury.ID, until, november); err == nil {
		t.Error("a backwards period was accepted")
	}
	if _, err := f.s.Statement(ctx, f.tn.org.ID, f.treasury.ID, november, november); err == nil {
		t.Error("an empty period was accepted")
	}

	// A treasury whose address the books follow as somebody's wallet: its
	// statement would be somebody else's money, or nothing.
	wallet := linkClassic(t, f.s, f.tn, f.tn.address, "shared")
	if _, err := f.s.Statement(ctx, f.tn.org.ID, wallet.ID, november, until); !errors.Is(err, ErrNotInBooks) {
		t.Errorf("a treasury booked as a wallet: %v", err)
	}
}

// A statement too long to be one file is refused rather than cut short: a
// truncated statement would close at a balance it does not show.
func TestAStatementTooLongIsRefusedNotTruncated(t *testing.T) {
	f := newStatementFixture(t, "statement-long")
	restore := maxStatementLines
	maxStatementLines = 3
	defer func() { maxStatementLines = restore }()

	for i := 0; i < 4; i++ {
		f.move(t, ledger.TxDeposit, november.Add(time.Duration(i)*time.Hour), randomHash(t),
			f.tn.external, f.account, f.tn.usdc, money.MustParse("1"))
	}
	_, err := f.s.Statement(context.Background(), f.tn.org.ID, f.treasury.ID, november, november.AddDate(0, 1, 0))
	if !errors.Is(err, ErrStatementTooLong) {
		t.Errorf("four lines over a limit of three: %v", err)
	}
}

// TestHistoryNamesCounterpartiesAsAStatementDoes: /history and /statement read
// the same books, and somebody comparing the two sees the same names.
func TestHistoryNamesCounterpartiesAsAStatementDoes(t *testing.T) {
	f := newStatementFixture(t, "history-names")
	ctx := context.Background()
	usdc := f.tn.usdc

	f.move(t, ledger.TxDeposit, november, randomHash(t),
		f.tn.external, f.account, usdc, money.MustParse("250.5"))
	f.move(t, ledger.TxSend, november.AddDate(0, 0, 14), randomHash(t),
		f.account, f.tn.account, usdc, money.MustParse("100"))

	account, err := f.s.TreasuryAccount(ctx, f.tn.org.ID, f.treasury.ID)
	must(t, err, "treasury account")
	if account != f.account {
		t.Fatalf("TreasuryAccount = %d, want %d", account, f.account)
	}
	rows, _, err := f.s.History(ctx, f.tn.org.ID, HistoryFilter{Account: account})
	must(t, err, "history")
	st, err := f.s.Statement(ctx, f.tn.org.ID, f.treasury.ID, november, november.AddDate(0, 1, 0))
	must(t, err, "statement")
	if len(rows) != 2 || len(st.Assets) != 1 || len(st.Assets[0].Lines) != 2 {
		t.Fatalf("history %+v, statement %+v", rows, st)
	}
	// History is newest first; a statement, oldest first.
	lines := st.Assets[0].Lines
	for i, row := range rows {
		line := lines[len(lines)-1-i]
		if row.Counterparty != line.Counterparty || row.Amount != line.Amount {
			t.Errorf("history row %+v, statement line %+v: want the same", row, line)
		}
	}
	if rows[0].Counterparty != "ada" || rows[1].Counterparty != "outside this workspace" {
		t.Errorf("counterparties %q, %q", rows[0].Counterparty, rows[1].Counterparty)
	}

	// A treasury the books follow as somebody's wallet has no treasury account
	// to read, and another workspace's treasury is not this one's.
	wallet := linkClassic(t, f.s, f.tn, f.tn.address, "shared")
	if _, err := f.s.TreasuryAccount(ctx, f.tn.org.ID, wallet.ID); !errors.Is(err, ErrNotInBooks) {
		t.Errorf("a treasury booked as a wallet: %v, want ErrNotInBooks", err)
	}
	other := newStatementFixture(t, "history-names-other")
	if _, err := f.s.TreasuryAccount(ctx, f.tn.org.ID, other.treasury.ID); !errors.Is(err, ErrNoTreasury) {
		t.Errorf("another workspace's treasury: %v, want ErrNoTreasury", err)
	}
}

// The outside address and memo reach the line, and a movement with neither
// still makes a statement.
func TestAStatementCarriesTheOutsideAddressAndMemo(t *testing.T) {
	f := newStatementFixture(t, "statement-counterparty")
	ctx := context.Background()
	f.move(t, ledger.TxDeposit, november, randomHash(t),
		f.tn.external, f.account, f.tn.usdc, money.MustParse("1"))

	payer := keypair.MustRandom().Address()
	req := ledger.PostRequest{
		Org: f.tn.org.ID, IdempotencyKey: "statement-counterparty", Kind: ledger.TxDeposit,
		ExternalRef: randomHash(t), OccurredAt: november.Add(time.Hour),
		Counterparty: &ledger.Counterparty{Address: payer, MemoType: "text", Memo: "invoice 42"},
		Postings: []ledger.Posting{
			{Account: f.tn.external, Asset: f.tn.usdc, Amount: -money.MustParse("2")},
			{Account: f.account, Asset: f.tn.usdc, Amount: money.MustParse("2")},
		},
	}
	first, err := f.s.Ledger().Post(ctx, req)
	must(t, err, "post")
	again, err := f.s.Ledger().Post(ctx, req)
	must(t, err, "replay")
	if first != again {
		t.Errorf("replay posted %d, then %d", first, again)
	}

	st, err := f.s.Statement(ctx, f.tn.org.ID, f.treasury.ID, november, november.AddDate(0, 1, 0))
	must(t, err, "statement")
	lines := st.Assets[0].Lines
	if len(lines) != 2 || lines[0].CounterpartyAddress != "" || lines[0].Memo != "" ||
		lines[1].CounterpartyAddress != payer || lines[1].Memo != "invoice 42" {
		t.Errorf("lines = %+v", lines)
	}
}
