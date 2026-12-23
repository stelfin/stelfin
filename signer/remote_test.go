package signer_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stellar/go-stellar-sdk/keypair"
	"github.com/stellar/go-stellar-sdk/network"
	"github.com/stellar/go-stellar-sdk/strkey"
	"github.com/stellar/go-stellar-sdk/txnbuild"

	"github.com/stelfin/stelfin/signer"
)

const keyVersion = "projects/p/locations/global/keyRings/r/cryptoKeys/k/cryptoKeyVersions/1"

// fakeKMS answers as Cloud KMS and the metadata server do, holding a key made
// from a Stellar seed so the result can be compared with the in-process signer.
type fakeKMS struct {
	key  ed25519.PrivateKey
	down bool
	lie  bool
}

func (f *fakeKMS) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if f.down {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	if strings.HasSuffix(r.URL.Path, "/token") {
		_, _ = io.WriteString(w, `{"access_token":"tok","expires_in":3600}`)
		return
	}
	if r.Header.Get("Authorization") != "Bearer tok" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	switch r.URL.Path {
	case "/v1/" + keyVersion + "/publicKey":
		der, _ := x509.MarshalPKIXPublicKey(f.key.Public())
		_ = json.NewEncoder(w).Encode(map[string]string{
			"pem": string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})),
		})
	case "/v1/" + keyVersion + ":asymmetricSign":
		var in struct{ Data []byte }
		_ = json.NewDecoder(r.Body).Decode(&in)
		if f.lie {
			in.Data = []byte("something else")
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"signature": ed25519.Sign(f.key, in.Data)})
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func newRemote(t *testing.T, account string) (*signer.Remote, *fakeKMS, *keypair.Full) {
	t.Helper()
	kp := keypair.MustRandom()
	raw, err := strkey.Decode(strkey.VersionByteSeed, kp.Seed())
	if err != nil {
		t.Fatal(err)
	}
	fake := &fakeKMS{key: ed25519.NewKeyFromSeed(raw)}
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	service, err := signer.NewGCPKMS(signer.GCPKMSConfig{
		KeyVersion: keyVersion, APIURL: srv.URL, MetadataHost: strings.TrimPrefix(srv.URL, "http://"),
	})
	if err != nil {
		t.Fatal(err)
	}
	remote, err := signer.NewRemote(context.Background(), service, network.TestNetworkPassphrase, account)
	if err != nil {
		t.Fatal(err)
	}
	return remote, fake, kp
}

func kmsTx(t *testing.T, source string) *txnbuild.Transaction {
	t.Helper()
	tx, err := txnbuild.NewTransaction(txnbuild.TransactionParams{
		SourceAccount: &txnbuild.SimpleAccount{AccountID: source, Sequence: 1},
		Operations: []txnbuild.Operation{&txnbuild.Payment{
			Destination: keypair.MustRandom().Address(), Amount: "1", Asset: txnbuild.NativeAsset{},
		}},
		BaseFee:       txnbuild.MinBaseFee,
		Preconditions: txnbuild.Preconditions{TimeBounds: txnbuild.NewInfiniteTimeout()},
	})
	if err != nil {
		t.Fatal(err)
	}
	return tx
}

