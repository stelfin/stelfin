package api

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"slices"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/stellar/go-stellar-sdk/clients/horizonclient"
	"github.com/stellar/go-stellar-sdk/strkey"
	"github.com/stellar/go-stellar-sdk/txnbuild"
	"github.com/stellar/go-stellar-sdk/xdr"

	"github.com/stelfin/stelfin/contracts/smartaccount"
	"github.com/stelfin/stelfin/contracts/treasuryabi"
	"github.com/stelfin/stelfin/crosschain"
	"github.com/stelfin/stelfin/internal/money"
	"github.com/stelfin/stelfin/ledger/store"
	"github.com/stelfin/stelfin/settlement"
)

// Guarded treasuries: held by a smart account (contracts/accounts), whose own
// rules say what one member may pay alone and what takes several.
//
// The rules a workspace agrees for a classic treasury are stelfin's to apply,
// and the network does not know them. These are the network's to apply. The
// server that creates the account and relays its payments is not one of its
// signers, so there is nothing it could send that the account would accept.

// GuardedConfig is what a guarded treasury runs.
type GuardedConfig struct {
	// WasmHash is the account's code.
	WasmHash string
	// Policies are the shared policy contracts its rules point at.
	Policies smartaccount.Policies
	// PolicyCode are the hashes of the code those run, to keep alive.
	PolicyCode []string
	// Crosschain asks the helper for what a payment to another chain needs. Nil
	// where there is none, and then no treasury can be given one to pay.
	Crosschain *crosschain.Client
}

// GuardCode is a refusal by the smart account or one of its policies.
type GuardCode uint32

// The refusals a payment meets. The first two are the rules doing their job.
// Numbered by the contracts: spending_limit.rs and simple_threshold.rs in
// OpenZeppelin stellar-accounts 0.8.0, and payee-policy/src/lib.rs here.
const (
	GuardOverLimit      GuardCode = 3221
	GuardPayeeNotListed GuardCode = 4005
	GuardNotSigner      GuardCode = 3202
	GuardHistoryFull    GuardCode = 3224
	// bridge-policy's own.
	GuardNotListed GuardCode = 4105
	GuardTooFew    GuardCode = 4106
)

// GuardRefusal is a treasury's own rules saying no, in simulation, before
// anybody was asked to sign.
type GuardRefusal struct{ Code GuardCode }

func (e *GuardRefusal) Error() string {
	return fmt.Sprintf("api: the treasury's rules refused it (code %d)", e.Code)
}

// ErrNoCrosschain reports a deployment that cannot pay other chains.
var ErrNoCrosschain = errors.New("api: payments to other chains are not set up here")

// ErrNoRouteRule reports a treasury none of whose rules pays other chains.
var ErrNoRouteRule = errors.New("api: no rule of that treasury pays an address on another chain")

// ErrNoGuardRule reports a payment in an asset no single member may pay.
var ErrNoGuardRule = errors.New("api: no rule of that treasury lets one member pay in this asset")

// CreateGuardedParams describes a new guarded treasury.
type CreateGuardedParams struct {
	Label string
	// Members are the wallets that sign for it, and Together how many of them
	// anything takes that Alone does not cover.
	Members  []string
	Together int
	// Alone is what one member may pay in Asset, in total over a day.
	Alone money.Stroops
	Asset txnbuild.Asset
	// Also are other assets the treasury pays in, each with an allowance of its
	// own. They are paid to Payees, and not to Beyond.
	Also []Allowance
	// Payees are the only addresses one member may pay. None is anybody.
	Payees []string
	// Beyond are addresses on other chains one member may also pay, out of the
	// same allowance, as they were typed: base:0x… When there are any, Payees
	// is a list even if it is empty, and then nobody on Stellar is paid alone.
	Beyond []string
	By     store.IdentityID
}

// Allowance is what one member may pay in an asset, in total over a day.
type Allowance struct {
	Asset txnbuild.Asset
	Alone money.Stroops
}

// maxAllowances bounds how many assets a treasury is created with. Each is a
// rule, and each rule is a write in the one transaction that creates it.
const maxAllowances = 5

