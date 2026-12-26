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
	"github.com/stelfin/stelfin/contracts/treasuryabi"
	"github.com/stelfin/stelfin/crosschain"
	"github.com/stelfin/stelfin/internal/money"
	"github.com/stelfin/stelfin/settlement"
)

// circleUSDC issues USDC on testnet, and is the only USDC the bridge carries.
const circleUSDC = "GBBD47IF6LWK7P7MDEVSCWR7DPUWV3NY3DTQEVFL4NAT4AQH3ZLLFLA5"

// TestCrosschainTreasuryEndToEnd creates a treasury that holds three assets and
// may pay an address on each of five other chains. It pays in all three, sends
// USDC to one chain and then to all five on one signature, waits for Circle to
// deliver them, and then tries to send the treasury's money somewhere else.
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
	payee, issuer := funded(t, horizon, "payee"), funded(t, horizon, "issuer")
	usdc := txnbuild.CreditAsset{Code: "USDC", Issuer: circleUSDC}
	// An asset stelfin was never told of, issued for this and worth nothing.
	voucher := txnbuild.CreditAsset{Code: "VOUCHER", Issuer: issuer.Address()}
	vouchers := voucher.Code + ":" + voucher.Issuer
	trust := func(asset txnbuild.CreditAsset) *txnbuild.ChangeTrust {
		t.Helper()
		line, err := asset.ToChangeTrustAsset()
		if err != nil {
			t.Fatal(err)
		}
		return &txnbuild.ChangeTrust{Line: line, Limit: txnbuild.MaxTrustlineLimit}
	}
	submit(t, horizon, payee, []txnbuild.Operation{trust(usdc), trust(voucher)}, payee)
	submit(t, horizon, ada, []txnbuild.Operation{trust(usdc), trust(voucher), &txnbuild.PathPaymentStrictReceive{
		SendAsset: txnbuild.NativeAsset{}, SendMax: "5000", Destination: ada.Address(), DestAsset: usdc, DestAmount: "30",
	}}, ada)
	submit(t, horizon, issuer, []txnbuild.Operation{
		&txnbuild.Payment{Destination: ada.Address(), Amount: "50", Asset: voucher},
	}, issuer)
	deployAssetContract(t, issuer, voucher)
	rec := &record{t: t, horizon: horizon}

	// Nobody has the key to any of these, on any chain.
	friends := make([]string, len(crosschain.Chains))
	for i, chain := range crosschain.Chains {
		friends[i] = chain.ID + ":" + throwaway(t)
	}
	friend, thief := friends[0], "base:"+throwaway(t)

	// ---- The rules: an allowance for each asset, and one address on each chain.

	asked := "/create-treasury ops alone:20 together:2 also:XLM=20," + vouchers + "=5 recipients:" +
		payee.Address() + "," + strings.Join(friends, ",")
	reply := chat.ask(adaID, "ada", asked)
	mustContain(t, reply, "Any one of them alone may pay up to 20.00 USDC in all, over about a day, and only to:")
	mustContain(t, reply, "Any one of them alone may pay up to 20.00 XLM in all")
	mustContain(t, reply, "Any one of them alone may pay up to 5.00 "+vouchers+" in all")
	mustContain(t, reply, friend+" (on Base)")
	treasury := regexp.MustCompile(`\bC[A-Z2-7]{55}\b`).FindString(reply)
	rec.Asked, rec.Treasury, rec.Rules = asked, treasury, reply
	t.Logf("treasury %s, under the policy at %s", treasury, policy.Instance)

	signed := func(what string, who int64, name string, by *keypair.Full, line string) {
		t.Helper()
		sent := memberCall(t, base, linkToken(t, chat.ask(who, name, line), base, "call")).send(t, base, by)
		rec.add(what, "paid", sent.Hash, "")
	}
	signed("Ada puts 25 USDC in", adaID, "ada", ada, "/deposit 25")
	signed("Ada puts 30 XLM in", adaID, "ada", ada, "/deposit 30 XLM")
	signed("Ada puts 10 VOUCHER in", adaID, "ada", ada, "/deposit 10 VOUCHER")
	mustContain(t, chat.ask(benID, "ben", "/balance"), "10.00 "+vouchers)

	// ---- One member pays in each asset here.

	signed("Ben alone pays 3 USDC to the listed address on Stellar", benID, "ben", ben, "/pay 3 to "+payee.Address())
	signed("Ben alone pays 5 XLM to the same address", benID, "ben", ben, "/pay 5 to "+payee.Address()+" asset:XLM")
	signed("Ada alone pays 2 VOUCHER to the same address", adaID, "ada", ada, "/pay 2 to "+payee.Address()+" asset:VOUCHER")

	// ---- Then USDC elsewhere: to one address, and to five at once.

	reply = chat.ask(adaID, "ada", "/pay 2 to "+friend)
	mustContain(t, reply, "To send 2.00 USDC from ops to\n"+friend)
	mustContain(t, reply, "Its rules let you make this one alone")
	one := linkToken(t, reply, base, "call")
	pay := memberCall(t, base, one)
	pay.refuse(t, base, ben, http.StatusBadRequest)
	rec.add("Ada alone sends 2 USDC to the listed address on Base", "paid", pay.send(t, base, ada).Hash, "")
	rec.arrived(delivered(t, base, one, 1))

	lines := make([]string, len(friends))
	for i, to := range friends {
		lines[i] = "2 to " + to
	}
	lines[0] = "3 to " + friend
	reply = chat.ask(adaID, "ada", "/pay "+strings.Join(lines, ", "))
	mustContain(t, reply, "To send 11.00 USDC from ops, as 5 payments:")
	mustContain(t, reply, "one signature makes all of them")
	all := linkToken(t, reply, base, "call")
	var hash string
	if chrome := os.Getenv("STELFIN_CHROME"); chrome != "" {
		// On the page, as Ada would.
		hash = signInBrowser(t, chrome, base+"/call#"+all, ada.Seed())
	} else {
		hash = memberCall(t, base, all).send(t, base, ada).Hash
	}
	rec.add("Ada alone sends 11 USDC to five addresses on five chains, on one signature", "paid", hash, "")
	rec.arrived(delivered(t, base, all, len(friends)))

	left := func() {
		t.Helper()
		rules := chat.ask(benID, "ben", "/rules")
		for _, want := range []string{"4.00 USDC", "15.00 XLM", "3.00 " + vouchers} {
			mustContain(t, rules, "Left of that now: "+want+".")
		}
	}
	left()
	mustContain(t, chat.ask(benID, "ben", "/pay 5 to "+friend), "more than ops lets one member pay alone")
	mustContain(t, chat.ask(benID, "ben", "/pay 3 to "+friend+", 3 to "+friends[1]), "more than ops lets one member pay alone")
	mustContain(t, chat.ask(benID, "ben", "/pay 2 to "+friend+", 2 to "+thief), "isn't one a member of ops may pay alone")
	mustContain(t, chat.ask(benID, "ben", "/pay 16 to "+payee.Address()+" asset:XLM"), "more than ops lets one member pay alone")

	// ---- Now without the bot, and sent whatever simulation says.

	b := newBreaker(t, treasury)
	client, err := crosschain.New(helper)
	if err != nil {
		t.Fatal(err)
	}
	sends := func(sum int64, to ...string) attempt {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		requests := make([]xdr.ScVal, len(to))
		for i, text := range to {
			recipient, err := crosschain.Parse(text)
			if err != nil {
				t.Fatal(err)
			}
			made, err := client.Prepare(ctx, treasury, recipient, money.Stroops(sum*10_000_000))
			if err != nil {
				t.Fatal(err)
			}
			requests[i] = made.Request
		}
		if len(requests) == 1 {
			return attempt{Contract: policy.Constructor["bridge"], Function: "bridge", Args: requests, Rule: 1}
		}
		return attempt{
			Contract: policy.Constructor["batcher"], Function: "batch", Rule: 1,
			Args: []xdr.ScVal{b.address(treasury), treasuryabi.Vec(requests)},
		}
	}
	xlm := func(stroops int64) attempt {
		return attempt{Contract: b.xlm, Function: "transfer", Rule: 2, Args: []xdr.ScVal{
			b.address(treasury), b.address(payee.Address()), b.amount(stroops),
		}}
	}
	members := []string{ada.Address(), ben.Address()}
	broken := func(what string, a attempt, sender *keypair.Full, signers []string, with *settlement.Simulation, code uint32) {
		t.Helper()
		rec.add(what, "refused", b.send(a, sender, signers, with, code), fmt.Sprint(code))
	}
	arc := friends[1]
	two, single := b.simulate(sends(2, friend, arc), ada, members), b.simulate(sends(2, friend), ada, members)
	// The network caps this and simulation does not, so PrepareSmartCall counts.
	t.Logf("events: %d bytes for one payment, %d for two, of %d", single.EventBytes, two.EventBytes, settlement.MaxEventBytes)
	// One payment alone returns the bridge's quote as well, and a batch nothing.
	if two.EventBytes <= single.EventBytes || two.EventBytes >= 2*single.EventBytes {
		t.Error("the events of a call are not being counted")
	}
	broken("stelfin's own server key sends the treasury's money to Base and Arc",
		sends(2, friend, arc), w.operator, []string{w.operator.Address()}, two, notASigner)
	broken("Ada alone sends to a listed address and, in the same batch, to one that is not",
		sends(2, friend, thief), ada, members, two, 4105)
	broken("Ada alone sends two payments that are each within what is left of the day's limit, and together over it",
		sends(3, friend, arc), ada, members, two, 3221)
	broken("Ada alone sends to the listed address, on another chain",
		sends(2, strings.Replace(friend, "base", "avalanche", 1)), ada, members, single, 4105)
	broken("Ada alone pays more XLM than is left of its own limit",
		xlm(160_000_000), ada, members, b.simulate(xlm(10_000_000), ada, members), 3221)

	// Nothing that was refused moved any, or used any allowance.
	left()
	balance := chat.ask(benID, "ben", "/balance")
	for _, want := range []string{"9.00 USDC", "25.00 XLM", "8.00 " + vouchers} {
		mustContain(t, balance, want)
	}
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

// delivered asks, as the page does, until every payment has arrived.
func delivered(t *testing.T, base, token string, payments int) []crosschain.Delivery {
	t.Helper()
	var at struct {
		Payments []crosschain.Delivery `json:"payments"`
	}
	for until := time.Now().Add(4 * time.Minute); time.Now().Before(until); time.Sleep(4 * time.Second) {
		call(t, "GET", base+"/v1/call/delivery", token, nil, http.StatusOK, &at)
		arrived := 0
		for _, p := range at.Payments {
			if p.State == crosschain.Failed {
				t.Fatalf("Circle could not deliver %+v", p)
			}
			if p.State == crosschain.Arrived {
				arrived++
			}
		}
		if arrived == payments {
			return at.Payments
		}
	}
	t.Fatalf("not all %d arrived: %+v", payments, at.Payments)
	return nil
}

// arrived records where the last step's money was paid out.
func (r *record) arrived(at []crosschain.Delivery) {
	last := &r.Steps[len(r.Steps)-1]
	for _, p := range at {
		last.Arrived = append(last.Arrived, arrival{Chain: p.Chain, Address: p.Address, Link: p.Link})
		r.t.Logf("arrived  on %s: %s", p.Chain, p.Link)
	}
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
