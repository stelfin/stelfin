# Recovering from a Stellar testnet reset

Stellar resets testnet periodically (roughly quarterly). A reset wipes every
account, trustline, balance, uploaded contract WASM, and deployed contract
instance, and restarts ledger sequences from the beginning.

Because different commands fail in different ways after a reset, this runbook
explains how to tell a testnet reset from a local bug, what a contributor does
locally, and what only a maintainer can do.

## 1. How to recognise a testnet reset

### Check Horizon's root endpoint and earliest ledger

Read the testnet's current ledger and earliest retained ledger from Horizon:

```bash
curl -fsSL https://horizon-testnet.stellar.org/ \
  | jq '{network_passphrase, history_latest_ledger, history_elder_ledger, history_latest_ledger_closed_at}'
```

Then fetch the elder ledger's close timestamp to see when the current testnet
history began (the approximate reset date):

```bash
elder=$(curl -fsSL https://horizon-testnet.stellar.org/ | jq -r '.history_elder_ledger')
curl -fsSL "https://horizon-testnet.stellar.org/ledgers/${elder}" | jq '{sequence, closed_at}'
```

Compare `closed_at` against the `uploaded_at` dates in
[`contracts/deployments.json`](../contracts/deployments.json). If testnet's
elder ledger is newer than any `uploaded_at` date — or `history_latest_ledger`
is lower than your local `STELFIN_SOROBAN_START_LEDGER` — testnet has been
reset since those contracts were uploaded or your local state was created.

### Symptoms by command

- **`make test-deploy`** (`TestTheCommittedHashesAreOnChain` in
  `contracts/registry_integration_test.go`): fails on every pinned contract
  whose WASM code entry was wiped, printing:

  ```text
  the network has no contract code under <wasm_hash>.
  deployments.json names an upload (<upload_tx>) that testnet does not have — either it never happened, or testnet has been reset since.
  ```

- **`TestContractTreasuryEndToEnd`** (`e2e/dao_test.go`, and the guarded /
  cross-chain contract e2e tests): fails when `/create-treasury` tries to
  deploy a contract instance from the pinned `wasm_hash` (or reference a pinned
  policy `instance` address) that no longer exists on chain, so the reply does
  not match `"is created, and held by a contract at"`.
- **`make dev`** (`cmd/stelfin-dev`): reuses `.dev/operator.seed` and
  `.dev/postgres`. At startup `ensureFunded` sees Horizon return `404` for the
  operator account and logs
  `operator account does not exist yet; asking friendbot`, re-funding the
  operator automatically — **however**, `.dev/postgres` still holds old
  workspaces, linked wallets, treasuries, and ingestion cursors pointing at
  accounts and contracts that vanished in the reset.
- **`STELFIN_SOROBAN_START_LEDGER`**: if set in `.env` or your shell to a
  ledger sequence from before the reset, that sequence is now meaningless (and
  likely ahead of the new `history_latest_ledger`), so Soroban token-event
  ingestion cannot read from it.

## 2. What a contributor does locally

> **Do not upload contracts to testnet yourself and do not edit `upload_tx`,
> `uploaded_at`, or `instance` in `contracts/deployments.json`.** As noted in
> [`CONTRIBUTING.md`](../CONTRIBUTING.md), contract uploads spend from the
> project's deployer account and are maintainer-only.

1. **Reset local dev state** (clears `.dev/postgres` and throwaway seeds under
   `.dev/`):

   ```bash
   rm -rf .dev/
   ```

2. **Refresh `STELFIN_SOROBAN_START_LEDGER`** if you set it in `.env` or your
   shell:

   ```bash
   curl -fsSL https://horizon-testnet.stellar.org/ | jq '.history_latest_ledger'
   ```

   Update `STELFIN_SOROBAN_START_LEDGER` in `.env` to that ledger number (or
   leave it unset if you are not running Soroban token-event ingestion).

3. **Start fresh locally:**

   ```bash
   make dev
   ```

   `cmd/stelfin-dev` creates a clean embedded Postgres under `.dev/postgres`,
   generates fresh throwaway seeds, and funds the new operator account through
   friendbot.

4. **Confirm on-chain contract status:**

   ```bash
   make test-deploy
   ```

   If `make test-deploy` still fails with `the network has no contract code
   under ...`, the maintainer has not yet re-uploaded the contracts after the
   reset. Ordinary unit and integration checks (`make check`) do not touch
   testnet and continue to pass; wait for the maintainer's re-upload before
   re-running contract e2e tests (`make e2e`).

## 3. What only a maintainer does

After a testnet reset, a maintainer must re-publish the pinned contract code
and shared policy instances using the project's deployer account:

1. **Verify the pinned toolchain and rebuild the committed WASM hashes**
   (without changing source):

   ```bash
   make check-wasm-tools
   make build-contracts
   make build-accounts
   make verify-wasm
   ```

2. **Re-fund the deployer account on the new testnet** (e.g. via friendbot) and
   re-upload each contract WASM listed in
   [`contracts/deployments.json`](../contracts/deployments.json) (`dao_treasury`,
   `connector_registry`, `treasury_account`, `bridge_policy`,
   `threshold_policy`, `spending_policy`, `payee_policy`) with
   `stellar contract upload --network testnet`.
3. **Re-deploy the shared policy instances** (`bridge_policy`,
   `threshold_policy`, `spending_policy`, `payee_policy` — passing the
   constructor arguments for `bridge_policy` once the testnet bridge contracts
   are live) with `stellar contract deploy --network testnet`.
4. **Update [`contracts/deployments.json`](../contracts/deployments.json)**
   with the new `upload_tx`, `uploaded_at`, and (for shared policy contracts)
   new `instance` addresses, leaving every `wasm_hash` unchanged unless the
   contract source itself changed.
5. **Verify on chain and end-to-end:**

   ```bash
   make test-deploy
   make e2e
   ```

   `make test-deploy` confirms every hash in `contracts/deployments.json`
   matches the exact WASM bytes served back by Soroban RPC on the new testnet.
