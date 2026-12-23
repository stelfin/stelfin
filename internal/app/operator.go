package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/stellar/go-stellar-sdk/keypair"
	"github.com/stellar/go-stellar-sdk/txnbuild"

	"github.com/stelfin/stelfin/internal/config"
	"github.com/stelfin/stelfin/signer"
)

// operatorSigner is whatever signs as the operator: the seed in the
// environment, or a key held in Cloud KMS.
func operatorSigner(ctx context.Context, cfg *config.Config, log *slog.Logger) (signer.Signer, error) {
	if cfg.KMSKey == "" {
		// config.validate has already required the mainnet acknowledgement.
		return signer.NewLocal(cfg.TreasurySeed, cfg.NetworkPassphrase, true)
	}
	service, err := signer.NewGCPKMS(signer.GCPKMSConfig{
		KeyVersion:      cfg.KMSKey,
		APIURL:          cfg.KMSAPIURL,
		CredentialsFile: cfg.GoogleCredentialsFile,
		MetadataHost:    cfg.GCEMetadataHost,
	})
	if err != nil {
		return nil, err
	}
	remote, err := signer.NewRemote(ctx, service, cfg.NetworkPassphrase, cfg.OperatorAddress)
	if err != nil {
		return nil, err
	}
	address, err := remote.Address(ctx)
	if err != nil {
		return nil, err
	}
	// The web-auth key signs material a stranger chose, so it must not be the
	// account that pays. With a seed, config can see this; here only now.
	if cfg.WebAuthSeed != "" {
		webAuth, err := keypair.ParseFull(cfg.WebAuthSeed)
		if err != nil {
			return nil, fmt.Errorf("parse web-auth seed: %w", err)
		}
		if webAuth.Address() == address {
			return nil, errors.New("STELFIN_WEBAUTH_SEED must not be the operator's account")
		}
	}
	log.Info("operator signs through cloud kms", "account", address)
	return remote, nil
}

// signTransaction adapts a signer to the function the service takes. The
// signer bounds its own call.
func signTransaction(
	s signer.Signer, network string,
) func(*txnbuild.Transaction) (*txnbuild.Transaction, error) {
	return func(tx *txnbuild.Transaction) (*txnbuild.Transaction, error) {
		res, err := s.Sign(context.Background(), signer.Request{
			Purpose: signer.PurposeSponsor, Network: network, Tx: tx,
		})
		return res.Tx, err
	}
}

func signFeeBump(
	s signer.Signer, network string,
) func(*txnbuild.FeeBumpTransaction) (*txnbuild.FeeBumpTransaction, error) {
	return func(tx *txnbuild.FeeBumpTransaction) (*txnbuild.FeeBumpTransaction, error) {
		res, err := s.Sign(context.Background(), signer.Request{
			Purpose: signer.PurposeFeeBump, Network: network, FeeBump: tx,
		})
		return res.FeeBump, err
	}
}
