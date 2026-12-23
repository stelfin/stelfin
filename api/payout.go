package api

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	"github.com/stellar/go-stellar-sdk/txnbuild"

	"github.com/stelfin/stelfin/anchor"
	"github.com/stelfin/stelfin/chat"
	"github.com/stelfin/stelfin/internal/money"
	"github.com/stelfin/stelfin/ledger/store"
)

var (
	// ErrPayoutsOff reports a deployment with no anchor configured.
	ErrPayoutsOff = errors.New("api: no anchor is configured")
	// ErrPayoutNotReady reports a payout the anchor is not waiting to be paid.
	ErrPayoutNotReady = errors.New("api: the anchor is not waiting for this payment")
	// ErrQuoteExpired reports a rate whose time has passed. It is never quoted
	// again on the payer's behalf.
	ErrQuoteExpired = errors.New("api: the anchor's quote has expired")
	// ErrPayoutChanged reports an anchor whose terms no longer match what was
	// asked for or first shown.
	ErrPayoutChanged = errors.New("api: the anchor's terms have changed")
	// ErrPayoutProposed reports a payout already put to the signers.
	ErrPayoutProposed = errors.New("api: this payout has already been proposed")
)

// quoteMargin is the least time a quote must still have for its payment to be
// worth putting to anybody.
const quoteMargin = 2 * time.Minute

// StartPayoutParams is a request to pay a bank account.
type StartPayoutParams struct {
	Treasury  store.TreasuryID
	Amount    money.Stroops
	CreatedBy store.MemberID
	// From is where it was asked for, and where progress is reported.
	From chat.Conversation
	// UserID is who asked, on that platform.
	UserID string
}

// StartPayout opens a withdrawal with the anchor. The link is where the bank
// details are given to the anchor.
func (s *Service) StartPayout(
	ctx context.Context, scope Scope, p StartPayoutParams,
) (store.Payout, string, error) {
	var none store.Payout
	if err := scope.check(); err != nil {
		return none, "", err
	}
	if s.cfg.Anchor == nil {
		return none, "", ErrPayoutsOff
	}
	if err := s.writable(); err != nil {
		return none, "", err
	}
	if p.Amount <= 0 {
		return none, "", errors.New("api: a payout must move a positive amount")
	}
	if err := s.checkSpend(ctx, scope.Org, p.Amount); err != nil {
		return none, "", err
	}
	treasury, err := s.store.Treasury(ctx, scope.Org, p.Treasury)
	if err != nil {
		return none, "", err
	}
	if treasury.Kind != store.TreasuryClassic {
		return none, "", fmt.Errorf("api: %s is a contract account; payouts need signatures", treasury.Address)
	}

	code, issuer := "native", ""
	if !s.cfg.Asset.IsNative() {
		code, issuer = s.cfg.Asset.GetCode(), s.cfg.Asset.GetIssuer()
	}
	// The rate is fixed here, once, and the payment is good only while it is.
	quote, err := s.cfg.Anchor.FirmQuote(ctx, code, issuer, p.Amount.String())
	if err != nil {
		return none, "", err
	}
	started, err := s.cfg.Anchor.StartWithdraw(ctx, code, issuer, p.Amount.String(), quote.ID)
	if err != nil {
		return none, "", err
	}
	payout, err := s.store.CreatePayout(ctx, store.Payout{
		Org: scope.Org, Treasury: treasury.ID, CreatedBy: p.CreatedBy,
		Anchor: s.cfg.Anchor.Domain(), AnchorTxn: started.ID,
		Status: anchor.StatusIncomplete, Amount: p.Amount,
		Channel: p.From.Channel, SpaceID: p.From.SpaceID, ThreadID: p.From.ThreadID,
		UserID: p.UserID,
	})
	if err != nil {
		return none, "", err
	}
	payout.QuoteID, payout.QuoteExpires, payout.Price = quote.ID, quote.ExpiresAt.UTC(), quote.TotalPrice
	payout.Receives = quote.BuyAmount + " " + assetName(s.cfg.Anchor.Currency())
	payout.Fee = quote.Fee.Total + " " + assetName(quote.Fee.Asset)
	if err := s.store.SavePayout(ctx, payout); err != nil {
		return none, "", err
	}
	return payout, started.URL, nil
}

