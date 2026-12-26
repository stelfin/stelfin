// Package smartaccount is the Go side of a per-treasury smart account built
// from OpenZeppelin stellar-accounts: the values its context rules are made of,
// and the checks a change to them has to pass before members are asked to sign
// it.
//
// Nothing here talks to a network.
//
// Every claim about OpenZeppelin below is about stellar-accounts v0.8.0
// (github.com/OpenZeppelin/stellar-contracts, tag v0.8.0, commit ddc327e), and
// cites the file under packages/accounts/ it comes from.
package smartaccount

import (
	"errors"
	"fmt"
	"math/bits"
	"slices"
	"sort"
	"strings"
)

// Limits on a smart account's rules.
const (
	// MaxSigners is OpenZeppelin's limit on one rule's signers (MAX_SIGNERS in
	// src/smart_account/mod.rs, enforced by validate_signers_and_policies in
	// src/smart_account/storage.rs).
	MaxSigners = 15
	// MaxPolicies is OpenZeppelin's limit on one rule's policies (MAX_POLICIES,
	// same files).
	MaxPolicies = 5
	// MaxRules is stelfin's own limit on a treasury's rules. OpenZeppelin has
	// none ("A single smart account can hold any number of context rules",
	// README.md); this one keeps a member change, which touches every rule,
	// small enough to sign and to read.
	MaxRules = 15
)

// Scope is what a rule may authorise: OpenZeppelin's ContextRuleType
// (src/smart_account/storage.rs).
type Scope int

const (
	// ScopeDefault matches any call the account authorises, payments and
	// changes to its own rules alike.
	ScopeDefault Scope = iota
	// ScopeAccount is a CallContract rule for the account's own address.
	// OpenZeppelin spells it CallContract(account); it is told apart here
	// because, with Default, it is the only kind of rule that can authorise a
	// change to the rules ("Losing the Last Administrative Rule", README.md).
	ScopeAccount
	// ScopeCallContract is a CallContract rule for any other contract.
	ScopeCallContract
	// ScopeCreateContract is a rule for deploying contracts.
	ScopeCreateContract
)

// Weighted is a weighted_threshold policy: a weight per signer, and the total
// weight of signatures a call needs.
type Weighted struct {
	Threshold uint32
	Weights   map[string]uint32
}

// Rule is a context rule as stelfin means to have it.
type Rule struct {
	// ID is the rule's ID on the account. A rule being added has none yet;
	// give it any ID no other rule uses.
	ID   uint32
	Name string
	// Scope, and Contract for ScopeCallContract.
	Scope    Scope
	Contract string
	// ValidUntil is the last ledger the rule may be used in, or 0 for a rule
	// that never expires.
	ValidUntil uint32
	// Signers are the rule's signers, by address.
	Signers []string
	// Simple is the threshold of a simple_threshold policy, or 0 for none.
	Simple uint32
	// Weighted is a weighted_threshold policy, or nil for none.
	Weighted *Weighted
	// Spending is a spending_limit policy, or nil for none, and Payees a payee
	// list, or nil for none. Both are only for a ScopeCallContract rule, whose
	// contract is the asset they are about. Like Other, they narrow the rule.
	Spending *SpendingLimit
	Payees   *PayeeList
	// Beyond are the addresses on other chains the rule may also pay, under the
	// same limit. Only Constructor reads it. The account writes such a rule as a
	// Default one whose only policy is bridge-policy, and ChangeRules sees that
	// as a rule with a policy it does not know.
	Beyond []Recipient
	// Other are the rule's other policies, by address.
	// Each narrows what the rule may authorise, so a rule with one is not
	// trusted to change the rules.
	Other []string
	// KeepThreshold says a change adds signers to this rule and keeps its
	// threshold on purpose. Without it, adding signers under an unchanged
	// threshold is refused as a lowering nobody decided on.
	KeepThreshold bool
}

// TreasurySigner is somebody who may sign for the treasury.
type TreasurySigner struct {
	Address string
	Name    string
}

