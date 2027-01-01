# Contracts workspace

This directory contains the Rust Soroban workspace used by stelfin for on-chain treasury operations. It is a Cargo workspace with two members:

## Packages

- **dao-treasury** — The core treasury contract. Handles proposal lifecycle, approval policies, and payments. Its WASM hash is committed to `contracts/deployments.json` and checked against Horizon to ensure deployment integrity.
- **connector-registry** — Declares and indexes org-level connectors (e.g. spreadsheets, MCP endpoints). Connectors are used only after the treasury's signers have signed a statement of intent.

## Building & Testing

The workspace uses `make test-contracts` (Rust) and `make build-contracts` to produce the WASM blobs that are pinned in `contracts/deployments.json`. The first build downloads the Soroban SDK and can take about ten minutes; subsequent builds are incremental.

All contract unit tests live under `contracts/dao-treasury/` and `contracts/connector-registry/`. Integration tests exercise the full flow from chat message to on-chain proposal.

## Deployment metadata

- `contracts/deployments.json` — Maps each contract's pinned WASM hash to its Cargo workspace version and brief description. The hash is verified on-chain during every payment; a mismatch signals an unintended code change.
- `contracts/treasuryabi/` — Go ABI definitions (`*.go` files) generated from the contract's `contractspecv0` section. Used by the API layer to decode contract call arguments.

## Running locally

```bash
# Build the contracts and verify the deployment hashes
make build-contracts

# Run the contract test suite
make test-contracts
```

See `docs/architecture.md` for the high-level design decisions behind why non-custodial custody was chosen and how the contracts fit into the overall stelfin architecture.

## License

MIT, as in the repository's [LICENSE](../LICENSE).
