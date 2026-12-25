package settlement

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"

	"github.com/stellar/go-stellar-sdk/keypair"
	"github.com/stellar/go-stellar-sdk/strkey"
	"github.com/stellar/go-stellar-sdk/txnbuild"
	"github.com/stellar/go-stellar-sdk/xdr"
)

// Authorisation for a call a smart account makes, approved by members as
// Delegated signers.
//
// The shapes are OpenZeppelin stellar-accounts v0.8.0:
//
//   - AuthPayload, AuthDigestPreimage and Signer::Delegated are in
//     packages/accounts/src/smart_account/storage.rs.
//   - do_check_auth and authenticate, in the same file, call
//     require_auth_for_args((preimage,)) on each delegated signer. The argument
//     is the preimage itself and not its digest.
//   - packages/accounts/src/smart_account/test/auth_entries.rs is the reference
//     construction.
//
// A call needs the account's own entry, whose signature is the AuthPayload, and
// one root entry per member invoking __check_auth on the account. Simulation
// returns only the first, so the others are built here, and the call is
// simulated again with all of them present before Assemble. That order matters:
// only the second simulation runs __check_auth, so only its footprint and fee
// pay for it.
//
// Recognising a wrong entry: the simulation or transaction fails with
// Error(Auth, InvalidAction), raised while running __check_auth, and the
// diagnostic events name the account. A contract error from the account itself
// narrows it: #3002 a context rule did not validate, #3014 the number of rule
// ids does not match the number of invocations, #3016 a signer is in none of
// the selected rules, #3017 a delegated signer is the contract being called.
// Without one of those, the usual cause is a member entry whose argument,
// address, nonce or expiration differs from what the member signed.

var (
	// ErrAuthExpired reports a signature expiration that is not in the future.
	ErrAuthExpired = errors.New("settlement: the signature expiration ledger is not in the future")
	// ErrNotARuleSigner reports a member the selected rules do not list.
	ErrNotARuleSigner = errors.New("settlement: not a signer of the selected context rules")
	// ErrAuthSupplied reports a call that already carries authorisation.
	ErrAuthSupplied = errors.New("settlement: the call already carries authorisation; it is not replaced")
	// ErrAuthIncomplete reports a member whose signature has not been attached.
	ErrAuthIncomplete = errors.New("settlement: not every member has signed")
)

// DelegatedRequest is what is needed to build the entries for one call.
type DelegatedRequest struct {
	// Simulation is the call simulated with no authorisation supplied.
	Simulation *Simulation
	// Account is the smart account's C-address.
	Account string
	// ContextRuleIDs names the rule for each invocation the account authorises,
	// in depth-first order.
	ContextRuleIDs []uint32
	// RuleSigners are the G-addresses those rules list as delegated signers, as
	// read from the account.
	RuleSigners []string
	// Members are the G-addresses that are going to sign.
	Members []string
	// Source is the member sending the transaction, when one of Members is.
	// Their signature on the transaction covers their approval, so they have
	// no entry of their own to sign. Empty when somebody else sends it.
	Source string
	// Nonce is used by every entry. Nonces are per address, so the entries do
	// not collide with each other.
	Nonce int64
	// ExpirationLedger is the last ledger the signatures are good for, and
	// CurrentLedger the latest one the network has closed.
	ExpirationLedger, CurrentLedger uint32
}

// MemberAuth is what one member has to sign.
type MemberAuth struct {
	Address string
	// Preimage is the base64 XDR HashIdPreimage, which is what a wallet's
	// signAuthEntry takes, and Hash its SHA-256, which is what gets signed.
	Preimage string
	Hash     [32]byte
}

// DelegatedAuth is the authorisation for one call, being collected.
type DelegatedAuth struct {
	// Entries holds the account's entry first, then one per member in the order
	// of Members, then any entry the source account authorises. A member who
	// sends the transaction is the last of these and not in Members.
	Entries []xdr.SorobanAuthorizationEntry
	Members []MemberAuth
}

