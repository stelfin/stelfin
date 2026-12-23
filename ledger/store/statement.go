package store

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/stelfin/stelfin/internal/money"
	"github.com/stelfin/stelfin/ledger"
)

// A statement is what a finance team reconciles a treasury against: one
// treasury, one period, every movement in it, and the balance it opened and
// closed at in each asset.
//
// It is read from the books, which are an index of what the network did since
// this deployment began following the treasury's address. It is not the
// authority on a balance; the network is. What it adds is the explanation:
// which movement, when, to or from whom, and which proposal carried it.

// ErrNotInBooks reports a treasury whose address these books do not follow as
// a treasury, so a statement of it would be empty or somebody else's.
var ErrNotInBooks = errors.New("store: these books do not follow that treasury")

// ErrStatementTooLong reports a period with more movements than one statement
// holds. Refused rather than cut short: a truncated statement closes at a
// balance its lines do not reach.
var ErrStatementTooLong = errors.New("store: too many movements for one statement")

// maxStatementLines bounds one statement. A variable so a test can lower it.
var maxStatementLines = 20000

// StatementLine is one movement of one asset in or out of the treasury.
type StatementLine struct {
	TxID        ledger.TxID
	Kind        ledger.TxKind
	OccurredAt  time.Time
	ExternalRef string
	// Amount is signed as it moved the treasury: positive in, negative out.
	Amount money.Stroops
	// Balance is what the treasury held in this asset after this line.
	Balance money.Stroops
	// Counterparty says who was on the other side, in words: a member's name,
	// another treasury's, "outside this workspace", "network fee". Never an
	// internal reference.
	Counterparty string
	// CounterpartyAddress is the outside address, and Memo the transaction's
	// memo. Both are empty where neither was recorded.
	CounterpartyAddress string
	Memo                string
	// Proposal is the proposal that carried this movement, or zero.
	Proposal ProposalID
}

// StatementAsset is one asset's part of a statement.
type StatementAsset struct {
	Asset            ledger.AssetID
	Code, Issuer     string
	Opening, Closing money.Stroops
	Lines            []StatementLine
}

// Statement is one treasury's movements over [From, Until).
type Statement struct {
	Treasury Treasury
	From     time.Time
	Until    time.Time
	// WatchedSince is when these books began following the treasury. Nothing
	// before it is in them, and money already held then appears as an opening
	// balance the first time some of it is spent.
	WatchedSince time.Time
	// Assets are ordered by code, then issuer. An asset appears if the
	// treasury held any at the start or moved any during the period.
	Assets []StatementAsset
}

// Statement reads one treasury's statement for [from, until).
//
// Half-open, so consecutive periods neither overlap nor leave a gap: a movement
// at midnight on the first of the month belongs to that month, and one month's
// closing balance is exactly the next one's opening.
func (s *Store) Statement(
	ctx context.Context, org ledger.OrgID, id TreasuryID, from, until time.Time,
) (Statement, error) {
	if !from.Before(until) {
		return Statement{}, fmt.Errorf("store: a statement from %s until %s covers no time", from, until)
	}
	treasury, account, since, err := s.treasuryAccount(ctx, org, id)
	if err != nil {
		return Statement{}, err
	}

	opening, err := s.openingBalances(ctx, org, account, from)
	if err != nil {
		return Statement{}, err
	}
	lines, err := s.statementLines(ctx, org, account, from, until)
	if err != nil {
		return Statement{}, err
	}

	byAsset := map[ledger.AssetID]*StatementAsset{}
	get := func(asset ledger.AssetID) *StatementAsset {
		a, ok := byAsset[asset]
		if !ok {
			a = &StatementAsset{Asset: asset, Opening: opening[asset]}
			a.Closing = a.Opening
			byAsset[asset] = a
		}
		return a
	}
	for asset, held := range opening {
		if held != 0 {
			get(asset)
		}
	}
	for _, l := range lines {
		a := get(l.asset)
		balance, err := a.Closing.Add(l.Amount)
		if err != nil {
			return Statement{}, fmt.Errorf("store: statement balance: %w", err)
		}
		l.Balance = balance
		a.Closing = balance
		a.Lines = append(a.Lines, l.StatementLine)
	}

	st := Statement{Treasury: treasury, From: from, Until: until, WatchedSince: since}
	for _, a := range byAsset {
		if err := s.pool.QueryRow(ctx,
			`SELECT code, COALESCE(issuer, '') FROM assets WHERE id = $1`, int16(a.Asset),
		).Scan(&a.Code, &a.Issuer); err != nil {
			return Statement{}, fmt.Errorf("store: statement asset %d: %w", a.Asset, err)
		}
		st.Assets = append(st.Assets, *a)
	}
	sort.Slice(st.Assets, func(i, j int) bool {
		if st.Assets[i].Code != st.Assets[j].Code {
			return st.Assets[i].Code < st.Assets[j].Code
		}
		return st.Assets[i].Issuer < st.Assets[j].Issuer
	})
	return st, nil
}

