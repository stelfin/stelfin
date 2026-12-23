package app

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"log/slog"
	"strings"
	"testing"

	"github.com/stellar/go-stellar-sdk/keypair"
	"github.com/stellar/go-stellar-sdk/network"

	"github.com/stelfin/stelfin/api/decoder"
	"github.com/stelfin/stelfin/internal/config"
	"github.com/stelfin/stelfin/internal/money"
	"github.com/stelfin/stelfin/signer"
)

func logged() (*slog.Logger, *bytes.Buffer) {
	var b bytes.Buffer
	return slog.New(slog.NewTextHandler(&b, nil)), &b
}

func TestDecoderFor(t *testing.T) {
	for name, c := range map[string]struct {
		cfg  config.Config
		says string
	}{
		"grammar":   {config.Config{Decoder: "grammar"}, "no language model is configured"},
		"anthropic": {config.Config{Decoder: "anthropic", AnthropicAPIKey: "k"}, "read by Anthropic"},
		"openai": {config.Config{
			Decoder: "openai", DecoderAPIKey: "k", DecoderModel: "m",
			DecoderBaseURL: "https://llm.example/v1",
		}, "provider=llm.example"},
	} {
		log, out := logged()
		d, err := decoderFor(&c.cfg, log)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !strings.Contains(out.String(), c.says) {
			t.Errorf("%s: logged %q", name, out)
		}
		// With no model configured the grammar is all there is, and with one it
		// still answers when the model cannot be reached.
		if d == nil {
			t.Fatalf("%s: no decoder", name)
		}
		if name != "grammar" {
			if _, bare := d.(decoder.Grammar); bare {
				t.Errorf("%s: the model was dropped", name)
			}
			cancelled, cancel := context.WithCancel(context.Background())
			cancel()
			if _, err := d.Decode(cancelled, []string{"send 5 to mum"}); err != nil {
				t.Errorf("%s: no grammar fallback: %v", name, err)
			}
		}
	}

	log, _ := logged()
	if _, err := decoderFor(&config.Config{Decoder: "openai"}, log); err == nil {
		t.Error("a compatible provider with no key or model was accepted")
	}
}

func TestProviderHost(t *testing.T) {
	for base, want := range map[string]string{
		"":                                   "api.openai.com",
		"https://api.groq.com/openai/v1":     "api.groq.com",
		"https://llm.example/secret-in-path": "llm.example",
		"://bad":                             "unknown",
		"no-host":                            "unknown",
	} {
		if got := providerHost(base); got != want {
			t.Errorf("providerHost(%q) = %q, want %q", base, got, want)
		}
	}
}

func serviceAccountKey(t *testing.T) []byte {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	out, err := json.Marshal(map[string]string{
		"type": "service_account", "client_email": "bot@example.iam.gserviceaccount.com",
		"private_key_id": "kid", "token_uri": "https://oauth2.googleapis.com/token",
		"private_key": string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})),
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestConnectorsFor(t *testing.T) {
	log, _ := logged()
	if got, err := connectorsFor(&config.Config{}, log); got != nil || err != nil {
		t.Errorf("unconfigured: %+v, %v", got, err)
	}

	got, err := connectorsFor(&config.Config{ConnectorKey: make([]byte, 32)}, log)
	if err != nil || got == nil || got.Sealer == nil || got.Egress == nil || got.Sheets != nil {
		t.Errorf("key only: %+v, %v", got, err)
	}

	got, err = connectorsFor(&config.Config{GoogleServiceAccount: serviceAccountKey(t)}, log)
	if err != nil || got == nil || got.Sheets == nil || got.Sealer != nil ||
		got.SheetsAccount != "bot@example.iam.gserviceaccount.com" {
		t.Errorf("account only: %+v, %v", got, err)
	}

	if _, err := connectorsFor(&config.Config{ConnectorKey: []byte("short")}, log); err == nil {
		t.Error("a short connector key was accepted")
	}
	if _, err := connectorsFor(&config.Config{GoogleServiceAccount: []byte("{}")}, log); err == nil {
		t.Error("a key file that is not a service account was accepted")
	}
}

func TestContractTreasuriesFor(t *testing.T) {
	operator := keypair.MustRandom()
	local, err := signer.NewLocal(operator.Seed(), network.TestNetworkPassphrase, false)
	if err != nil {
		t.Fatal(err)
	}
	log, _ := logged()
	base := config.Config{NetworkPassphrase: network.TestNetworkPassphrase}

	if got, err := contractTreasuriesFor(&base, local, operator.Address(), log); got != nil || err != nil {
		t.Errorf("no soroban: %+v, %v", got, err)
	}

	cfg := base
	cfg.SorobanRPCURL = "https://rpc.example"
	got, err := contractTreasuriesFor(&cfg, local, operator.Address(), log)
	if err != nil || got == nil || got.WasmHash == "" || got.RelayAddress != operator.Address() || got.SignRelay == nil {
		t.Fatalf("with soroban: %+v, %v", got, err)
	}

	relay := keypair.MustRandom()
	cfg.RelaySeed = relay.Seed()
	got, err = contractTreasuriesFor(&cfg, local, operator.Address(), log)
	if err != nil || got == nil || got.RelayAddress != relay.Address() {
		t.Errorf("with a relay: %+v, %v", got, err)
	}

	cfg.RelaySeed = "not a seed"
	if _, err := contractTreasuriesFor(&cfg, local, operator.Address(), log); err == nil {
		t.Error("an unreadable relay seed was accepted")
	}

	// Whether or not the code has been uploaded to the public network, starting
	// there is not an error.
	mainnet := config.Config{NetworkPassphrase: network.PublicNetworkPassphrase, SorobanRPCURL: "https://rpc.example"}
	if _, err := contractTreasuriesFor(&mainnet, local, operator.Address(), log); err != nil {
		t.Errorf("public network: %v", err)
	}
}

func TestCeilingNetworkNameAndBaseHost(t *testing.T) {
	for raw, want := range map[string]money.Stroops{"": 0, "12.5": money.MustParse("12.5"), "nonsense": 0} {
		if got := ceiling(raw); got != want {
			t.Errorf("ceiling(%q) = %s, want %s", raw, got, want)
		}
	}
	for passphrase, want := range map[string]string{
		network.TestNetworkPassphrase: "testnet", network.PublicNetworkPassphrase: "public",
	} {
		if got := networkName(&config.Config{NetworkPassphrase: passphrase}); got != want {
			t.Errorf("networkName(%q) = %q, want %q", passphrase, got, want)
		}
	}
	for base, want := range map[string]string{
		"https://stelfin.example":       "stelfin.example",
		"https://stelfin.example:8443/": "stelfin.example:8443",
		"nonsense":                      "nonsense",
	} {
		if got := baseHost(base); got != want {
			t.Errorf("baseHost(%q) = %q, want %q", base, got, want)
		}
	}
}
