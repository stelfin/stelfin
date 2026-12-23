package api

// Approval policy: the rules a treasury holds its own payments to, beyond the
// signing weight the network asks for.
//
// On a classic multisig account these are stelfin's rules and not the
// network's. They are checked when a payment is proposed and again before it
// is submitted, so nothing that breaks them is sent from here, but a signer
// using another tool can still sign and submit anything the account's
// thresholds allow. That is said wherever the rules are shown.
//
// The rules themselves are agreed the way a connector's grant is: the
// treasury's signers sign a statement of the whole policy at the weight a
// payment takes. A chat role cannot loosen them alone, which is the point of
// having them.

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/stellar/go-stellar-sdk/strkey"
	"github.com/stellar/go-stellar-sdk/txnbuild"

	"github.com/stelfin/stelfin/chat"
	"github.com/stelfin/stelfin/internal/money"
	"github.com/stelfin/stelfin/ledger/store"
	"github.com/stelfin/stelfin/settlement"
)

var (
	// ErrBadPolicy reports rules that cannot be put to a treasury's signers.
	ErrBadPolicy = errors.New("api: that is not a policy that can be put in force")
	// ErrPayeeNotListed reports a payment to an address the payee list does
	// not have, under a policy that refuses those.
	ErrPayeeNotListed = errors.New("api: that address is not on this treasury's payee list")
	// ErrPolicyNotMet reports a proposal with the signing weight the network
	// asks for, short of what the treasury's own policy asks for.
	ErrPolicyNotMet = errors.New("api: this proposal does not meet the treasury's approval policy yet")
)

// Limits on a policy, so a statement stays something a person can read.
const (
	maxPolicyTiers   = 10
	maxPolicyPayees  = 200
	maxPolicySigners = 20
	// MaxPayeeHold is the longest a new payee can be made to wait.
	MaxPayeeHold = 90 * 24 * time.Hour
)

var payeeName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)

// PayeeOnHoldError reports a payment to a payee still waiting out the hold.
type PayeeOnHoldError struct {
	Payee store.PolicyPayee
	Until time.Time
}

// PayeeNotListedError is a payment to an address off the payee list, when the
// policy refuses those. It is ErrPayeeNotListed under errors.Is.
type PayeeNotListedError struct{ Address string }

func (e *PayeeNotListedError) Error() string {
	return fmt.Sprintf("%s: %s", ErrPayeeNotListed, e.Address)
}

// Is makes a PayeeNotListedError match ErrPayeeNotListed.
func (e *PayeeNotListedError) Is(target error) bool { return target == ErrPayeeNotListed }

func (e *PayeeOnHoldError) Error() string {
	return fmt.Sprintf("api: %s (%s) can be paid from %s", e.Payee.Name, e.Payee.Address,
		e.Until.UTC().Format(time.RFC3339))
}

// PolicyCheck is what a treasury's policy asks of one proposal, and how much
// of it the proposal has.
type PolicyCheck struct {
	Version int

	// Signers is how many different signers it needs, and Role a role one of
	// them must hold. Zero and RoleNone for none.
	Signers int
	Role    chat.Role
	// Unlisted names the addresses it pays that are not on the payee list,
	// when the policy asks one more signer for those.
	Unlisted []string

	HaveSigners int
	HaveRole    bool

	// Blocked is why the policy refuses it outright: a payee off the list,
	// or one still on hold. No number of signatures changes that.
	Blocked error
}

// Met reports whether the proposal meets the policy.
func (c *PolicyCheck) Met() bool {
	return c.Blocked == nil && c.HaveSigners >= c.Signers && (c.Role == chat.RoleNone || c.HaveRole)
}

// PolicyError reports a proposal short of its policy, and by how much.
type PolicyError struct{ Check *PolicyCheck }

func (e *PolicyError) Error() string {
	var short []string
	if e.Check.HaveSigners < e.Check.Signers {
		short = append(short, fmt.Sprintf("%d different signers, and has %d", e.Check.Signers, e.Check.HaveSigners))
	}
	if e.Check.Role != chat.RoleNone && !e.Check.HaveRole {
		short = append(short, "a signer with the "+e.Check.Role.String()+" role")
	}
	return fmt.Sprintf("%s: it needs %s", ErrPolicyNotMet, strings.Join(short, ", and "))
}

