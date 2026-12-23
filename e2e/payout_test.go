//go:build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stellar/go-stellar-sdk/clients/horizonclient"
	"github.com/stellar/go-stellar-sdk/keypair"
	"github.com/stellar/go-stellar-sdk/txnbuild"

	"github.com/stelfin/stelfin/internal/pgtest"
)

// Testnet's reference anchor, and the two servers behind its form.
const (
	testAnchor       = "testanchor.stellar.org"
	testAnchorForm   = "https://anchor-reference-server-testanchor.stellar.org"
	testAnchorIssuer = "GBBD47IF6LWK7P7MDEVSCWR7DPUWV3NY3DTQEVFL4NAT4AQH3ZLLFLA5"
)

// fillAnchorForm does what the person does on the anchor's page, with made-up
// bank details. It is particular to the reference anchor.
func fillAnchorForm(t *testing.T, link string) {
	t.Helper()
	u, err := url.Parse(link)
	if err != nil {
		t.Fatal(err)
	}
	var session struct {
		SessionID string `json:"sessionId"`
	}
	post := func(path, token, body string) {
		req, err := http.NewRequest(http.MethodPost, testAnchorForm+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		res, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
		if err != nil {
			t.Fatalf("anchor form %s: %v", path, err)
		}
		defer func() { _ = res.Body.Close() }()
		raw, _ := io.ReadAll(res.Body)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("anchor form %s: %d %s", path, res.StatusCode, raw)
		}
		if err := json.Unmarshal(raw, &session); err != nil {
			t.Fatalf("anchor form %s: %v", path, err)
		}
	}
	post("/start", u.Query().Get("token"), "")
	post("/submit", session.SessionID, `{"amount":"5","name":"Test","surname":"Supplier",`+
		`"email":"supplier@example.com","bank":"011000015","account":"000123456789"}`)
}

func TestBankPayoutEndToEnd(t *testing.T) {
	horizon := &horizonclient.Client{HorizonURL: horizonURL, HTTP: &http.Client{Timeout: 60 * time.Second}}
	operator := funded(t, horizon, "operator")
	treasury := funded(t, horizon, "treasury")
	ada := keypair.MustRandom()
	webAuth := keypair.MustRandom()

	// The anchor takes testnet USDC, which is bought on the exchange.
	usdc := txnbuild.CreditAsset{Code: "USDC", Issuer: testAnchorIssuer}
	one := txnbuild.Threshold(1)
	submit(t, horizon, treasury, []txnbuild.Operation{
		&txnbuild.ChangeTrust{Line: usdc.MustToChangeTrustAsset()},
		&txnbuild.PathPaymentStrictReceive{
			SendAsset: txnbuild.NativeAsset{}, SendMax: "1000",
			Destination: treasury.Address(), DestAsset: usdc, DestAmount: "10",
		},
		&txnbuild.SetOptions{
			Signer:       &txnbuild.Signer{Address: ada.Address(), Weight: 1},
			MasterWeight: &one, LowThreshold: &one, MediumThreshold: &one, HighThreshold: &one,
		},
	}, treasury)

	db, err := pgtest.Start(freePort(t), func(string) error { return nil })
	if err != nil {
		t.Fatalf("start postgres: %v", err)
	}
	t.Cleanup(func() { _ = db.Stop() })
	telegram := newFakeTelegram(t)
	port := freePort(t)
	base := fmt.Sprintf("http://localhost:%d", port)
	startServer(t, base, map[string]string{
		"STELFIN_HTTP_ADDR":               fmt.Sprintf("127.0.0.1:%d", port),
		"STELFIN_BASE_URL":                base,
		"STELFIN_DATABASE_URL":            db.DSN,
		"STELFIN_NETWORK":                 "testnet",
		"STELFIN_HORIZON_URL":             horizonURL,
		"STELFIN_TREASURY_SEED":           operator.Seed(),
		"STELFIN_WEBAUTH_SEED":            webAuth.Seed(),
		"STELFIN_ASSET_CODE":              "USDC",
		"STELFIN_ASSET_ISSUER":            testAnchorIssuer,
		"STELFIN_CONFIRM_TOKEN_SECRET":    confirmSecret,
		"STELFIN_TELEGRAM_BOT_TOKEN":      botToken,
		"STELFIN_TELEGRAM_WEBHOOK_SECRET": webhookSecret,
		"STELFIN_TELEGRAM_API_URL":        telegram.URL,
		"STELFIN_ANCHOR_DOMAIN":           testAnchor,
		"STELFIN_ANCHOR_CURRENCY":         "iso4217:USD",
		"STELFIN_ANCHOR_DELIVERY_METHOD":  "WIRE",
		"STELFIN_ANCHOR_COUNTRY":          "US",
		"STELFIN_SHUTDOWN_GRACE":          "5s",
	})
	chat := &group{t: t, base: base, telegram: telegram}

	mustContain(t, chat.ask(adaID, "ada", "/setup Acme DAO"), "Acme DAO")
	token := linkToken(t, chat.ask(adaID, "ada", "/link-treasury "+treasury.Address()), base, "link")
	var challenge struct {
		XDR string `json:"xdr"`
	}
	call(t, "GET", base+"/v1/link", token, nil, http.StatusOK, &challenge)
	call(t, "POST", base+"/v1/link/submit", token,
		map[string]string{"signed_xdr": sign(t, challenge.XDR, ada), "label": "ops"}, http.StatusOK, nil)

	reply := chat.ask(adaID, "ada", "/payout 5")
	link := regexp.MustCompile(`https://anchor-ref-ui\S+`).FindString(reply)
	if link == "" {
		t.Fatalf("no anchor link in: %s", reply)
	}
	fillAnchorForm(t, link)

	// The anchor takes a moment to be ready for the money.
	for i := 0; ; i++ {
		reply = chat.ask(adaID, "ada", "/payout #1")
		if strings.Contains(reply, "Proposal #1") {
			break
		}
		if i == 20 {
			t.Fatalf("never proposed: %s", reply)
		}
		time.Sleep(3 * time.Second)
	}
	t.Log(reply)
	mustContain(t, reply, "Payee receives:")
	mustContain(t, reply, "Quoted rate:")

	approve := linkToken(t, reply, base, "approve")
	var proposal struct {
		XDR    string         `json:"xdr"`
		Ready  bool           `json:"ready"`
		Payout map[string]any `json:"payout"`
	}
	call(t, "GET", base+"/v1/proposal", approve, nil, http.StatusOK, &proposal)
	if proposal.Payout["receives"] == "" || proposal.Payout["rate"] == "" {
		t.Fatalf("the signing page is not given the quote: %v", proposal.Payout)
	}
	call(t, "POST", base+"/v1/proposal/approve", approve,
		map[string]string{"signed_xdr": sign(t, proposal.XDR, ada)}, http.StatusOK, &proposal)
	mustContain(t, chat.ask(adaID, "ada", "/execute 1"), "on chain")

	// The anchor sees the payment by its memo and pays the bank. The server
	// reports it in the chat without being asked.
	deadline := time.Now().Add(5 * time.Minute)
	for {
		message := telegram.next(t, adaID)
		t.Log(message)
		if strings.Contains(message, "is complete") {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the anchor's completion was never reported")
		}
	}
}
