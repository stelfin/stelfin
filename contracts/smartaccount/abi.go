package smartaccount

import (
	"errors"
	"fmt"
	"math/big"
	"slices"

	"github.com/stellar/go-stellar-sdk/xdr"

	abi "github.com/stelfin/stelfin/contracts/treasuryabi"
	"github.com/stelfin/stelfin/internal/money"
)

// The treasury-account contract as Go sees it: what its constructor takes, and
// what the account and its policies answer. The encoding is checked byte for
// byte against a file the contract's own tests write: see abi_test.go.

// DefaultRuleID is the rule the constructor writes for every call. The rules it
// is given are 1 and up, in their order.
const DefaultRuleID = 0

// Policies are the policy contracts a treasury's rules point at. Each is
// deployed once per network and shared.
type Policies struct {
	Bridge, Payees, Spending, Threshold string
}

// ScVal renders the policies.
func (p Policies) ScVal() (xdr.ScVal, error) {
	bridge, err := abi.Address(p.Bridge)
	if err != nil {
		return xdr.ScVal{}, err
	}
	payees, err := abi.Address(p.Payees)
	if err != nil {
		return xdr.ScVal{}, err
	}
	spending, err := abi.Address(p.Spending)
	if err != nil {
		return xdr.ScVal{}, err
	}
	threshold, err := abi.Address(p.Threshold)
	if err != nil {
		return xdr.ScVal{}, err
	}
	return abi.Struct(map[string]xdr.ScVal{
		"bridge": bridge, "payees": payees, "spending": spending, "threshold": threshold,
	}), nil
}

// Constructor renders what a treasury is created with: its members, how many of
// them anything takes, the policy contracts, and the rules AssetRules compiled.
//
// The contract's PayRule says less than a Rule can. A rule that says anything
// it has no place for is refused, and not written without it.
func Constructor(members []string, threshold uint32, policies Policies, rules []Rule) ([]xdr.ScVal, error) {
	who, err := abi.Addresses(members)
	if err != nil {
		return nil, err
	}
	at, err := policies.ScVal()
	if err != nil {
		return nil, err
	}
	encoded := make([]xdr.ScVal, len(rules))
	for i, r := range rules {
		if r.ID != uint32(i)+1 {
			return nil, refuse(ErrMalformed, "rule %q is numbered %d and would be created as %d", r.Name, r.ID, i+1)
		}
		if !sameAddresses(r.Signers, members) {
			return nil, refuse(ErrMalformed, "rule %q is not signed for by all of the treasury's members", r.Name)
		}
		if encoded[i], err = payRule(r); err != nil {
			return nil, err
		}
	}
	return []xdr.ScVal{who, abi.U32(threshold), at, abi.Vec(encoded)}, nil
}

func payRule(r Rule) (xdr.ScVal, error) {
	if r.Scope != ScopeCallContract || r.Spending == nil || r.Simple == 0 ||
		r.Weighted != nil || r.ValidUntil != 0 || len(r.Other) != 0 {
		return xdr.ScVal{}, refuse(ErrMalformed, "rule %q is not one a treasury can be created with", r.Name)
	}
	if len(r.Beyond) > 0 && r.Payees == nil {
		// The contract takes this for a list with nobody on it. It is said here
		// instead, because it is not what somebody who left it out meant.
		return xdr.ScVal{}, refuse(ErrMalformed, "rule %q pays other chains, so it has to say whom it pays on Stellar", r.Name)
	}
	asset, err := abi.Address(r.Contract)
	if err != nil {
		return xdr.ScVal{}, err
	}
	limit, err := abi.Amount(big.NewInt(int64(r.Spending.Amount)))
	if err != nil {
		return xdr.ScVal{}, err
	}
	// Option<Vec<Address>>: nothing is anybody, and an empty list is nobody.
	payees := xdr.ScVal{Type: xdr.ScValTypeScvVoid}
	if r.Payees != nil {
		if payees, err = abi.Addresses(r.Payees.Addresses); err != nil {
			return xdr.ScVal{}, err
		}
	}
	beyond := make([]xdr.ScVal, len(r.Beyond))
	for i, to := range r.Beyond {
		beyond[i] = to.ScVal()
	}
	return abi.Struct(map[string]xdr.ScVal{
		"asset": asset, "limit": limit, "payees": payees,
		"period_ledgers": abi.U32(r.Spending.PeriodLedgers), "recipients": abi.Vec(beyond), "threshold": abi.U32(r.Simple),
	}), nil
}