func (e *PolicyError) Unwrap() error { return ErrPolicyNotMet }

// NormaliseRules checks rules and puts them in the one order a statement of
// them is written in, so the same policy always reads, and hashes, the same.
func NormaliseRules(r store.ApprovalRules) (store.ApprovalRules, error) {
	bad := func(format string, args ...any) (store.ApprovalRules, error) {
		return store.ApprovalRules{}, fmt.Errorf("%w: "+format, append([]any{ErrBadPolicy}, args...)...)
	}
	out := store.ApprovalRules{Outside: r.Outside, Hold: r.Hold}
	switch out.Outside {
	case "":
		out.Outside = store.OutsideAllow
	case store.OutsideAllow, store.OutsideExtra, store.OutsideRefuse:
	default:
		return bad("payments off the list are allowed, need an extra signer, or are refused")
	}
	if out.Hold < 0 || out.Hold > MaxPayeeHold {
		return bad("a new payee's hold is between none and %d days", int(MaxPayeeHold.Hours()/24))
	}
	out.Hold = out.Hold.Truncate(time.Minute)

	if len(r.Tiers) > maxPolicyTiers {
		return bad("at most %d tiers", maxPolicyTiers)
	}
	seen := map[money.Stroops]bool{}
	for _, t := range r.Tiers {
		switch {
		case t.Above < 0:
			return bad("a tier starts at an amount of at least zero")
		case seen[t.Above]:
			return bad("two tiers start at %s", t.Above.Display())
		case t.Signers < 0 || t.Signers > maxPolicySigners:
			return bad("a tier asks for between 1 and %d signers", maxPolicySigners)
		case t.Role != chat.RoleNone && t.Role != chat.RoleApprover && t.Role != chat.RoleAdmin:
			return bad("a tier can ask for an approver or an admin")
		case t.Signers == 0 && t.Role == chat.RoleNone:
			return bad("a tier asks for signers, a role, or both")
		}
		seen[t.Above] = true
		out.Tiers = append(out.Tiers, t)
	}
	sort.Slice(out.Tiers, func(i, j int) bool { return out.Tiers[i].Above < out.Tiers[j].Above })

	if len(r.Payees) > maxPolicyPayees {
		return bad("at most %d payees", maxPolicyPayees)
	}
	names, addresses := map[string]bool{}, map[string]bool{}
	for _, p := range r.Payees {
		p.Name = strings.ToLower(strings.TrimSpace(p.Name))
		switch {
		case !payeeName.MatchString(p.Name):
			return bad("a payee's name is one word of letters, digits, - or _, up to 32 long")
		// A G… account and never a muxed address: listing the account covers
		// every muxed address under it.
		case !strkey.IsValidEd25519PublicKey(p.Address):
			return bad("%s is not a Stellar account address", p.Address)
		case names[p.Name]:
			return bad("two payees are called %s", p.Name)
		case addresses[p.Address]:
			return bad("%s is listed twice", p.Address)
		}
		names[p.Name], addresses[p.Address] = true, true
		out.Payees = append(out.Payees, p)
	}
	sort.Slice(out.Payees, func(i, j int) bool { return out.Payees[i].Name < out.Payees[j].Name })
	return out, nil
}

// assetCode names the deployment's asset in a statement.
func (s *Service) assetCode() string {
	if s.cfg.AssetCode != "" {
		return s.cfg.AssetCode
	}
	if s.cfg.Asset == nil || s.cfg.Asset.IsNative() {
		return "XLM"
	}
	return s.cfg.Asset.GetCode()
}

// policyStatement is the text a treasury's signers agree to: the whole of the
// policy, line by line, in the format a connector's grant uses.
func policyStatement(org store.Org, treasury store.Treasury, version int, r store.ApprovalRules, asset string) string {
	var b strings.Builder
	line := func(key, value string) { fmt.Fprintf(&b, "%s\t%s\n", key, value) }
	b.WriteString("stelfin-approval-policy-1\n")
	line("workspace", fmt.Sprintf("%d %s", org.ID, oneLine(org.DisplayName)))
	line("network", org.Network)
	line("treasury", treasury.Address)
	line("version", fmt.Sprintf("%d", version))
	for _, t := range r.Tiers {
		line("tier", describeTier(t, asset))
	}
	if len(r.Tiers) == 0 {
		line("tier", "none: the network's signing weight decides every payment")
	}
	line("outside", describeOutside(r.Outside))
	line("hold", describeHold(r.Hold))
	for _, p := range r.Payees {
		line("payee", p.Name+" "+p.Address)
	}
	line("enforced", "by stelfin, before it submits; a signer using another tool is not bound by it")
	return b.String()
}

