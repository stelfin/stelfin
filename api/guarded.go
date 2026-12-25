package api

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"slices"

	"github.com/stellar/go-stellar-sdk/clients/horizonclient"
	"github.com/stellar/go-stellar-sdk/strkey"
	"github.com/stellar/go-stellar-sdk/txnbuild"
	"github.com/stellar/go-stellar-sdk/xdr"

	"github.com/stelfin/stelfin/contracts/smartaccount"
	"github.com/stelfin/stelfin/contracts/treasuryabi"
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
)

// GuardRefusal is a treasury's own rules saying no, in simulation, before
// anybody was asked to sign.
type GuardRefusal struct{ Code GuardCode }

func (e *GuardRefusal) Error() string {
	return fmt.Sprintf("api: the treasury's rules refused it (code %d)", e.Code)
}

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
	// Payees are the only addresses one member may pay. None is anybody.
	Payees []string
	By     store.IdentityID
}

// GuardedRule is what one member may do, as the account has it.
type GuardedRule struct {
	ID    uint32
	Token string
	// Need is how many members it takes, and Signers who they may be.
	Need    uint32
	Signers []string
	Spent   smartaccount.Spent
	// Payees are the only addresses it pays, when Listed.
	Listed bool
	Payees []string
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
	token, err := s.settle.AssetContract(p.Asset)
	if err != nil {
		return nil, err
	}

	policy := store.ApprovalRules{
		Tiers:   []store.PolicyTier{{Above: p.Alone, Signers: p.Together}},
		Outside: store.OutsideAllow,
	}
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
	rules, err := smartaccount.AssetRules(policy, signers, []string{token}, smartaccount.DayLedgers)
	var refused *smartaccount.RefusedError
	if errors.As(err, &refused) {
		return nil, refusef("%s", refused.Reason)
	}
	if err != nil {
		return nil, err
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
		return s.settle.ReadAt(ctx, settlement.CallRequest{
			Source: cfg.RelayAddress, Contract: contract, Function: function, Args: args,
		})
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
			default:
				known = false
			}
		}
		switch {
		case known && id == smartaccount.DefaultRuleID && rule.Scope == smartaccount.ScopeDefault:
			state.Members, state.Together = rule.Signers, out.Need
		case known && limited && rule.Scope == smartaccount.ScopeCallContract:
			state.Rules = append(state.Rules, out)
		default:
			state.Unread++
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
	default:
		return &GuardRefusal{Code: GuardCode(code)}
	}
}