// GuardedRule is what one member may do, as the account has it.
type GuardedRule struct {
	ID    uint32
	Token string
	// Asset is the token as a classic asset, or nil for one that is not. Name
	// says it either way.
	Asset txnbuild.Asset
	Name  string
	// Need is how many members it takes, and Signers who they may be.
	Need    uint32
	Signers []string
	Spent   smartaccount.Spent
	// Payees are the only addresses it pays, when Listed.
	Listed bool
	Payees []string
	// Crosses says the rule pays other chains as well, and Beyond which
	// addresses there.
	Crosses bool
	Beyond  []smartaccount.Recipient
}

// GuardedState is a guarded treasury as the network has it.
type GuardedState struct {
	Treasury store.Treasury
	Members  []string
	Together uint32
	Rules    []GuardedRule
	// Unread counts rules of a kind stelfin does not write. They were added
	// from elsewhere, by enough of the members to do it.
	Unread int
}

func (s *Service) guardedOn() (*ContractTreasuryConfig, error) {
	cfg, err := s.contractTreasuriesOn()
	if err != nil {
		return nil, err
	}
	if cfg.Guarded == nil {
		return nil, ErrContractTreasuriesOff
	}
	return cfg, nil
}

// CreateGuardedTreasury creates a smart account with its rules in it and
// records it. What comes back is read from the network.
//
// The rules are what AssetRules compiles from an approval policy, so they are
// never looser than the sentence the workspace was shown.
func (s *Service) CreateGuardedTreasury(ctx context.Context, scope Scope, p CreateGuardedParams) (*GuardedState, error) {
	if err := scope.check(); err != nil {
		return nil, err
	}
	if err := s.writable(); err != nil {
		return nil, err
	}
	cfg, err := s.guardedOn()
	if err != nil {
		return nil, err
	}
	if p.Together < 2 || p.Together > len(p.Members) {
		return nil, refusef("a treasury like this needs at least 2 members with a wallet, and no more signatures than it has members")
	}
	all := append([]Allowance{{p.Asset, p.Alone}}, p.Also...)
	tokens, err := s.allowed(ctx, cfg, all)
	if err != nil {
		return nil, err
	}
	token := tokens[0]
	if len(p.Also) > 0 && len(p.Beyond) > 0 && len(p.Payees) == 0 {
		return nil, refusef("only %s goes to other chains, so a treasury that holds something else as well has to "+
			"list somebody on Stellar to pay it to", s.AssetName(p.Asset))
	}
	beyond, err := s.recipientsBeyond(ctx, cfg, token, p.Beyond)
	if err != nil {
		return nil, err
	}

	policy := store.ApprovalRules{Outside: store.OutsideAllow}
	if len(p.Payees) > 0 {
		policy.Outside = store.OutsideExtra
		for _, address := range p.Payees {
			policy.Payees = append(policy.Payees, store.PolicyPayee{Address: address})
		}
	}
	signers := make([]smartaccount.TreasurySigner, len(p.Members))
	for i, address := range p.Members {
		signers[i] = smartaccount.TreasurySigner{Address: address}
	}
	var rules []smartaccount.Rule
	for i, a := range all {
		policy.Tiers = []store.PolicyTier{{Above: a.Alone, Signers: p.Together}}
		made, err := smartaccount.AssetRules(policy, signers, []string{tokens[i]}, smartaccount.DayLedgers)
		var refused *smartaccount.RefusedError
		if errors.As(err, &refused) {
			return nil, refusef("%s", refused.Reason)
		}
		if err != nil {
			return nil, err
		}
		for _, rule := range made {
			rule.ID = uint32(len(rules)) + 1
			rules = append(rules, rule)
		}
	}
	if len(beyond) > 0 {
		// The first is the asset the bridge carries: see recipientsBeyond.
		rules[0].Beyond = beyond
		if rules[0].Payees == nil {
			rules[0].Payees = &smartaccount.PayeeList{}
		}
	}
	constructor, err := smartaccount.Constructor(p.Members, uint32(p.Together), cfg.Guarded.Policies, rules)
	if err != nil {
		return nil, err
	}

	var salt [32]byte
	if _, err := rand.Read(salt[:]); err != nil {
		return nil, fmt.Errorf("api: salt for a new treasury: %w", err)
	}
	address, hash, err := s.createByRelay(ctx, cfg, cfg.Guarded.WasmHash, salt, constructor)
	if err != nil {
		return nil, err
	}
	treasury, err := s.store.AddGuardedTreasury(ctx, scope.Org, address, p.Label, p.By)
	if err != nil {
		return nil, fmt.Errorf("api: treasury %s was created (transaction %s) and could not be recorded: %w",
			address, hash, err)
	}
	return s.guardedState(ctx, cfg, treasury)
}

