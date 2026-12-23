package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/stelfin/stelfin/chat"
	"github.com/stelfin/stelfin/internal/money"
	"github.com/stelfin/stelfin/ledger"
)

// PurposeSetPolicy proves a treasury's signers agreed to an approval policy.
const PurposeSetPolicy = "set_policy"

var (
	// ErrNoPolicy reports a treasury with no approval policy in force.
	ErrNoPolicy = errors.New("store: that treasury has no approval policy in force")
	// ErrPolicyChanged reports a request made against a version that is no
	// longer the one in force.
	ErrPolicyChanged = errors.New("store: another version of the policy was put in force first")
)

// What a payment to somebody not on the payee list gets.
const (
	// OutsideAllow lets it through as any other payment.
	OutsideAllow = "allow"
	// OutsideExtra lets it through with one more signer than it would need.
	OutsideExtra = "extra"
	// OutsideRefuse refuses it.
	OutsideRefuse = "refuse"
)

// PolicyTier is what a payment over an amount needs before it is submitted.
type PolicyTier struct {
	// Above is the amount a payment must exceed for the tier to apply.
	Above money.Stroops
	// Signers is how many different signers it needs. Zero for none beyond
	// what the network asks.
	Signers int
	// Role is a role one of those signers must hold. RoleNone for none.
	Role chat.Role
}

// PolicyPayee is somebody the treasury pays, by name.
type PolicyPayee struct {
	Name    string
	Address string
}

// ApprovalRules is the whole of a treasury's approval policy. The zero value
// is no policy: every payment is decided by the network's thresholds alone.
type ApprovalRules struct {
	// Tiers, in order of Above.
	Tiers []PolicyTier
	// Payees, in order of Name.
	Payees []PolicyPayee
	// Outside is what a payment to an address not in Payees gets: one of
	// OutsideAllow, OutsideExtra or OutsideRefuse. Empty is OutsideAllow.
	Outside string
	// Hold is how long a payee added to the list waits before they can be paid.
	Hold time.Duration
}

// Listed returns the payee with this address, if there is one. Payees are G…
// accounts, so a muxed address has to be resolved to its account first.
func (r ApprovalRules) Listed(address string) (PolicyPayee, bool) {
	for _, p := range r.Payees {
		if p.Address == address {
			return p, true
		}
	}
	return PolicyPayee{}, false
}

// rulesJSON is how rules are kept. Field names are spelled out so that a Go
// rename cannot change what an old row means.
type rulesJSON struct {
	Tiers []struct {
		Above   int64  `json:"above"`
		Signers int    `json:"signers"`
		Role    string `json:"role,omitempty"`
	} `json:"tiers"`
	Payees []struct {
		Name    string `json:"name"`
		Address string `json:"address"`
	} `json:"payees"`
	Outside     string `json:"outside"`
	HoldSeconds int64  `json:"hold_seconds"`
}

func encodeRules(r ApprovalRules) ([]byte, error) {
	var j rulesJSON
	for _, t := range r.Tiers {
		role := ""
		if t.Role != chat.RoleNone {
			role = t.Role.String()
		}
		j.Tiers = append(j.Tiers, struct {
			Above   int64  `json:"above"`
			Signers int    `json:"signers"`
			Role    string `json:"role,omitempty"`
		}{int64(t.Above), t.Signers, role})
	}
	for _, p := range r.Payees {
		j.Payees = append(j.Payees, struct {
			Name    string `json:"name"`
			Address string `json:"address"`
		}{p.Name, p.Address})
	}
	j.Outside = r.Outside
	if j.Outside == "" {
		j.Outside = OutsideAllow
	}
	j.HoldSeconds = int64(r.Hold / time.Second)
	return json.Marshal(j)
}

func decodeRules(raw []byte) (ApprovalRules, error) {
	var j rulesJSON
	if err := json.Unmarshal(raw, &j); err != nil {
		return ApprovalRules{}, fmt.Errorf("store: read policy rules: %w", err)
	}
	r := ApprovalRules{Outside: j.Outside, Hold: time.Duration(j.HoldSeconds) * time.Second}
	for _, t := range j.Tiers {
		r.Tiers = append(r.Tiers, PolicyTier{Above: money.Stroops(t.Above), Signers: t.Signers, Role: parseRole(t.Role)})
	}
	for _, p := range j.Payees {
		r.Payees = append(r.Payees, PolicyPayee{Name: p.Name, Address: p.Address})
	}
	return r, nil
}

// ApprovalPolicy is one version of a treasury's policy, asked for or in force.
type ApprovalPolicy struct {
	ID              int64
	Org             ledger.OrgID
	Treasury        TreasuryID
	Version         int
	Rules           ApprovalRules
	Statement       string
	StatementDigest string
	ChallengeHash   string
	SignedXDR       string
	SignedBy        []string
	RequestedBy     MemberID
	CreatedAt       time.Time
	// InForceAt is when its signers put it in force. Zero while it is asked for.
	InForceAt time.Time
}

