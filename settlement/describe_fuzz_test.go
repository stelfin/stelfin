package settlement

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stellar/go-stellar-sdk/network"
	"github.com/stellar/go-stellar-sdk/txnbuild"
)

// FuzzDescribeNeverPanics: DescribeTx and DescribeFeeBump read envelopes that
// came from outside, and the hash of what they produce is what a confirmation
// binds. A panic there is a crash on attacker input; a description that is not
// the same every time is a signer approving one text and the server checking
// another.
func FuzzDescribeNeverPanics(f *testing.F) {
	files, err := filepath.Glob(filepath.Join("testdata", "describe", "*.json"))
	if err != nil || len(files) == 0 {
		f.Fatalf("no golden corpus to seed from (%v)", err)
	}
	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			f.Fatal(err)
		}
		var c struct {
			XDR string `json:"xdr"`
		}
		if err := json.Unmarshal(raw, &c); err != nil {
			f.Fatalf("%s: %v", file, err)
		}
		f.Add(c.XDR)
	}

	c, err := NewWith(&fakeHorizon{}, Config{
		HorizonURL:        "https://horizon-testnet.stellar.org",
		NetworkPassphrase: network.TestNetworkPassphrase,
	})
	if err != nil {
		f.Fatalf("client: %v", err)
	}

	// describe decodes the envelope afresh every time, so the comparison below
	// also covers decoding, not only describing.
	describe := func(envelope string) (string, bool) {
		parsed, err := txnbuild.TransactionFromXDR(envelope)
		if err != nil {
			return "", false
		}
		if tx, ok := parsed.Transaction(); ok {
			d, err := c.DescribeTx(tx)
			if err != nil {
				return "", false
			}
			return d.Canonical(), true
		}
		if fb, ok := parsed.FeeBump(); ok {
			d, err := c.DescribeFeeBump(fb)
			if err != nil {
				return "", false
			}
			return d.Canonical(), true
		}
		return "", false
	}

	f.Fuzz(func(t *testing.T, envelope string) {
		first, ok := describe(envelope)
		if !ok {
			return
		}
		second, ok := describe(envelope)
		if !ok {
			t.Fatalf("an envelope described once was refused the second time")
		}
		if first != second {
			t.Fatalf("one envelope described two ways:\n--- first ---\n%s\n--- second ---\n%s", first, second)
		}
	})
}
