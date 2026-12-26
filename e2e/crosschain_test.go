//go:build e2e

package e2e

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stellar/go-stellar-sdk/clients/horizonclient"
	"github.com/stellar/go-stellar-sdk/keypair"
	"github.com/stellar/go-stellar-sdk/txnbuild"
	"github.com/stellar/go-stellar-sdk/xdr"

	"github.com/stelfin/stelfin/contracts"
	"github.com/stelfin/stelfin/crosschain"
	"github.com/stelfin/stelfin/internal/money"
)

// circleUSDC issues USDC on testnet, and is the only USDC the bridge carries.
const circleUSDC = "GBBD47IF6LWK7P7MDEVSCWR7DPUWV3NY3DTQEVFL4NAT4AQH3ZLLFLA5"

// TestCrosschainTreasuryEndToEnd creates a treasury that may pay one address on
// Base, sends it USDC on one member's signature, waits for Circle to deliver
// it, and then tries to send the treasury's money somewhere else.
//
// It needs Node and crosschain/helper's packages, and `make demo-crosschain`
// sees to both.
func TestCrosschainTreasuryEndToEnd(t *testing.T) {
	if _, err := os.Stat("../crosschain/helper/node_modules"); err != nil {
		t.Skip("crosschain/helper has no packages installed: make demo-crosschain installs them")
	}
	horizon := &horizonclient.Client{HorizonURL: horizonURL, HTTP: &http.Client{Timeout: 60 * time.Second}}
	policy, err := contracts.Lookup(contracts.BridgePolicy, contracts.Testnet)
	if err != nil {
		t.Fatal(err)
	}
	helper := startHelper(t)
	w := newGuardedWorkspace(t, horizon, circleUSDC, map[string]string{"STELFIN_CROSSCHAIN_URL": helper})
	chat, base, ada, ben := w.chat, w.base, w.ada, w.ben
	payee := funded(t, horizon, "payee")
	usdc := txnbuild.CreditAsset{Code: "USDC", Issuer: circleUSDC}
	line, err := usdc.ToChangeTrustAsset()
	if err != nil {
		t.Fatal(err)
	}
	trust := &txnbuild.ChangeTrust{Line: line, Limit: txnbuild.MaxTrustlineLimit}
	submit(t, horizon, payee, []txnbuild.Operation{trust}, payee)
	submit(t, horizon, ada, []txnbuild.Operation{trust, &txnbuild.PathPaymentStrictReceive{
		SendAsset: txnbuild.NativeAsset{}, SendMax: "9000", Destination: ada.Address(), DestAsset: usdc, DestAmount: "20",
	}}, ada)
	rec := &record{t: t, horizon: horizon}

	// Nobody has the key to either of these, on any chain.
	friend, thief := "base:"+throwaway(t), "base:"+throwaway(t)

	// ---- The rules: one allowance, for one address here and one on Base.

	asked := "/create-treasury ops alone:12 together:2 recipients:" + payee.Address() + "," + friend
	reply := chat.ask(adaID, "ada", asked)
	mustContain(t, reply, "Any one of them alone may pay up to 12.00 USDC in all, over about a day, and only to:")
	mustContain(t, reply, friend+" (on Base)")
	treasury := regexp.MustCompile(`\bC[A-Z2-7]{55}\b`).FindString(reply)
	rec.Asked, rec.Treasury, rec.Rules = asked, treasury, reply
	t.Logf("treasury %s, under the policy at %s", treasury, policy.Instance)

	reply = chat.ask(adaID, "ada", "/deposit 18")
	sent := memberCall(t, base, linkToken(t, reply, base, "call")).send(t, base, ada)
	rec.add("Ada puts 18 USDC in", "paid", sent.Hash, "")

	// ---- One member pays here, and then on Base, out of the one allowance.

	reply = chat.ask(benID, "ben", "/pay 3 to "+payee.Address())
	sent = memberCall(t, base, linkToken(t, reply, base, "call")).send(t, base, ben)
	rec.add("Ben alone pays 3 USDC to the listed address on Stellar", "paid", sent.Hash, "")

	reply = chat.ask(adaID, "ada", "/pay 5 to "+friend)
	mustContain(t, reply, "To send 5.00 USDC from ops to\n"+friend)
	mustContain(t, reply, "Its rules let you make this one alone")
	token := linkToken(t, reply, base, "call")
	pay := memberCall(t, base, token)
	pay.refuse(t, base, ben, http.StatusBadRequest)
	if chrome := os.Getenv("STELFIN_CHROME"); chrome != "" {
		// On the page, as Ada would.
		sent.Hash = signInBrowser(t, chrome, base+"/call#"+token, ada.Seed())
	} else {
		sent = pay.send(t, base, ada)
	}
	rec.add("Ada alone sends 5 USDC to the listed address on Base", "paid", sent.Hash, "")
	at := delivered(t, base, token)
	rec.Steps[len(rec.Steps)-1].Arrived = at.Link
	t.Logf("arrived  %s", at.Link)

	mustContain(t, chat.ask(benID, "ben", "/rules"), "Left of that now: 4.00 USDC.")
	mustContain(t, chat.ask(benID, "ben", "/pay 5 to "+friend), "more than ops lets one member pay alone")
	mustContain(t, chat.ask(benID, "ben", "/pay 2 to "+thief), "isn't one a member of ops may pay alone")
	mustContain(t, chat.ask(benID, "ben", "/pay 2 to "+strings.Replace(friend, "base", "avalanche", 1)), "isn't one a member of ops may pay alone")

	// ---- Now without the bot, and sent whatever simulation says.

	b := newBreaker(t, treasury)
	client, err := crosschain.New(helper)
	if err != nil {
		t.Fatal(err)
	}
	sends := func(to string, usdc int64) attempt {
		t.Helper()
		recipient, err := crosschain.Parse(to)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		made, err := client.Prepare(ctx, treasury, recipient, money.Stroops(usdc*10_000_000))
		if err != nil {
			t.Fatal(err)
		}
		return attempt{Contract: policy.Constructor["bridge"], Function: "bridge", Args: []xdr.ScVal{made.Request}, Rule: 1}
	}
	members := []string{ada.Address(), ben.Address()}
	allowed := b.simulate(sends(friend, 2), ada, members)
	broken := func(what string, a attempt, sender *keypair.Full, signers []string, code uint32) {
		t.Helper()
		rec.add(what, "refused", b.send(a, sender, signers, allowed, code), fmt.Sprint(code))
	}
	broken("stelfin's own server key sends the treasury's money to Base",
		sends(friend, 2), w.operator, []string{w.operator.Address()}, notASigner)
	broken("Ada alone sends to an address on Base that is not listed", sends(thief, 2), ada, members, 4105)
	broken("Ada alone sends to the listed address, on another chain",
		sends(strings.Replace(friend, "base", "avalanche", 1), 5), ada, members, 4105)
	broken("Ada alone sends the listed address more than is left of the day's limit", sends(friend, 5), ada, members, 3221)

	// Eighteen in, three and five out, and nothing that was refused moved any.
	mustContain(t, chat.ask(benID, "ben", "/rules"), "Left of that now: 4.00 USDC.")
	mustContain(t, chat.ask(benID, "ben", "/balance"), "10.00 USDC")
	rec.write()
}

