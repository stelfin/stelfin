package smartaccount

import (
	"errors"
	"fmt"
	"slices"
	"testing"
)

const (
	ada = "GADA"
	bo  = "GBO"
	cy  = "GCY"
	dee = "GDEE"
)

var treasurySigners = []TreasurySigner{
	{Address: ada, Name: "ada"},
	{Address: bo, Name: "bo"},
	{Address: cy, Name: "cy"},
	{Address: dee, Name: "dee"},
}

// members is the rule that changes the rules: two of three.
func members() Rule {
	return Rule{ID: 0, Name: "members", Scope: ScopeDefault, Signers: []string{ada, bo, cy}, Simple: 2}
}

// payments is a narrower rule: one of three may pay with the token, under a
// spending limit.
func payments() Rule {
	return Rule{
		ID: 1, Name: "payments", Scope: ScopeCallContract, Contract: "CTOKEN",
		Signers: []string{ada, bo, cy}, Simple: 1, Other: []string{"CLIMIT"},
	}
}

// council is the rule that changes the rules, by weight.
func council(threshold uint32, weights map[string]uint32, signers ...string) Rule {
	return Rule{
		ID: 0, Name: "council", Scope: ScopeDefault, Signers: signers,
		Weighted: &Weighted{Threshold: threshold, Weights: weights},
	}
}

func with(r Rule, change func(*Rule)) Rule {
	r = clone(r)
	change(&r)
	return r
}

