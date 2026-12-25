package api

import (
	"context"
	"encoding/hex"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/stellar/go-stellar-sdk/keypair"
	"github.com/stellar/go-stellar-sdk/txnbuild"
	"github.com/stellar/go-stellar-sdk/xdr"

	"github.com/stelfin/stelfin/contracts/smartaccount"
	"github.com/stelfin/stelfin/contracts/treasuryabi"
	"github.com/stelfin/stelfin/ledger/store"
)

var guardPolicies = smartaccount.Policies{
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
	account, token := addressOf(t, g.guarded.Address), addressOf(t, g.xlm)
	entry, err := xdr.MarshalBase64(xdr.SorobanAuthorizationEntry{
		Credentials: xdr.SorobanCredentials{
			Type: xdr.SorobanCredentialsTypeSorobanCredentialsAddress,
			Address: &xdr.SorobanAddressCredentials{
				Address: *account.Address, Signature: xdr.ScVal{Type: xdr.ScValTypeScvVoid},
			},
		},
		RootInvocation: xdr.SorobanAuthorizedInvocation{Function: xdr.SorobanAuthorizedFunction{
			Type:       xdr.SorobanAuthorizedFunctionTypeSorobanAuthorizedFunctionTypeContractFn,
			ContractFn: &xdr.InvokeContractArgs{ContractAddress: *token.Address, FunctionName: "transfer"},
		}},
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