// allowed checks the assets a new treasury is to pay in, and says each one's
// contract.
func (s *Service) allowed(ctx context.Context, cfg *ContractTreasuryConfig, all []Allowance) ([]string, error) {
	if len(all) > maxAllowances {
		return nil, refusef("a treasury can be created to pay in up to %d assets, and that is %d", maxAllowances, len(all))
	}
	tokens := make([]string, len(all))
	for i, a := range all {
		token, err := s.settle.AssetContract(a.Asset)
		if err != nil {
			return nil, err
		}
		if slices.Contains(tokens[:i], token) {
			return nil, refusef("%s is given two allowances, and can have one", s.AssetName(a.Asset))
		}
		tokens[i] = token
		if i == 0 {
			continue
		}
		// A rule for an asset with no contract could pay nothing, and would look
		// as if it could.
		named, err := s.namedToken(ctx, cfg, token)
		if err != nil {
			return nil, err
		}
		if named == nil {
			return nil, refusef("%s has no contract on this network yet, so a treasury can't hold it", s.AssetName(a.Asset))
		}
	}
	return tokens, nil
}

// namedToken is the classic asset a token contract is for, or nil when it is
// not one, or is not there.
//
// A contract says its own name, and can say anything. An asset's contract has
// an address that follows from the asset, so the name is believed only when it
// leads back to the contract that gave it.
func (s *Service) namedToken(ctx context.Context, cfg *ContractTreasuryConfig, token string) (txnbuild.Asset, error) {
	for _, known := range []txnbuild.Asset{txnbuild.NativeAsset{}, s.cfg.Asset} {
		if known == nil {
			continue
		}
		if at, err := s.settle.AssetContract(known); err == nil && at == token {
			return known, nil
		}
	}
	v, _, err := s.readContract(ctx, cfg, token, "name")
	if errors.Is(err, settlement.ErrSimulationFailed) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if v.Str == nil {
		return nil, nil
	}
	code, issuer, ok := strings.Cut(string(*v.Str), ":")
	if !ok || !validCode(code) || !strkey.IsValidEd25519PublicKey(issuer) {
		return nil, nil
	}
	asset := txnbuild.CreditAsset{Code: code, Issuer: issuer}
	if at, err := s.settle.AssetContract(asset); err != nil || at != token {
		return nil, nil
	}
	return asset, nil
}

// GuardedAsset reads what somebody called an asset, for a treasury whose rules
// name some. A code alone is enough for one of those.
func (s *Service) GuardedAsset(ctx context.Context, scope Scope, treasury store.Treasury, text string) (txnbuild.Asset, error) {
	if asset, err := s.TreasuryAsset(text); err == nil {
		return asset, nil
	}
	state, err := s.GuardedTreasuryState(ctx, scope, treasury)
	if err != nil {
		return nil, err
	}
	var held []Holding
	for _, rule := range state.Rules {
		if rule.Asset != nil {
			held = append(held, Holding{Asset: rule.Asset})
		}
	}
	return s.parseAsset(text, held)
}

// recipientsBeyond checks the addresses on other chains a new treasury is to
// pay, and that what it pays them in is what the bridge carries.
func (s *Service) recipientsBeyond(
	ctx context.Context, cfg *ContractTreasuryConfig, token string, typed []string,
) ([]smartaccount.Recipient, error) {
	if len(typed) == 0 {
		return nil, nil
	}
	if cfg.Guarded.Crosschain == nil {
		return nil, ErrNoCrosschain
	}
	route, err := s.route(ctx, cfg)
	if err != nil {
		return nil, err
	}
	v, _, err := s.readContract(ctx, cfg, route.Bridge, "get_usdc")
	if err != nil {
		return nil, err
	}
	usdc, err := treasuryabi.AsAddress(v)
	if err != nil {
		return nil, err
	}
	if token != usdc {
		return nil, refusef("only USDC issued by Circle can be sent to another chain, so that is what alone: has to be in for a " +
			"treasury with recipients on one. also: gives it other assets to pay on Stellar")
	}
	out := make([]smartaccount.Recipient, 0, len(typed))
	for _, text := range typed {
		to, err := cfg.Guarded.Crosschain.Check(ctx, text)
		if err != nil {
			return nil, crosschainRefusal(err)
		}
		if slices.Contains(out, to) {
			return nil, refusef("%s is listed twice", crosschain.Display(to))
		}
		if err := s.screen(evmAddress(to)); err != nil {
			return nil, err
		}
		out = append(out, to)
	}
	return out, nil
}

