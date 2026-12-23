package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/stelfin/stelfin/chat"
	"github.com/stelfin/stelfin/internal/money"
	"github.com/stelfin/stelfin/ledger"
)

// ErrNoPayout reports a payout this workspace does not have.
var ErrNoPayout = errors.New("store: no such payout")

// Payout is a payment to a bank account through an anchor.
type Payout struct {
	ID        int64
	Org       ledger.OrgID
	Treasury  TreasuryID
	CreatedBy MemberID
	Anchor    string
	AnchorTxn string
	Status    string
	Amount    money.Stroops
	// Fee, Receives and Price are the anchor's words for what it charges and
	// pays out, shown as said.
	Fee, Receives, Price string
	QuoteID              string
	// QuoteExpires is zero for a payout the anchor priced without a quote.
	QuoteExpires time.Time
	// Stated is set when the anchor's transaction record disagrees with its
	// quote.
	Stated string
	// Proposal is zero until the payment has been put to the signers.
	Proposal ProposalID

	Channel           chat.Channel
	SpaceID, ThreadID string
	// UserID is the platform id of whoever asked.
	UserID string
}

const payoutColumns = `id, org_id, treasury_id, created_by, anchor, anchor_txn_id, status, amount,
	fee, receives, price, quote_id, quote_expires, COALESCE(proposal_id, 0), channel, space_id, thread_id, user_id, stated`

func scanPayout(row pgx.Row) (Payout, error) {
	var p Payout
	var expires *time.Time
	err := row.Scan(&p.ID, &p.Org, &p.Treasury, &p.CreatedBy, &p.Anchor, &p.AnchorTxn, &p.Status,
		&p.Amount, &p.Fee, &p.Receives, &p.Price, &p.QuoteID, &expires, &p.Proposal,
		&p.Channel, &p.SpaceID, &p.ThreadID, &p.UserID, &p.Stated)
	if expires != nil {
		p.QuoteExpires = expires.UTC()
	}
	return p, err
}

// CreatePayout records a payout the anchor has opened.
func (s *Store) CreatePayout(ctx context.Context, p Payout) (Payout, error) {
	out, err := scanPayout(s.pool.QueryRow(ctx, `
		INSERT INTO anchor_payouts (org_id, treasury_id, created_by, anchor, anchor_txn_id,
			status, amount, channel, space_id, thread_id, user_id)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
		RETURNING `+payoutColumns,
		p.Org, p.Treasury, p.CreatedBy, p.Anchor, p.AnchorTxn, p.Status, p.Amount,
		p.Channel, p.SpaceID, p.ThreadID, p.UserID))
	if err != nil {
		return Payout{}, fmt.Errorf("store: create payout: %w", err)
	}
	return out, nil
}

// Payout returns one of a workspace's payouts.
func (s *Store) Payout(ctx context.Context, org ledger.OrgID, id int64) (Payout, error) {
	return s.onePayout(ctx, `org_id = $1 AND id = $2`, org, id)
}

// PayoutForProposal returns the payout a proposal pays, if it pays one.
func (s *Store) PayoutForProposal(
	ctx context.Context, org ledger.OrgID, proposal ProposalID,
) (Payout, error) {
	return s.onePayout(ctx, `org_id = $1 AND proposal_id = $2`, org, proposal)
}

func (s *Store) onePayout(ctx context.Context, where string, args ...any) (Payout, error) {
	p, err := scanPayout(s.pool.QueryRow(ctx,
		`SELECT `+payoutColumns+` FROM anchor_payouts WHERE `+where, args...))
	if errors.Is(err, pgx.ErrNoRows) {
		return Payout{}, ErrNoPayout
	}
	if err != nil {
		return Payout{}, fmt.Errorf("store: payout: %w", err)
	}
	return p, nil
}

// SavePayout records what has changed about a payout.
func (s *Store) SavePayout(ctx context.Context, p Payout) error {
	var expires *time.Time
	if !p.QuoteExpires.IsZero() {
		expires = &p.QuoteExpires
	}
	_, err := s.pool.Exec(ctx, `
		UPDATE anchor_payouts
		   SET status = $3, fee = $4, receives = $5, price = $6, quote_id = $7,
		       quote_expires = $8, proposal_id = NULLIF($9, 0), stated = $10
		 WHERE id = $1 AND org_id = $2`,
		p.ID, p.Org, p.Status, p.Fee, p.Receives, p.Price, p.QuoteID, expires, p.Proposal, p.Stated)
	if err != nil {
		return fmt.Errorf("store: save payout: %w", err)
	}
	return nil
}

// UnfinishedPayouts returns the payouts whose status may still change, oldest
// first, skipping any older than since.
func (s *Store) UnfinishedPayouts(
	ctx context.Context, finished []string, since time.Time, limit int,
) ([]Payout, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT `+payoutColumns+` FROM anchor_payouts
		  WHERE NOT (status = ANY($1)) AND created_at > $2 ORDER BY id LIMIT $3`,
		finished, since, limit)
	if err != nil {
		return nil, fmt.Errorf("store: unfinished payouts: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Payout, error) { return scanPayout(row) })
}
