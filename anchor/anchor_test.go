package anchor_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stellar/go-stellar-sdk/keypair"
	"github.com/stellar/go-stellar-sdk/network"
	"github.com/stellar/go-stellar-sdk/txnbuild"

	"github.com/stelfin/stelfin/anchor"
)

// fake is an anchor. challenge, when set, replaces the honest SEP-10 one.
type fake struct {
	srv       *httptest.Server
	key       *keypair.Full
	challenge func(account string) string
}

func newFake(t *testing.T) *fake {
	f := &fake{key: keypair.MustRandom()}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u := f.srv.URL
		switch {
		case r.URL.Path == "/.well-known/stellar.toml":
			_, _ = io.WriteString(w, "SIGNING_KEY = \""+f.key.Address()+"\"\n"+
				"WEB_AUTH_ENDPOINT = \""+u+"/auth\"\nTRANSFER_SERVER_SEP0024 = \""+u+"/sep24\"\n"+
				"ANCHOR_QUOTE_SERVER = \""+u+"/sep38\"\n[[CURRENCIES]]\ncode = \"USDC\"\n")
		case r.URL.Path == "/auth" && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]string{"transaction": f.challenge(r.URL.Query().Get("account"))})
		case r.URL.Path == "/auth":
			_, _ = io.WriteString(w, `{"token":"tok"}`)
		case r.Header.Get("Authorization") != "Bearer tok":
			w.WriteHeader(http.StatusForbidden)
		case r.URL.Path == "/sep24/transaction":
			_, _ = io.WriteString(w, `{"transaction":{"id":"`+r.URL.Query().Get("id")+`","status":"completed"}}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(f.srv.Close)
	host := f.srv.Listener.Addr().String()
	f.challenge = func(account string) string {
		tx, err := txnbuild.BuildChallengeTx(f.key.Seed(), account, host, host,
			network.TestNetworkPassphrase, time.Minute, nil)
		if err != nil {
			t.Fatal(err)
		}
		out, _ := tx.Base64()
		return out
	}
	return f
}

func client(t *testing.T, f *fake, signed *int) *anchor.Client {
	t.Helper()
	kp := keypair.MustRandom()
	c, err := anchor.New(anchor.Config{
		Domain: f.srv.URL, Currency: "iso4217:USD", NetworkPassphrase: network.TestNetworkPassphrase, Account: kp.Address(),
		Sign: func(tx *txnbuild.Transaction) (*txnbuild.Transaction, error) {
			*signed++
			return tx.Sign(network.TestNetworkPassphrase, kp)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestSignsInOnceAndReads(t *testing.T) {
	signed := 0
	c := client(t, newFake(t), &signed)
	for range 2 {
		w, err := c.Withdrawal(t.Context(), "abc")
		if err != nil || w.Status != anchor.StatusCompleted {
			t.Fatalf("%+v %v", w, err)
		}
	}
	if signed != 1 {
		t.Errorf("signed %d challenges, want 1", signed)
	}
}

// The key that answers challenges also pays fees: an anchor that sends a real
// transaction in place of one must get nothing signed.
func TestAPaymentOfferedAsAChallengeIsNotSigned(t *testing.T) {
	f := newFake(t)
	f.challenge = func(account string) string {
		tx, err := txnbuild.NewTransaction(txnbuild.TransactionParams{
			SourceAccount: &txnbuild.SimpleAccount{AccountID: account, Sequence: 41},
			Operations: []txnbuild.Operation{&txnbuild.Payment{
				Destination: f.key.Address(), Amount: "1000", Asset: txnbuild.NativeAsset{},
			}},
			BaseFee:              txnbuild.MinBaseFee,
			IncrementSequenceNum: true,
			Preconditions:        txnbuild.Preconditions{TimeBounds: txnbuild.NewTimeout(60)},
		})
		if err != nil {
			t.Fatal(err)
		}
		tx, err = tx.Sign(network.TestNetworkPassphrase, f.key)
		if err != nil {
			t.Fatal(err)
		}
		out, _ := tx.Base64()
		return out
	}
	signed := 0
	if _, err := client(t, f, &signed).Withdrawal(t.Context(), "abc"); err == nil || signed != 0 {
		t.Fatalf("err = %v, signed %d", err, signed)
	}
}