// evmAddress is a recipient's address without its chain, as a screening list
// has it.
func evmAddress(to smartaccount.Recipient) string {
	_, address, _ := crosschain.Split(crosschain.Display(to))
	return address
}

// crosschainRefusal is what the bridge would not take, as something to say.
func crosschainRefusal(err error) error {
	var refused *crosschain.RefusalError
	if errors.As(err, &refused) {
		return refusef("%s", refused.Reason)
	}
	return err
}

func (s *Service) readContract(
	ctx context.Context, cfg *ContractTreasuryConfig, contract, function string, args ...xdr.ScVal,
) (xdr.ScVal, uint32, error) {
	return s.settle.ReadAt(ctx, settlement.CallRequest{
		Source: cfg.RelayAddress, Contract: contract, Function: function, Args: args,
	})
}

// route is the bridge the policy's rules are bound to, as the policy has it.
func (s *Service) route(ctx context.Context, cfg *ContractTreasuryConfig) (smartaccount.Route, error) {
	v, _, err := s.readContract(ctx, cfg, cfg.Guarded.Policies.Bridge, "get_route")
	if err != nil {
		return smartaccount.Route{}, err
	}
	return smartaccount.AsRoute(v)
}

// GuardedTreasuryState reads a guarded treasury's rules from the network.
func (s *Service) GuardedTreasuryState(ctx context.Context, scope Scope, treasury store.Treasury) (*GuardedState, error) {
	if err := scope.check(); err != nil {
		return nil, err
	}
	cfg, err := s.guardedOn()
	if err != nil {
		return nil, err
	}
	if treasury.Kind != store.TreasuryGuarded || treasury.Org != scope.Org {
		return nil, ErrNotContractTreasury
	}
	return s.guardedState(ctx, cfg, treasury)
}

// maxRulesRead bounds how many rule numbers are looked at. Numbers are never
// reused, so a treasury whose rules were changed often has gaps.
const maxRulesRead = 32

