package config

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func TestKnownVariablesIsExactlyWhatLoadReads(t *testing.T) {
	read := map[string]bool{}
	// Every lookup returns empty, which takes Load down every branch that
	// reads a variable before it reports the missing required ones.
	if _, err := load(func(key string) string { read[key] = true; return "" }); err == nil {
		t.Fatal("load with an empty environment succeeded; expected missing variables")
	}

	var got []string
	for name := range read {
		got = append(got, name)
	}
	slices.Sort(got)
	if !slices.Equal(got, KnownVariables) {
		t.Fatalf("KnownVariables is out of step with Load.\nLoad reads: %v\nlisted:     %v", got, KnownVariables)
	}
	if !slices.IsSorted(KnownVariables) {
		t.Fatal("KnownVariables is not sorted")
	}
}

func TestEnvExampleNamesOnlyKnownVariables(t *testing.T) {
	raw, err := os.ReadFile("../../.env.example")
	if err != nil {
		t.Fatal(err)
	}
	// An assignment, commented out or not: "STELFIN_X=" or "# STELFIN_X=".
	assignment := regexp.MustCompile(`^\s*#?\s*([A-Z][A-Z0-9_]*)=`)
	seen := 0
	for _, line := range strings.Split(string(raw), "\n") {
		m := assignment.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		seen++
		if !slices.Contains(KnownVariables, m[1]) {
			t.Errorf(".env.example sets %s, which config.Load does not read", m[1])
		}
	}
	if seen == 0 {
		t.Fatal("found no variables in .env.example; is the pattern still right?")
	}
}

func TestUnknownVariables(t *testing.T) {
	environ := []string{
		"STELFIN_MAX_DAILLY=5000",        // typo of STELFIN_MAX_DAILY
		"STELFIN_MAX_DAILY=5000",         // known
		"STELFIN_CONTRACT_CALL=false",    // typo of STELFIN_CONTRACT_CALLS
		"PATH=/usr/bin",                  // not ours
		"ANTHROPIC_API_KEY=sk-ant-x",     // known, unprefixed
		"XSTELFIN_NOT_OURS=1",            // prefix must be at the start
		"STELFIN_MAX_DAILLY=again",       // reported once
		"STELFIN_NO_EQUALS_SIGN_AT_ALL",  // malformed entry still has a name
		"STELFIN_ASSET_ISSUER=GA=B=C",    // known, value containing "="
		"STELFIN_ENTIRELY_MADE_UP=value", // far from anything known
	}
	want := []string{
		"STELFIN_CONTRACT_CALL",
		"STELFIN_ENTIRELY_MADE_UP",
		"STELFIN_MAX_DAILLY",
		"STELFIN_NO_EQUALS_SIGN_AT_ALL",
	}
	if got := UnknownVariables(environ); !slices.Equal(got, want) {
		t.Fatalf("UnknownVariables = %v, want %v", got, want)
	}
	if got := UnknownVariables(nil); len(got) != 0 {
		t.Fatalf("UnknownVariables(nil) = %v, want none", got)
	}
}

func TestClosestVariable(t *testing.T) {
	cases := []struct {
		in, want string
		ok       bool
	}{
		{"STELFIN_MAX_DAILLY", "STELFIN_MAX_DAILY", true},         // inserted letter
		{"STELFIN_CONTRACT_CALL", "STELFIN_CONTRACT_CALLS", true}, // dropped letter
		{"STELFIN_RELAYS_SEED", "STELFIN_RELAY_SEED", true},       // extra letter
		{"STELFIN_NETWROK", "STELFIN_NETWORK", true},              // transposition is two edits
		{"STELFIN_ENTIRELY_MADE_UP", "", false},                   // nothing within two
		{"STELFIN_MAX_DAILY", "STELFIN_MAX_DAILY", true},          // exact
		{"STELFIN_DISCORD_APP_ID", "", false},                     // a marketing-site name, not a typo
	}
	for _, c := range cases {
		got, ok := ClosestVariable(c.in)
		if got != c.want || ok != c.ok {
			t.Errorf("ClosestVariable(%q) = (%q, %v), want (%q, %v)", c.in, got, ok, c.want, c.ok)
		}
	}
}

func TestEditDistance(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"", "", 0},
		{"abc", "", 3},
		{"", "abc", 3},
		{"kitten", "sitting", 3},
		{"STELFIN_MAX_DAILY", "STELFIN_MAX_DAILLY", 1},
	}
	for _, c := range cases {
		if got := editDistance(c.a, c.b); got != c.want {
			t.Errorf("editDistance(%q, %q) = %d, want %d", c.a, c.b, got, c.want)
		}
	}
}
