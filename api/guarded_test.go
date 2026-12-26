package api

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stellar/go-stellar-sdk/keypair"
	"github.com/stellar/go-stellar-sdk/txnbuild"
	"github.com/stellar/go-stellar-sdk/xdr"

	"github.com/stelfin/stelfin/contracts/smartaccount"
	"github.com/stelfin/stelfin/contracts/treasuryabi"
	"github.com/stelfin/stelfin/crosschain"
	"github.com/stelfin/stelfin/ledger/store"
	"github.com/stelfin/stelfin/settlement"
)

var guardPolicies = smartaccount.Policies{
	Bridge:    "CDLMYAKK6ZCKYG2C3QVZTXPAQHMM4WUQ2W4LWPQ6Q6J65YL5ALXON2UE",
	Payees:    "CDHON2V7V53KHIIRMGOUJ3RA5W7QHICUNALT33VF6GNCQCPA26L2V4ZF",
	Spending:  "CA5KDGHNBGWEKZ5YOSJEORZMPHHJRCSO3QZCENIU4OATF6LFUSFDJQ74",
	Threshold: "CAYOUQNX5CTYZA32SF26EMH5SBPE4YMQ4WQMQTZAKSQS6Y5OBJAXRTIM",
}

func symbolOf(s string) xdr.ScVal {
	v := xdr.ScSymbol(s)
	return xdr.ScVal{Type: xdr.ScValTypeScvSymbol, Sym: &v}
}

