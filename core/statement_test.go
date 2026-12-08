package core

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stellar/go-stellar-sdk/keypair"

	"github.com/stelfin/stelfin/api"
	"github.com/stelfin/stelfin/chat"
	"github.com/stelfin/stelfin/ledger/store"
)

func utc(y int, m time.Month, d, h, min, s int) time.Time {
	return time.Date(y, m, d, h, min, s, 0, time.UTC)
}

func TestStatementPeriod(t *testing.T) {
	now := utc(2026, 12, 8, 14, 3, 27)
	for _, tc := range []struct {
		text        string
		now         time.Time
		from, until time.Time
	}{
		// Nothing written is last month: what a month-end close asks for.
		{"", now, utc(2026, 11, 1, 0, 0, 0), utc(2026, 12, 1, 0, 0, 0)},
		{"", utc(2027, 1, 15, 9, 0, 0), utc(2026, 12, 1, 0, 0, 0), utc(2027, 1, 1, 0, 0, 0)},
		{"", utc(2026, 12, 1, 0, 0, 0), utc(2026, 11, 1, 0, 0, 0), utc(2026, 12, 1, 0, 0, 0)},
		{"2026-11", now, utc(2026, 11, 1, 0, 0, 0), utc(2026, 12, 1, 0, 0, 0)},
		{"2026-02", now, utc(2026, 2, 1, 0, 0, 0), utc(2026, 3, 1, 0, 0, 0)},
		{"2026-q3", now, utc(2026, 7, 1, 0, 0, 0), utc(2026, 10, 1, 0, 0, 0)},
		{"2026-Q1", now, utc(2026, 1, 1, 0, 0, 0), utc(2026, 4, 1, 0, 0, 0)},
		{"2024", now, utc(2024, 1, 1, 0, 0, 0), utc(2025, 1, 1, 0, 0, 0)},
		{"2026-11-05", now, utc(2026, 11, 5, 0, 0, 0), utc(2026, 11, 6, 0, 0, 0)},
		{"2026-11-01 to 2026-11-30", now, utc(2026, 11, 1, 0, 0, 0), utc(2026, 12, 1, 0, 0, 0)},
		{"2026-11-01 2026-11-30", now, utc(2026, 11, 1, 0, 0, 0), utc(2026, 12, 1, 0, 0, 0)},
		{"2026-11-30 TO 2026-11-30", now, utc(2026, 11, 30, 0, 0, 0), utc(2026, 12, 1, 0, 0, 0)},
		// A period still under way ends now: the file says what has happened.
		{"2026-Q4", now, utc(2026, 10, 1, 0, 0, 0), now},
		{"2026-12-08", now, utc(2026, 12, 8, 0, 0, 0), now},
		{"2026", now, utc(2026, 1, 1, 0, 0, 0), now},
	} {
		from, until, err := statementPeriod(tc.text, tc.now)
		if err != nil {
			t.Errorf("%q at %s: %v", tc.text, tc.now, err)
			continue
		}
		if !from.Equal(tc.from) || !until.Equal(tc.until) {
			t.Errorf("%q at %s = [%s, %s), want [%s, %s)", tc.text, tc.now, from, until, tc.from, tc.until)
		}
	}
}

func TestStatementPeriodRefusals(t *testing.T) {
	now := utc(2026, 12, 8, 14, 3, 27)
	for _, text := range []string{
		"2026-11-30 to 2026-11-01", // backwards
		"2026-12-09",               // not begun
		"2027-01",
		"2027",
		"2025-01-01 to 2026-06-30", // more than a year
		"2026-13", "2026-Q5", "2026-Q0", "26-Q1", "yesterday", "November",
		"2026-11-01 to", "to 2026-11-30", "to", "2026-11 2026-12", "2026-11-01 to 2026-11-30 extra",
	} {
		if from, until, err := statementPeriod(text, now); !errors.Is(err, errPeriod) {
			t.Errorf("%q = [%s, %s), %v; want a refusal", text, from, until, err)
		}
	}
}

func TestDescribePeriod(t *testing.T) {
	for _, tc := range []struct {
		from, until time.Time
		want        string
	}{
		{utc(2026, 11, 1, 0, 0, 0), utc(2026, 12, 1, 0, 0, 0), "1 November 2026 to 30 November 2026"},
		{utc(2026, 11, 5, 0, 0, 0), utc(2026, 11, 6, 0, 0, 0), "5 November 2026"},
		{utc(2026, 10, 1, 0, 0, 0), utc(2026, 12, 8, 14, 3, 27), "1 October 2026 to 8 December 2026, 14:03 UTC"},
	} {
		if got := describePeriod(tc.from, tc.until); got != tc.want {
			t.Errorf("describePeriod(%s, %s) = %q, want %q", tc.from, tc.until, got, tc.want)
		}
	}
}

