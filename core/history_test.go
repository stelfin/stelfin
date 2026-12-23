package core

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stelfin/stelfin/chat"
	"github.com/stelfin/stelfin/internal/money"
	"github.com/stelfin/stelfin/ledger"
	"github.com/stelfin/stelfin/ledger/store"
)

// booksFor watches the workspace's treasury and returns its ledger account,
// one for the outside world, and an asset to move.
func booksFor(t *testing.T, h *harness, org store.Org, tr store.Treasury) (treasury, outside ledger.AccountID, usdc ledger.AssetID) {
	t.Helper()
	ctx := context.Background()
	if _, err := h.store.WatchLinkedTreasuries(ctx); err != nil {
		t.Fatalf("watch: %v", err)
	}
	treasury, err := h.store.TreasuryAccount(ctx, org.ID, tr.ID)
	if err != nil {
		t.Fatalf("treasury account: %v", err)
	}
	outside, err = h.store.EnsureAccount(ctx, org.ID, ledger.AccountExternal, "", "external")
	if err != nil {
		t.Fatalf("external account: %v", err)
	}
	usdc, err = h.store.Ledger().EnsureAsset(ctx, "USDC", "GBBD47IF6LWK7P7MDEVSCWR7DPUWV3NY3DTQEVFL4NAT4AQH3ZLLFLA5")
	if err != nil {
		t.Fatalf("asset: %v", err)
	}
	return treasury, outside, usdc
}

var historyKeys int

// moveAt posts amount from one account to another at a given time.
func moveAt(t *testing.T, h *harness, org store.Org, kind ledger.TxKind, at time.Time, from, to ledger.AccountID, asset ledger.AssetID, amount string) string {
	t.Helper()
	historyKeys++
	hash := fmt.Sprintf("%08x%056x", historyKeys, at.UnixNano())
	if _, err := h.store.Post(context.Background(), ledger.PostRequest{
		Org:            org.ID,
		IdempotencyKey: fmt.Sprintf("history-%d", historyKeys),
		Kind:           kind,
		ExternalRef:    hash,
		OccurredAt:     at,
		Postings: []ledger.Posting{
			{Account: from, Asset: asset, Amount: -money.MustParse(amount)},
			{Account: to, Asset: asset, Amount: money.MustParse(amount)},
		},
	}); err != nil {
		t.Fatalf("post: %v", err)
	}
	return hash
}

var cursorPattern = regexp.MustCompile(`/history before:([0-9a-z]+-[0-9a-z]+)`)

func TestHistoryOfAnEmptyTreasury(t *testing.T) {
	h := newHarness(t, true)
	org, tr := adminWithTreasury(t, h, "-530001")
	booksFor(t, h, org, tr)

	if got, want := h.say(t, "-530001", "history", ""), "Nothing has moved in or out of main yet."; got != want {
		t.Errorf("reply = %q, want %q", got, want)
	}
}