// What a change is refused for. Every refusal is a *RefusedError wrapping one
// of these, with a reason meant to be read by the members.
var (
	// ErrMalformed is a set of rules that cannot be written as it is.
	ErrMalformed = errors.New("smartaccount: the rules cannot be written as given")
	// ErrTooMany is a change past a limit on rules, signers or policies.
	ErrTooMany = errors.New("smartaccount: over a smart account's limits")
	// ErrUnknownSigner is a rule naming somebody who is not one of the
	// treasury's signers.
	ErrUnknownSigner = errors.New("smartaccount: a rule names somebody who does not sign for the treasury")
	// ErrPastValidUntil is a rule that would be written already expired.
	ErrPastValidUntil = errors.New("smartaccount: a rule would already have expired")
	// ErrUnreachable is a threshold nobody could meet.
	ErrUnreachable = errors.New("smartaccount: a threshold could never be met")
	// ErrImplicitLowering is signers added under a threshold nobody decided on.
	ErrImplicitLowering = errors.New("smartaccount: signers added without a decision about the threshold")
	// ErrLockedOut is a change after which nothing could change the rules.
	ErrLockedOut = errors.New("smartaccount: nothing could change the rules afterwards")
	// ErrUnordered is a change with no safe order to make its calls in.
	ErrUnordered = errors.New("smartaccount: no safe order for the calls")
)

// RefusedError is a refused change, and why, in words for the members.
type RefusedError struct {
	Kind   error
	Reason string
}

func (e *RefusedError) Error() string { return e.Reason }

func (e *RefusedError) Unwrap() error { return e.Kind }

func refuse(kind error, format string, args ...any) error {
	return &RefusedError{Kind: kind, Reason: fmt.Sprintf(format, args...)}
}

// Call is one of the account's, or one of its policies', functions.
type Call string

// The calls a change is made of.
const (
	CallAddRule       Call = "add_context_rule"
	CallSetValidUntil Call = "update_context_rule_valid_until"
	CallAddPolicy     Call = "add_policy"
	CallAddSigner     Call = "add_signer"
	CallSetWeight     Call = "weighted_threshold.set_signer_weight"
	CallSetSimple     Call = "simple_threshold.set_threshold"
	CallSetWeighted   Call = "weighted_threshold.set_threshold"
	CallRemoveSigner  Call = "remove_signer"
	CallRemovePolicy  Call = "remove_policy"
	CallRemoveRule    Call = "remove_context_rule"
)

// The threshold policies, as a Step names them.
const (
	policySimple   = "simple_threshold"
	policyWeighted = "weighted_threshold"
)

// Step is one call of a change.
type Step struct {
	Call Call
	Rule uint32
	// Signer, for a signer or a weight.
	Signer string
	// Policy, for adding or removing one: "simple_threshold",
	// "weighted_threshold", or another policy's address.
	Policy string
	// Value is the threshold, weight or valid_until the call sets.
	Value uint32
}

// CheckChange reports whether a treasury's rules may go from before to after,
// at ledger now, and if not, why. It is Plan without the plan.
func CheckChange(before, after []Rule, signers []TreasurySigner, now uint32) error {
	_, err := Plan(before, after, signers, now)
	return err
}

// Plan checks a change as CheckChange does and returns the calls that make it,
// in an order in which every call is accepted and nothing is locked out between
// one call and the next:
//
//   - rules are added first and removed last, so that a rule able to change
//     the rules is always there;
//   - within a rule, signers and weights are added and raised before its
//     threshold changes, and removed and lowered after it. That is
//     OpenZeppelin's own advice ("Update the threshold ... BEFORE removing or
//     AFTER adding signers", src/policies/simple_threshold.rs; the same for
//     weights, src/policies/weighted_threshold.rs), and it keeps the threshold
//     within reach at every step whenever it is within reach at the end.
func Plan(before, after []Rule, signers []TreasurySigner, now uint32) ([]Step, error) {
	c := checker{names: map[string]string{}, now: now}
	for _, s := range signers {
		c.names[s.Address] = s.Name
	}
	old, err := c.index(before)
	if err != nil {
		return nil, err
	}
	if _, err := c.index(after); err != nil {
		return nil, err
	}
	if err := c.shapes(old, after); err != nil {
		return nil, err
	}
	if err := c.limits(after); err != nil {
		return nil, err
	}
	if err := c.known(after); err != nil {
		return nil, err
	}
	if err := c.expiries(old, after); err != nil {
		return nil, err
	}
	for _, r := range after {
		if was, ok := old[r.ID]; ok {
			if err := c.change(was, r); err != nil {
				return nil, err
			}
		}
	}
	for _, r := range after {
		if err := c.reachable(r); err != nil {
			return nil, err
		}
	}
	if err := c.unlocked(after); err != nil {
		return nil, err
	}
	steps := c.order(old, after)
	if err := c.replay(before, after, steps); err != nil {
		return nil, err
	}
	return steps, nil
}

type checker struct {
	names map[string]string
	now   uint32
}