// adminWithTreasury sets a space up with a treasury; the speaker, "42", is
// its first admin.
func adminWithTreasury(t *testing.T, h *harness, space string) (store.Org, store.Treasury) {
	t.Helper()
	org := setUpWorkspace(t, h, space)
	tr := treasuryFor(t, h, org)
	h.out = &fakeReplier{}
	return org, tr
}

func TestStatementHandsAnAdminALinkForThePeriod(t *testing.T) {
	h := newHarness(t, true)
	_, tr := adminWithTreasury(t, h, "-480001")

	if err := h.handle(t, message("-480001", "statement", "2025-11")); err != nil {
		t.Fatalf("statement: %v", err)
	}
	body := h.out.only(t).Text
	want := "/statement#" + api.StatementToken(tr.ID, utc(2025, 11, 1, 0, 0, 0), utc(2025, 12, 1, 0, 0, 0))
	if !strings.Contains(body, want) {
		t.Errorf("reply does not carry the link for November 2025:\n%s", body)
	}
	for _, say := range []string{"main", "1 November 2025 to 30 November 2025", "15 minutes", "don't forward it"} {
		if !strings.Contains(body, say) {
			t.Errorf("reply does not say %q:\n%s", say, body)
		}
	}
}

func TestStatementIsAdminOnly(t *testing.T) {
	h := newHarness(t, true)
	org, _ := adminWithTreasury(t, h, "-480002")
	// An approver signs payments; the books are still an admin's to hand out.
	grantRole(t, h, org, "99", chat.RoleApprover)
	h.out = &fakeReplier{}

	if err := h.handle(t, messageFrom("99", "-480002", "statement", "2025-11")); err != nil {
		t.Fatalf("statement: %v", err)
	}
	body := h.out.only(t).Text
	if strings.Contains(body, "/statement#") {
		t.Fatalf("a non-admin was handed a statement link:\n%s", body)
	}
	if !strings.Contains(body, "admin role") {
		t.Errorf("refusal does not say why:\n%s", body)
	}
}

func TestStatementSaysWhatItCannotRead(t *testing.T) {
	h := newHarness(t, true)
	adminWithTreasury(t, h, "-480003")

	if err := h.handle(t, message("-480003", "statement", "2024-01-01 to 2025-06-30")); err != nil {
		t.Fatalf("statement: %v", err)
	}
	body := h.out.only(t).Text
	if strings.Contains(body, "/statement#") {
		t.Fatalf("an unreadable period got a link:\n%s", body)
	}
	if !strings.Contains(body, "at most a year") {
		t.Errorf("refusal does not say why:\n%s", body)
	}
}

func TestStatementNeedsATreasury(t *testing.T) {
	h := newHarness(t, true)
	setUpWorkspace(t, h, "-480004")
	h.out = &fakeReplier{}

	if err := h.handle(t, message("-480004", "statement", "")); err != nil {
		t.Fatalf("statement: %v", err)
	}
	if body := h.out.only(t).Text; !strings.Contains(body, "No treasury is linked") {
		t.Errorf("reply does not say there is no treasury:\n%s", body)
	}
}

// TestStatementReadsWhichTreasuryFromTheLine: with two treasuries, the one
// named is the one in the link, whether it was written in the line or given
// as an option, and the name is not read as part of the period.
func TestStatementReadsWhichTreasuryFromTheLine(t *testing.T) {
	h := newHarness(t, true)
	org, main := adminWithTreasury(t, h, "-480005")
	ops, err := h.store.LinkTreasury(context.Background(), store.LinkTreasuryParams{
		Org: org.ID, Kind: store.TreasuryClassic,
		Address: keypair.MustRandom().Address(), Label: "ops",
		Low: 1, Medium: 1, High: 1,
	})
	if err != nil {
		t.Fatalf("link second treasury: %v", err)
	}
	from, until := utc(2025, 10, 1, 0, 0, 0), utc(2026, 1, 1, 0, 0, 0)

	if err := h.handle(t, message("-480005", "statement", "2025-Q4")); err != nil {
		t.Fatalf("statement: %v", err)
	}
	if body := h.out.only(t).Text; !strings.Contains(body, "more than one treasury") {
		t.Errorf("did not ask which treasury:\n%s", body)
	}

	h.out = &fakeReplier{}
	if err := h.handle(t, message("-480005", "statement", "2025-Q4 treasury:ops")); err != nil {
		t.Fatalf("statement: %v", err)
	}
	if body := h.out.only(t).Text; !strings.Contains(body, api.StatementToken(ops.ID, from, until)) {
		t.Errorf("treasury:ops in the line was not the one linked:\n%s", body)
	}

	h.out = &fakeReplier{}
	m := message("-480005", "statement", "")
	m.Options = map[string]string{"period": "2025-Q4", "treasury": "main"}
	if err := h.handle(t, m); err != nil {
		t.Fatalf("statement: %v", err)
	}
	if body := h.out.only(t).Text; !strings.Contains(body, api.StatementToken(main.ID, from, until)) {
		t.Errorf("the treasury option was not the one linked:\n%s", body)
	}
}