func TestHistoryShowsTenAndPagesBack(t *testing.T) {
	h := newHarness(t, true)
	org, tr := adminWithTreasury(t, h, "-530002")
	treasury, outside, usdc := booksFor(t, h, org, tr)

	// Twelve deposits an hour apart, then one payment out of it.
	start := time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)
	var hashes []string
	for i := range 12 {
		hashes = append(hashes, moveAt(t, h, org, ledger.TxDeposit, start.Add(time.Duration(i)*time.Hour), outside, treasury, usdc, fmt.Sprint(i+1)))
	}
	paid := moveAt(t, h, org, ledger.TxSend, start.Add(12*time.Hour), treasury, outside, usdc, "5.5")

	first := h.say(t, "-530002", "history", "")
	lines := strings.Count(first, "\n· ")
	if lines != historyPage {
		t.Fatalf("%d lines, want %d:\n%s", lines, historyPage, first)
	}
	// Newest first: the payment out, then the last deposit.
	mentions(t, first, "Latest movements of main",
		"· 2 Nov 21:00 · out 5.50 USDC to outside this workspace · tx "+paid[:historyHashLength],
		"· 2 Nov 20:00 · in 12.00 USDC from outside this workspace · tx "+hashes[11][:historyHashLength])
	if strings.Index(first, "out 5.50") > strings.Index(first, "in 12.00") {
		t.Errorf("not newest first:\n%s", first)
	}
	if len(first) > 2000 {
		t.Errorf("a page of ten is %d characters, over Discord's 2,000", len(first))
	}
	m := cursorPattern.FindStringSubmatch(first)
	if m == nil {
		t.Fatalf("a full page does not say how to page back:\n%s", first)
	}

	// The rest: the three oldest deposits, and nothing after them.
	second := h.say(t, "-530002", "history", "before:"+m[1])
	if got := strings.Count(second, "\n· "); got != 3 {
		t.Fatalf("%d lines on the second page, want 3:\n%s", got, second)
	}
	mentions(t, second, "Earlier movements of main", "in 3.00 USDC", "in 2.00 USDC", "in 1.00 USDC")
	if strings.Contains(second, "in 4.00 USDC") || strings.Contains(second, "before:") {
		t.Errorf("the second page repeats the first or offers a third:\n%s", second)
	}

	// The cursor as a Discord option pages back the same way.
	msg := message("-530002", "history", "")
	msg.Options = map[string]string{"before": m[1]}
	h.out = &fakeReplier{}
	if err := h.handle(t, msg); err != nil {
		t.Fatalf("history before: %v", err)
	}
	if got := h.out.only(t).Text; got != second {
		t.Errorf("the option read differently from the line:\n%s\n---\n%s", got, second)
	}

	// Past the oldest, nothing more.
	oldest := store.Cursor{OccurredAt: start, TxID: 1}
	if got := h.say(t, "-530002", "history", "before:"+historyCursor(oldest)); got != "Nothing older has moved in or out of main." {
		t.Errorf("past the oldest: %q", got)
	}
}

func TestHistoryIsAdminOnly(t *testing.T) {
	h := newHarness(t, true)
	org, tr := adminWithTreasury(t, h, "-530003")
	treasury, outside, usdc := booksFor(t, h, org, tr)
	moveAt(t, h, org, ledger.TxDeposit, time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC), outside, treasury, usdc, "10")
	grantRole(t, h, org, "99", chat.RoleApprover)
	h.out = &fakeReplier{}

	if err := h.handle(t, messageFrom("99", "-530003", "history", "")); err != nil {
		t.Fatalf("history: %v", err)
	}
	body := h.out.only(t).Text
	if strings.Contains(body, "10.00") {
		t.Fatalf("a non-admin was shown the books:\n%s", body)
	}
	if !strings.Contains(body, "admin role") {
		t.Errorf("refusal does not say why:\n%s", body)
	}
}

func TestHistoryRefusesACursorItDidNotWrite(t *testing.T) {
	h := newHarness(t, true)
	org, tr := adminWithTreasury(t, h, "-530004")
	booksFor(t, h, org, tr)
	for _, bad := range []string{"yesterday", "before:zz", "before:-1-2", "before:0-0"} {
		if got := h.say(t, "-530004", "history", bad); !strings.HasPrefix(got, "I can't page back from") {
			t.Errorf("%q: %q", bad, got)
		}
	}
}

func TestHistoryCursorRoundTrips(t *testing.T) {
	c := store.Cursor{OccurredAt: time.Date(2026, 12, 22, 19, 25, 3, 123456000, time.UTC), TxID: 98765}
	got, err := parseHistoryCursor(historyCursor(c))
	if err != nil || !got.OccurredAt.Equal(c.OccurredAt) || got.TxID != c.TxID {
		t.Errorf("round trip: %+v, %v, want %+v", got, err, c)
	}
}

func TestAHistoryLineKeepsToItsLength(t *testing.T) {
	line := historyLine(store.HistoryRow{
		OccurredAt: time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC), AssetCode: "USDC",
		Amount: money.MustParse("-1"), Counterparty: strings.Repeat("a very long treasury name, ", 10),
		ExternalRef: strings.Repeat("f", 64),
	})
	if len([]rune(line)) > 100 || !strings.Contains(line, "… · tx ffffffff") {
		t.Errorf("line = %q (%d runes)", line, len([]rune(line)))
	}
}