func (s *Service) guardedState(ctx context.Context, cfg *ContractTreasuryConfig, treasury store.Treasury) (*GuardedState, error) {
	read := func(contract, function string, args ...xdr.ScVal) (xdr.ScVal, uint32, error) {
		return s.readContract(ctx, cfg, contract, function, args...)
	}
	v, _, err := read(treasury.Address, "get_context_rules_count")
	if err != nil {
		return nil, err
	}
	count, err := treasuryabi.AsU32(v)
	if err != nil {
		return nil, err
	}
	account, err := treasuryabi.Address(treasury.Address)
	if err != nil {
		return nil, err
	}

	state := &GuardedState{Treasury: treasury}
	at := cfg.Guarded.Policies
	for id, found := uint32(0), uint32(0); found < count && id < maxRulesRead; id++ {
		v, _, err := read(treasury.Address, "get_context_rule", treasuryabi.U32(id))
		if _, refused := settlement.ContractErrorCode(err); refused {
			continue // A number whose rule was removed.
		}
		if err != nil {
			return nil, err
		}
		found++
		rule, err := smartaccount.AsRule(v)
		if errors.Is(err, smartaccount.ErrUnreadableRule) {
			state.Unread++
			continue
		}
		if err != nil {
			return nil, err
		}
		out := GuardedRule{ID: id, Token: rule.Contract, Signers: rule.Signers, Need: uint32(len(rule.Signers))}
		known := rule.ValidUntil == 0
		var limited bool
		for _, policy := range rule.Policies {
			switch policy {
			case at.Threshold:
				if v, _, err = read(policy, "get_threshold", treasuryabi.U32(id), account); err != nil {
					return nil, err
				}
				if out.Need, err = treasuryabi.AsU32(v); err != nil {
					return nil, err
				}
			case at.Spending:
				v, now, err := read(policy, "get_spending_limit_data", treasuryabi.U32(id), account)
				if err != nil {
					return nil, err
				}
				if out.Spent, err = smartaccount.AsSpent(v, now); err != nil {
					return nil, err
				}
				limited = true
			case at.Payees:
				if v, _, err = read(policy, "get_payees", treasuryabi.U32(id), account); err != nil {
					return nil, err
				}
				out.Listed = true
				if out.Payees, err = treasuryabi.AsAddresses(v); err != nil {
					return nil, err
				}
			case at.Bridge:
				if v, _, err = read(policy, "get_reach", treasuryabi.U32(id), account); err != nil {
					return nil, err
				}
				reach, err := smartaccount.AsReach(v)
				if err != nil {
					return nil, err
				}
				v, now, err := read(policy, "get_spending_limit_data", treasuryabi.U32(id), account)
				if err != nil {
					return nil, err
				}
				if out.Spent, err = smartaccount.AsSpent(v, now); err != nil {
					return nil, err
				}
				out.Token, out.Need, out.Listed, out.Payees = reach.Token, reach.Threshold, true, reach.Payees
				out.Crosses, out.Beyond = true, reach.Recipients
			default:
				known = false
			}
		}
		switch {
		case known && out.Crosses && len(rule.Policies) == 1 && rule.Scope == smartaccount.ScopeDefault:
			// It matches every call, and its one policy refuses all but payments.
			state.Rules = append(state.Rules, out)
		case out.Crosses:
			state.Unread++
		case known && id == smartaccount.DefaultRuleID && rule.Scope == smartaccount.ScopeDefault:
			state.Members, state.Together = rule.Signers, out.Need
		case known && limited && rule.Scope == smartaccount.ScopeCallContract:
			state.Rules = append(state.Rules, out)
		default:
			state.Unread++
		}
	}
	for i := range state.Rules {
		rule := &state.Rules[i]
		if rule.Asset, err = s.namedToken(ctx, cfg, rule.Token); err != nil {
			return nil, err
		}
		if rule.Name = "token " + rule.Token; rule.Asset != nil {
			rule.Name = s.AssetName(rule.Asset)
		}
	}
	return state, nil
}

// PayGuarded builds a payment out of a guarded treasury on one member's
// signature, if its rules allow that.
//
// The rules are the network's to apply. Both simulations here ask it, and a
// refusal comes back as a GuardRefusal with the policy's own code.
func (s *Service) PayGuarded(
	ctx context.Context, scope Scope, treasury store.Treasury, member store.Member,
	asset txnbuild.Asset, to string, amount money.Stroops,
) (*PreparedCall, error) {
	if err := scope.check(); err != nil {
		return nil, err
	}
	if err := s.writable(); err != nil {
		return nil, err
	}
	if !member.HasAddress() {
		return nil, ErrNoWallet
	}
	state, err := s.GuardedTreasuryState(ctx, scope, treasury)
	if err != nil {
		return nil, err
	}
	token, from, err := s.guardedTransfer(treasury, asset, to, amount)
	if err != nil {
		return nil, err
	}
	if err := s.screen(to); err != nil {
		return nil, err
	}
	for _, rule := range state.Rules {
		if rule.Token != token || rule.Need != 1 {
			continue
		}
		if !slices.Contains(rule.Signers, member.Address) {
			// The network would say the same, and could not be asked: there is
			// no authorisation to build for somebody the rule does not name.
			return nil, &GuardRefusal{Code: GuardNotSigner}
		}
		prepared, err := s.settle.PrepareSmartCall(ctx, settlement.SmartCallRequest{
			CallRequest: settlement.CallRequest{
				Source: member.Address, Contract: token, Function: "transfer", Args: from,
				Timeout: memberCallLifetime,
			},
			Account: treasury.Address, Rule: rule.ID, RuleSigners: rule.Signers,
		})
		if err != nil {
			return nil, guardRefusalOf(err, member.Address)
		}
		return s.recordMemberCall(ctx, scope, memberCall{
			Treasury: treasury, Member: member, Contract: token, Function: "transfer",
			Says: fmt.Sprintf("Pay %s %s to %s", amount.Display(), s.AssetName(asset), to),
		}, prepared)
	}
	return nil, ErrNoGuardRule
}

