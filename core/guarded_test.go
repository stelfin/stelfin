package core

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/stellar/go-stellar-sdk/keypair"
	"github.com/stellar/go-stellar-sdk/txnbuild"

	"github.com/stelfin/stelfin/api"
	"github.com/stelfin/stelfin/chat"
	"github.com/stelfin/stelfin/contracts/smartaccount"
	"github.com/stelfin/stelfin/crosschain"
	"github.com/stelfin/stelfin/internal/money"
	"github.com/stelfin/stelfin/ledger/store"
)

func (f *fakeSender) TokenName(contract string) string { return contract }

func (f *fakeSender) CreateGuardedTreasury(
	ctx context.Context, scope api.Scope, p api.CreateGuardedParams,
) (*api.GuardedState, error) {
	if f.chain.refuse != nil {
		return nil, f.chain.refuse
	}
	f.chain.guarded = append(f.chain.guarded, p)
	treasury, err := f.db.AddGuardedTreasury(ctx, scope.Org, someContract(), p.Label, p.By)
	if err != nil {
		return nil, err
	}
	return &api.GuardedState{
		Treasury: treasury, Members: p.Members, Together: uint32(p.Together),
		Rules: []api.GuardedRule{{
			ID: 1, Token: "USDC", Need: 1, Signers: p.Members,
			Spent:  smartaccount.Spent{Limit: p.Alone, PeriodLedgers: smartaccount.DayLedgers},
			Listed: len(p.Payees) > 0, Payees: p.Payees,
		}},
	}, nil
}

func (f *fakeSender) GuardedTreasuryState(
	_ context.Context, _ api.Scope, treasury store.Treasury,
) (*api.GuardedState, error) {
	return &api.GuardedState{
		Treasury: treasury, Members: []string{"GADA", "GBEN"}, Together: 2, Unread: 1,
		Rules: []api.GuardedRule{{
			ID: 1, Token: "USDC", Need: 1,
			Spent: smartaccount.Spent{Limit: 5_000_000_000, PeriodLedgers: smartaccount.DayLedgers, InWindow: 1_200_000_000},
		}},
	}, f.chain.refuse
}

func (f *fakeSender) PayGuarded(
	_ context.Context, _ api.Scope, _ store.Treasury, _ store.Member, asset txnbuild.Asset, to string, amount money.Stroops,
) (*api.PreparedCall, error) {
	f.chain.paid = append(f.chain.paid, fmt.Sprintf("%s to %s native:%v", amount.Display(), to, asset.IsNative()))
	return f.prepared()
}

func (f *fakeSender) SendGuarded(
	_ context.Context, _ api.Scope, _ store.Treasury, _ store.Member, to string, amount money.Stroops,
) (*api.SentBeyond, error) {
	f.chain.paid = append(f.chain.paid, amount.Display()+" USDC to "+to)
	call, err := f.prepared()
	if err != nil {
		return nil, err
	}
	return &api.SentBeyond{PreparedCall: call, Fee: 550_000, Arrives: amount - 550_000}, nil
}

// guardedWorkspace has two approvers with wallets, and one without.
func guardedWorkspace(t *testing.T, h *harness, space string) (store.Org, []string) {
	t.Helper()
	org := setUpWorkspace(t, h, space)
	var wallets []string
	for user, role := range map[string]chat.Role{"42": chat.RoleAdmin, "50": chat.RoleApprover, "51": chat.RoleApprover} {
		id := grantRole(t, h, org, user, role)
		if user == "51" {
			continue
		}
		wallet := keypair.MustRandom().Address()
		if err := h.store.SetMemberAddress(context.Background(), org.ID, id, wallet, store.AddressLinked); err != nil {
			t.Fatalf("set address: %v", err)
		}
		wallets = append(wallets, wallet)
	}
	return org, wallets
}