// startHelper runs crosschain/helper and says where it answers.
func startHelper(t *testing.T) string {
	t.Helper()
	at := fmt.Sprintf("127.0.0.1:%d", freePort(t))
	cmd := exec.Command("node", "main.mjs")
	cmd.Dir, cmd.Env = "../crosschain/helper", append(os.Environ(), "HELPER_ADDR="+at)
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	for attempt := 0; attempt < 50; attempt++ {
		if res, err := http.Get("http://" + at + "/healthz"); err == nil {
			_ = res.Body.Close()
			return "http://" + at
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatal("the helper did not start")
	return ""
}

// signInBrowser signs a payment on its page in headless Chrome, waits there for
// it to arrive, and says which transaction it was.
func signInBrowser(t *testing.T, chrome, link, seed string) string {
	t.Helper()
	port := fmt.Sprint(freePort(t))
	browser := exec.Command(chrome, "--headless=new", "--remote-debugging-port="+port,
		"--user-data-dir="+t.TempDir(), "--no-first-run", "--window-size=900,1400", "about:blank")
	if err := browser.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = browser.Process.Kill(); _ = browser.Wait() }()
	walk := exec.Command("node", "browser/send.mjs", link, seed)
	walk.Env = append(os.Environ(), "DEVTOOLS_PORT="+port)
	out, err := walk.CombinedOutput()
	t.Logf("in the browser:\n%s", out)
	if err != nil {
		t.Fatal(err)
	}
	found := regexp.MustCompile(`/tx/([0-9a-f]{64})`).FindSubmatch(out)
	if found == nil {
		t.Fatal("the page links to no transaction")
	}
	return string(found[1])
}

// delivered asks, as the page does, until the payment has arrived.
func delivered(t *testing.T, base, token string) crosschain.Delivery {
	t.Helper()
	var at crosschain.Delivery
	for until := time.Now().Add(4 * time.Minute); time.Now().Before(until); time.Sleep(4 * time.Second) {
		call(t, "GET", base+"/v1/call/delivery", token, nil, http.StatusOK, &at)
		if at.State == crosschain.Arrived {
			return at
		}
		if at.State == crosschain.Failed {
			break
		}
	}
	t.Fatalf("the payment did not arrive: %+v", at)
	return at
}

// throwaway is an address on another chain that nobody has the key to.
func throwaway(t *testing.T) string {
	t.Helper()
	raw := make([]byte, 20)
	if _, err := rand.Read(raw); err != nil {
		t.Fatal(err)
	}
	return "0x" + hex.EncodeToString(raw)
}