func describeTier(t store.PolicyTier, asset string) string {
	var needs []string
	if t.Signers > 0 {
		noun := "signers"
		if t.Signers == 1 {
			noun = "signer"
		}
		needs = append(needs, fmt.Sprintf("%d different %s", t.Signers, noun))
	}
	if t.Role != chat.RoleNone {
		needs = append(needs, "a signer with the "+t.Role.String()+" role")
	}
	return fmt.Sprintf("over %s %s: %s", t.Above.Display(), asset, strings.Join(needs, " and "))
}

func describeOutside(outside string) string {
	switch outside {
	case store.OutsideRefuse:
		return "a payment to anyone not listed is refused"
	case store.OutsideExtra:
		return "a payment to anyone not listed needs one more signer than it otherwise would"
	default:
		return "a payment to anyone not listed is treated like any other"
	}
}

func describeHold(hold time.Duration) string {
	if hold == 0 {
		return "none: a payee can be paid as soon as they are listed"
	}
	return "a payee can be paid " + humanDuration(hold) + " after they are listed"
}

func humanDuration(d time.Duration) string {
	if d%(24*time.Hour) == 0 {
		if n := int(d / (24 * time.Hour)); n != 1 {
			return fmt.Sprintf("%d days", n)
		}
		return "1 day"
	}
	if d%time.Hour == 0 {
		if n := int(d / time.Hour); n != 1 {
			return fmt.Sprintf("%d hours", n)
		}
		return "1 hour"
	}
	return fmt.Sprintf("%d minutes", int(d/time.Minute))
}

// evaluatePolicy works out what rules ask of a payment of amount to these
// destinations, at now. HaveSigners and HaveRole are left for the caller.
func evaluatePolicy(
	r store.ApprovalRules, amount money.Stroops, destinations []string,
	payableFrom map[string]time.Time, now time.Time,
) *PolicyCheck {
	c := &PolicyCheck{}
	for _, t := range r.Tiers {
		if amount > t.Above {
			c.Signers = max(c.Signers, t.Signers)
			if t.Role > c.Role {
				c.Role = t.Role
			}
		}
	}
	for _, d := range destinations {
		// The list and the dates are of accounts, so a muxed address is looked
		// up as the account it belongs to.
		account := settlement.AccountOf(d)
		payee, listed := r.Listed(account)
		if listed {
			// A listed payee missing a date was never put in force here:
			// waiting forever is the safe reading of that.
			from, ok := payableFrom[account]
			if !ok || now.Before(from) {
				if c.Blocked == nil {
					c.Blocked = &PayeeOnHoldError{Payee: payee, Until: from}
				}
			}
			continue
		}
		switch r.Outside {
		case store.OutsideRefuse:
			if c.Blocked == nil {
				c.Blocked = &PayeeNotListedError{Address: d}
			}
		case store.OutsideExtra:
			c.Unlisted = append(c.Unlisted, d)
		}
	}
	if len(c.Unlisted) > 0 {
		c.Signers = max(c.Signers, 1) + 1
	}
	return c
}

// destinationsOf returns every account a transaction sends value to, other
// than the treasury itself: a swap's proceeds come home and pay nobody. A muxed
// address is the account it belongs to, so two of one exchange's deposit
// addresses are one destination.
func destinationsOf(tx *txnbuild.Transaction, treasury string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(d string) {
		d = settlement.AccountOf(d)
		if d != "" && d != treasury && !seen[d] {
			seen[d] = true
			out = append(out, d)
		}
	}
	for _, op := range tx.Operations() {
		switch o := op.(type) {
		case *txnbuild.Payment:
			add(o.Destination)
		case *txnbuild.PathPaymentStrictSend:
			add(o.Destination)
		case *txnbuild.PathPaymentStrictReceive:
			add(o.Destination)
		case *txnbuild.CreateAccount:
			add(o.Destination)
		case *txnbuild.AccountMerge:
			add(o.Destination)
		case *txnbuild.CreateClaimableBalance:
			for _, c := range o.Destinations {
				add(c.Destination)
			}
		}
	}
	return out
}