func TestATreasuryWithAnAloneAmountIsCreatedWithItsRules(t *testing.T) {
	h := newHarness(t, true)
	space := nextSpace()
	_, wallets := guardedWorkspace(t, h, space)
	payee := keypair.MustRandom().Address()

	body := h.say(t, space, "create-treasury", "ops alone:500 together:2 recipients:"+payee)
	if len(h.sender.chain.guarded) != 1 || len(h.sender.chain.created) != 0 {
		t.Fatalf("created %d guarded and %d voted:\n%s", len(h.sender.chain.guarded), len(h.sender.chain.created), body)
	}
	p := h.sender.chain.guarded[0]
	if p.Label != "ops" || p.Alone != 5_000_000_000 || p.Together != 2 || len(p.Members) != 2 ||
		len(p.Payees) != 1 || p.Payees[0] != payee || p.Asset.GetCode() != "USDC" {
		t.Errorf("created with %+v", p)
	}
	mentions(t, body, append(wallets,
		"Any one of them alone may pay up to 500.00 USDC in all, over about a day, and only to:", payee,
		"takes 2 of them signing together", "1 approver(s) here had no wallet",
		"stelfin is not one of the signers")...)

	mentions(t, h.say(t, space, "treasuries", ""), "its members sign for it", "/rules shows them")
}

func TestWhatAGuardedTreasuryCannotBeIsSaid(t *testing.T) {
	h := newHarness(t, true)
	space := nextSpace()
	guardedWorkspace(t, h, space)
	for args, want := range map[string]string{
		"ops alone:500 voting:2d":  "isn't voted on, so voting:",
		"ops alone:lots":           "what one member may pay alone in a day",
		"ops alone:0":              "what one member may pay alone in a day",
		"ops alone:5 together:1":   "It is 2 or more",
		"ops alone:5 together:two": "It is 2 or more",
		"ops alone:5 together:3":   "needs 3 people to sign with, and 2 here can",
		"ops together:2":           "goes with alone:",
		"ops alone:5 asset:DOGE":   "I don't know which DOGE you mean",
	} {
		mentions(t, h.say(t, space, "create-treasury", args), want)
	}
	if n := len(h.sender.chain.guarded) + len(h.sender.chain.created); n != 0 {
		t.Errorf("%d treasuries were created", n)
	}
}

// heldByMembers is a workspace whose only treasury is a guarded one.
func heldByMembers(t *testing.T, h *harness, space string) store.Treasury {
	t.Helper()
	org, _ := guardedWorkspace(t, h, space)
	treasury, err := h.store.AddGuardedTreasury(context.Background(), org.ID, someContract(), "ops", 0)
	if err != nil {
		t.Fatalf("add treasury: %v", err)
	}
	return treasury
}

func TestAPaymentFromAGuardedTreasuryIsOneLinkToSign(t *testing.T) {
	h := newHarness(t, true)
	space := nextSpace()
	heldByMembers(t, h, space)
	to := keypair.MustRandom().Address()

	mentions(t, h.say(t, space, "pay", "12 to "+to+" asset:XLM"),
		"To pay 12.00 from ops to\n"+to, "Sign it here", "let you make this one alone")
	if got := strings.Join(h.sender.chain.paid, ";"); got != "12.00 to "+to+" native:true" {
		t.Errorf("built %q", got)
	}
	// A memo has nowhere to go, and is not dropped without a word.
	mentions(t, h.say(t, space, "pay", "12 to "+to+" for the audit"), "can't carry a memo")
	if len(h.sender.chain.paid) != 1 || len(h.sender.chain.proposed) != 0 {
		t.Errorf("built %v and proposed %v", h.sender.chain.paid, h.sender.chain.proposed)
	}
}

const onBase = "base:0x9f1b2c3d4e5f60718293a4b5c6d7e8f901234567"