// BuildDelegatedAuth builds the unsigned entries for a simulated call.
func (c *Client) BuildDelegatedAuth(req DelegatedRequest) (*DelegatedAuth, error) {
	switch {
	case req.Simulation == nil:
		return nil, errors.New("settlement: cannot build authorisation without a simulation")
	case len(req.Members) == 0:
		return nil, errors.New("settlement: no members to sign")
	case req.ExpirationLedger <= req.CurrentLedger:
		return nil, fmt.Errorf("%w: %d, and the network is at %d",
			ErrAuthExpired, req.ExpirationLedger, req.CurrentLedger)
	}

	members := make([]xdr.ScAddress, len(req.Members))
	for i, m := range req.Members {
		if !slices.Contains(req.RuleSigners, m) {
			return nil, fmt.Errorf("%w: %s", ErrNotARuleSigner, m)
		}
		if slices.Contains(req.Members[:i], m) {
			return nil, fmt.Errorf("settlement: %s is listed twice", m)
		}
		address, err := accountScAddress(m)
		if err != nil {
			return nil, err
		}
		members[i] = address
	}
	account, err := contractScAddress(req.Account)
	if err != nil {
		return nil, err
	}

	recorded, err := decodeAuth(req.Simulation.Auth)
	if err != nil {
		return nil, err
	}
	var accountEntry *xdr.SorobanAuthorizationEntry
	var others []xdr.SorobanAuthorizationEntry
	for _, entry := range recorded {
		switch {
		case entry.Credentials.Type == xdr.SorobanCredentialsTypeSorobanCredentialsSourceAccount:
			others = append(others, entry)
		case accountEntry == nil && isFor(entry, req.Account):
			accountEntry = &entry
		default:
			// Somebody else has to agree too, or the account has to twice.
			// Neither is something these signatures cover.
			return nil, errors.New("settlement: the call needs authorisation beyond one entry for the account")
		}
	}
	if accountEntry == nil {
		return nil, fmt.Errorf("settlement: the simulation asks nothing of %s", req.Account)
	}
	root := accountEntry.RootInvocation
	if n := invocations(root); n != len(req.ContextRuleIDs) {
		return nil, fmt.Errorf("settlement: the account authorises %d invocations and %d rule ids were given",
			n, len(req.ContextRuleIDs))
	}

	payload, err := c.authHash(req.Nonce, req.ExpirationLedger, root)
	if err != nil {
		return nil, err
	}
	ruleIDs := make([]xdr.ScVal, len(req.ContextRuleIDs))
	for i, id := range req.ContextRuleIDs {
		ruleIDs[i] = authU32(id)
	}
	// AuthDigestPreimage. A contract struct is a map with its fields in order
	// of name.
	digestPreimage := authMap(
		field("account", xdr.ScVal{Type: xdr.ScValTypeScvAddress, Address: &account}),
		field("context_rule_ids", authVec(ruleIDs...)),
		field("signature_payload", authBytes(payload.hash[:])),
	)

	// Map<Signer, Bytes> has to be in key order, which for accounts is the
	// order of their public keys. A delegated signer's bytes are empty.
	order := slices.Clone(members)
	slices.SortFunc(order, func(a, b xdr.ScAddress) int {
		return bytes.Compare(a.AccountId.Ed25519[:], b.AccountId.Ed25519[:])
	})
	signers := make([]xdr.ScMapEntry, len(order))
	for i := range order {
		signers[i] = xdr.ScMapEntry{
			Key: authVec(authSymbol("Delegated"), xdr.ScVal{Type: xdr.ScValTypeScvAddress, Address: &order[i]}),
			Val: authBytes(nil),
		}
	}

	out := &DelegatedAuth{Entries: []xdr.SorobanAuthorizationEntry{addressEntry(
		account, req.Nonce, req.ExpirationLedger,
		authMap(
			field("context_rule_ids", authVec(ruleIDs...)),
			field("signers", authMap(signers...)),
		),
		root,
	)}}
	for i, member := range members {
		invocation := xdr.SorobanAuthorizedInvocation{
			Function: xdr.SorobanAuthorizedFunction{
				Type: xdr.SorobanAuthorizedFunctionTypeSorobanAuthorizedFunctionTypeContractFn,
				ContractFn: &xdr.InvokeContractArgs{
					ContractAddress: account,
					FunctionName:    "__check_auth",
					Args:            []xdr.ScVal{digestPreimage},
				},
			},
		}
		if req.Members[i] == req.Source {
			others = append(others, xdr.SorobanAuthorizationEntry{
				Credentials: xdr.SorobanCredentials{
					Type: xdr.SorobanCredentialsTypeSorobanCredentialsSourceAccount,
				},
				RootInvocation: invocation,
			})
			continue
		}
		signed, err := c.authHash(req.Nonce, req.ExpirationLedger, invocation)
		if err != nil {
			return nil, err
		}
		out.Entries = append(out.Entries, addressEntry(
			member, req.Nonce, req.ExpirationLedger, xdr.ScVal{Type: xdr.ScValTypeScvVoid}, invocation))
		out.Members = append(out.Members, MemberAuth{
			Address: req.Members[i], Preimage: signed.preimage, Hash: signed.hash,
		})
	}
	out.Entries = append(out.Entries, others...)
	return out, nil
}