// The same key must produce the same envelope in process and in the service.
func TestRemoteSignsAsTheLocalSignerDoes(t *testing.T) {
	ctx := context.Background()
	remote, _, kp := newRemote(t, "")
	local, err := signer.NewLocal(kp.Seed(), network.TestNetworkPassphrase, false)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := remote.Address(ctx); got != kp.Address() {
		t.Fatalf("address = %s, want %s", got, kp.Address())
	}

	tx := kmsTx(t, kp.Address())
	bump, err := txnbuild.NewFeeBumpTransaction(txnbuild.FeeBumpTransactionParams{
		Inner: kmsTx(t, keypair.MustRandom().Address()), FeeAccount: kp.Address(), BaseFee: 200,
	})
	if err != nil {
		t.Fatal(err)
	}
	for name, req := range map[string]signer.Request{
		"transaction": {Purpose: signer.PurposeSponsor, Network: network.TestNetworkPassphrase, Tx: tx},
		"fee bump":    {Purpose: signer.PurposeFeeBump, Network: network.TestNetworkPassphrase, FeeBump: bump},
	} {
		a, err := local.Sign(ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		b, err := remote.Sign(ctx, req)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var want, got string
		if req.Tx != nil {
			want, _ = a.Tx.Base64()
			got, _ = b.Tx.Base64()
		} else {
			want, _ = a.FeeBump.Base64()
			got, _ = b.FeeBump.Base64()
		}
		if got != want || !b.Complete {
			t.Errorf("%s: remote envelope differs from local", name)
		}
	}
}

// After a rotation the account is not the key's own.
func TestRemoteSignsAsAnotherAccount(t *testing.T) {
	account := keypair.MustRandom().Address()
	remote, _, kp := newRemote(t, account)
	if got, _ := remote.Address(context.Background()); got != account {
		t.Fatalf("address = %s, want %s", got, account)
	}
	signed, err := remote.Sign(context.Background(), signer.Request{
		Purpose: signer.PurposeSponsor, Network: network.TestNetworkPassphrase,
		Tx: kmsTx(t, account),
	})
	if err != nil {
		t.Fatal(err)
	}
	if hint := signed.Tx.Signatures()[0].Hint; hint != kp.Hint() {
		t.Errorf("hint names %x, want the signing key %x", hint, kp.Hint())
	}
}

func TestRemoteRefusesWhatItCannotTrust(t *testing.T) {
	remote, fake, kp := newRemote(t, "")
	req := signer.Request{
		Purpose: signer.PurposeSponsor, Network: network.TestNetworkPassphrase,
		Tx: kmsTx(t, kp.Address()),
	}
	fake.lie = true
	if _, err := remote.Sign(context.Background(), req); err == nil {
		t.Error("a signature over something else was accepted")
	}
	fake.lie, fake.down = false, true
	if _, err := remote.Sign(context.Background(), req); err == nil {
		t.Error("an unreachable service must be an error")
	}
}

type unreachable struct{}

func (unreachable) PublicKey(context.Context) (ed25519.PublicKey, error) {
	return nil, errors.New("no route")
}

func (unreachable) Sign(context.Context, []byte) ([]byte, error) { return nil, errors.New("no route") }

func TestRemoteNeedsTheKeyAtStart(t *testing.T) {
	if _, err := signer.NewRemote(context.Background(), unreachable{},
		network.TestNetworkPassphrase, ""); err == nil {
		t.Fatal("started without a public key")
	}
	if _, err := signer.NewGCPKMS(signer.GCPKMSConfig{KeyVersion: "my-key"}); err == nil {
		t.Fatal("accepted a name that is not a key version")
	}
}

func TestServiceAccountFileIsExchangedForAToken(t *testing.T) {
	var form string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			b, _ := io.ReadAll(r.Body)
			form = string(b)
			_, _ = io.WriteString(w, `{"access_token":"tok","expires_in":3600}`)
			return
		}
		_, _ = io.WriteString(w, `{"signature":"c2ln"}`)
	}))
	defer srv.Close()

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, _ := x509.MarshalPKCS8PrivateKey(key)
	raw, _ := json.Marshal(map[string]string{
		"client_email": "a@p.iam.gserviceaccount.com", "token_uri": srv.URL + "/token",
		"private_key": string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})),
	})
	path := filepath.Join(t.TempDir(), "sa.json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	service, err := signer.NewGCPKMS(signer.GCPKMSConfig{
		KeyVersion: keyVersion, APIURL: srv.URL, CredentialsFile: path,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.Sign(context.Background(), []byte("x")); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(form, "jwt-bearer") || !strings.Contains(form, "assertion=") {
		t.Errorf("token request: %s", form)
	}
}