func TestATreasuryCanPayAnotherChain(t *testing.T) {
	h := newHarness(t, true)
	space := nextSpace()
	guardedWorkspace(t, h, space)
	payee := keypair.MustRandom().Address()

	mentions(t, h.say(t, space, "create-treasury", "far recipients:"+onBase), "Only a treasury with alone:")
	mentions(t, h.say(t, space, "create-treasury", "far alone:500 recipients:base:0x12"), "isn't an address on Base")
	mentions(t, h.say(t, space, "create-treasury", "far alone:500 recipients:solana:0x12"), "I can send to base, arc")
	if len(h.sender.chain.guarded) != 0 {
		t.Fatalf("created %+v", h.sender.chain.guarded)
	}
	h.say(t, space, "create-treasury", "far alone:500 recipients:"+payee+","+onBase)
	p := h.sender.chain.guarded[0]
	if len(p.Payees) != 1 || p.Payees[0] != payee || len(p.Beyond) != 1 || p.Beyond[0] != onBase {
		t.Fatalf("created with %+v", p)
	}

	mentions(t, h.say(t, space, "pay", "5 to "+onBase), "To send 5.00 USDC from far to\n"+onBase,
		"cost up to 0.055 of it, so about 4.945 arrives", "Sign it here", "can't be called back")
	mentions(t, h.say(t, space, "pay", "5 to "+onBase+" asset:XLM"), "Only USDC")
	mentions(t, h.say(t, space, "pay", "5 to base:0x12"), "isn't an address on Base")
	mentions(t, h.say(t, space, "pay", "5 to "+onBase+" for lunch"), "can't carry a memo")
	if got := strings.Join(h.sender.chain.paid, ";"); got != "5.00 USDC to "+onBase {
		t.Errorf("built %q", got)
	}
	for want, refusal := range map[string]error{
		"isn't set up to pay other chains":                             api.ErrNoCrosschain,
		"no rule that lets one member pay an address on another chain": api.ErrNoRouteRule,
		"couldn't get a price":                                         fmt.Errorf("asking: %w", crosschain.ErrUnavailable),
		"I threw it away":                                              crosschain.ErrNotAsked,
	} {
		h.sender.chain.refuse = refusal
		mentions(t, h.say(t, space, "pay", "5 to "+onBase), want)
	}
}

func TestWhatTheNetworkRefusesIsSaidInWords(t *testing.T) {
	h := newHarness(t, true)
	space := nextSpace()
	heldByMembers(t, h, space)
	pay := "12 to " + keypair.MustRandom().Address()
	for want, refusal := range map[string]error{
		"more than ops lets one member pay alone":    &api.GuardRefusal{Code: api.GuardOverLimit},
		"isn't one a member of ops may pay alone":    &api.GuardRefusal{Code: api.GuardPayeeNotListed},
		"isn't one of the signers of ops":            &api.GuardRefusal{Code: api.GuardNotSigner},
		"as many separate payments as its limit can": &api.GuardRefusal{Code: api.GuardHistoryFull},
		"don't have words for (3999)":                &api.GuardRefusal{Code: 3999},
		"no rule that lets one member pay in that":   api.ErrNoGuardRule,
	} {
		h.sender.chain.refuse = refusal
		mentions(t, h.say(t, space, "pay", pay), want)
	}
	h.sender.chain.refuse = errors.New("something else")
	h.out = &fakeReplier{}
	if err := h.handle(t, message(space, "pay", pay)); err == nil {
		t.Error("an error nobody can explain was explained")
	}
}

func TestAGuardedTreasuryShowsItsRulesAndHasNoVotes(t *testing.T) {
	h := newHarness(t, true)
	space := nextSpace()
	treasury := heldByMembers(t, h, space)

	mentions(t, h.say(t, space, "rules", ""), treasury.Address, "up to 500.00 USDC in all", "to anybody",
		"Left of that now: 380.00 USDC", "takes 2 of them signing together", "1 rule(s) I didn't write")
	mentions(t, h.say(t, space, "deposit", "5"), "leaves only as its rules allow")
	mentions(t, h.say(t, space, "policy", ""), "carries its rules itself")
	mentions(t, h.say(t, space, "allow", keypair.MustRandom().Address()+" treasury:ops"), "isn't voted on")
	mentions(t, h.say(t, space, "stop", "1 treasury:ops"), "isn't voted on")
	mentions(t, h.say(t, space, "approve", "1 treasury:ops"), "has no proposals")
}