// Attach puts a member's signature on their entry.
//
// The signature is verified against the member's own key first, so a wrong one
// is refused here rather than by the network. A member account whose threshold
// its own key does not meet will still be refused there.
func (a *DelegatedAuth) Attach(member string, signature []byte) error {
	for i, m := range a.Members {
		if m.Address != member {
			continue
		}
		key, err := keypair.ParseAddress(member)
		if err != nil {
			return fmt.Errorf("settlement: %s: %w", member, err)
		}
		if err := key.Verify(m.Hash[:], signature); err != nil {
			return fmt.Errorf("settlement: that is not %s's signature over this call: %w", member, err)
		}
		public, err := strkey.Decode(strkey.VersionByteAccountID, member)
		if err != nil {
			return fmt.Errorf("settlement: %s: %w", member, err)
		}
		// The built-in account's signature: a vector of {public_key, signature}.
		// Entries[0] is the account's, so member i has entry i+1.
		a.Entries[i+1].Credentials.Address.Signature = authVec(authMap(
			field("public_key", authBytes(public)),
			field("signature", authBytes(signature)),
		))
		return nil
	}
	return fmt.Errorf("%w: %s", ErrNotARuleSigner, member)
}

// SimulateWithAuth puts the collected entries on the call and simulates it
// again, returning the call and the simulation to Assemble it with.
//
// The call passed in is not changed. One that already carries authorisation is
// refused, since it carries something somebody may have signed.
func (c *Client) SimulateWithAuth(
	ctx context.Context, tx *txnbuild.Transaction, auth *DelegatedAuth,
) (*txnbuild.Transaction, *Simulation, error) {
	op, err := sorobanOp(tx)
	if err != nil {
		return nil, nil, err
	}
	invoke, ok := op.(*txnbuild.InvokeHostFunction)
	if !ok {
		return nil, nil, fmt.Errorf("%w: it is a %T", ErrNotSoroban, op)
	}
	if len(invoke.Auth) > 0 {
		return nil, nil, ErrAuthSupplied
	}
	for i, m := range auth.Members {
		if auth.Entries[i+1].Credentials.Address.Signature.Type == xdr.ScValTypeScvVoid {
			return nil, nil, fmt.Errorf("%w: %s", ErrAuthIncomplete, m.Address)
		}
	}

	withAuth := *invoke
	withAuth.Auth = slices.Clone(auth.Entries)
	source := tx.SourceAccount()
	rebuilt, err := txnbuild.NewTransaction(txnbuild.TransactionParams{
		SourceAccount:        &source,
		IncrementSequenceNum: false,
		BaseFee:              c.baseFee,
		Memo:                 tx.Memo(),
		Preconditions:        txnbuild.Preconditions{TimeBounds: tx.Timebounds()},
		Operations:           []txnbuild.Operation{&withAuth},
	})
	if err != nil {
		return nil, nil, fmt.Errorf("settlement: rebuild contract call: %w", err)
	}
	sim, err := c.Simulate(ctx, rebuilt)
	if err != nil {
		return nil, nil, err
	}
	return rebuilt, sim, nil
}

type authPreimage struct {
	preimage string
	hash     [32]byte
}