func addressOf(t *testing.T, a string) xdr.ScVal {
	t.Helper()
	v, err := treasuryabi.Address(a)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// ruleValue is a context rule as an account reports it. The shape is checked
// against the contract's own encoding in contracts/smartaccount.
func ruleValue(t *testing.T, id uint32, token string, signers, policies []string) xdr.ScVal {
	t.Helper()
	kind := treasuryabi.Vec([]xdr.ScVal{symbolOf("Default")})
	if token != "" {
		kind = treasuryabi.Vec([]xdr.ScVal{symbolOf("CallContract"), addressOf(t, token)})
	}
	who := make([]xdr.ScVal, len(signers))
	for i, s := range signers {
		who[i] = treasuryabi.Vec([]xdr.ScVal{symbolOf("Delegated"), addressOf(t, s)})
	}
	at, err := treasuryabi.Addresses(policies)
	if err != nil {
		t.Fatal(err)
	}
	void := xdr.ScVal{Type: xdr.ScValTypeScvVoid}
	return treasuryabi.Struct(map[string]xdr.ScVal{
		"context_type": kind, "id": treasuryabi.U32(id), "name": void, "policies": at,
		"policy_ids": void, "signer_ids": void, "signers": treasuryabi.Vec(who), "valid_until": void,
	})
}

type guardedFixture struct {
	*daoFixture
	guarded store.Treasury
	xlm     string
	payee   string
}

// newGuardedFixture has a treasury whose one rule lets either of two members
// pay XLM alone, to one payee. Rule 1 was removed at some point.
func newGuardedFixture(t *testing.T, name string) *guardedFixture {
	t.Helper()
	f := newDaoFixture(t, name)
	f.svc.cfg.Treasuries.Guarded = &GuardedConfig{WasmHash: treasuryCode, Policies: guardPolicies}
	treasury, err := f.store.AddGuardedTreasury(context.Background(), f.scope.Org, anotherContract(), "vault", f.identity)
	if err != nil {
		t.Fatal(err)
	}
	xlm, err := f.svc.settle.AssetContract(txnbuild.NativeAsset{})
	if err != nil {
		t.Fatal(err)
	}
	g := &guardedFixture{daoFixture: f, guarded: treasury, xlm: xlm, payee: keypair.MustRandom().Address()}
	members := []string{f.wallet.Address(), keypair.MustRandom().Address()}

	raw, err := os.ReadFile("../contracts/accounts/treasury-account/testdata/abi.tsv")
	if err != nil {
		t.Fatal(err)
	}
	var spent xdr.ScVal
	for _, line := range strings.Split(string(raw), "\n") {
		if value, ok := strings.CutPrefix(line, "spending_limit_data\t"); ok {
			data, _ := hex.DecodeString(value)
			if err := xdr.SafeUnmarshal(data, &spent); err != nil {
				t.Fatal(err)
			}
		}
	}
	f.chain.answer = func(name string, args []xdr.ScVal) (xdr.ScVal, bool) {
		switch name {
		case "get_context_rules_count":
			return treasuryabi.U32(2), true
		case "get_context_rule":
			switch id := uint32(*args[0].U32); id {
			case 0:
				return ruleValue(t, id, "", members, []string{guardPolicies.Threshold}), true
			case 2:
				return ruleValue(t, id, xlm, members,
					[]string{guardPolicies.Threshold, guardPolicies.Spending, guardPolicies.Payees}), true
			}
		case "get_threshold":
			if uint32(*args[0].U32) == 0 {
				return treasuryabi.U32(2), true
			}
			return treasuryabi.U32(1), true
		case "get_spending_limit_data":
			return spent, true
		case "get_payees":
			v, err := treasuryabi.Addresses([]string{g.payee})
			return v, err == nil
		}
		return xdr.ScVal{}, false
	}
	return g
}

// transferAsks is what simulation says a payment from the treasury needs.
func (g *guardedFixture) transferAsks(t *testing.T) {
	t.Helper()
	g.asksFor(t, g.xlm, "transfer")
}

// asksFor is what simulation says a call needs the treasury to authorise, with
// others under it.
func (g *guardedFixture) asksFor(t *testing.T, contract, function string, under ...string) {
	t.Helper()
	account, token := addressOf(t, g.guarded.Address), addressOf(t, contract)
	made := func(name string) xdr.SorobanAuthorizedFunction {
		return xdr.SorobanAuthorizedFunction{
			Type:       xdr.SorobanAuthorizedFunctionTypeSorobanAuthorizedFunctionTypeContractFn,
			ContractFn: &xdr.InvokeContractArgs{ContractAddress: *token.Address, FunctionName: xdr.ScSymbol(name)},
		}
	}
	root := xdr.SorobanAuthorizedInvocation{Function: made(function)}
	for _, name := range under {
		root.SubInvocations = append(root.SubInvocations, xdr.SorobanAuthorizedInvocation{Function: made(name)})
	}
	entry, err := xdr.MarshalBase64(xdr.SorobanAuthorizationEntry{
		Credentials: xdr.SorobanCredentials{
			Type: xdr.SorobanCredentialsTypeSorobanCredentialsAddress,
			Address: &xdr.SorobanAddressCredentials{
				Address: *account.Address, Signature: xdr.ScVal{Type: xdr.ScValTypeScvVoid},
			},
		},
		RootInvocation: root,
	})
	if err != nil {
		t.Fatal(err)
	}
	g.chain.asks = []string{entry}
}

func TestAGuardedTreasurysRulesAreReadFromTheNetwork(t *testing.T) {
	g := newGuardedFixture(t, "guarded-state")
	state, err := g.svc.GuardedTreasuryState(context.Background(), g.scope, g.guarded)
	if err != nil {
		t.Fatal(err)
	}
	if state.Together != 2 || len(state.Members) != 2 || len(state.Rules) != 1 {
		t.Fatalf("read %+v", state)
	}
	r := state.Rules[0]
	if r.ID != 2 || r.Token != g.xlm || r.Need != 1 || !r.Listed || !slices.Equal(r.Payees, []string{g.payee}) ||
		r.Spent.Limit != 5_000_000_000 || r.Spent.InWindow != 7 {
		t.Errorf("read the rule as %+v", r)
	}
	// One held by votes is not one of these, whoever asks.
	if _, err := g.svc.GuardedTreasuryState(context.Background(), g.scope, g.treasury); !errors.Is(err, ErrNotContractTreasury) {
		t.Errorf("a voted treasury: %v", err)
	}
}

func TestOneMembersPaymentIsBuiltUnderTheirRule(t *testing.T) {
	g := newGuardedFixture(t, "guarded-pay")
	g.transferAsks(t)
	ctx := context.Background()

	prepared, err := g.svc.PayGuarded(ctx, g.scope, g.guarded, g.who, txnbuild.NativeAsset{}, g.payee, 120_000_000)
	if err != nil {
		t.Fatal(err)
	}
	view, err := g.svc.LoadMemberCall(ctx, g.scope, prepared.Hash)
	if err != nil {
		t.Fatal(err)
	}
	if view.Call.Function != "transfer" || view.Call.Source != g.wallet.Address() || view.Treasury.ID != g.guarded.ID ||
		view.Call.Says != "Pay 12.00 XLM to "+g.payee {
		t.Errorf("recorded %+v", view.Call)
	}

	// Refused where the rules are run, which is the second simulation.
	g.chain.refusesSigned = map[string]uint32{"transfer": 3221}
	var refusal *GuardRefusal
	if _, err := g.svc.PayGuarded(ctx, g.scope, g.guarded, g.who, txnbuild.NativeAsset{}, g.payee, 1); !errors.As(err, &refusal) ||
		refusal.Code != GuardOverLimit {
		t.Errorf("over the limit: %v", err)
	}
	// The token's own refusals are not the treasury's.
	g.chain.refusesSigned = map[string]uint32{"transfer": 10}
	var token *TokenRefusal
	if _, err := g.svc.PayGuarded(ctx, g.scope, g.guarded, g.who, txnbuild.NativeAsset{}, g.payee, 1); !errors.As(err, &token) {
		t.Errorf("not enough in it: %v", err)
	}
	g.chain.refusesSigned = nil

	if _, err := g.svc.PayGuarded(ctx, g.scope, g.guarded, g.who, g.svc.cfg.Asset, g.payee, 1); !errors.Is(err, ErrNoGuardRule) {
		t.Errorf("an asset with no rule: %v", err)
	}
	stranger := g.who
	stranger.Address = keypair.MustRandom().Address()
	if _, err := g.svc.PayGuarded(ctx, g.scope, g.guarded, stranger, txnbuild.NativeAsset{}, g.payee, 1); !errors.As(err, &refusal) ||
		refusal.Code != GuardNotSigner {
		t.Errorf("not a signer: %v", err)
	}
}

func TestAGuardedTreasuryIsCreatedAndRecorded(t *testing.T) {
	g := newGuardedFixture(t, "guarded-create")
	ctx := context.Background()
	params := CreateGuardedParams{
		Label: "till", Members: []string{g.wallet.Address(), keypair.MustRandom().Address()}, Together: 2,
		Alone: 5_000_000_000, Asset: txnbuild.NativeAsset{}, Payees: []string{g.payee}, By: g.identity,
	}
	var said *RefusalError
	for name, change := range map[string]func(*CreateGuardedParams){
		"one signature is no sharing": func(p *CreateGuardedParams) { p.Together = 1 },
		"more than there are":         func(p *CreateGuardedParams) { p.Together = 3 },
	} {
		p := params
		change(&p)
		if _, err := g.svc.CreateGuardedTreasury(ctx, g.scope, p); !errors.As(err, &said) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if g.chain.creations != 0 {
		t.Fatalf("%d were created", g.chain.creations)
	}
	// The fake creates everything at one address, which another test's
	// workspace may have.
	fresh := createdAt
	createdAt = anotherContract()
	t.Cleanup(func() { createdAt = fresh })
	state, err := g.svc.CreateGuardedTreasury(ctx, g.scope, params)
	if err != nil {
		t.Fatal(err)
	}
	if state.Treasury.Kind != store.TreasuryGuarded || state.Treasury.Address != createdAt || state.Treasury.Label != "till" {
		t.Errorf("recorded %+v", state.Treasury)
	}

	g.svc.cfg.Treasuries.Guarded = nil
	if _, err := g.svc.CreateGuardedTreasury(ctx, g.scope, params); !errors.Is(err, ErrContractTreasuriesOff) {
		t.Errorf("with its contracts not on this network: %v", err)
	}
}

const (
	farFriend = "base:0x9f1b2c3d4e5f60718293a4b5c6d7e8f901234567"
	farOther  = "base:0x1111111111111111111111111111111111111111"
	bridgeAt  = "CBKBCGWRTE2LGLSJZV33GVAX5GI3ESSZLUCIZL2UTPCTWFIERJIXIFFG"
	batcherAt = "CC7ZLBD534WFN7RZRWAAIA6SR5JYX26IANGWQIEPITCTRJPB3P3FYIS5"
)

// helperSays stands in for crosschain/helper. It answers any payment with the
// request for that payment, as its own tests check it does.
type helperSays struct {
	to       string
	delivery string
}

func (h *helperSays) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/v1/delivery/") {
		_, _ = fmt.Fprintf(w, `{"payments":[{"state":%q,"chain":"Base"}]}`, h.delivery)
		return
	}
	var ask struct{ User, Address, Amount string }
	_ = json.NewDecoder(r.Body).Decode(&ask)
	address := ask.Address
	if h.to != "" {
		address = h.to
	}
	var recipient, nobody [32]byte
	raw, _ := hex.DecodeString(strings.TrimPrefix(address, "0x"))
	copy(recipient[12:], raw)
	out := map[string]any{"domain": 6, "recipient": hex.EncodeToString(recipient[:])}
	if r.URL.Path == "/v1/prepare" {
		sum, _ := strconv.ParseInt(ask.Amount, 10, 64)
		number := func(n int64) xdr.ScVal { v, _ := treasuryabi.Amount(big.NewInt(n)); return v }
		user, _ := treasuryabi.Address(ask.User)
		deadline := xdr.Uint64(1)
		request, _ := xdr.MarshalBase64(treasuryabi.Struct(map[string]xdr.ScVal{
			"user": user, "amount": number(sum), "destination_domain": treasuryabi.U32(6),
			"mint_recipient": treasuryabi.Memo(recipient), "max_fee": number(550_000), "max_wrapper_fee": number(550_000),
			"min_finality_threshold": treasuryabi.U32(2000), "approval_expiration_ledger": treasuryabi.U32(1),
			"recipient_needs_account": treasuryabi.Bool(false), "recipient_owner": treasuryabi.Memo(nobody),
			"deadline": {Type: xdr.ScValTypeScvU64, U64: &deadline},
		}))
		out["request"], out["fee"], out["arrives"] = request, "550000", strconv.FormatInt(sum-550_000, 10)
	}
	_ = json.NewEncoder(w).Encode(out)
}

