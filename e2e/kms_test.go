//go:build e2e

package e2e

import (
	"crypto/ed25519"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/stellar/go-stellar-sdk/keypair"
	"github.com/stellar/go-stellar-sdk/strkey"
)

// operatorKey says how the server under test holds the operator's key.
//
// By default it is given the seed. With E2E_FAKE_KMS=1 it is given a Cloud KMS
// key name instead, served by a stand-in in this process that holds the same
// key, so every signature the operator makes goes through the remote signer to
// testnet.
func operatorKey(t *testing.T, env map[string]string, operator *keypair.Full) {
	t.Helper()
	if os.Getenv("E2E_FAKE_KMS") == "" {
		env["STELFIN_TREASURY_SEED"] = operator.Seed()
		return
	}
	const version = "projects/e2e/locations/global/keyRings/e2e/cryptoKeys/operator/cryptoKeyVersions/1"
	seed, err := strkey.Decode(strkey.VersionByteSeed, operator.Seed())
	if err != nil {
		t.Fatal(err)
	}
	key := ed25519.NewKeyFromSeed(seed)
	signed := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/token"):
			_, _ = io.WriteString(w, `{"access_token":"e2e","expires_in":3600}`)
		case strings.HasSuffix(r.URL.Path, "/publicKey"):
			der, _ := x509.MarshalPKIXPublicKey(key.Public())
			_ = json.NewEncoder(w).Encode(map[string]string{
				"pem": string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})),
			})
		case strings.HasSuffix(r.URL.Path, ":asymmetricSign"):
			var in struct{ Data []byte }
			_ = json.NewDecoder(r.Body).Decode(&in)
			signed++
			_ = json.NewEncoder(w).Encode(map[string]any{"signature": ed25519.Sign(key, in.Data)})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(func() {
		srv.Close()
		t.Logf("the stand-in key service signed %d times", signed)
	})
	env["STELFIN_KMS_KEY"] = version
	env["STELFIN_KMS_API_URL"] = srv.URL
	env["GCE_METADATA_HOST"] = strings.TrimPrefix(srv.URL, "http://")
}
