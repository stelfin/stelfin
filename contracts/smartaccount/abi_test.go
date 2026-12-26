package smartaccount

import (
	"bytes"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stellar/go-stellar-sdk/xdr"

	"github.com/stelfin/stelfin/chat"
	"github.com/stelfin/stelfin/ledger/store"
)

const (
	abiAda   = "GDKQYYPKNOHKK6W5JVT57WZDEWHQY5IQYLZHFNXS2326H7ROC5ZU5763"
	abiBen   = "GDKPHLEWQQIGMPZDRXDPMFU7YMG6QVFJK7L2XGKXW5X56HED3GBUOFMW"
	abiAsset = "CDLZFC3SYJYDZT7K67VZ75HPJVIEUVNIXF47ZG2FB2RMQQVU2HHGCYSC"
	abiNow   = 100_000
)

var abiPolicies = Policies{
	Bridge:    "CBKBCGWRTE2LGLSJZV33GVAX5GI3ESSZLUCIZL2UTPCTWFIERJIXIFFG",
	Payees:    "CDHON2V7V53KHIIRMGOUJ3RA5W7QHICUNALT33VF6GNCQCPA26L2V4ZF",
	Spending:  "CA5KDGHNBGWEKZ5YOSJEORZMPHHJRCSO3QZCENIU4OATF6LFUSFDJQ74",
	Threshold: "CAYOUQNX5CTYZA32SF26EMH5SBPE4YMQ4WQMQTZAKSQS6Y5OBJAXRTIM",
}

// abiGolden reads the file the contract's own tests write.
func abiGolden(t *testing.T) map[string]xdr.ScVal {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "accounts", "treasury-account", "testdata", "abi.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]xdr.ScVal{}
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		name, value, _ := strings.Cut(line, "\t")
		data, err := hex.DecodeString(value)
		if err != nil {
			t.Fatal(err)
		}
		var v xdr.ScVal
		if err := xdr.SafeUnmarshal(data, &v); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		out[name] = v
	}
	return out
}

func compiled(t *testing.T, outside string, payees ...string) []Rule {
	t.Helper()
	rules := store.ApprovalRules{
		Tiers:   []store.PolicyTier{{Above: 5_000_000_000, Signers: 2, Role: chat.RoleNone}},
		Outside: outside,
	}
	for _, p := range payees {
		rules.Payees = append(rules.Payees, store.PolicyPayee{Address: p})
	}
	out, err := AssetRules(rules, []TreasurySigner{{Address: abiAda}, {Address: abiBen}}, []string{abiAsset}, 0)
	if err != nil || len(out) != 1 {
		t.Fatalf("compiled %d rules, %v", len(out), err)
	}
	return out
}

func TestACompiledPolicyIsEncodedAsTheContractEncodesIt(t *testing.T) {
	want := abiGolden(t)
	same := func(name string, got xdr.ScVal) {
		t.Helper()
		if !got.Equals(want[name]) {
			t.Errorf("%s is not encoded as the contract encodes it", name)
		}
	}
	at, err := abiPolicies.ScVal()
	if err != nil {
		t.Fatal(err)
	}
	same("policies", at)

	abroad := Recipient{Domain: 6, Address: [32]byte(bytes.Repeat([]byte{7}, 32))}
	beyond := compiled(t, store.OutsideExtra, abiBen)
	beyond[0].Beyond = []Recipient{abroad}
	reach, err := AsReach(want["reach"])
	if err != nil || reach.Token != abiAsset || reach.Threshold != 1 || !slices.Equal(reach.Payees, []string{abiBen}) ||
		!slices.Equal(reach.Recipients, []Recipient{abroad}) {
		t.Errorf("read the reach as %+v, %v", reach, err)
	}
	route, err := AsRoute(want["route"])
	if err != nil || route != (Route{
		Batcher:   "CC7ZLBD534WFN7RZRWAAIA6SR5JYX26IANGWQIEPITCTRJPB3P3FYIS5",
		Bridge:    "CBKBCGWRTE2LGLSJZV33GVAX5GI3ESSZLUCIZL2UTPCTWFIERJIXIFFG",
		Messenger: "CDNG7HXAPBWICI2E3AUBP3YZWZELJLYSB6F5CC7WLDTLTHVM74SLRTHP",
	}) {
		t.Errorf("read the route as %+v, %v", route, err)
	}

	for name, rules := range map[string][]Rule{
		"rule_beyond": beyond,
		"rule_open":   compiled(t, store.OutsideAllow),
		"rule_listed": compiled(t, store.OutsideExtra, abiBen),
	} {
		args, err := Constructor([]string{abiAda, abiBen}, 2, abiPolicies, rules)
		if err != nil {
			t.Fatal(err)
		}
		if len(args) != 4 {
			t.Fatalf("the constructor takes 4 values and is given %d", len(args))
		}
		same(name, (**args[3].Vec)[0])
	}
}

func TestARuleTheConstructorCannotSayIsRefused(t *testing.T) {
	members := []string{abiAda, abiBen}
	for name, change := range map[string]func(*Rule){
		"an expiry":         func(r *Rule) { r.ValidUntil = 9 },
		"another policy":    func(r *Rule) { r.Other = []string{abiAsset} },
		"weights":           func(r *Rule) { r.Weighted = &Weighted{Threshold: 1} },
		"no limit":          func(r *Rule) { r.Spending = nil },
		"no threshold":      func(r *Rule) { r.Simple = 0 },
		"a signer left out": func(r *Rule) { r.Signers = r.Signers[:1] },
		"another number":    func(r *Rule) { r.ID = 4 },
		"every call":        func(r *Rule) { r.Scope = ScopeDefault },
		"no list here":      func(r *Rule) { r.Beyond = []Recipient{{Domain: 6}} },
	} {
		rules := compiled(t, store.OutsideAllow)
		change(&rules[0])
		if _, err := Constructor(members, 2, abiPolicies, rules); !errors.Is(err, ErrMalformed) {
			t.Errorf("a rule with %s: %v", name, err)
		}
	}
}

func TestWhatTheAccountAnswersIsRead(t *testing.T) {
	golden := abiGolden(t)
	rule, err := AsRule(golden["context_rule"])
	if err != nil {
		t.Fatal(err)
	}
	if rule.ID != 1 || rule.Scope != ScopeCallContract || rule.Contract != abiAsset || rule.ValidUntil != 0 ||
		!slices.Equal(rule.Signers, []string{abiAda, abiBen}) ||
		!slices.Equal(rule.Policies, []string{abiPolicies.Threshold, abiPolicies.Spending}) {
		t.Errorf("read %+v", rule)
	}
	all, err := AsRule(golden["context_rule_default"])
	if err != nil || all.ID != DefaultRuleID || all.Scope != ScopeDefault || all.ValidUntil != abiNow {
		t.Errorf("read %+v, %v", all, err)
	}
	if _, err := AsRule(golden["policies"]); err == nil {
		t.Error("read a rule out of something else")
	}

	// The older payment is on the edge of the window, which is outside it.
	spent, err := AsSpent(golden["spending_limit_data"], abiNow)
	if err != nil || spent.Limit != 5_000_000_000 || spent.PeriodLedgers != DayLedgers || spent.InWindow != 7 {
		t.Errorf("read %+v, %v", spent, err)
	}
	if spent, _ := AsSpent(golden["spending_limit_data"], abiNow-1); spent.InWindow != 17 {
		t.Errorf("a ledger earlier, %+v", spent)
	}
}
