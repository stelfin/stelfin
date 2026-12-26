# The guarded treasury

A treasury held by a smart account built from OpenZeppelin
[`stellar-accounts` 0.8.0](https://github.com/OpenZeppelin/stellar-contracts/tree/v0.8.0/packages/accounts),
with the members as `Delegated` signers using the wallets they already have. What one
member may pay alone, in which asset, how much of it in a day and to whom, are rules
in the account, which the network checks on every payment.

It is on testnet, pinned in `../deployments.json`, and is what the bot creates for
`/create-treasury ops alone:500 together:2`. **It has not been audited.** Which parts
of stelfin's approval policy it covers, and which it does not, is in
`docs/architecture.md`, under "On chain, for a smart-account treasury".

`dao_treasury` is not touched, and it keeps no approval policy.

## What is here

- `treasury-account/`: the account. Its constructor takes the members, a threshold,
  the addresses of the four policies below, and a list of pay rules. It writes one
  `Default` rule with the members as `Delegated` signers, which needs the threshold,
  and one narrower rule for each pay rule: one asset, fewer signatures, a limit over a
  window, and a payee list if there is one. All of it happens in the transaction that
  creates the account, so whoever sends that has no say in it afterwards. `__check_auth` is OpenZeppelin's
  `do_check_auth`, and the rule-management functions are OpenZeppelin's defaults, so
  each of them needs the account's own authorisation, and therefore the threshold.
  It has no `execute` entry point and no upgrade path yet.
- `threshold-policy/`: OpenZeppelin's `simple_threshold` policy as a contract, the
  same as `examples/multisig-smart-account/threshold-policy` at v0.8.0. One deployment
  serves every treasury, because its state is keyed by account and by rule.
- `spending-policy/`: OpenZeppelin's `spending_limit` policy as a contract, shared in
  the same way. The limit is the rule's, so it is one amount for all the members
  together, over a rolling window.
- `payee-policy/`: a payee list, stelfin's own and not OpenZeppelin's. A
  `CallContract(token)` rule it is attached to can `transfer` that token to the
  listed payees and do nothing else. It holds up to 200 payees per account and rule,
  and only the account can change its list. It does not count signers, so it goes
  beside `threshold-policy` on the same rule, and it does not bind the `Default`
  rule. `treasury-account` attaches it to a pay rule that has a list. Its limits and measured cost are in the
  documentation at the top of `src/lib.rs`.

- `bridge-policy/`: stelfin's own, for a treasury that also pays addresses on other
  chains. It is attached by itself to a `Default` rule, since such a payment calls three
  contracts, and it lets that rule do only this: `transfer` the token to a listed payee,
  or send it through Xebra's bridge to a listed address on a listed chain. Both count
  against one limit. It checks the burn that Circle carries out, and not only the
  request to the bridge: the recipient, the chain, that nobody is named to hold the
  delivery up, and that Circle's fee is under a tenth. It counts signers itself, so a
  rule that lost it would need every signer and not just one. It also lets Xebra's batch
  router make several of these payments in one call, and checks each of them the same
  way. The bridge, the router and Circle's contract are fixed when it is deployed. `treasury-account` uses it in place of the
  other three when a pay rule names recipients on other chains.

## Why a workspace of its own

`stellar-accounts` 0.8.0 is built on `soroban-sdk` 28. `../Cargo.toml` pins
`soroban-sdk = "=27.0.6"` so that the committed WASM hashes of `dao_treasury` and
`connector_registry` stay reproducible.

Moving that workspace to 28 would change both hashes, and so need a maintainer upload
of two deployed contracts that have not changed. A separate workspace keeps them byte
for byte as they are. It has its own lock file and the same exact pin,
`soroban-sdk = "=28.0.0"`. The two workspaces can be merged on whichever SDK the
deployed contracts move to next.

## Running it

    cargo test --manifest-path contracts/accounts/Cargo.toml    # part of make test-contracts
    make build-accounts                                           # stellar contract build
    make demo-treasury                                            # create one on testnet and try to break it
    make demo-crosschain                                          # the same, in three assets, paying addresses on five other chains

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