// policyRules returns a treasury's policy in force and its payees' dates, or
// a nil policy if there is none.
func (s *Service) policyRules(
	ctx context.Context, scope Scope, treasury store.TreasuryID,
) (*store.ApprovalPolicy, map[string]time.Time, error) {
	p, err := s.store.PolicyInForce(ctx, scope.Org, treasury)
	if errors.Is(err, store.ErrNoPolicy) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	payable, err := s.store.PayableFrom(ctx, treasury)
	if err != nil {
		return nil, nil, err
	}
	return &p, payable, nil
}

// checkPayees refuses, before an envelope is built, a payment the policy
// would refuse at any number of signatures.
func (s *Service) checkPayees(ctx context.Context, scope Scope, treasury store.Treasury, destinations []string) error {
	policy, payable, err := s.policyRules(ctx, scope, treasury.ID)
	if err != nil || policy == nil {
		return err
	}
	return evaluatePolicy(policy.Rules, 0, destinations, payable, time.Now()).Blocked
}

// policyCheck works out what a proposal's treasury policy asks of it, and how
// much of that the signatures it has meet. Nil when the treasury has none.
func (s *Service) policyCheck(
	ctx context.Context, scope Scope, treasury store.Treasury, proposal store.Proposal,
	tx *txnbuild.Transaction, signed []string,
) (*PolicyCheck, error) {
	policy, payable, err := s.policyRules(ctx, scope, treasury.ID)
	if err != nil || policy == nil {
		return nil, err
	}
	c := evaluatePolicy(policy.Rules, proposal.Amount, destinationsOf(tx, treasury.Address), payable, time.Now())
	c.Version = policy.Version
	c.HaveSigners = len(signed)
	if c.Role != chat.RoleNone && len(signed) > 0 {
		roles, err := s.store.RolesOfAddresses(ctx, scope.Org, signed)
		if err != nil {
			return nil, err
		}
		for _, r := range roles {
			if r.AtLeast(c.Role) {
				c.HaveRole = true
			}
		}
	}
	return c, nil
}

// PolicyState is a treasury's policy as it stands, for showing.
type PolicyState struct {
	Treasury store.Treasury
	// Policy is nil when none has been put in force.
	Policy      *store.ApprovalPolicy
	PayableFrom map[string]time.Time
	Asset       string
}

// Policy returns a treasury's approval policy as it stands.
func (s *Service) Policy(ctx context.Context, scope Scope, treasuryID store.TreasuryID) (*PolicyState, error) {
	if err := scope.check(); err != nil {
		return nil, err
	}
	treasury, err := s.store.Treasury(ctx, scope.Org, treasuryID)
	if err != nil {
		return nil, err
	}
	policy, payable, err := s.policyRules(ctx, scope, treasury.ID)
	if err != nil {
		return nil, err
	}
	return &PolicyState{Treasury: treasury, Policy: policy, PayableFrom: payable, Asset: s.assetCode()}, nil
}

// PolicyRequest is a version of a policy put to a treasury's signers.
type PolicyRequest struct {
	Challenge *LinkChallenge
	Treasury  store.Treasury
	Version   int
	Rules     store.ApprovalRules
	Statement string
}

