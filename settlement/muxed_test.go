package settlement

import (
	"strings"
	"testing"

	"github.com/stellar/go-stellar-sdk/txnbuild"
)

func TestAccountOf(t *testing.T) {
	for name, tc := range map[string]struct {
		address, account string
		valid            bool
	}{
		"an account":          {goldenDest, goldenDest, true},
		"a muxed address":     {goldenMuxed, goldenDest, true},
		"a mistyped muxed":    {goldenMuxed[:len(goldenMuxed)-1] + "3", goldenMuxed[:len(goldenMuxed)-1] + "3", false},
		"a contract":          {"CA3D5KRYM6CB7OWQ6TWYRR3Z4T7GNZLKERYNZGGA5SOAOPIFY6YQGAXE", "CA3D5KRYM6CB7OWQ6TWYRR3Z4T7GNZLKERYNZGGA5SOAOPIFY6YQGAXE", false},
		"nothing":             {"", "", false},
		"a name, not address": {"Mary", "Mary", false},
	} {
		if got := AccountOf(tc.address); got != tc.account {
			t.Errorf("%s: AccountOf = %q, want %q", name, got, tc.account)
		}
		if got := ValidDestination(tc.address); got != tc.valid {
			t.Errorf("%s: ValidDestination = %v, want %v", name, got, tc.valid)
		}
	}
}

// TestASignerSeesBothHalvesOfAMuxedAddress: the summary is not in the canonical
// form, so the golden corpus does not hold it to anything.
func TestASignerSeesBothHalvesOfAMuxedAddress(t *testing.T) {
	c := goldenClient(t)
	cases := goldenCases(t)
	for _, name := range []string{
		"payment_muxed", "path_payment_strict_send_muxed", "path_payment_strict_receive_muxed", "account_merge_muxed",
	} {
		d, err := c.DescribeTx(cases[name])
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if want := goldenMuxed + " (account " + goldenDest + ")"; !strings.Contains(d.Operations[0].Summary, want) {
			t.Errorf("%s: summary %q does not name both", name, d.Operations[0].Summary)
		}
	}

	ops, err := Payroll(goldenSource, []PayrollLine{{To: goldenMuxed, Asset: usdc(), Amount: 1}})
	if err != nil {
		t.Fatalf("Payroll: %v", err)
	}
	if to := ops[0].(*txnbuild.Payment).Destination; to != goldenMuxed {
		t.Errorf("a payroll line to a muxed address pays %s", to)
	}
}
