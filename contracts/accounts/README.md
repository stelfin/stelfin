# Smart-account treasury (spike)

**This is a spike. It is not deployed, it has no entry in `../deployments.json` or
`../registry.go`, and nothing in stelfin calls it.** It exists to answer one question
before the build starts: can a treasury be a smart account built from OpenZeppelin
[`stellar-accounts` 0.8.0](https://github.com/OpenZeppelin/stellar-contracts/tree/v0.8.0/packages/accounts),
with the members as `Delegated` signers using the wallets they already have? The
mapping from stelfin's approval policy onto its rules is written down in
`docs/architecture.md`, under "On chain, for a smart-account treasury (proposed)".

`dao_treasury` is not touched, and it keeps no approval policy.

## What is here

- `treasury-account/`: the account. Its constructor takes the members, a threshold
  and a deployed `threshold-policy`. It writes one `Default` rule with the members as
  `Delegated` signers and the policy attached. `__check_auth` is OpenZeppelin's
  `do_check_auth`, and the rule-management functions are OpenZeppelin's defaults, so
  each of them needs the account's own authorisation, and therefore the threshold.
  It has no `execute` entry point and no upgrade path yet.
- `threshold-policy/`: OpenZeppelin's `simple_threshold` policy as a contract, the
  same as `examples/multisig-smart-account/threshold-policy` at v0.8.0. One deployment
  serves every treasury, because its state is keyed by account and by rule.

## Why a workspace of its own

`stellar-accounts` 0.8.0 is built on `soroban-sdk` 28. `../Cargo.toml` pins
`soroban-sdk = "=27.0.6"` so that the committed WASM hashes of `dao_treasury` and
`connector_registry` stay reproducible.

Moving that workspace to 28 would change both hashes, and so need a maintainer upload
of two deployed contracts, for the sake of a contract that is still a spike. A
separate workspace keeps them byte for byte as they are. It has its own lock file and
the same exact pin, `soroban-sdk = "=28.0.0"`. When the smart account is agreed, the
two workspaces can be merged on whichever SDK the deployed contracts move to next.

## Running it

    cargo test --manifest-path contracts/accounts/Cargo.toml    # part of make test-contracts
    make build-accounts                                           # stellar contract build

Since `soroban-sdk` 28, a plain `cargo build --target wasm32v1-none` is not enough for
a release WASM. Use `stellar contract build` (`stellar-cli` 25.2.0 or later).

**On Windows with the GNU toolchain** the tests do not link. The crate exports no
symbols natively, so GNU ld exports every global symbol instead. That comes to more
than the 65,535 a DLL can hold (`export ordinal too large`). This hits
`stellar-accounts` itself, which is a `cdylib`, and so every crate that depends on
it. Linux and macOS, which CI uses, are not affected. Locally, turn the automatic
export off:

    cargo test --manifest-path contracts/accounts/Cargo.toml \
      --config 'target.x86_64-pc-windows-gnu.rustflags=["-C","link-arg=-Wl,--exclude-all-symbols"]'