func TestCheckChangeRefusesWithAReason(t *testing.T) {
	const now = 100
	many := make([]TreasurySigner, 16)
	manyAddresses := make([]string, 16)
	for i := range many {
		manyAddresses[i] = fmt.Sprintf("GMEMBER%02d", i)
		many[i] = TreasurySigner{Address: manyAddresses[i], Name: fmt.Sprintf("member %d", i)}
	}
	sixteenRules := []Rule{members()}
	for i := uint32(1); i < 16; i++ {
		sixteenRules = append(sixteenRules, with(payments(), func(r *Rule) { r.ID = i; r.Name = fmt.Sprintf("payments %d", i) }))
	}

	tests := []struct {
		name          string
		before, after []Rule
		signers       []TreasurySigner
		kind          error
		reason        string
	}{
		// 1. Something that never expires must still be able to change the rules.
		{
			name:   "1: the last rule that can change the rules is removed",
			before: []Rule{members(), payments()},
			after:  []Rule{payments()},
			kind:   ErrLockedOut,
			reason: "after this change no rule could change the rules, and the treasury could never change them again",
		},
		{
			name:   "1: the rule that changes the rules is narrowed by a spending limit",
			before: []Rule{members()},
			after:  []Rule{with(members(), func(r *Rule) { r.Other = []string{"CLIMIT"} })},
			kind:   ErrLockedOut,
			reason: "after this change no rule could change the rules, and the treasury could never change them again",
		},
		// 2. Thresholds within reach.
		{
			name:   "2: a simple threshold above the rule's signers",
			before: []Rule{members()},
			after:  []Rule{with(members(), func(r *Rule) { r.Simple = 4 })},
			kind:   ErrUnreachable,
			reason: `"members" needs 4 signatures but has only 3 signers`,
		},
		{
			name:   "2: a weighted threshold above the signers' weights",
			before: []Rule{council(2, map[string]uint32{ada: 1, bo: 1, cy: 1}, ada, bo, cy)},
			after:  []Rule{council(4, map[string]uint32{ada: 1, bo: 1, cy: 1}, ada, bo, cy)},
			kind:   ErrUnreachable,
			reason: `"council" needs a weight of 4 but its signers weigh 3 together`,
		},
		{
			name:   "2: a weight that belongs to nobody in the rule does not count",
			before: []Rule{council(2, map[string]uint32{ada: 1, bo: 1}, ada, bo)},
			after:  []Rule{council(3, map[string]uint32{ada: 1, bo: 1, dee: 5}, ada, bo)},
			kind:   ErrUnreachable,
			reason: `"council" needs a weight of 3 but its signers weigh 2 together`,
		},
		// 3. Signers removed or added with the threshold decided.
		{
			name:   "3: a signer removed under a threshold that no longer fits",
			before: []Rule{with(members(), func(r *Rule) { r.Simple = 3 })},
			after:  []Rule{with(members(), func(r *Rule) { r.Simple = 3; r.Signers = []string{ada, bo} })},
			kind:   ErrUnreachable,
			reason: `removing cy from "members" leaves it needing 3 of 2 signers: lower its threshold to 2 or less in the same change`,
		},
		{
			name:   "3: a signer removed from a weighted rule under a threshold that no longer fits",
			before: []Rule{council(3, map[string]uint32{ada: 1, bo: 1, cy: 1}, ada, bo, cy)},
			after:  []Rule{council(3, map[string]uint32{ada: 1, bo: 1}, ada, bo)},
			kind:   ErrUnreachable,
			reason: `removing cy from "council" leaves a weight of 2 against a threshold of 3: lower the threshold to 2 or less in the same change`,
		},
		{
			name:   "3: a signer added under an unchanged threshold",
			before: []Rule{members()},
			after:  []Rule{with(members(), func(r *Rule) { r.Signers = append(r.Signers, dee) })},
			kind:   ErrImplicitLowering,
			reason: `adding dee to "members" keeps its threshold at 2, so 2 of 4 would be enough where 2 of 3 was: set the threshold, or say it is kept on purpose`,
		},
		{
			name:   "3: a signer added with weight under an unchanged weighted threshold",
			before: []Rule{council(2, map[string]uint32{ada: 1, bo: 1}, ada, bo)},
			after:  []Rule{council(2, map[string]uint32{ada: 1, bo: 1, cy: 1}, ada, bo, cy)},
			kind:   ErrImplicitLowering,
			reason: `adding cy to "council" with weight keeps its threshold at 2, so less of the treasury would be enough: set the threshold, or say it is kept on purpose`,
		},
		// 4. valid_until.
		{
			name:   "4: a rule added already expired",
			before: []Rule{members()},
			after:  []Rule{members(), with(payments(), func(r *Rule) { r.Name = "budget"; r.ValidUntil = 90 })},
			kind:   ErrPastValidUntil,
			reason: `"budget" would stop at ledger 90, which is not after the current ledger 100`,
		},
		{
			name:   "4: a rule added to stop in the ledger it is written in",
			before: []Rule{members()},
			after:  []Rule{members(), with(payments(), func(r *Rule) { r.Name = "budget"; r.ValidUntil = now })},
			kind:   ErrPastValidUntil,
			reason: `"budget" would stop at ledger 100, which is not after the current ledger 100`,
		},
		{
			name:   "4: every rule that can change the rules left to expire",
			before: []Rule{members(), payments()},
			after:  []Rule{with(members(), func(r *Rule) { r.ValidUntil = 5000 }), payments()},
			kind:   ErrLockedOut,
			reason: "every rule that can change the rules would expire, the last at ledger 5000, and after that nothing could change them again: keep one that never expires",
		},
		// 5. Limits.
		{
			name:   "5: more rules than a treasury may have",
			before: []Rule{members()},
			after:  sixteenRules,
			kind:   ErrTooMany,
			reason: "a treasury may have at most 15 rules, and this change leaves 16",
		},
		{
			name:    "5: more signers than a rule may have",
			before:  []Rule{with(members(), func(r *Rule) { r.Signers = manyAddresses[:15]; r.Simple = 8 })},
			after:   []Rule{with(members(), func(r *Rule) { r.Signers = manyAddresses; r.Simple = 9 })},
			signers: many,
			kind:    ErrTooMany,
			reason:  `"members" would have 16 signers, and a rule may have at most 15`,
		},
		{
			name:   "5: more policies than a rule may have",
			before: []Rule{members(), payments()},
			after:  []Rule{members(), with(payments(), func(r *Rule) { r.Other = []string{"C1", "C2", "C3", "C4", "C5"} })},
			kind:   ErrTooMany,
			reason: `"payments" would have 6 policies, and a rule may have at most 5`,
		},
		// 6. Weighted changes that have no safe order.
		{
			name:   "6: a signer leaves a weighted rule but keeps their weight",
			before: []Rule{council(2, map[string]uint32{ada: 1, bo: 1, cy: 1}, ada, bo, cy)},
			after:  []Rule{council(2, map[string]uint32{ada: 1, bo: 1, cy: 1}, ada, bo)},
			kind:   ErrUnordered,
			reason: `cy leaves "council" but keeps a weight of 1 in its weighted threshold, which OpenZeppelin goes on counting: set that weight to 0 in the same change`,
		},
		// Shapes and names.
		{
			name:   "a rule naming somebody who does not sign for the treasury",
			before: []Rule{members()},
			after:  []Rule{with(members(), func(r *Rule) { r.Signers = append(r.Signers, "GSTRANGER"); r.Simple = 3 })},
			kind:   ErrUnknownSigner,
			reason: `"members" names GSTRANGER, who does not sign for this treasury`,
		},
		{
			name:   "a rule changing what it is for",
			before: []Rule{members(), payments()},
			after:  []Rule{members(), with(payments(), func(r *Rule) { r.Contract = "COTHER" })},
			kind:   ErrMalformed,
			reason: `"payments" cannot change what it is for: remove it and add a new rule`,
		},
		{
			name:   "a signer named twice",
			before: []Rule{members()},
			after:  []Rule{with(members(), func(r *Rule) { r.Signers = []string{ada, bo, bo} })},
			kind:   ErrMalformed,
			reason: `"members" names bo twice`,
		},
		{
			name:   "two rules with one ID",
			before: []Rule{members()},
			after:  []Rule{members(), with(payments(), func(r *Rule) { r.ID = 0 })},
			kind:   ErrMalformed,
			reason: "two rules have the ID 0",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			signers := tt.signers
			if signers == nil {
				signers = treasurySigners
			}
			err := CheckChange(tt.before, tt.after, signers, now)
			if !errors.Is(err, tt.kind) {
				t.Fatalf("CheckChange: %v, want %v", err, tt.kind)
			}
			var refused *RefusedError
			if !errors.As(err, &refused) || refused.Reason != tt.reason || err.Error() != tt.reason {
				t.Errorf("reason:\n got %q\nwant %q", err, tt.reason)
			}
		})
	}
}

