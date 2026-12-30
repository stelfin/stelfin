# Contributing to stelfin

Thanks for considering a contribution. stelfin moves real money, so the bar for
changes touching intent verification, settlement, or the ledger is higher than
for a typical web app — read this before opening a pull request.

## Before you begin

- Read [docs/architecture.md](docs/architecture.md) first. It explains *why* the system is shaped the
  way it is: why custody was rejected, why the intent-verification scheme has
  the checks it has, and what tradeoffs were accepted on purpose rather than by
  accident. A change that looks like a simplification is often reopening a
  question already settled there.
- Read [docs/threat-model.md](docs/threat-model.md) if your change touches any
  trust boundary (webhooks, decoder/intent verification, signing pages,
  submission, RPC/Horizon responses, connectors, or MCP tokens) — it maps each
  boundary to the controls and tests that enforce it.
- If you want the guided version — one payment walked through the code, from the
  webhook to the ledger row, with the Stellar terms explained — read
  [docs/codebase-tour.md](docs/codebase-tour.md).
- Read the [Code of Conduct](CODE_OF_CONDUCT.md). All participation is expected
  to follow it.
- Open an issue before starting non-trivial work, so the approach can be agreed
  on before code is written.

## Development setup

You need Go and Node 22+ (Node is required for `make test-js`, which `make check` runs).

```bash
git clone https://github.com/stelfin/stelfin.git
cd stelfin
make check              # fmt + vet + full Go and JS test suite
make dev                # start the server locally on http://localhost:8080
```

No `.env` file is required for local development. `make dev` (`cmd/stelfin-dev`)
starts an embedded Postgres under `.dev/postgres`, generates throwaway testnet
keys under `.dev/`, and uses the testnet USDC issuer by default. Tests bring up
their own embedded Postgres too — see `internal/pgtest` — so no local database
or Docker setup is required. The first run downloads a Postgres binary and caches
it under `$HOME`.

Only create a local `.env` when you want to wire up optional integrations — for
example, a Telegram bot token and webhook secret (`STELFIN_TELEGRAM_BOT_TOKEN`,
`STELFIN_TELEGRAM_WEBHOOK_SECRET`), Discord credentials, or a decoder API key
(`ANTHROPIC_API_KEY`). See [docs/running-locally.md](docs/running-locally.md)
for details.

Copying `.env.example` (`cp .env.example .env`) is for configuring a deployment
(`cmd/stelfind`), where every required value must be filled in explicitly.

### The parts `make check` does not cover

`make check` is the Go and browser-script loop. Two other parts of the repo have
their own toolchain and their own command, and CI runs all of them:

| You changed          | You need                                  | Run                                                |
| -------------------- | ----------------------------------------- | -------------------------------------------------- |
| `contracts/` (Rust)  | rustup, and the pinned `stellar` CLI      | `make test-contracts`, then `make verify-wasm`     |
| `contracts/` (Rust)  | Rust with `rustfmt` and `clippy`          | `make lint-contracts`                              |
| `marketing/` (Next)  | Node                                      | `make check-web`                                   |
| anything on testnet  | network access                            | `make e2e` (see [running locally](docs/running-locally.md)) |

Contracts are deliberately outside `make check`: a first Rust build takes about ten
minutes and would make the ordinary loop unusable for anyone touching Go. Run
`make test-contracts` whenever a contract changes.

A contract change has one more step. The committed WASM hashes in
`contracts/deployments.json` and the README table are the proof of what is on
chain, so if your change alters the built WASM the hash changes too. Open the PR
with the code and the new hash from `make build-contracts`; **do not upload to
testnet yourself and do not edit the upload transaction** — a maintainer does the
upload, because it spends from the project's deployer account. `make test-deploy`
(which reads the code back from testnet) will fail on your branch until then, and
that is expected.

### Which tools build the committed hashes

The WASM hash depends on more than the source: rustc and the `stellar` CLI each
write their own version into the contract (`rsver` and `cliver` in its
`contractmetav0` section), so the same source built with another compiler or
CLI is a different hash. Both are pinned:

| Tool         | Version  | Pinned in                                       |
| ------------ | -------- | ----------------------------------------------- |
| rustc        | `1.97.1` | `contracts/rust-toolchain.toml` (rustup reads it, with the `wasm32v1-none` target) |
| `stellar`    | `25.2.0` | `STELLAR_CLI_VERSION` in the `Makefile`         |
| soroban-sdk  | `27.0.6` | `contracts/Cargo.toml`                          |