func (c *checker) who(address string) string {
	if name := c.names[address]; name != "" {
		return name
	}
	return address
}

func (c *checker) list(addresses []string) string {
	named := make([]string, len(addresses))
	for i, a := range addresses {
		named[i] = c.who(a)
	}
	return strings.Join(named, ", ")
}

func label(r Rule) string {
	if r.Name != "" {
		return fmt.Sprintf("%q", r.Name)
	}
	return fmt.Sprintf("rule %d", r.ID)
}

func (c *checker) index(rules []Rule) (map[uint32]Rule, error) {
	out := make(map[uint32]Rule, len(rules))
	for _, r := range rules {
		if _, dup := out[r.ID]; dup {
			return nil, refuse(ErrMalformed, "two rules have the ID %d", r.ID)
		}
		out[r.ID] = r
	}
	return out, nil
}

func policies(r Rule) int {
	n := len(r.Other)
	if r.Simple > 0 {
		n++
	}
	if r.Weighted != nil {
		n++
	}
	if r.Spending != nil {
		n++
	}
	if r.Payees != nil {
		n++
	}
	return n
}

// shapes refuses rules that cannot be written at all.
func (c *checker) shapes(old map[uint32]Rule, after []Rule) error {
	for _, r := range after {
		seen := map[string]bool{}
		for _, s := range r.Signers {
			if seen[s] {
				return refuse(ErrMalformed, "%s names %s twice", label(r), c.who(s))
			}
			seen[s] = true
		}
		if r.Scope == ScopeCallContract && r.Contract == "" {
			return refuse(ErrMalformed, "%s is for calls to a contract but names none", label(r))
		}
		// "must have at least one signer or one policy":
		// validate_signers_and_policies, src/smart_account/storage.rs.
		if len(r.Signers) == 0 && policies(r) == 0 {
			return refuse(ErrMalformed, "%s has no signers and no policies", label(r))
		}
		// A rule's context type is fixed when it is added: there is an update
		// for its name and its valid_until, and none for its type
		// (src/smart_account/mod.rs).
		if was, ok := old[r.ID]; ok && (was.Scope != r.Scope || was.Contract != r.Contract) {
			return refuse(ErrMalformed, "%s cannot change what it is for: remove it and add a new rule", label(r))
		}
		if (r.Spending != nil || r.Payees != nil) && r.Scope != ScopeCallContract {
			return refuse(ErrMalformed, "%s has a spending limit or a payee list, which only a rule for calls to one asset's contract can have", label(r))
		}
		// No Step says how to change these two on a rule that is there, so a
		// change to one is refused and never left out of the plan.
		if was, ok := old[r.ID]; ok && !sameCaps(was, r) {
			return refuse(ErrMalformed, "%s cannot change its spending limit or its payees: remove it and add a new rule", label(r))
		}
		// InvalidLimitOrPeriod, src/policies/spending_limit.rs.
		if l := r.Spending; l != nil && (l.Amount <= 0 || l.PeriodLedgers == 0) {
			return refuse(ErrMalformed, "%s needs a spending limit above zero, over at least one ledger", label(r))
		}
	}
	return nil
}

func (c *checker) limits(after []Rule) error {
	if len(after) > MaxRules {
		return refuse(ErrTooMany, "a treasury may have at most %d rules, and this change leaves %d", MaxRules, len(after))
	}
	for _, r := range after {
		if len(r.Signers) > MaxSigners {
			return refuse(ErrTooMany, "%s would have %d signers, and a rule may have at most %d", label(r), len(r.Signers), MaxSigners)
		}
		if n := policies(r); n > MaxPolicies {
			return refuse(ErrTooMany, "%s would have %d policies, and a rule may have at most %d", label(r), n, MaxPolicies)
		}
	}
	return nil
}

func (c *checker) known(after []Rule) error {
	for _, r := range after {
		for _, s := range r.Signers {
			if _, ok := c.names[s]; !ok {
				return refuse(ErrUnknownSigner, "%s names %s, who does not sign for this treasury", label(r), s)
			}
		}
	}
	return nil
}

// expiries refuses a rule written, or rewritten, to end in the past or now.
// OpenZeppelin refuses only a valid_until below the current ledger
// (PastValidUntil, src/smart_account/storage.rs); a rule usable for no more
// than the ledger it is written in is refused here too.
func (c *checker) expiries(old map[uint32]Rule, after []Rule) error {
	for _, r := range after {
		if r.ValidUntil == 0 {
			continue
		}
		was, kept := old[r.ID]
		if kept && was.ValidUntil == r.ValidUntil {
			continue
		}
		if r.ValidUntil <= c.now {
			return refuse(ErrPastValidUntil, "%s would stop at ledger %d, which is not after the current ledger %d", label(r), r.ValidUntil, c.now)
		}
	}
	return nil
}