// Recipient is an address on another chain.
type Recipient struct {
	// Domain is Circle's number for the chain.
	Domain uint32
	// Address is as Circle's messages carry it: an EVM address in the last 20
	// bytes.
	Address [32]byte
}

// ScVal renders the recipient.
func (r Recipient) ScVal() xdr.ScVal {
	return abi.Struct(map[string]xdr.ScVal{"address": abi.Memo(r.Address), "domain": abi.U32(r.Domain)})
}

// Reach is what bridge-policy lets a rule do, apart from its limit.
type Reach struct {
	Token      string
	Threshold  uint32
	Payees     []string
	Recipients []Recipient
}

// AsReach reads what bridge-policy's get_reach returns.
func AsReach(v xdr.ScVal) (Reach, error) {
	f, err := abi.Fields(v, "payees", "recipients", "threshold", "token")
	if err != nil {
		return Reach{}, err
	}
	var out Reach
	if out.Token, err = abi.AsAddress(f["token"]); err != nil {
		return Reach{}, err
	}
	if out.Threshold, err = abi.AsU32(f["threshold"]); err != nil {
		return Reach{}, err
	}
	if out.Payees, err = abi.AsAddresses(f["payees"]); err != nil {
		return Reach{}, err
	}
	recipients, err := abi.AsVec(f["recipients"])
	if err != nil {
		return Reach{}, err
	}
	for _, item := range recipients {
		r, err := abi.Fields(item, "address", "domain")
		if err != nil {
			return Reach{}, err
		}
		var to Recipient
		if to.Domain, err = abi.AsU32(r["domain"]); err != nil {
			return Reach{}, err
		}
		if r["address"].Bytes == nil || len(*r["address"].Bytes) != len(to.Address) {
			return Reach{}, fmt.Errorf("%w: an address on another chain is not 32 bytes", abi.ErrShape)
		}
		copy(to.Address[:], *r["address"].Bytes)
		out.Recipients = append(out.Recipients, to)
	}
	return out, nil
}

// Route is the contracts payments to other chains go through. Batcher is for
// several at once.
type Route struct{ Batcher, Bridge, Messenger string }

// AsRoute reads what bridge-policy's get_route returns.
func AsRoute(v xdr.ScVal) (Route, error) {
	f, err := abi.Fields(v, "batcher", "bridge", "messenger")
	if err != nil {
		return Route{}, err
	}
	var out Route
	if out.Batcher, err = abi.AsAddress(f["batcher"]); err != nil {
		return Route{}, err
	}
	if out.Bridge, err = abi.AsAddress(f["bridge"]); err != nil {
		return Route{}, err
	}
	out.Messenger, err = abi.AsAddress(f["messenger"])
	return out, err
}

func sameAddresses(a, b []string) bool {
	a, b = slices.Clone(a), slices.Clone(b)
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(a, b)
}

// OnChainRule is a context rule as the account reports it.
type OnChainRule struct {
	ID         uint32
	Scope      Scope
	Contract   string
	Signers    []string
	Policies   []string
	ValidUntil uint32
}

// ErrUnreadableRule reports a rule of a kind stelfin does not write. The
// members can add one from elsewhere, and it is said to be there rather than
// described as something it is not.
var ErrUnreadableRule = errors.New("smartaccount: a rule of a kind this does not read")