// refreshPayout asks the anchor how a payout stands and records it. The quote
// is the one taken when it was started; an anchor that names another is
// refused, so a rate is never replaced without anybody being told.
func (s *Service) refreshPayout(
	ctx context.Context, payout store.Payout,
) (store.Payout, anchor.Withdrawal, error) {
	w, err := s.cfg.Anchor.Withdrawal(ctx, payout.AnchorTxn)
	if err != nil {
		return payout, w, err
	}
	payout.Status = w.Status
	if w.QuoteID != "" && w.QuoteID != payout.QuoteID {
		return payout, w, fmt.Errorf("%w: it quoted again", ErrPayoutChanged)
	}
	// Shown beside the quote rather than instead of it: the signers should see
	// both when an anchor's two accounts of one payment differ.
	payout.Stated = ""
	if w.AmountOut != "" && !sameAmount(w.AmountOut+" "+assetName(w.OutAsset), payout.Receives) {
		payout.Stated = w.AmountOut + " " + assetName(w.OutAsset)
		if w.Fee.Total != "" {
			payout.Stated += ", fee " + w.Fee.Total + " " + assetName(w.Fee.Asset)
		}
	}
	return payout, w, s.store.SavePayout(ctx, payout)
}

// sameAmount compares two "12.50 USD" strings by value.
func sameAmount(a, b string) bool {
	x, xa, _ := strings.Cut(a, " ")
	y, ya, _ := strings.Cut(b, " ")
	m, okm := new(big.Rat).SetString(x)
	n, okn := new(big.Rat).SetString(y)
	return xa == ya && okm && okn && m.Cmp(n) == 0
}

// assetName is the short name in a SEP-38 asset string.
func assetName(sep38 string) string {
	parts := strings.Split(sep38, ":")
	if len(parts) > 1 {
		return parts[1]
	}
	return sep38
}

// Payout returns a payout as the anchor has it now.
func (s *Service) Payout(ctx context.Context, scope Scope, id int64) (store.Payout, error) {
	if err := scope.check(); err != nil {
		return store.Payout{}, err
	}
	if s.cfg.Anchor == nil {
		return store.Payout{}, ErrPayoutsOff
	}
	payout, err := s.store.Payout(ctx, scope.Org, id)
	if err != nil {
		return payout, err
	}
	payout, _, err = s.refreshPayout(ctx, payout)
	return payout, err
}

