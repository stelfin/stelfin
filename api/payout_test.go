package api

import (
	"context"
	"encoding/base64"
	"errors"
	"testing"
	"time"

	"github.com/stelfin/stelfin/chat"
	"github.com/stelfin/stelfin/internal/money"
	"github.com/stelfin/stelfin/ledger/store"
)

func TestAnchorMemos(t *testing.T) {
	hash := base64.StdEncoding.EncodeToString(make([]byte, 32))
	for _, ok := range [][2]string{{"id", "3210045497303382692"}, {"text", "abc"}, {"hash", hash}} {
		if _, err := anchorMemo(ok[0], ok[1]); err != nil {
			t.Errorf("%v: %v", ok, err)
		}
	}
	// Never shortened or guessed: money under the wrong memo reaches nobody.
	for _, bad := range [][2]string{
		{"id", "-1"}, {"text", "a memo far longer than twenty-eight bytes"}, {"hash", "AAAA"}, {"", "x"},
	} {
		if _, err := anchorMemo(bad[0], bad[1]); !errors.Is(err, ErrPayoutChanged) {
			t.Errorf("%v: %v", bad, err)
		}
	}
}

// A payment whose quote has run out gets no signature and is not submitted.
func TestAnExpiredQuoteIsRefused(t *testing.T) {
	ctx := context.Background()
	f := newProposalFixture(t, "expired quote")
	view := f.propose(t)

	payout, err := f.store.CreatePayout(ctx, store.Payout{
		Org: f.scope.Org, Treasury: f.treasuryRow.ID, CreatedBy: f.member,
		Anchor: "anchor.example", AnchorTxn: "tx-1", Status: "pending_user_transfer_start",
		Amount: money.MustParse("250"), Channel: chat.Telegram, SpaceID: "-1", UserID: f.user,
	})
	if err != nil {
		t.Fatal(err)
	}
	payout.QuoteID, payout.QuoteExpires = "q1", time.Now().Add(-time.Second)
	payout.Proposal = view.Proposal.ID
	if err := f.store.SavePayout(ctx, payout); err != nil {
		t.Fatal(err)
	}

	if _, err := f.svc.Approve(ctx, f.scope, view.Proposal.ID,
		signEnvelope(t, view.Proposal.XDR, f.treasury), f.identity); !errors.Is(err, ErrQuoteExpired) {
		t.Errorf("signing: %v", err)
	}
	if _, err := f.svc.ExecuteProposal(ctx, f.scope, view.Proposal.ID, f.identity); !errors.Is(err, ErrQuoteExpired) {
		t.Errorf("executing: %v", err)
	}
}