Install the CLI from its
[v25.2.0 release](https://github.com/stellar/stellar-cli/releases/tag/v25.2.0)
(or `cargo install --locked stellar-cli --version 25.2.0`). `make
build-contracts` and `make verify-wasm` refuse to run with any other version
rather than produce a hash that matches nothing.

These versions were not guessed. The contract-code entry on testnet *is* the
WASM, and its `contractmetav0` section names the tools that built it, so you can
check them yourself:

```bash
stellar contract fetch --wasm-hash e229a1d4f0fcbe5deb9abb78ed99db0c186a4254d15bf62c04e0727d9e64d14a \
  --network testnet -o dao_treasury.wasm
stellar contract info meta --wasm dao_treasury.wasm   # rsver 1.97.1, cliver 25.2.0#2848488…
```

`make verify-wasm` rebuilds both contracts with those tools and compares them to
`contracts/deployments.json`; unlike the plain test, it fails instead of skipping
when a tool is missing. CI runs it on every PR that touches `contracts/` and on
every push to `main`. If you bump either version, every hash changes and both
contracts need a new upload, so that is a maintainer's change, not a drive-by.

## Reporting a vulnerability

Do not open a public issue for a security problem. Follow
[SECURITY.md](SECURITY.md).

## Workflow

1. Fork the repo and create a branch off `main`.
2. Make your change, with tests. See [Code Standards](#code-standards) below
   for what's expected of tests in this repo specifically.
3. Run `make check` locally before opening a PR — CI will run the same thing.
4. Open a PR against `main` with a clear description of what changed and why.
   Link the issue it addresses.
5. Address review feedback. Once approved, a maintainer will merge.

## Code Standards

### GitHub Actions

Pin each external action to its full 40-character commit SHA and put the
matching release tag or ref in a trailing comment. Verify the commit in the
action's upstream repository. Dependabot checks GitHub Actions weekly.

Set `permissions` explicitly on each workflow and job. Use `contents: read`
for checkout and grant extra access only to the job that needs it.

### Money

All amounts flow through `internal/money`, the fixed-point type built to avoid
float rounding on real currency. Never introduce a second numeric
representation of an amount (`float64`, raw `int64` cents, `string` parsed ad
hoc) anywhere on the path from a user's message to a settled payment. If
`internal/money` doesn't do something you need, extend it — don't work around
it.

Run `make lint-money` to check the payment packages listed in the Makefile.
It flags floating-point types and variables, `strconv.ParseFloat`, and
decoding JSON into interface values without a prior `UseNumber()` call on
the same decoder. The check is local to each function. For a non-monetary
use, put `//money:float-ok <reason>` at the end of the affected line.

### Trust boundaries

The decoder (`api/decoder`) turns free-text chat messages into a structured
intent using an LLM. That output is **untrusted** the same way any external
input is: it must pass through `api/intent`'s tokenizer, verifier, and
normalizer before it can affect a balance, and the user must confirm the exact
terms on the signed confirmation link before anything settles. Do not add a
path where decoder output — or any other unverified input — can trigger
settlement directly.

### Tests

- New logic in `internal/money`, `api/intent`, `ledger`, or `settlement` needs
  tests that exercise the edge cases, not just the happy path — these are the
  packages closest to moving money.
- `ledger` and `settlement` tests exercise Postgres/Stellar interaction
  directly rather than mocking it out; follow that pattern for new tests in
  those packages rather than introducing a mock-based style.
- Run `make test-race` before submitting anything touching concurrency
  (webhook handling, ingestion).

### Commits

This repo uses [Conventional Commits](https://www.conventionalcommits.org/)
with a scope, matching the existing history:

```
feat(api): add enroll tokens, versioned separately from confirm tokens
fix(ledger): correct rounding in double-entry balance check
```

Common types: `feat`, `fix`, `refactor`, `test`, `docs`, `chore`. Scopes match
the top-level package touched: `api`, `core`, `chat`, `ledger`, `settlement`,
`ingestion`, `identity`, `signer`, `connector`, `mcp`, `contracts`, `web` (the
signing pages), `marketing` (the site), `config`, `e2e`, `deploy`.

## Pull request checklist

- [ ] `make check` passes locally.
- [ ] New/changed behavior has test coverage.
- [ ] If the change touches `internal/config` or `.env.example`, both are
      updated together.
- [ ] If the change touches the intent-verification scheme or custody model,
      [docs/architecture.md](docs/architecture.md) is updated to match.
- [ ] If the change touches `contracts/` or `marketing/`, the matching command in
      [the table above](#the-parts-make-check-does-not-cover) passes.
- [ ] Commit messages follow the Conventional Commits format above.

## Questions

Open an issue, or start a discussion, if anything here is unclear or you're
unsure whether an approach fits before investing time in it.