// ProposePayout puts the payment to the anchor to the treasury's signers. It
// is an ordinary payment: the anchor is its payee and signs nothing.
func (s *Service) ProposePayout(
	ctx context.Context, scope Scope, id int64, by store.MemberID,
) (*ProposalView, store.Payout, error) {
	if err := scope.check(); err != nil {
		return nil, store.Payout{}, err
	}
	if s.cfg.Anchor == nil {
		return nil, store.Payout{}, ErrPayoutsOff
	}
	if err := s.writable(); err != nil {
		return nil, store.Payout{}, err
	}
	payout, err := s.store.Payout(ctx, scope.Org, id)
	if err != nil {
		return nil, payout, err
	}
	if payout.Proposal != 0 {
		previous, err := s.store.Proposal(ctx, scope.Org, payout.Proposal)
		if err != nil {
			return nil, payout, err
		}
		if previous.Status == store.ProposalOpen || previous.Status == store.ProposalExecuted {
			return nil, payout, ErrPayoutProposed
		}
	}
	payout, w, err := s.refreshPayout(ctx, payout)
	if err != nil {
		return nil, payout, err
	}
	if w.Status != anchor.StatusAwaitingPayment {
		return nil, payout, fmt.Errorf("%w: it says %s", ErrPayoutNotReady, w.Status)
	}
	// The amount can be typed again on the anchor's own form.
	if amountIn, err := money.Parse(w.AmountIn); err != nil || amountIn != payout.Amount {
		return nil, payout, fmt.Errorf("%w: it expects %s, and %s was asked for",
			ErrPayoutChanged, w.AmountIn, payout.Amount.String())
	}
	if !payout.QuoteExpires.IsZero() && time.Until(payout.QuoteExpires) < quoteMargin {
		return nil, payout, ErrQuoteExpired
	}
	memo, err := anchorMemo(w.MemoType, w.Memo)
	if err != nil {
		return nil, payout, err
	}
	if err := s.preflight(ctx, w.Account, payout.Amount); err != nil {
		return nil, payout, err
	}

	org, err := s.store.Org(ctx, scope.Org)
	if err != nil {
		return nil, payout, err
	}
	// The envelope stops being valid when the quote does, so the network itself
	// refuses a late payment, whoever submits it.
	if left := time.Until(payout.QuoteExpires); !payout.QuoteExpires.IsZero() && left < org.ProposalTTL {
		org.ProposalTTL = left.Truncate(time.Second)
	}
	treasury, err := s.store.Treasury(ctx, scope.Org, payout.Treasury)
	if err != nil {
		return nil, payout, err
	}
	if err := s.checkPayees(ctx, scope, treasury, []string{w.Account}); err != nil {
		return nil, payout, err
	}
	view, err := s.openProposalWithMemo(ctx, scope, org, treasury, "payment",
		[]txnbuild.Operation{&txnbuild.Payment{
			Destination: w.Account, Amount: payout.Amount.String(), Asset: s.cfg.Asset,
		}}, memo, payout.Amount, by)
	if err != nil {
		return nil, payout, err
	}
	payout.Proposal = view.Proposal.ID
	return view, payout, s.store.SavePayout(ctx, payout)
}

// PayoutForProposal returns the payout a proposal pays, or nil.
func (s *Service) PayoutForProposal(
	ctx context.Context, scope Scope, id store.ProposalID,
) (*store.Payout, error) {
	payout, err := s.store.PayoutForProposal(ctx, scope.Org, id)
	if errors.Is(err, store.ErrNoPayout) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &payout, nil
}

// quoteStillHolds refuses a payout's proposal once its quote has expired.
func (s *Service) quoteStillHolds(ctx context.Context, scope Scope, id store.ProposalID) error {
	payout, err := s.PayoutForProposal(ctx, scope, id)
	if err != nil || payout == nil {
		return err
	}
	if !payout.QuoteExpires.IsZero() && !time.Now().Before(payout.QuoteExpires) {
		return ErrQuoteExpired
	}
	return nil
}

// How far back and how much the status poller looks at once.
const (
	payoutWindow = 14 * 24 * time.Hour
	payoutBatch  = 100
)

// PollPayouts asks the anchor about every unfinished payout and returns those
// whose status changed.
func (s *Service) PollPayouts(ctx context.Context) ([]store.Payout, error) {
	if s.cfg.Anchor == nil {
		return nil, nil
	}
	finished := []string{anchor.StatusCompleted, "refunded", "expired", "error", "no_market", "too_small", "too_large"}
	open, err := s.store.UnfinishedPayouts(ctx, finished, time.Now().Add(-payoutWindow), payoutBatch)
	if err != nil {
		return nil, err
	}
	var changed []store.Payout
	var errs []error
	for _, p := range open {
		now, _, err := s.refreshPayout(ctx, p)
		if err != nil {
			errs = append(errs, fmt.Errorf("payout %d: %w", p.ID, err))
			continue
		}
		if now.Status != p.Status {
			changed = append(changed, now)
		}
	}
	return changed, errors.Join(errs...)
}

// anchorMemo is the memo the anchor asked for, which is how it knows whose
// money has arrived.
func anchorMemo(kind, value string) (txnbuild.Memo, error) {
	memo, err := parseAnchorMemo(kind, value)
	if err != nil {
		return nil, fmt.Errorf("%w: its %s memo cannot be used", ErrPayoutChanged, kind)
	}
	return memo, nil
}