// change checks what happens to one rule's signers.
func (c *checker) change(was, r Rule) error {
	added := minus(r.Signers, was.Signers)
	removed := minus(was.Signers, r.Signers)

	// OpenZeppelin does not tell a threshold policy that its rule's signers
	// changed ("Security Warning: Signer Set Divergence",
	// src/policies/simple_threshold.rs and src/policies/weighted_threshold.rs),
	// so the threshold has to be set with the change, in the right direction.
	if len(removed) > 0 && r.Simple > uint32(len(r.Signers)) {
		return refuse(ErrUnreachable, "removing %s from %s leaves it needing %d of %d signers: lower its threshold to %d or less in the same change",
			c.list(removed), label(r), r.Simple, len(r.Signers), len(r.Signers))
	}
	if len(removed) > 0 && r.Weighted != nil {
		if total := weightOf(r.Weighted, r.Signers); r.Weighted.Threshold > total {
			return refuse(ErrUnreachable, "removing %s from %s leaves a weight of %d against a threshold of %d: lower the threshold to %d or less in the same change",
				c.list(removed), label(r), total, r.Weighted.Threshold, total)
		}
	}
	if len(added) > 0 && !r.KeepThreshold {
		if r.Simple > 0 && r.Simple == was.Simple {
			return refuse(ErrImplicitLowering, "adding %s to %s keeps its threshold at %d, so %d of %d would be enough where %d of %d was: set the threshold, or say it is kept on purpose",
				c.list(added), label(r), r.Simple, r.Simple, len(r.Signers), was.Simple, len(was.Signers))
		}
		if r.Weighted != nil && was.Weighted != nil && r.Weighted.Threshold == was.Weighted.Threshold && weightOf(r.Weighted, added) > 0 {
			return refuse(ErrImplicitLowering, "adding %s to %s with weight keeps its threshold at %d, so less of the treasury would be enough: set the threshold, or say it is kept on purpose",
				c.list(added), label(r), r.Weighted.Threshold)
		}
	}
	// A signer leaving a weighted rule has to take their weight with them.
	// OpenZeppelin checks a threshold against every weight its policy holds
	// (calculate_total_weight, src/policies/weighted_threshold.rs), not only
	// against the rule's signers, so a weight left behind would let later
	// calls set a threshold the remaining signers cannot reach. Lowering it is
	// a call of its own, and with no such call in the change it has no place
	// in the order.
	if r.Weighted != nil {
		for _, s := range removed {
			if w := r.Weighted.Weights[s]; w > 0 {
				return refuse(ErrUnordered, "%s leaves %s but keeps a weight of %d in its weighted threshold, which OpenZeppelin goes on counting: set that weight to 0 in the same change",
					c.who(s), label(r), w)
			}
		}
	}
	return nil
}

// reachable refuses a threshold nobody could meet.
func (c *checker) reachable(r Rule) error {
	// "threshold is 0 or exceeds number of signers": simple_threshold's
	// install and set_threshold (src/policies/simple_threshold.rs).
	if r.Simple > uint32(len(r.Signers)) {
		return refuse(ErrUnreachable, "%s needs %d signatures but has only %d signers", label(r), r.Simple, len(r.Signers))
	}
	if w := r.Weighted; w != nil {
		if w.Threshold == 0 {
			return refuse(ErrUnreachable, "%s has a weighted threshold of 0, which OpenZeppelin refuses", label(r))
		}
		// Counted over the rule's own signers. OpenZeppelin's check counts
		// every weight in the policy, a signer who left the rule included,
		// and a signature counts only from a signer of the rule
		// (calculate_weight and calculate_total_weight,
		// src/policies/weighted_threshold.rs), so its check is the weaker.
		if total := weightOf(w, r.Signers); w.Threshold > total {
			return refuse(ErrUnreachable, "%s needs a weight of %d but its signers weigh %d together", label(r), w.Threshold, total)
		}
	}
	return nil
}

// admin reports whether a rule can authorise a change to the rules.
func admin(r Rule) bool {
	return (r.Scope == ScopeDefault || r.Scope == ScopeAccount) && len(r.Other) == 0 &&
		r.Spending == nil && r.Payees == nil
}