// bridgeCallLifetime is how long a member has to sign a payment to another
// chain. The request inside it lets Circle take the money for about five
// minutes and no longer, so the envelope ends before that does.
const bridgeCallLifetime = 4 * time.Minute

// bridgeCalls is the most a treasury authorises for one: the bridge, its fee,
// Circle's allowance and the burn. A fee that is all Circle's leaves one out.
const bridgeCalls = 4

// What payments to other chains call: the bridge for one, and Xebra's batch
// router for several.
const (
	BridgeFunction = "bridge"
	BatchFunction  = "batch"
)

// Outgoing is one payment to another chain, as it was asked for.
type Outgoing struct {
	To     string
	Amount money.Stroops
}

// SentBeyond is payments to other chains, ready to sign on one signature, and
// what they cost. Fee and Arrives are for all of them together.
type SentBeyond struct {
	*PreparedCall
	Fee, Arrives money.Stroops
}

// SendGuarded builds payments out of a guarded treasury to addresses on other
// chains, on one member's signature, if its rules allow that. Several are one
// transaction, so either all of them are made or none is.
//
// The helper prices and encodes it, and crosschain checks that against what was
// asked. Which bridge it goes to is read from the policy the rule is under, and
// never from the helper.
func (s *Service) SendGuarded(
	ctx context.Context, scope Scope, treasury store.Treasury, member store.Member,
	payments []Outgoing,
) (*SentBeyond, error) {
	if err := scope.check(); err != nil {
		return nil, err
	}
	if len(payments) == 0 || len(payments) > crosschain.MaxBatch {
		return nil, refusef("I can send up to %d payments to other chains at once, and that is %d", crosschain.MaxBatch, len(payments))
	}
	if err := s.writable(); err != nil {
		return nil, err
	}
	if !member.HasAddress() {
		return nil, ErrNoWallet
	}
	cfg, err := s.guardedOn()
	if err != nil {
		return nil, err
	}
	if cfg.Guarded.Crosschain == nil {
		return nil, ErrNoCrosschain
	}
	state, err := s.GuardedTreasuryState(ctx, scope, treasury)
	if err != nil {
		return nil, err
	}
	at := slices.IndexFunc(state.Rules, func(r GuardedRule) bool { return r.Crosses && r.Need == 1 })
	if at < 0 {
		return nil, ErrNoRouteRule
	}
	rule := state.Rules[at]
	if !slices.Contains(rule.Signers, member.Address) {
		return nil, &GuardRefusal{Code: GuardNotSigner}
	}
	recipients := make([]smartaccount.Recipient, len(payments))
	for i, p := range payments {
		recipient, err := cfg.Guarded.Crosschain.Check(ctx, p.To)
		if err != nil {
			return nil, crosschainRefusal(err)
		}
		if err := s.screen(evmAddress(recipient)); err != nil {
			return nil, err
		}
		if !slices.Contains(rule.Beyond, recipient) {
			// As above: the network would say so too, after the bridge had been
			// asked for a price, and what is wrong with the price is not the
			// news.
			return nil, &GuardRefusal{Code: GuardPayeeNotListed}
		}
		if slices.Contains(recipients[:i], recipient) {
			return nil, refusef("%s is there twice. Put the two together as one payment", crosschain.Display(recipient))
		}
		recipients[i] = recipient
	}
	route, err := s.route(ctx, cfg)
	if err != nil {
		return nil, err
	}
	asked := make([]*crosschain.Prepared, len(payments))
	group, asking := errgroup.WithContext(ctx)
	for i, p := range payments {
		group.Go(func() (err error) {
			asked[i], err = cfg.Guarded.Crosschain.Prepare(asking, treasury.Address, recipients[i], p.Amount)
			return err
		})
	}
	if err := group.Wait(); err != nil {
		return nil, crosschainRefusal(err)
	}
	out := &SentBeyond{}
	requests := make([]xdr.ScVal, len(asked))
	says := make([]string, len(asked))
	for i, a := range asked {
		requests[i], out.Fee, out.Arrives = a.Request, out.Fee+a.Fee, out.Arrives+a.Arrives
		says[i] = fmt.Sprintf("%s USDC to %s", payments[i].Amount.Display(), crosschain.Display(recipients[i]))
	}
	contract, function, args, calls := route.Bridge, BridgeFunction, requests, bridgeCalls
	if len(requests) > 1 {
		account, err := treasuryabi.Address(treasury.Address)
		if err != nil {
			return nil, err
		}
		contract, function = route.Batcher, BatchFunction
		args, calls = []xdr.ScVal{account, treasuryabi.Vec(requests)}, 1+bridgeCalls*len(requests)
	}
	prepared, err := s.settle.PrepareSmartCall(ctx, settlement.SmartCallRequest{
		CallRequest: settlement.CallRequest{
			Source: member.Address, Contract: contract, Function: function, Args: args, Timeout: bridgeCallLifetime,
		},
		Account: treasury.Address, Rule: rule.ID, RuleSigners: rule.Signers, MaxCalls: calls,
	})
	if errors.Is(err, settlement.ErrTooManyEvents) {
		return nil, refusef("those are too much for one transaction. Send them as two lots")
	}
	if err != nil {
		return nil, guardRefusalOf(err, member.Address)
	}
	call, err := s.recordMemberCall(ctx, scope, memberCall{
		Treasury: treasury, Member: member, Contract: contract, Function: function,
		Says: "Send " + strings.Join(says, ", and "),
	}, prepared)
	if err != nil {
		return nil, err
	}
	// The page goes on to follow the payments to the other chains.
	call.LinkUntil = call.ExpiresAt.Add(deliveryWatched)
	out.PreparedCall = call
	return out, nil
}