const policyColumns = `id, org_id, treasury_id, version, rules, statement, statement_digest,
	challenge_hash, signed_xdr, signed_by, requested_by, created_at, in_force_at`

func scanPolicy(row pgx.Row) (ApprovalPolicy, error) {
	var p ApprovalPolicy
	var raw []byte
	var inForce *time.Time
	if err := row.Scan(&p.ID, &p.Org, &p.Treasury, &p.Version, &raw, &p.Statement, &p.StatementDigest,
		&p.ChallengeHash, &p.SignedXDR, &p.SignedBy, &p.RequestedBy, &p.CreatedAt, &inForce); err != nil {
		return ApprovalPolicy{}, err
	}
	rules, err := decodeRules(raw)
	if err != nil {
		return ApprovalPolicy{}, err
	}
	p.Rules = rules
	if inForce != nil {
		p.InForceAt = inForce.UTC()
	}
	return p, nil
}

// RequestPolicyParams is a version of a policy put to a treasury's signers.
type RequestPolicyParams struct {
	Org             ledger.OrgID
	Treasury        TreasuryID
	Version         int
	Rules           ApprovalRules
	Statement       string
	StatementDigest string
	ChallengeHash   string
	RequestedBy     MemberID
}

// RequestPolicy records a version of a policy waiting on its signers.
func (s *Store) RequestPolicy(ctx context.Context, p RequestPolicyParams) error {
	raw, err := encodeRules(p.Rules)
	if err != nil {
		return err
	}
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO approval_policies
		    (org_id, treasury_id, version, rules, statement, statement_digest, challenge_hash, requested_by)
		SELECT $1, t.id, $3, $4, $5, $6, $7, $8
		  FROM org_treasuries t WHERE t.id = $2 AND t.org_id = $1`,
		int64(p.Org), int64(p.Treasury), p.Version, raw, p.Statement, p.StatementDigest,
		p.ChallengeHash, int64(p.RequestedBy)); err != nil {
		return fmt.Errorf("store: request policy: %w", err)
	}
	return nil
}

// PolicyRequest returns the version of a policy a challenge is waiting on.
func (s *Store) PolicyRequest(ctx context.Context, org ledger.OrgID, challengeHash string) (ApprovalPolicy, error) {
	p, err := scanPolicy(s.pool.QueryRow(ctx, `
		SELECT `+policyColumns+` FROM approval_policies
		 WHERE org_id = $1 AND challenge_hash = $2 AND in_force_at IS NULL`,
		int64(org), challengeHash))
	if errors.Is(err, pgx.ErrNoRows) {
		return ApprovalPolicy{}, fmt.Errorf("%w: %s", ErrNoChallenge, challengeHash)
	}
	if err != nil {
		return ApprovalPolicy{}, fmt.Errorf("store: read policy request: %w", err)
	}
	return p, nil
}

// PolicyInForce returns a treasury's policy as it stands, or ErrNoPolicy.
func (s *Store) PolicyInForce(ctx context.Context, org ledger.OrgID, treasury TreasuryID) (ApprovalPolicy, error) {
	return policyInForceTx(ctx, s.pool, org, treasury)
}

func policyInForceTx(ctx context.Context, q querier, org ledger.OrgID, treasury TreasuryID) (ApprovalPolicy, error) {
	p, err := scanPolicy(q.QueryRow(ctx, `
		SELECT `+policyColumns+` FROM approval_policies
		 WHERE org_id = $1 AND treasury_id = $2 AND in_force_at IS NOT NULL
		 ORDER BY version DESC LIMIT 1`, int64(org), int64(treasury)))
	if errors.Is(err, pgx.ErrNoRows) {
		return ApprovalPolicy{}, ErrNoPolicy
	}
	if err != nil {
		return ApprovalPolicy{}, fmt.Errorf("store: read policy: %w", err)
	}
	return p, nil
}

// ConsumePolicyChallenge puts a version of a policy in force, once its
// signatures have been checked.
//
// Refused with ErrPolicyChanged if another version was put in force since this
// one was asked for. The treasury's row is locked first, so two versions
// signed at once are put in force one after the other and the second is
// measured against the first.
func (s *Store) ConsumePolicyChallenge(
	ctx context.Context, org ledger.OrgID, challengeHash, address, signedXDR string, signedBy []string,
) (ApprovalPolicy, error) {
	if signedXDR == "" || len(signedBy) == 0 {
		return ApprovalPolicy{}, errors.New("store: a policy is put in force by signatures")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return ApprovalPolicy{}, fmt.Errorf("store: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	tag, err := tx.Exec(ctx, `
		UPDATE auth_challenges
		   SET consumed_at = now()
		 WHERE hash = $1 AND org_id = $2 AND address = $3 AND purpose = $4
		   AND consumed_at IS NULL AND expires_at > now()`,
		challengeHash, int64(org), address, PurposeSetPolicy)
	if err != nil {
		return ApprovalPolicy{}, fmt.Errorf("store: consume policy challenge: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ApprovalPolicy{}, fmt.Errorf("%w: %s", ErrNoChallenge, challengeHash)
	}

	request, err := scanPolicy(tx.QueryRow(ctx, `
		SELECT `+policyColumns+` FROM approval_policies
		 WHERE org_id = $1 AND challenge_hash = $2 AND in_force_at IS NULL`,
		int64(org), challengeHash))
	if errors.Is(err, pgx.ErrNoRows) {
		return ApprovalPolicy{}, fmt.Errorf("%w: %s", ErrNoChallenge, challengeHash)
	}
	if err != nil {
		return ApprovalPolicy{}, fmt.Errorf("store: find policy request: %w", err)
	}

	if _, err := tx.Exec(ctx, `SELECT 1 FROM org_treasuries WHERE id = $1 FOR UPDATE`,
		int64(request.Treasury)); err != nil {
		return ApprovalPolicy{}, fmt.Errorf("store: lock treasury: %w", err)
	}
	current := 0
	switch p, err := policyInForceTx(ctx, tx, org, request.Treasury); {
	case errors.Is(err, ErrNoPolicy):
	case err != nil:
		return ApprovalPolicy{}, err
	default:
		current = p.Version
	}
	if request.Version != current+1 {
		return ApprovalPolicy{}, fmt.Errorf("%w: asked for as version %d, and version %d is in force",
			ErrPolicyChanged, request.Version, current)
	}

	p, err := scanPolicy(tx.QueryRow(ctx, `
		UPDATE approval_policies
		   SET in_force_at = now(), signed_xdr = $3, signed_by = $4
		 WHERE org_id = $1 AND challenge_hash = $2
		RETURNING `+policyColumns, int64(org), challengeHash, signedXDR, signedBy))
	if err != nil {
		return ApprovalPolicy{}, fmt.Errorf("store: put policy in force: %w", err)
	}

	// Payees no longer listed lose their place; new ones start their wait now.
	listed := make([]string, 0, len(p.Rules.Payees))
	for _, payee := range p.Rules.Payees {
		listed = append(listed, payee.Address)
	}
	if _, err := tx.Exec(ctx, `
		DELETE FROM policy_payees WHERE treasury_id = $1 AND NOT (address = ANY($2))`,
		int64(p.Treasury), listed); err != nil {
		return ApprovalPolicy{}, fmt.Errorf("store: drop payees: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO policy_payees (treasury_id, address, payable_from)
		SELECT $1, a, $3::timestamptz + make_interval(secs => $4) FROM unnest($2::text[]) AS a
		ON CONFLICT (treasury_id, address) DO NOTHING`,
		int64(p.Treasury), listed, p.InForceAt, p.Rules.Hold.Seconds()); err != nil {
		return ApprovalPolicy{}, fmt.Errorf("store: add payees: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return ApprovalPolicy{}, fmt.Errorf("store: commit policy: %w", err)
	}
	return p, nil
}