func TestPlanOrdersASafeChange(t *testing.T) {
	const now = 100
	tests := []struct {
		name          string
		before, after []Rule
		want          []Step
	}{
		{
			name:   "a member leaves: the threshold comes down first, then the signer goes",
			before: []Rule{with(members(), func(r *Rule) { r.Simple = 3 })},
			after:  []Rule{with(members(), func(r *Rule) { r.Signers = []string{ada, bo} })},
			want: []Step{
				{Call: CallSetSimple, Rule: 0, Value: 2},
				{Call: CallRemoveSigner, Rule: 0, Signer: cy},
			},
		},
		{
			name:   "a member leaves a weighted rule: the threshold, then their weight, then the signer",
			before: []Rule{council(3, map[string]uint32{ada: 1, bo: 1, cy: 1}, ada, bo, cy)},
			after:  []Rule{council(2, map[string]uint32{ada: 1, bo: 1, cy: 0}, ada, bo)},
			want: []Step{
				{Call: CallSetWeighted, Rule: 0, Value: 2},
				{Call: CallSetWeight, Rule: 0, Signer: cy, Value: 0},
				{Call: CallRemoveSigner, Rule: 0, Signer: cy},
			},
		},
		{
			name:   "a member joins and the threshold goes up: the signer first, then the threshold",
			before: []Rule{members()},
			after:  []Rule{with(members(), func(r *Rule) { r.Signers = append(r.Signers, dee); r.Simple = 3 })},
			want: []Step{
				{Call: CallAddSigner, Rule: 0, Signer: dee},
				{Call: CallSetSimple, Rule: 0, Value: 3},
			},
		},
		{
			name:   "a member joins under a threshold kept on purpose",
			before: []Rule{members()},
			after:  []Rule{with(members(), func(r *Rule) { r.Signers = append(r.Signers, dee); r.KeepThreshold = true })},
			want:   []Step{{Call: CallAddSigner, Rule: 0, Signer: dee}},
		},
		{
			name:   "weights raised with the threshold: the weights first",
			before: []Rule{council(2, map[string]uint32{ada: 1, bo: 1}, ada, bo)},
			after:  []Rule{council(3, map[string]uint32{ada: 2, bo: 1}, ada, bo)},
			want: []Step{
				{Call: CallSetWeight, Rule: 0, Signer: ada, Value: 2},
				{Call: CallSetWeighted, Rule: 0, Value: 3},
			},
		},
		{
			name:   "the threshold lowered with the weights: the threshold first",
			before: []Rule{council(4, map[string]uint32{ada: 2, bo: 2}, ada, bo)},
			after:  []Rule{council(2, map[string]uint32{ada: 1, bo: 1}, ada, bo)},
			want: []Step{
				{Call: CallSetWeighted, Rule: 0, Value: 2},
				{Call: CallSetWeight, Rule: 0, Signer: ada, Value: 1},
				{Call: CallSetWeight, Rule: 0, Signer: bo, Value: 1},
			},
		},
		{
			name:   "the rule that changes the rules is replaced: the new one is added before the old one goes",
			before: []Rule{members()},
			after:  []Rule{with(members(), func(r *Rule) { r.ID = 2; r.Name = "members, again"; r.Simple = 3 })},
			want: []Step{
				{Call: CallAddRule, Rule: 2},
				{Call: CallRemoveRule, Rule: 0},
			},
		},
		{
			name:   "nothing changes",
			before: []Rule{members(), payments()},
			after:  []Rule{members(), payments()},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			steps, err := Plan(tt.before, tt.after, treasurySigners, now)
			if err != nil {
				t.Fatalf("Plan: %v", err)
			}
			if !slices.Equal(steps, tt.want) {
				t.Errorf("steps:\n got %+v\nwant %+v", steps, tt.want)
			}
		})
	}
}

// TestPlanLeavesItsInputAlone: the replay works on copies.
func TestPlanLeavesItsInputAlone(t *testing.T) {
	before := []Rule{council(3, map[string]uint32{ada: 1, bo: 1, cy: 1}, ada, bo, cy)}
	after := []Rule{council(2, map[string]uint32{ada: 1, bo: 1, cy: 0}, ada, bo)}
	if _, err := Plan(before, after, treasurySigners, 100); err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if got := before[0]; len(got.Signers) != 3 || got.Weighted.Threshold != 3 || got.Weighted.Weights[cy] != 1 {
		t.Errorf("before was changed: %+v %+v", got, got.Weighted)
	}
}