// PreparePolicy puts a whole new version of a treasury's policy to its
// signers. Nothing changes until they have signed it.
func (s *Service) PreparePolicy(
	ctx context.Context, scope Scope, identity store.IdentityID, by store.MemberID,
	treasuryID store.TreasuryID, rules store.ApprovalRules,
) (*PolicyRequest, error) {
	if err := scope.check(); err != nil {
		return nil, err
	}
	if s.challenges == nil {
		return nil, ErrLinkingUnavailable
	}
	rules, err := NormaliseRules(rules)
	if err != nil {
		return nil, err
	}
	org, err := s.store.Org(ctx, scope.Org)
	if err != nil {
		return nil, err
	}
	treasury, err := s.store.Treasury(ctx, scope.Org, treasuryID)
	if err != nil {
		return nil, err
	}
	if treasury.Kind != store.TreasuryClassic {
		return nil, fmt.Errorf("api: %s is a contract account; its rules are its own code", treasury.Address)
	}

	version := 1
	switch current, err := s.store.PolicyInForce(ctx, scope.Org, treasury.ID); {
	case errors.Is(err, store.ErrNoPolicy):
	case err != nil:
		return nil, err
	default:
		version = current.Version + 1
	}

	statement := policyStatement(org, treasury, version, rules, s.assetCode())
	digest := digestOf(statement)
	challenge, err := s.challenges.BuildStatement(treasury.Address, digest)
	if err != nil {
		return nil, err
	}
	if err := s.store.SaveChallenge(ctx, store.Challenge{
		Hash: challenge.Hash, Org: scope.Org, Identity: identity,
		Purpose: store.PurposeSetPolicy, Address: challenge.Address,
		XDR: challenge.XDR, ExpiresAt: challenge.ExpiresAt,
	}); err != nil {
		return nil, err
	}
	if err := s.store.RequestPolicy(ctx, store.RequestPolicyParams{
		Org: scope.Org, Treasury: treasury.ID, Version: version, Rules: rules,
		Statement: statement, StatementDigest: digest, ChallengeHash: challenge.Hash, RequestedBy: by,
	}); err != nil {
		return nil, err
	}
	return &PolicyRequest{
		Challenge: &LinkChallenge{
			Address: challenge.Address, XDR: challenge.XDR, Hash: challenge.Hash,
			NetworkPassphrase: s.challenges.Network(), Purpose: store.PurposeSetPolicy,
			Statement: statement,
		},
		Treasury: treasury, Version: version, Rules: rules, Statement: statement,
	}, nil
}

// PolicyResult describes a version of a policy now in force.
type PolicyResult struct {
	Policy    store.ApprovalPolicy
	Treasury  store.Treasury
	Threshold int32
}

// SubmitPolicy checks a signed policy statement against the treasury's own
// signers, as they stand now, and puts that version in force.
func (s *Service) SubmitPolicy(ctx context.Context, scope Scope, hash, signedXDR string) (*PolicyResult, error) {
	if err := scope.check(); err != nil {
		return nil, err
	}
	if s.challenges == nil {
		return nil, ErrLinkingUnavailable
	}
	if signedXDR == "" {
		return nil, errors.New("api: a signed challenge is required")
	}
	c, err := s.store.LiveChallenge(ctx, scope.Org, hash)
	if errors.Is(err, store.ErrNoChallenge) {
		return nil, fmt.Errorf("%w: %s", ErrNoChallenge, hash)
	}
	if err != nil {
		return nil, err
	}
	if c.Purpose != store.PurposeSetPolicy {
		return nil, fmt.Errorf("%w: %s", ErrNoChallenge, hash)
	}
	request, err := s.store.PolicyRequest(ctx, scope.Org, hash)
	if err != nil {
		return nil, err
	}
	treasury, err := s.store.Treasury(ctx, scope.Org, request.Treasury)
	if err != nil {
		return nil, err
	}
	if treasury.Address != c.Address {
		return nil, fmt.Errorf("%w: %s", ErrNoChallenge, hash)
	}

	set, err := s.settle.SignerSetOf(ctx, c.Address)
	if err != nil {
		return nil, err
	}
	summary := set.Summary(c.Address)
	if len(summary) == 0 {
		return nil, fmt.Errorf("%w: %s has no key signers", ErrTreasuryUnprovable, c.Address)
	}
	signed, err := s.challenges.VerifyStatement(
		signedXDR, txnbuild.Threshold(set.Medium), summary, request.StatementDigest)
	if err != nil {
		return nil, err
	}
	sort.Strings(signed)

	policy, err := s.store.ConsumePolicyChallenge(ctx, scope.Org, hash, c.Address, signedXDR, signed)
	if err != nil {
		return nil, err
	}
	return &PolicyResult{Policy: policy, Treasury: treasury, Threshold: int32(set.Medium)}, nil
}
