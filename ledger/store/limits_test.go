package store

import (
	"context"
	"errors"
	"testing"
)

func TestLoosens(t *testing.T) {
	old := SpendPolicy{PerPayment: 10, Daily: 100}
	for name, c := range map[string]struct {
		from, to SpendPolicy
		want     bool
	}{
		"unchanged":              {old, old, false},
		"lower":                  {old, SpendPolicy{PerPayment: 5, Daily: 50}, false},
		"set where none":         {SpendPolicy{}, old, false},
		"raised":                 {old, SpendPolicy{PerPayment: 11, Daily: 100}, true},
		"removed":                {old, SpendPolicy{PerPayment: 10}, true},
		"one down, the other up": {old, SpendPolicy{PerPayment: 5, Daily: 101}, true},
	} {
		if got := c.from.Loosens(c.to); got != c.want {
			t.Errorf("%s: Loosens = %v, want %v", name, got, c.want)
		}
	}
}

func TestTwoChangesBuiltOnOneVersionCannotBothApply(t *testing.T) {
	s := New(testPool)
	ctx := context.Background()
	tn := newTenant(t, s, "-limits-1")

	must(t, s.ChangeSpendPolicy(ctx, tn.org.ID, 0, SpendPolicy{Daily: 100}, tn.member.ID), "first")
	if err := s.ChangeSpendPolicy(ctx, tn.org.ID, 0, SpendPolicy{Daily: 900}, tn.member.ID); !errors.Is(err, ErrLimitsChanged) {
		t.Fatalf("second change on the same version: %v", err)
	}

	got, err := s.SpendPolicyOf(ctx, tn.org.ID)
	must(t, err, "read")
	version, err := s.SpendLimitVersion(ctx, tn.org.ID)
	must(t, err, "version")
	if got.Daily != 100 || version != 1 {
		t.Fatalf("daily = %d, version = %d", got.Daily, version)
	}
}