// deliveryWatched is how long after a payment to another chain had to be signed
// its link still says where the payment has got to.
const deliveryWatched = time.Hour

// CallDelivery says where a member's payments to other chains have got to.
func (s *Service) CallDelivery(ctx context.Context, scope Scope, hash string) ([]crosschain.Delivery, error) {
	if err := scope.check(); err != nil {
		return nil, err
	}
	cfg, err := s.guardedOn()
	if err != nil {
		return nil, err
	}
	if cfg.Guarded.Crosschain == nil {
		return nil, ErrNoCrosschain
	}
	call, err := s.store.MemberCall(ctx, scope.Org, scope.OwnerRef, hash)
	if err != nil {
		return nil, err
	}
	if (call.Function != BridgeFunction && call.Function != BatchFunction) || call.LandedHash == "" || call.Failed {
		return nil, fmt.Errorf("%w: %s sent nothing to another chain", store.ErrNoMemberCall, hash)
	}
	return cfg.Guarded.Crosschain.Deliveries(ctx, call.LandedHash)
}

func (s *Service) guardedTransfer(
	treasury store.Treasury, asset txnbuild.Asset, to string, amount money.Stroops,
) (token string, args []xdr.ScVal, err error) {
	if token, err = s.settle.AssetContract(asset); err != nil {
		return "", nil, err
	}
	from, err := treasuryabi.Address(treasury.Address)
	if err != nil {
		return "", nil, err
	}
	payee, err := treasuryabi.Address(to)
	if err != nil {
		return "", nil, err
	}
	sum, err := treasuryabi.Amount(big.NewInt(int64(amount)))
	if err != nil {
		return "", nil, err
	}
	return token, []xdr.ScVal{from, payee, sum}, nil
}

// guardRefusalOf turns a simulation the treasury's rules refused into which.
// The token refuses too, and numbers its own reasons from one.
func guardRefusalOf(err error, source string) error {
	var problem *horizonclient.Error
	if errors.As(err, &problem) && problem.Problem.Status == http.StatusNotFound && strkey.IsValidEd25519PublicKey(source) {
		return fmt.Errorf("%w: %s", ErrWalletNotOnChain, source)
	}
	code, ok := settlement.ContractErrorCode(err)
	switch {
	case !ok:
		return err
	case code < 3000:
		return &TokenRefusal{Code: code}
	case GuardCode(code) == GuardNotListed:
		// Two policies keep a list, and to whoever asked they are one.
		return &GuardRefusal{Code: GuardPayeeNotListed}
	default:
		return &GuardRefusal{Code: GuardCode(code)}
	}
}
