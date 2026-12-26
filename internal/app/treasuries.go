package app

import (
	"errors"
	"fmt"
	"log/slog"

	"github.com/stellar/go-stellar-sdk/keypair"

	"github.com/stelfin/stelfin/api"
	"github.com/stelfin/stelfin/contracts"
	"github.com/stelfin/stelfin/crosschain"
	"github.com/stelfin/stelfin/internal/config"
	"github.com/stelfin/stelfin/signer"
)

// contractTreasuriesFor works out whether this deployment can hold a treasury
// in a contract, and with what.
//
// Two things have to be true, and neither is a reason not to start: there is a
// Soroban RPC to reach a contract through, and the treasury code this binary
// was built with has been uploaded to the network it is running on. Without
// either the answer is nil, the commands that need it are not offered, and the
// log says which was missing.
//
// The code's hash comes from the manifest compiled into the binary, not from
// configuration. What a treasury created here runs is a property of the build,
// and a variable that could point it at other code would be a way to hand a
// workspace a treasury that is not the one this source describes.
func contractTreasuriesFor(
	cfg *config.Config, operator signer.Signer, operatorAddress string, log *slog.Logger,
) (*api.ContractTreasuryConfig, error) {
	if !cfg.HasSoroban() {
		log.Info("no soroban rpc configured; treasuries held by a contract are not offered")
		return nil, nil
	}
	deployment, err := contracts.Lookup(contracts.DAOTreasury, networkName(cfg))
	if errors.Is(err, contracts.ErrNotDeployed) {
		log.Warn("the treasury contract has not been uploaded to this network; "+
			"treasuries held by a contract are not offered", "network", networkName(cfg))
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	relay, relayAddress := operator, operatorAddress
	if cfg.RelaySeed != "" {
		kp, err := keypair.ParseFull(cfg.RelaySeed)
		if err != nil {
			return nil, fmt.Errorf("parse relay seed: %w", err)
		}
		relay, err = signer.NewLocal(cfg.RelaySeed, cfg.NetworkPassphrase, true)
		if err != nil {
			return nil, err
		}
		relayAddress = kp.Address()
	}
	guarded, err := guardedTreasuriesFor(networkName(cfg))
	if errors.Is(err, contracts.ErrNotDeployed) {
		log.Warn("the smart-account contracts have not been uploaded to this network; "+
			"guarded treasuries are not offered", "network", networkName(cfg))
	} else if err != nil {
		return nil, err
	}
	if cfg.CrosschainURL != "" {
		if guarded == nil {
			return nil, errors.New("app: STELFIN_CROSSCHAIN_URL is set, and the contracts that pay other chains " +
				"are not on this network")
		}
		if guarded.Crosschain, err = crosschain.New(cfg.CrosschainURL); err != nil {
			return nil, err
		}
		log.Info("treasuries can pay other chains", "chains", crosschain.Names())
	}
	log.Info("treasuries held by a contract are available",
		"wasm_hash", deployment.WasmHash, "relay", relayAddress,
		"relay_is_operator", relayAddress == operatorAddress)

	return &api.ContractTreasuryConfig{
		WasmHash:     deployment.WasmHash,
		RelayAddress: relayAddress,
		SignRelay:    signTransaction(relay, cfg.NetworkPassphrase),
		Guarded:      guarded,
	}, nil
}

// guardedTreasuriesFor reads what a treasury held by a smart account needs from
// the manifest: the account's code, and the policy contracts it shares with
// every other one.
func guardedTreasuriesFor(network string) (*api.GuardedConfig, error) {
	account, err := contracts.Lookup(contracts.TreasuryAccount, network)
	if err != nil {
		return nil, err
	}
	out := &api.GuardedConfig{WasmHash: account.WasmHash}
	for name, at := range map[string]*string{
		contracts.BridgePolicy:    &out.Policies.Bridge,
		contracts.PayeePolicy:     &out.Policies.Payees,
		contracts.SpendingPolicy:  &out.Policies.Spending,
		contracts.ThresholdPolicy: &out.Policies.Threshold,
	} {
		deployment, err := contracts.Lookup(name, network)
		if err != nil {
			return nil, err
		}
		if deployment.Instance == "" {
			return nil, fmt.Errorf("%w: %s has no shared instance on %s", contracts.ErrNotDeployed, name, network)
		}
		*at = deployment.Instance
		out.PolicyCode = append(out.PolicyCode, deployment.WasmHash)
	}
	return out, nil
}
