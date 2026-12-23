package signer

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"time"

	"github.com/stellar/go-stellar-sdk/strkey"
	"github.com/stellar/go-stellar-sdk/xdr"
)

// KeyService holds an Ed25519 key that never leaves it.
type KeyService interface {
	// PublicKey is the public half of the key.
	PublicKey(ctx context.Context) (ed25519.PublicKey, error)
	// Sign returns a PureEdDSA signature over message.
	Sign(ctx context.Context, message []byte) ([]byte, error)
}

// signTimeout bounds one call to the service. Some callers have no context of
// their own to bound it with.
const signTimeout = 15 * time.Second

// Remote signs with a key held by a key service.
//
// It may be used on the public network: not holding the key is the point of it.
type Remote struct {
	service KeyService
	network string
	public  ed25519.PublicKey
	address string
	hint    [4]byte
}

// NewRemote asks the service for its public key, so that a key which cannot be
// reached or is of the wrong kind stops the process at start.
//
// account is the Stellar account to sign as, when it is not the key's own: after
// a rotation the account stays and the key behind it changes. Empty means the
// key's own account.
func NewRemote(ctx context.Context, service KeyService, networkPassphrase, account string) (*Remote, error) {
	if service == nil {
		return nil, errors.New("signer: remote signer needs a key service")
	}
	if networkPassphrase == "" {
		return nil, errors.New("signer: remote signer needs a network")
	}
	ctx, cancel := context.WithTimeout(ctx, signTimeout)
	defer cancel()
	public, err := service.PublicKey(ctx)
	if err != nil {
		return nil, fmt.Errorf("signer: read the key service's public key: %w", err)
	}
	if len(public) != ed25519.PublicKeySize {
		return nil, errors.New("signer: the key service's key is not an Ed25519 key")
	}
	address, err := strkey.Encode(strkey.VersionByteAccountID, public)
	if err != nil {
		return nil, fmt.Errorf("signer: encode the public key: %w", err)
	}
	if account != "" {
		if !strkey.IsValidEd25519PublicKey(account) {
			return nil, errors.New("signer: the account to sign as is not a Stellar address")
		}
		address = account
	}
	r := &Remote{service: service, network: networkPassphrase, public: public, address: address}
	// A signature's hint names the key that made it, not the account.
	copy(r.hint[:], public[len(public)-4:])
	return r, nil
}

// Address reports the account this signs as.
func (r *Remote) Address(context.Context) (string, error) { return r.address, nil }

// Sign adds the service's signature.
func (r *Remote) Sign(ctx context.Context, req Request) (Response, error) {
	if req.FeeBump != nil {
		hash, err := req.FeeBump.Hash(r.network)
		if err != nil {
			return Response{}, fmt.Errorf("signer: hash fee bump: %w", err)
		}
		sig, err := r.sign(ctx, hash[:])
		if err != nil {
			return Response{}, err
		}
		signed, err := req.FeeBump.AddSignatureDecorated(sig)
		if err != nil {
			return Response{}, fmt.Errorf("signer: attach signature: %w", err)
		}
		return Response{FeeBump: signed, Complete: true}, nil
	}

	hash, err := req.Tx.Hash(r.network)
	if err != nil {
		return Response{}, fmt.Errorf("signer: hash transaction: %w", err)
	}
	sig, err := r.sign(ctx, hash[:])
	if err != nil {
		return Response{}, err
	}
	signed, err := req.Tx.AddSignatureDecorated(sig)
	if err != nil {
		return Response{}, fmt.Errorf("signer: attach signature: %w", err)
	}
	return Response{Tx: signed, Complete: true}, nil
}

func (r *Remote) sign(ctx context.Context, hash []byte) (xdr.DecoratedSignature, error) {
	ctx, cancel := context.WithTimeout(ctx, signTimeout)
	defer cancel()
	signature, err := r.service.Sign(ctx, hash)
	if err != nil {
		return xdr.DecoratedSignature{}, fmt.Errorf("signer: key service: %w", err)
	}
	// Checked here, so a wrong key version or a corrupted answer is reported as
	// itself and nothing is submitted with it.
	if !ed25519.Verify(r.public, hash, signature) {
		return xdr.DecoratedSignature{}, errors.New("signer: the key service's signature does not verify")
	}
	return xdr.DecoratedSignature{Hint: r.hint, Signature: signature}, nil
}