// AsRule reads what get_context_rule returns.
func AsRule(v xdr.ScVal) (OnChainRule, error) {
	f, err := abi.Fields(v, "context_type", "id", "name", "policies", "policy_ids",
		"signer_ids", "signers", "valid_until")
	if err != nil {
		return OnChainRule{}, err
	}
	var out OnChainRule
	if out.ID, err = abi.AsU32(f["id"]); err != nil {
		return OnChainRule{}, err
	}
	kind, payload, err := abi.Variant(f["context_type"])
	if err != nil {
		return OnChainRule{}, err
	}
	switch {
	case kind == "Default" && len(payload) == 0:
		out.Scope = ScopeDefault
	case kind == "CallContract" && len(payload) == 1:
		out.Scope = ScopeCallContract
		if out.Contract, err = abi.AsAddress(payload[0]); err != nil {
			return OnChainRule{}, err
		}
	default:
		return OnChainRule{ID: out.ID}, fmt.Errorf("%w: rule %d covers %s", ErrUnreadableRule, out.ID, kind)
	}
	signers, err := abi.AsVec(f["signers"])
	if err != nil {
		return OnChainRule{}, err
	}
	for _, s := range signers {
		kind, payload, err := abi.Variant(s)
		if err != nil {
			return OnChainRule{}, err
		}
		if kind != "Delegated" || len(payload) != 1 {
			return OnChainRule{ID: out.ID}, fmt.Errorf("%w: rule %d has a signer of kind %s", ErrUnreadableRule, out.ID, kind)
		}
		address, err := abi.AsAddress(payload[0])
		if err != nil {
			return OnChainRule{}, err
		}
		out.Signers = append(out.Signers, address)
	}
	if out.Policies, err = abi.AsAddresses(f["policies"]); err != nil {
		return OnChainRule{}, err
	}
	if f["valid_until"].Type != xdr.ScValTypeScvVoid {
		if out.ValidUntil, err = abi.AsU32(f["valid_until"]); err != nil {
			return OnChainRule{}, err
		}
	}
	return out, nil
}

// Spent is a rule's limit and what it has paid out of it.
type Spent struct {
	Limit         money.Stroops
	PeriodLedgers uint32
	// InWindow is what has been paid in the window that ends at the ledger it
	// was read for.
	InWindow money.Stroops
}

// AsSpent reads what spending-policy's get_spending_limit_data returns, as it
// stands at ledger now. The contract keeps payments that have left the window
// until the next one is made, so they are left out here.
func AsSpent(v xdr.ScVal, now uint32) (Spent, error) {
	f, err := abi.Fields(v, "cached_total_spent", "period_ledgers", "spending_history", "spending_limit")
	if err != nil {
		return Spent{}, err
	}
	var out Spent
	if out.Limit, err = asStroops(f["spending_limit"]); err != nil {
		return Spent{}, err
	}
	if out.PeriodLedgers, err = abi.AsU32(f["period_ledgers"]); err != nil {
		return Spent{}, err
	}
	history, err := abi.AsVec(f["spending_history"])
	if err != nil {
		return Spent{}, err
	}
	var from uint32
	if now > out.PeriodLedgers {
		from = now - out.PeriodLedgers
	}
	for _, item := range history {
		entry, err := abi.Fields(item, "amount", "ledger_sequence")
		if err != nil {
			return Spent{}, err
		}
		at, err := abi.AsU32(entry["ledger_sequence"])
		if err != nil {
			return Spent{}, err
		}
		amount, err := asStroops(entry["amount"])
		if err != nil {
			return Spent{}, err
		}
		if at > from {
			out.InWindow += amount
		}
	}
	return out, nil
}

func asStroops(v xdr.ScVal) (money.Stroops, error) {
	n, err := abi.AsAmount(v)
	if err != nil {
		return 0, err
	}
	if !n.IsInt64() {
		return 0, fmt.Errorf("%w: %s is more than any classic asset has", abi.ErrShape, n)
	}
	return money.Stroops(n.Int64()), nil
}