// authHash is the HashIdPreimage of type SorobanAuthorization for one entry.
func (c *Client) authHash(
	nonce int64, expiration uint32, invocation xdr.SorobanAuthorizedInvocation,
) (authPreimage, error) {
	preimage := xdr.HashIdPreimage{
		Type: xdr.EnvelopeTypeEnvelopeTypeSorobanAuthorization,
		SorobanAuthorization: &xdr.HashIdPreimageSorobanAuthorization{
			NetworkId:                 xdr.Hash(sha256.Sum256([]byte(c.network))),
			Nonce:                     xdr.Int64(nonce),
			SignatureExpirationLedger: xdr.Uint32(expiration),
			Invocation:                invocation,
		},
	}
	raw, err := preimage.MarshalBinary()
	if err != nil {
		return authPreimage{}, fmt.Errorf("settlement: encode authorisation preimage: %w", err)
	}
	encoded, err := xdr.MarshalBase64(preimage)
	if err != nil {
		return authPreimage{}, fmt.Errorf("settlement: encode authorisation preimage: %w", err)
	}
	return authPreimage{preimage: encoded, hash: sha256.Sum256(raw)}, nil
}

func invocations(root xdr.SorobanAuthorizedInvocation) int {
	n := 1
	for _, sub := range root.SubInvocations {
		n += invocations(sub)
	}
	return n
}

func isFor(entry xdr.SorobanAuthorizationEntry, contract string) bool {
	address := entry.Credentials.Address
	if address == nil || address.Address.ContractId == nil {
		return false
	}
	got, err := strkey.Encode(strkey.VersionByteContract, address.Address.ContractId[:])
	return err == nil && got == contract
}

func addressEntry(
	address xdr.ScAddress, nonce int64, expiration uint32, signature xdr.ScVal,
	invocation xdr.SorobanAuthorizedInvocation,
) xdr.SorobanAuthorizationEntry {
	return xdr.SorobanAuthorizationEntry{
		Credentials: xdr.SorobanCredentials{
			Type: xdr.SorobanCredentialsTypeSorobanCredentialsAddress,
			Address: &xdr.SorobanAddressCredentials{
				Address: address, Nonce: xdr.Int64(nonce),
				SignatureExpirationLedger: xdr.Uint32(expiration), Signature: signature,
			},
		},
		RootInvocation: invocation,
	}
}

func accountScAddress(address string) (xdr.ScAddress, error) {
	var id xdr.AccountId
	if err := id.SetAddress(address); err != nil {
		return xdr.ScAddress{}, fmt.Errorf("settlement: %q is not an account address: %w", address, err)
	}
	return xdr.ScAddress{Type: xdr.ScAddressTypeScAddressTypeAccount, AccountId: &id}, nil
}

func contractScAddress(address string) (xdr.ScAddress, error) {
	raw, err := strkey.Decode(strkey.VersionByteContract, address)
	if err != nil {
		return xdr.ScAddress{}, fmt.Errorf("settlement: %q is not a contract address: %w", address, err)
	}
	var id xdr.ContractId
	copy(id[:], raw)
	return xdr.ScAddress{Type: xdr.ScAddressTypeScAddressTypeContract, ContractId: &id}, nil
}

func authU32(v uint32) xdr.ScVal {
	u := xdr.Uint32(v)
	return xdr.ScVal{Type: xdr.ScValTypeScvU32, U32: &u}
}

func authBytes(b []byte) xdr.ScVal {
	v := xdr.ScBytes(append([]byte{}, b...))
	return xdr.ScVal{Type: xdr.ScValTypeScvBytes, Bytes: &v}
}

func authSymbol(s string) xdr.ScVal {
	v := xdr.ScSymbol(s)
	return xdr.ScVal{Type: xdr.ScValTypeScvSymbol, Sym: &v}
}

func authVec(items ...xdr.ScVal) xdr.ScVal {
	v := xdr.ScVec(items)
	p := &v
	return xdr.ScVal{Type: xdr.ScValTypeScvVec, Vec: &p}
}

func authMap(entries ...xdr.ScMapEntry) xdr.ScVal {
	v := xdr.ScMap(entries)
	p := &v
	return xdr.ScVal{Type: xdr.ScValTypeScvMap, Map: &p}
}

func field(name string, value xdr.ScVal) xdr.ScMapEntry {
	return xdr.ScMapEntry{Key: authSymbol(name), Val: value}
}