// newFarFixture has a treasury whose one rule pays other chains too.
func newFarFixture(t *testing.T, name string) (*guardedFixture, *helperSays) {
	t.Helper()
	g := newGuardedFixture(t, name)
	says := &helperSays{delivery: crosschain.Waiting}
	srv := httptest.NewServer(says)
	t.Cleanup(srv.Close)
	client, err := crosschain.New(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	g.svc.cfg.Treasuries.Guarded.Crosschain = client
	usdc, err := g.svc.settle.AssetContract(g.svc.cfg.Asset)
	if err != nil {
		t.Fatal(err)
	}
	var listed []xdr.ScVal
	for _, to := range []string{farFriend, farOther} {
		friend, err := crosschain.Parse(to)
		if err != nil {
			t.Fatal(err)
		}
		listed = append(listed, friend.ScVal())
	}
	before := g.chain.answer
	g.chain.answer = func(name string, args []xdr.ScVal) (xdr.ScVal, bool) {
		switch name {
		case "get_route":
			return treasuryabi.Struct(map[string]xdr.ScVal{
				"batcher": addressOf(t, batcherAt), "bridge": addressOf(t, bridgeAt), "messenger": addressOf(t, g.xlm),
			}), true
		case "get_usdc":
			return addressOf(t, usdc), true
		case "get_context_rule":
			if uint32(*args[0].U32) == 2 {
				return ruleValue(t, 2, "", []string{g.wallet.Address(), g.payee}, []string{guardPolicies.Bridge}), true
			}
		case "get_reach":
			payees, err := treasuryabi.Addresses([]string{g.payee})
			return treasuryabi.Struct(map[string]xdr.ScVal{
				"payees": payees, "recipients": treasuryabi.Vec(listed),
				"threshold": treasuryabi.U32(1), "token": addressOf(t, usdc),
			}), err == nil
		}
		return before(name, args)
	}
	return g, says
}

func TestAPaymentToAnotherChainIsBuiltUnderItsRule(t *testing.T) {
	g, says := newFarFixture(t, "guarded-far")
	ctx := context.Background()

	state, err := g.svc.GuardedTreasuryState(ctx, g.scope, g.guarded)
	if err != nil {
		t.Fatal(err)
	}
	if len(state.Rules) != 1 || state.Unread != 0 || !state.Rules[0].Crosses || state.Rules[0].Need != 1 ||
		len(state.Rules[0].Beyond) != 2 || crosschain.Display(state.Rules[0].Beyond[0]) != farFriend {
		t.Fatalf("read %+v", state)
	}

	g.asksFor(t, bridgeAt, "bridge", "transfer", "approve", "deposit_for_burn_with_hook")
	sent, err := g.svc.SendGuarded(ctx, g.scope, g.guarded, g.who, []Outgoing{{farFriend, 50_000_000}})
	if err != nil {
		t.Fatal(err)
	}
	view, err := g.svc.LoadMemberCall(ctx, g.scope, sent.Hash)
	if err != nil {
		t.Fatal(err)
	}
	if view.Call.Function != BridgeFunction || view.Call.Contract != bridgeAt || sent.Fee != 550_000 ||
		view.Call.Says != "Send 5.00 USDC to "+farFriend || !sent.LinkUntil.After(sent.ExpiresAt) {
		t.Errorf("recorded %+v for %+v", view.Call, sent)
	}
	// Signing has to be over before Circle's allowance runs out.
	if left := time.Until(sent.ExpiresAt); left > 5*time.Minute {
		t.Errorf("there are %s to sign in", left)
	}
	// Nothing has been sent, so there is nothing to follow.
	if _, err := g.svc.CallDelivery(ctx, g.scope, sent.Hash); !errors.Is(err, store.ErrNoMemberCall) {
		t.Errorf("following what was not sent: %v", err)
	}

	stranger := "base:0x" + strings.Repeat("5", 40)
	var unlisted *GuardRefusal
	if _, err := g.svc.SendGuarded(ctx, g.scope, g.guarded, g.who, []Outgoing{{stranger, 1}}); !errors.As(err, &unlisted) ||
		unlisted.Code != GuardPayeeNotListed {
		t.Errorf("a stranger: %v", err)
	}

	// The bridge's policy and the payee policy each say "not listed".
	g.chain.refusesSigned = map[string]uint32{"bridge": 4105}
	var refusal *GuardRefusal
	if _, err := g.svc.SendGuarded(ctx, g.scope, g.guarded, g.who, []Outgoing{{farFriend, 50_000_000}}); !errors.As(err, &refusal) ||
		refusal.Code != GuardPayeeNotListed {
		t.Errorf("not listed: %v", err)
	}
	g.chain.refusesSigned = nil

	// A call that asks the treasury for more than a payment is not built.
	g.asksFor(t, bridgeAt, "bridge", "transfer", "approve", "deposit_for_burn_with_hook", "transfer")
	if _, err := g.svc.SendGuarded(ctx, g.scope, g.guarded, g.who, []Outgoing{{farFriend, 50_000_000}}); !errors.Is(err, settlement.ErrTooManyCalls) {
		t.Errorf("a call too many: %v", err)
	}
	// Nor is one the helper made out to somebody else.
	says.to = "0x" + strings.Repeat("5", 40)
	if _, err := g.svc.SendGuarded(ctx, g.scope, g.guarded, g.who, []Outgoing{{farFriend, 50_000_000}}); !errors.Is(err, crosschain.ErrNotAsked) {
		t.Errorf("another recipient: %v", err)
	}

	g.svc.cfg.Treasuries.Guarded.Crosschain = nil
	if _, err := g.svc.SendGuarded(ctx, g.scope, g.guarded, g.who, []Outgoing{{farFriend, 1}}); !errors.Is(err, ErrNoCrosschain) {
		t.Errorf("with no helper: %v", err)
	}
}

func TestSeveralPaymentsToOtherChainsAreOneCall(t *testing.T) {
	g, _ := newFarFixture(t, "guarded-far-batch")
	ctx := context.Background()
	each := []string{"bridge", "transfer", "approve", "deposit_for_burn_with_hook"}
	g.asksFor(t, batcherAt, "batch", append(each, each...)...)
	both := []Outgoing{{farFriend, 50_000_000}, {farOther, 30_000_000}}

	sent, err := g.svc.SendGuarded(ctx, g.scope, g.guarded, g.who, both)
	if err != nil {
		t.Fatal(err)
	}
	view, err := g.svc.LoadMemberCall(ctx, g.scope, sent.Hash)
	if err != nil {
		t.Fatal(err)
	}
	if view.Call.Function != BatchFunction || view.Call.Contract != batcherAt || sent.Fee != 1_100_000 ||
		sent.Arrives != 78_900_000 || view.Call.Says != "Send 5.00 USDC to "+farFriend+", and 3.00 USDC to "+farOther {
		t.Errorf("recorded %+v for %+v", view.Call, sent)
	}

	// One call more than two payments take.
	g.asksFor(t, batcherAt, "batch", append(append(each, each...), "transfer")...)
	if _, err := g.svc.SendGuarded(ctx, g.scope, g.guarded, g.who, both); !errors.Is(err, settlement.ErrTooManyCalls) {
		t.Errorf("a call too many: %v", err)
	}
	var said *RefusalError
	for name, payments := range map[string][]Outgoing{
		"none":                  nil,
		"too many":              slices.Repeat(both, crosschain.MaxBatch),
		"the same person twice": {{farFriend, 50_000_000}, {farFriend, 30_000_000}},
	} {
		if _, err := g.svc.SendGuarded(ctx, g.scope, g.guarded, g.who, payments); !errors.As(err, &said) {
			t.Errorf("%s: %v", name, err)
		}
	}
	var unlisted *GuardRefusal
	mixed := []Outgoing{{farFriend, 50_000_000}, {"base:0x" + strings.Repeat("5", 40), 30_000_000}}
	if _, err := g.svc.SendGuarded(ctx, g.scope, g.guarded, g.who, mixed); !errors.As(err, &unlisted) {
		t.Errorf("one of them a stranger: %v", err)
	}
}

// A treasury's rules can be for assets this deployment does not deal in. The
// contract says which asset it is for, and is believed only if that asset's
// contract is the one that said it.
func TestATreasurysOtherAssetsAreNamed(t *testing.T) {
	g := newGuardedFixture(t, "guarded-assets")
	ctx := context.Background()
	euro := txnbuild.CreditAsset{Code: "EURC", Issuer: keypair.MustRandom().Address()}
	at, err := g.svc.settle.AssetContract(euro)
	if err != nil {
		t.Fatal(err)
	}
	name, before := euro.Code+":"+euro.Issuer, g.chain.answer
	g.chain.answer = func(fn string, args []xdr.ScVal) (xdr.ScVal, bool) {
		switch {
		case fn == "name":
			s := xdr.ScString(name)
			return xdr.ScVal{Type: xdr.ScValTypeScvString, Str: &s}, true
		case fn == "balance":
			v, err := treasuryabi.Amount(big.NewInt(70_000_000))
			return v, err == nil
		case fn == "get_context_rule" && uint32(*args[0].U32) == 2:
			return ruleValue(t, 2, at, []string{g.wallet.Address(), g.payee},
				[]string{guardPolicies.Threshold, guardPolicies.Spending, guardPolicies.Payees}), true
		}
		return before(fn, args)
	}

	state, err := g.svc.GuardedTreasuryState(ctx, g.scope, g.guarded)
	if err != nil {
		t.Fatal(err)
	}
	if r := state.Rules[0]; r.Name != name || !sameAsset(r.Asset, euro) {
		t.Errorf("read the rule as %+v", r)
	}
	if asset, err := g.svc.GuardedAsset(ctx, g.scope, g.guarded, "eurc"); err != nil || !sameAsset(asset, euro) {
		t.Errorf("by its code: %v, %v", asset, err)
	}
	balance, err := g.svc.contractBalance(ctx, g.guarded)
	if err != nil || !slices.ContainsFunc(balance.Lines, func(l BalanceLine) bool { return l.Asset == name }) {
		t.Errorf("the balance is %+v, %v", balance, err)
	}

	g.asksFor(t, at, "transfer")
	prepared, err := g.svc.PayGuarded(ctx, g.scope, g.guarded, g.who, euro, g.payee, 10)
	if err != nil {
		t.Fatal(err)
	}
	view, err := g.svc.LoadMemberCall(ctx, g.scope, prepared.Hash)
	if err != nil || !slices.ContainsFunc(view.Assets, func(a txnbuild.Asset) bool { return sameAsset(a, euro) }) {
		t.Errorf("the page is given %v, %v", view, err)
	}

	name = euro.Code + ":" + keypair.MustRandom().Address()
	if state, err = g.svc.GuardedTreasuryState(ctx, g.scope, g.guarded); err != nil {
		t.Fatal(err)
	}
	if r := state.Rules[0]; r.Asset != nil || r.Name != "token "+at {
		t.Errorf("a contract that calls itself something else is %+v", r)
	}
}

func TestATreasuryIsCreatedToPayAnotherChain(t *testing.T) {
	g, _ := newFarFixture(t, "guarded-far-create")
	ctx := context.Background()
	params := CreateGuardedParams{
		Label: "far", Members: []string{g.wallet.Address(), keypair.MustRandom().Address()}, Together: 2,
		Alone: 5_000_000_000, Asset: g.svc.cfg.Asset, Beyond: []string{farFriend}, By: g.identity,
	}
	var said *RefusalError
	for name, change := range map[string]func(*CreateGuardedParams){
		"in something the bridge does not carry": func(p *CreateGuardedParams) { p.Asset = txnbuild.NativeAsset{} },
		"to the same one twice":                  func(p *CreateGuardedParams) { p.Beyond = []string{farFriend, farFriend} },
		"with another asset, and nobody to pay it to": func(p *CreateGuardedParams) {
			p.Also = []Allowance{{txnbuild.NativeAsset{}, 5}}
		},
		"with two allowances in one asset": func(p *CreateGuardedParams) {
			p.Payees, p.Also = []string{g.payee}, []Allowance{{g.svc.cfg.Asset, 5}}
		},
	} {
		p := params
		change(&p)
		if _, err := g.svc.CreateGuardedTreasury(ctx, g.scope, p); !errors.As(err, &said) {
			t.Errorf("%s: %v", name, err)
		}
	}
	fresh := createdAt
	createdAt = anotherContract()
	t.Cleanup(func() { createdAt = fresh })
	if _, err := g.svc.CreateGuardedTreasury(ctx, g.scope, params); err != nil {
		t.Fatal(err)
	}

	createdAt = anotherContract()
	params.Label, params.Payees, params.Also = "both", []string{g.payee}, []Allowance{{txnbuild.NativeAsset{}, 1_000_000_000}}
	if _, err := g.svc.CreateGuardedTreasury(ctx, g.scope, params); err != nil {
		t.Errorf("with another asset: %v", err)
	}

	g.svc.cfg.Treasuries.Guarded.Crosschain = nil
	if _, err := g.svc.CreateGuardedTreasury(ctx, g.scope, params); !errors.Is(err, ErrNoCrosschain) {
		t.Errorf("with no helper: %v", err)
	}
}