// unlocked refuses a change after which nothing could change the rules again,
// for good: every rule, signer and policy change is authorised by the account
// itself, and nothing stops the last rule able to do that being removed or
// left to expire ("Losing the Last Administrative Rule", README.md).
func (c *checker) unlocked(after []Rule) error {
	last, expiring := uint32(0), false
	for _, r := range after {
		if !admin(r) {
			continue
		}
		if r.ValidUntil == 0 {
			return nil
		}
		expiring = true
		last = max(last, r.ValidUntil)
	}
	if expiring {
		return refuse(ErrLockedOut, "every rule that can change the rules would expire, the last at ledger %d, and after that nothing could change them again: keep one that never expires", last)
	}
	return refuse(ErrLockedOut, "after this change no rule could change the rules, and the treasury could never change them again")
}

func minus(a, b []string) []string {
	var out []string
	for _, s := range a {
		if !slices.Contains(b, s) {
			out = append(out, s)
		}
	}
	return out
}

func weightOf(w *Weighted, of []string) uint32 {
	var total uint32
	for _, s := range of {
		sum, carry := bits.Add32(total, w.Weights[s], 0)
		if carry != 0 {
			return ^uint32(0)
		}
		total = sum
	}
	return total
}

func sortedIDs(rules map[uint32]Rule) []uint32 {
	ids := make([]uint32, 0, len(rules))
	for id := range rules {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids
}

// order lists the calls of a change, in the order Plan describes.
func (c *checker) order(old map[uint32]Rule, after []Rule) []Step {
	var steps []Step
	next := map[uint32]Rule{}
	for _, r := range after {
		next[r.ID] = r
	}
	for _, r := range after {
		if _, ok := old[r.ID]; !ok {
			steps = append(steps, Step{Call: CallAddRule, Rule: r.ID, Value: r.ValidUntil})
		}
	}
	for _, id := range sortedIDs(next) {
		if was, ok := old[id]; ok {
			steps = append(steps, ruleSteps(was, next[id])...)
		}
	}
	for _, id := range sortedIDs(old) {
		if _, ok := next[id]; !ok {
			steps = append(steps, Step{Call: CallRemoveRule, Rule: id})
		}
	}
	return steps
}

// ruleSteps orders one rule's calls: what narrows it or adds to it, then its
// thresholds, then what is taken away.
func ruleSteps(was, r Rule) []Step {
	id := r.ID
	var raise, threshold, lower []Step

	for _, p := range minus(r.Other, was.Other) {
		raise = append(raise, Step{Call: CallAddPolicy, Rule: id, Policy: p})
	}
	for _, s := range minus(r.Signers, was.Signers) {
		raise = append(raise, Step{Call: CallAddSigner, Rule: id, Signer: s})
	}
	if was.Weighted != nil && r.Weighted != nil {
		for _, s := range weightKeys(was.Weighted, r.Weighted) {
			from, to := was.Weighted.Weights[s], r.Weighted.Weights[s]
			switch {
			case to > from:
				raise = append(raise, Step{Call: CallSetWeight, Rule: id, Signer: s, Value: to})
			case to < from:
				lower = append(lower, Step{Call: CallSetWeight, Rule: id, Signer: s, Value: to})
			}
		}
	}

	switch {
	case was.Simple == 0 && r.Simple > 0:
		threshold = append(threshold, Step{Call: CallAddPolicy, Rule: id, Policy: policySimple, Value: r.Simple})
	case was.Simple > 0 && r.Simple == 0:
		threshold = append(threshold, Step{Call: CallRemovePolicy, Rule: id, Policy: policySimple})
	case was.Simple != r.Simple:
		threshold = append(threshold, Step{Call: CallSetSimple, Rule: id, Value: r.Simple})
	}
	switch {
	case was.Weighted == nil && r.Weighted != nil:
		threshold = append(threshold, Step{Call: CallAddPolicy, Rule: id, Policy: policyWeighted, Value: r.Weighted.Threshold})
	case was.Weighted != nil && r.Weighted == nil:
		threshold = append(threshold, Step{Call: CallRemovePolicy, Rule: id, Policy: policyWeighted})
	case was.Weighted != nil && was.Weighted.Threshold != r.Weighted.Threshold:
		threshold = append(threshold, Step{Call: CallSetWeighted, Rule: id, Value: r.Weighted.Threshold})
	}

	for _, s := range minus(was.Signers, r.Signers) {
		lower = append(lower, Step{Call: CallRemoveSigner, Rule: id, Signer: s})
	}
	for _, p := range minus(was.Other, r.Other) {
		lower = append(lower, Step{Call: CallRemovePolicy, Rule: id, Policy: p})
	}
	if was.ValidUntil != r.ValidUntil {
		lower = append(lower, Step{Call: CallSetValidUntil, Rule: id, Value: r.ValidUntil})
	}

	steps := append(raise, threshold...)
	return append(steps, lower...)
}

func weightKeys(a, b *Weighted) []string {
	seen := map[string]bool{}
	var keys []string
	for _, m := range []map[string]uint32{a.Weights, b.Weights} {
		for k := range m {
			if !seen[k] {
				seen[k] = true
				keys = append(keys, k)
			}
		}
	}
	sort.Strings(keys)
	return keys
}

// replay makes the calls one at a time and checks every state on the way: each
// rule's thresholds within reach, and a rule able to change the rules there to
// authorise the next call. The order above keeps both whenever the end state
// passes the checks before it; this is the proof of that for each change, not a
// second set of rules.
func (c *checker) replay(before, after []Rule, steps []Step) error {
	state := map[uint32]Rule{}
	for _, r := range before {
		state[r.ID] = clone(r)
	}
	end := map[uint32]Rule{}
	for _, r := range after {
		end[r.ID] = r
	}
	for i, s := range steps {
		r := state[s.Rule]
		switch s.Call {
		case CallAddRule:
			r = clone(end[s.Rule])
		case CallRemoveRule:
		case CallAddSigner:
			r.Signers = append(r.Signers, s.Signer)
		case CallRemoveSigner:
			r.Signers = minus(r.Signers, []string{s.Signer})
		case CallSetWeight:
			r.Weighted.Weights[s.Signer] = s.Value
		case CallSetSimple:
			r.Simple = s.Value
		case CallSetWeighted:
			r.Weighted.Threshold = s.Value
		case CallSetValidUntil:
			r.ValidUntil = s.Value
		case CallAddPolicy, CallRemovePolicy:
			r = applyPolicy(r, s, end[s.Rule])
		}
		state[s.Rule] = r
		if s.Call == CallRemoveRule {
			delete(state, s.Rule)
		}
		if r, ok := state[s.Rule]; ok {
			if err := c.reachable(r); err != nil {
				return refuse(ErrUnordered, "no safe order for this change: after call %d (%s), %s", i+1, s.Call, err)
			}
		}
		if !c.anyAdmin(state) {
			return refuse(ErrUnordered, "no safe order for this change: after call %d (%s) no rule could authorise the rest", i+1, s.Call)
		}
	}
	return nil
}

func (c *checker) anyAdmin(state map[uint32]Rule) bool {
	for _, r := range state {
		if admin(r) && (r.ValidUntil == 0 || r.ValidUntil >= c.now) && c.reachable(r) == nil {
			return true
		}
	}
	return false
}

func applyPolicy(r Rule, s Step, end Rule) Rule {
	add := s.Call == CallAddPolicy
	switch s.Policy {
	case policySimple:
		r.Simple = 0
		if add {
			r.Simple = s.Value
		}
	case policyWeighted:
		// Installed whole: its threshold and weights are the change's own.
		r.Weighted = nil
		if add {
			r.Weighted = clone(end).Weighted
		}
	default:
		if add {
			r.Other = append(r.Other, s.Policy)
		} else {
			r.Other = minus(r.Other, []string{s.Policy})
		}
	}
	return r
}

func clone(r Rule) Rule {
	r.Signers = slices.Clone(r.Signers)
	r.Other = slices.Clone(r.Other)
	if r.Spending != nil {
		l := *r.Spending
		r.Spending = &l
	}
	if r.Payees != nil {
		r.Payees = &PayeeList{Addresses: slices.Clone(r.Payees.Addresses)}
	}
	if r.Weighted != nil {
		w := *r.Weighted
		w.Weights = make(map[string]uint32, len(r.Weighted.Weights))
		for k, v := range r.Weighted.Weights {
			w.Weights[k] = v
		}
		r.Weighted = &w
	}
	return r
}

// sameCaps reports whether two rules have the same spending limit and payees.
func sameCaps(a, b Rule) bool {
	if (a.Spending == nil) != (b.Spending == nil) || (a.Payees == nil) != (b.Payees == nil) {
		return false
	}
	if a.Spending != nil && *a.Spending != *b.Spending {
		return false
	}
	return a.Payees == nil || slices.Equal(a.Payees.Addresses, b.Payees.Addresses)
}