// openingBalances sums every movement on account before from, per asset.
func (s *Store) openingBalances(
	ctx context.Context, org ledger.OrgID, account ledger.AccountID, from time.Time,
) (map[ledger.AssetID]money.Stroops, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT e.asset_id, SUM(e.amount)::bigint
		  FROM ledger_entries e
		  JOIN ledger_transactions t ON t.id = e.transaction_id
		 WHERE e.account_id = $1 AND t.org_id = $2 AND t.occurred_at < $3
		 GROUP BY e.asset_id`,
		int64(account), int64(org), from)
	if err != nil {
		return nil, fmt.Errorf("store: opening balances: %w", err)
	}
	defer rows.Close()

	out := map[ledger.AssetID]money.Stroops{}
	for rows.Next() {
		var asset ledger.AssetID
		var sum int64
		if err := rows.Scan(&asset, &sum); err != nil {
			return nil, fmt.Errorf("store: scan opening balance: %w", err)
		}
		out[asset] = money.Stroops(sum)
	}
	return out, rows.Err()
}

type statementRow struct {
	StatementLine
	asset ledger.AssetID
}

// TreasuryAccount returns the ledger account the books keep a treasury's
// movements on. ErrNotInBooks if these books do not follow it.
func (s *Store) TreasuryAccount(ctx context.Context, org ledger.OrgID, id TreasuryID) (ledger.AccountID, error) {
	_, account, _, err := s.treasuryAccount(ctx, org, id)
	return account, err
}

func (s *Store) treasuryAccount(
	ctx context.Context, org ledger.OrgID, id TreasuryID,
) (Treasury, ledger.AccountID, time.Time, error) {
	treasury, err := s.Treasury(ctx, org, id)
	if err != nil {
		return Treasury{}, 0, time.Time{}, err
	}

	// Through the watch, and only a treasury's: an address the books follow as
	// somebody's wallet is that person's history, not this treasury's.
	var account ledger.AccountID
	var since time.Time
	err = s.pool.QueryRow(ctx, `
		SELECT ledger_account_id, created_at
		  FROM tracked_addresses
		 WHERE address = $1 AND org_id = $2 AND role = $3`,
		treasury.Address, int64(org), RoleTreasury,
	).Scan(&account, &since)
	if errors.Is(err, pgx.ErrNoRows) {
		return Treasury{}, 0, time.Time{}, fmt.Errorf("%w: %s", ErrNotInBooks, treasury.Address)
	}
	if err != nil {
		return Treasury{}, 0, time.Time{}, fmt.Errorf("store: statement account for %s: %w", treasury.Address, err)
	}
	return treasury, account, since, nil
}

// counterpartySQL names who was on the other side of ledger entry e in
// transaction t, in words: a member by their name here, a treasury by its own,
// and the accounts the books keep for the outside world, fees, trades and
// reserves by what they stand for. Never an internal reference. Empty for a
// movement with no other side in the same asset.
//
// One expression, so /statement and /history name a counterparty the same way.
const counterpartySQL = `COALESCE((
		           SELECT string_agg(DISTINCT CASE a.kind
		                      WHEN 'treasury' THEN a.name
		                      WHEN 'member' THEN COALESCE((
		                          SELECT m.display_name
		                            FROM user_identities i
		                            JOIN members m ON m.id = i.member_id AND m.org_id = i.org_id
		                           WHERE i.org_id = a.org_id
		                             AND i.channel || ':' || i.channel_user_id = a.owner_ref
		                           LIMIT 1), 'a member')
		                      WHEN 'external' THEN 'outside this workspace'
		                      WHEN 'fee_expense' THEN 'network fee'
		                      WHEN 'trading' THEN 'exchange'
		                      WHEN 'sponsored_reserve' THEN 'sponsored reserve'
		                  END, ', ')
		             FROM ledger_entries o
		             JOIN ledger_accounts a ON a.id = o.account_id
		            WHERE o.transaction_id = t.id
		              AND o.asset_id = e.asset_id
		              AND o.account_id <> e.account_id), '')`

// statementLines reads every movement on account in [from, until), oldest
// first, with who was on the other side and which proposal carried it.
func (s *Store) statementLines(
	ctx context.Context, org ledger.OrgID, account ledger.AccountID, from, until time.Time,
) ([]statementRow, error) {
	// The counterparty is named by counterpartySQL, as /history names it.
	//
	// A proposal is matched on either hash it carries: the envelope its
	// approvers signed, and what was submitted, which differs when the
	// operator wrapped it to pay the fee.
	rows, err := s.pool.Query(ctx, `
		SELECT t.id, t.kind, t.occurred_at, COALESCE(t.external_ref, ''),
		       e.asset_id, e.amount, COALESCE(c.address, ''), COALESCE(c.memo, ''),
		       `+counterpartySQL+`,
		       COALESCE((
		           SELECT p.id FROM proposals p
		            WHERE p.org_id = t.org_id
		              AND t.external_ref IS NOT NULL
		              AND (p.submitted_hash = t.external_ref OR p.tx_hash = t.external_ref)
		            ORDER BY p.id
		            LIMIT 1), 0)
		  FROM ledger_entries e
		  JOIN ledger_transactions t ON t.id = e.transaction_id
		  LEFT JOIN ledger_counterparties c ON c.transaction_id = t.id
		 WHERE e.account_id = $1 AND t.org_id = $2
		   AND t.occurred_at >= $3 AND t.occurred_at < $4
		 ORDER BY t.occurred_at, t.id, e.id
		 LIMIT $5`,
		int64(account), int64(org), from, until, maxStatementLines+1)
	if err != nil {
		return nil, fmt.Errorf("store: statement lines: %w", err)
	}
	defer rows.Close()

	var out []statementRow
	for rows.Next() {
		var r statementRow
		var proposal int64
		if err := rows.Scan(&r.TxID, &r.Kind, &r.OccurredAt, &r.ExternalRef,
			&r.asset, &r.Amount, &r.CounterpartyAddress, &r.Memo,
			&r.Counterparty, &proposal); err != nil {
			return nil, fmt.Errorf("store: scan statement line: %w", err)
		}
		r.OccurredAt = r.OccurredAt.UTC()
		r.Proposal = ProposalID(proposal)
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: statement lines: %w", err)
	}
	if len(out) > maxStatementLines {
		return nil, fmt.Errorf("%w: more than %d in this period", ErrStatementTooLong, maxStatementLines)
	}
	return out, nil
}
