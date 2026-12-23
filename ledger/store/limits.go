package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/stelfin/stelfin/internal/money"
	"github.com/stelfin/stelfin/ledger"
)

// ErrLimitsChanged reports a change built on a version of the ceilings that is
// no longer the latest.
var ErrLimitsChanged = errors.New("store: the limits were changed by someone else first")

// Loosens reports whether moving from p to next raises or removes a ceiling. A
// change that tightens one and loosens the other loosens.
func (p SpendPolicy) Loosens(next SpendPolicy) bool {
	loosens := func(from, to money.Stroops) bool {
		return from != 0 && (to == 0 || to > from)
	}
	return loosens(p.PerPayment, next.PerPayment) || loosens(p.Daily, next.Daily)
}

// SpendLimitVersion is the number of the latest change to an org's ceilings,
// zero if none has been recorded. Read it before reading the ceilings.
func (s *Store) SpendLimitVersion(ctx context.Context, org ledger.OrgID) (int, error) {
	var version int
	if err := s.pool.QueryRow(ctx, `
		SELECT COALESCE(max(version), 0) FROM spend_limit_versions WHERE org_id = $1`,
		int64(org)).Scan(&version); err != nil {
		return 0, fmt.Errorf("store: read limit version: %w", err)
	}
	return version, nil
}

// ChangeSpendPolicy replaces an org's ceilings and records who did, if version
// is still the latest. Otherwise it returns ErrLimitsChanged.
func (s *Store) ChangeSpendPolicy(
	ctx context.Context, org ledger.OrgID, version int, p SpendPolicy, by MemberID,
) error {
	if p.PerPayment < 0 || p.Daily < 0 {
		return errors.New("store: a ceiling cannot be negative")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("store: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// The org's row is locked first, so changes are applied one at a time.
	tag, err := tx.Exec(ctx, `
		UPDATE orgs SET payment_ceiling_stroops = $2, daily_ceiling_stroops = $3 WHERE id = $1`,
		int64(org), int64(p.PerPayment), int64(p.Daily))
	if err != nil {
		return fmt.Errorf("store: set spend policy: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%w: %d", ErrOrgNotFound, org)
	}
	var latest int
	if err := tx.QueryRow(ctx, `
		SELECT COALESCE(max(version), 0) FROM spend_limit_versions WHERE org_id = $1`,
		int64(org)).Scan(&latest); err != nil {
		return fmt.Errorf("store: read limit version: %w", err)
	}
	if latest != version {
		return ErrLimitsChanged
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO spend_limit_versions
		    (org_id, version, payment_ceiling_stroops, daily_ceiling_stroops, changed_by)
		VALUES ($1, $2, $3, $4, $5)`,
		int64(org), version+1, int64(p.PerPayment), int64(p.Daily), int64(by)); err != nil {
		return fmt.Errorf("store: record limits: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("store: commit limits: %w", err)
	}
	return nil
}