// PayableFrom returns when each listed payee of a treasury can first be paid.
func (s *Store) PayableFrom(ctx context.Context, treasury TreasuryID) (map[string]time.Time, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT address, payable_from FROM policy_payees WHERE treasury_id = $1`, int64(treasury))
	if err != nil {
		return nil, fmt.Errorf("store: read payees: %w", err)
	}
	defer rows.Close()
	out := make(map[string]time.Time)
	for rows.Next() {
		var address string
		var from time.Time
		if err := rows.Scan(&address, &from); err != nil {
			return nil, fmt.Errorf("store: scan payee: %w", err)
		}
		out[address] = from.UTC()
	}
	return out, rows.Err()
}

// RolesOfAddresses returns the role granted in this workspace to the member
// who proved each address. An address no member proved is not in the map.
//
// Only roles granted here are read, not those a platform role binds: whose
// signature an envelope carries says nothing about which chat they last
// spoke in.
func (s *Store) RolesOfAddresses(
	ctx context.Context, org ledger.OrgID, addresses []string,
) (map[string]chat.Role, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT m.address, r.role
		  FROM members m
		  JOIN member_roles r ON r.org_id = m.org_id AND r.member_id = m.id
		 WHERE m.org_id = $1 AND m.address = ANY($2)`, int64(org), addresses)
	if err != nil {
		return nil, fmt.Errorf("store: read signer roles: %w", err)
	}
	defer rows.Close()
	out := make(map[string]chat.Role)
	for rows.Next() {
		var address, name string
		if err := rows.Scan(&address, &name); err != nil {
			return nil, fmt.Errorf("store: scan signer role: %w", err)
		}
		if r := parseRole(name); r > out[address] {
			out[address] = r
		}
	}
	return out, rows.Err()
}
