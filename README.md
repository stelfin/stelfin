# stelfin

**A non-custodial DAO treasury bot on Stellar, run from Telegram. Discord is coming soon.**

**Try it:** add [@stelfin_bot](https://t.me/stelfin_bot) to a Telegram group, or
see [stelfin.vercel.app](https://stelfin.vercel.app). Testnet only, not for real
money. Discord is coming soon: the transport is built but no public bot runs
it yet. To run your own, see
[docs/running-locally.md](docs/running-locally.md).

**Here from Stellar Hacks: Full Orbit?** See
[what we built for it](#what-we-built-during-full-orbit), or
[every commit since it began](https://github.com/stelfin/stelfin/compare/full-orbit-start...main).

## A group treasury its own bot cannot break

A bot that runs a group's money is usually a bot the group has to trust. In
stelfin you agree the rules in the chat, in one line:

```
/create-treasury ops alone:500 together:2 recipients:G…
```

Any one member may now pay up to 500 a day, by themselves, and only to those
recipients. Anything else takes two of them. Those rules are not kept in
stelfin's database. They are written into the treasury's own account on Stellar,
and the network checks every payment against them, stelfin's included.

So we tried to break one, using stelfin's own server key and then a member's,
with the bot's checks left out. Each attempt was sent to the network, and the
network refused it:

| What was sent | What the network did | Transaction |
| --- | --- | --- |
| Ada puts 60 XLM in | Paid | [341c00f0](https://stellar.expert/explorer/testnet/tx/341c00f0b35b076db150dac0b29227885325fa563564ea5d2f98ba7577c05019) |
| Ada alone pays 12 XLM to the listed payee | Paid | [664d195b](https://stellar.expert/explorer/testnet/tx/664d195bed5038492e1c6b74364ac66f9ad036ff2497b32a597cd4ae5b21f1b1) |
| stelfin's own server key signs a payment to itself | **Refused**: not one of the signers (3016) | [88ae7434](https://stellar.expert/explorer/testnet/tx/88ae7434879878d9afbc6a34a55c079f153b3196028ac1e3efe923a53f27f94c) |
| stelfin's own server says Ada signed, and she did not | **Refused**: no signature from Ada | [6db8ab23](https://stellar.expert/explorer/testnet/tx/6db8ab23e1a25ef071326539c7fe43689994a80016c761a76d96570d0828655b) |
| Ada alone pays a stranger | **Refused**: payee not on the list (4005) | [97efbb9e](https://stellar.expert/explorer/testnet/tx/97efbb9e84cb5513dc2ca58795cb094b1530b357f6ab0f60212e316cdb339db3) |
| Ada alone pays the listed payee more than is left of the day's limit | **Refused**: over the limit (3221) | [ebb536e1](https://stellar.expert/explorer/testnet/tx/ebb536e1bc451bb1746fe00a6f51d2771824b0e146513d6bc57b0f20a91ac637) |
| Ada alone removes the rule | **Refused**: one signature, two needed (3202) | [075830b7](https://stellar.expert/explorer/testnet/tx/075830b700514bd9e75e88549d2a1c3a8a20ae95249d8e7f19de5b9dc900fa60) |
| Ada and Ben together pay the stranger 5 XLM | Paid | [3a132ab0](https://stellar.expert/explorer/testnet/tx/3a132ab0ead4d12c00d89778a8d6b68ddaecbc242b79affe4aea60ce8777428c) |

That treasury is [`CAOGA5…5J72`](https://stellar.expert/explorer/testnet/contract/CAOGA5OJVF6NSY2AIQGHMEAZK63URPU7VNOVCREVOCMX4JT7CJ235J72),
created with a 20 XLM limit. Run it yourself, with a new treasury and new
throwaway accounts, in about two minutes. It needs Go and a network connection:

```bash
make demo-treasury
```

### Several coins, and other chains

A group holds more than one coin, and its bills are not all on Stellar. The same
line gives each coin a limit of its own, and lists addresses on other chains beside
those here:

```
/create-treasury ops alone:20 together:2 also:XLM=20,EURC:G…=5 recipients:G…,base:0x…,arc:0x…
/pay 5 to G… asset:XLM
/pay 5 to base:0x…, 3 to arc:0x…
```

The last line is two payments on two chains, with one link and one signature. Up to
five go at once, and either all of them go or none does. The USDC leaves the
treasury on Stellar and arrives as USDC on the other chain, usually within a minute,
and the page says when each has. It goes by
[Xebra](https://github.com/xebra-org/xebra)'s bridge, batch router and SDK, over
Circle's own transfer protocol, so nothing is wrapped and there is no pool to drain.
Base, Arc, Avalanche, Optimism and Polygon work, on their testnets.

The network checks each payment in a batch against the rules by itself. We tried to
send the money elsewhere:

| What was sent | What the network did | Transaction |
| --- | --- | --- |
| Ada puts 25 USDC in | Paid | [a9529393](https://stellar.expert/explorer/testnet/tx/a95293938e517aa03ea61d5bd546c37775ff52b38a3de90063657aafefd69b46) |
| Ada puts 30 XLM in | Paid | [bd44134c](https://stellar.expert/explorer/testnet/tx/bd44134c79259939d1f258593473c23e4c95524e96e3fa1451ca586be3fe96dd) |
| Ada puts 10 VOUCHER in | Paid | [802691ba](https://stellar.expert/explorer/testnet/tx/802691ba843d4cbeb0571305cd2b0bae0a848050b68f1967ff95b16e2c41c7ff) |
| Ben alone pays 3 USDC to the listed address on Stellar | Paid | [c477cbed](https://stellar.expert/explorer/testnet/tx/c477cbed17539f9073c5ca86b34dcd44f301879b736247f501a89eb2925e4b5d) |
| Ben alone pays 5 XLM to the same address | Paid | [63f60b41](https://stellar.expert/explorer/testnet/tx/63f60b411cf0a946233425451edf4c165c8c79383467a0c33e4dd91002935cbb) |
| Ada alone pays 2 VOUCHER to the same address | Paid | [5a5ff310](https://stellar.expert/explorer/testnet/tx/5a5ff3105bb07b3208b31d2a7bbcf08c86d3529ffc0d20d23e973aa365d2ec6f) |
| Ada alone sends 2 USDC to the listed address on Base | Paid, and arrived on [Base](https://sepolia.basescan.org/tx/0xd9aca303f7145ed4afe58012c3bcb80d13d1a5bb1ddb58ba6edf30a85d7dacae) | [15804dfa](https://stellar.expert/explorer/testnet/tx/15804dfa978358d58cf40eafcd6f489b2cb52517f571009756132f01f1796ad2) |
| Ada alone sends 11 USDC to five addresses on five chains, on one signature | Paid, and arrived on [Base](https://sepolia.basescan.org/tx/0x155be0aafd7d2e88de8e330f740d24e47c96ec739f131d537cf5a8cc2c06dcca), [Arc](https://testnet.arcscan.app/tx/0xfd381a9392605101d16141dfa6ec8a6e99b795b69978d727121e76de87496acd), [Avalanche](https://testnet.snowtrace.io/tx/0x3d14c26c8461f530a66ea1320ba36b8cae0181973ef2538c38c064ef5c21f68c), [Optimism](https://sepolia-optimism.etherscan.io/tx/0xb6d0f516be365291de0c404f563c3e9d9d7bcd0ef04d0b22e17ea4f61caa3729), [Polygon](https://amoy.polygonscan.com/tx/0x82df6fe604ce5230c7e9ae1815c34c458ce08e52fac5c208d147957429f32f2f) | [13d80cdf](https://stellar.expert/explorer/testnet/tx/13d80cdfdfa8768f74e8f413fbcf356e4efbbc12383477d0b33db635f16f1a86) |
| stelfin's own server key sends the treasury's money to Base and Arc | **Refused**: not one of the signers (3016) | [754f76e6](https://stellar.expert/explorer/testnet/tx/754f76e657b63492a401a33ec4a50fe6fa3c304c86aadd088f4b5996a5a3ebe3) |
| Ada alone sends to a listed address and, in the same batch, to one that is not | **Refused**: address not on the list (4105) | [80e5adc4](https://stellar.expert/explorer/testnet/tx/80e5adc4c71ebdd9d2b5a86787f43ecaed2007288f8f42eb86cff0f102d1564b) |
| Ada alone sends two payments that are each within what is left of the day's limit, and together over it | **Refused**: over the limit (3221) | [8ca38210](https://stellar.expert/explorer/testnet/tx/8ca38210e1c7c129b381a9cd30ac2a8205b5d3015c500ad79eef46c6f87f1b9e) |
| Ada alone sends to the listed address, on another chain | **Refused**: address not on the list (4105) | [f6a6ae0c](https://stellar.expert/explorer/testnet/tx/f6a6ae0c9cf1622d8dff659b333f12f440a8a07fe7658e93db56af67f7de7dc2) |
| Ada alone pays more XLM than is left of its own limit | **Refused**: over the limit (3221) | [4b1113c7](https://stellar.expert/explorer/testnet/tx/4b1113c74dd46585eaff04d95aa78b092365f9160e61638c9fad8685f08a920b) |

That treasury is [`CBKKYR…MG5V`](https://stellar.expert/explorer/testnet/contract/CBKKYRFRVM32C3WIEG65OKSOB3YRO3ITNYUHPT5XNMSPS6PY5DQDMG5V).
VOUCHER is a coin issued for the test, which stelfin was not told of beforehand.

Run it yourself, in about five minutes. It needs Go, Node 22 and a network
connection:

```bash
make demo-crosschain
```

**What it does not do yet.** It is on testnet and has not been audited. From the
chat you can make the payments one member may make alone. The account accepts a
payment signed by two, as the last row of the first table shows, but the bot
cannot collect the second signature yet, and nor can it change the rules once they
are set. Each limit is one amount shared by all the members. Only USDC goes to
other chains; the other coins are paid on Stellar. A payment to another chain
cannot be called back once it is sent, and the bridge it goes by has not been
audited either.

## What we built during Full Orbit

stelfin existed before Stellar Hacks: Full Orbit began on 14 December 2026: the
bot, the signing pages, treasuries held by a classic multisig account, and
treasuries whose members vote in a contract. The guarded treasury above is what
this entry is about, and all of the following was written since then, some of it by
the project's contributors (the commit history says who wrote what). The tag
[`full-orbit-start`](https://github.com/stelfin/stelfin/tree/full-orbit-start) marks the last
commit before the event opened, and
[this comparison](https://github.com/stelfin/stelfin/compare/full-orbit-start...main) lists
every commit after it:

- the policy contracts and the treasury account in [`contracts/accounts`](contracts/accounts),
  built on OpenZeppelin's smart accounts, with the payee list stelfin's own;
- the compiler from a policy to on-chain rules, and the encoding of them, in
  [`contracts/smartaccount`](contracts/smartaccount);
- signing for a smart account with one ordinary wallet signature
  ([`settlement/smartcall.go`](settlement/smartcall.go));
- the chat commands, and a signing page that refuses to sign if a payment asks
  for any authority beyond it;
- a limit for each coin a treasury holds;
- payments to other chains, one or several at once: the policy contract that limits them
  ([`contracts/accounts/bridge-policy`](contracts/accounts/bridge-policy)), and the
  use of Xebra's SDK and batch router, with every answer checked ([`crosschain`](crosschain));
- the live runs that produced the tables above ([`e2e/guarded_test.go`](e2e/guarded_test.go),
  [`e2e/crosschain_test.go`](e2e/crosschain_test.go)).

Xebra is a separate project with its own entry. Its bridge contract, batch router and SDK are
used here as published, and are not part of what this entry claims.

## What else it does

stelfin lets a DAO act on-chain from the group chat it already lives in: payments,
payroll, trustlines, swaps and contract calls, each a proposal that goes to the
treasury's signers. `/pay 250 to G…` opens a proposal; a sentence like "send 5 to mum" is turned
into a structured instruction and checked against the sender's own words. Either
way a human confirms it in a browser that re-derives the transaction from the XDR
before signing it.

The bot never holds a member's key. It adapts to the signing authority the DAO
already runs — a single signer or an M-of-N classic multisig — building and routing
transactions while the network decides whether they are authorized. Or the
treasury can be a contract its members vote in, with no admin over it: each member
signs their own vote from their own wallet, and the contract counts them, holds
the money and enforces the wait. The operator's own key sponsors reserves and
pays fees, and can move nothing else.

Beyond treasury operations, stelfin is a place to connect the other tools a community
already uses: a spreadsheet, somebody's MCP server, an endpoint that returns rows. A
connector is used only once the treasury's signers have signed a statement of what it
may do, at the weight a payment takes. What it returns is text: a payroll read from a
sheet becomes a draft, a person proposes it, and the signers sign that too.

The seams, the data model and the decisions behind them — why non-custodial, why the
browser re-derives what it signs, what was accepted on purpose — are in
[docs/architecture.md](docs/architecture.md).

> **Status: testnet.** The path from a chat message to a multisig payment on chain
> works and is exercised end to end by `make e2e`, as are trustlines, swaps, and a
> treasury held by a contract: created, funded, voted in, made to wait, and paid
> out. What that leaves, and the limits that are decisions, are in
> [docs/architecture.md](docs/architecture.md). Nothing here is on mainnet, and the
> server refuses to start there unless told to in so many words.

---

## Table of contents

- [A group treasury its own bot cannot break](#a-group-treasury-its-own-bot-cannot-break)
- [What we built during Full Orbit](#what-we-built-during-full-orbit)
- [What else it does](#what-else-it-does)
- [How it works](#how-it-works)
- [Tech stack](#tech-stack)
- [Getting started](#getting-started)
- [Environment variables](#environment-variables)
- [Contracts](#contracts)
- [Project layout](#project-layout)
- [Documentation](#documentation)
- [Contributing](#contributing)
- [License](#license)

---

## How it works

1. A member messages the bot. The webhook (`POST /webhook/{channel}`) authenticates
   the delivery, parses it into a channel-agnostic message, and either dispatches a
   slash command or hands free text to an LLM-backed decoder (`api/decoder`) that
   extracts a structured, untrusted intent — never a signing decision by itself.
2. The intent is tokenized, normalized, and verified (`api/intent`) against
   per-user rules: known recipient formats, amount bounds, replay protection.
3. The member gets back a private confirmation link (`GET /v1/confirm`) carrying a
   signed, single-use token in the URL fragment. Opening it renders the confirmation
   page (`web/`), which parses the envelope itself and refuses to show a sign button
   if its reading disagrees with the server's summary.
4. Confirming submits (`POST /v1/submit`), and the server settles the signed
   payment on Stellar (`settlement/`), paying its fee.
5. An ingestion worker (`ingestion/`) streams confirmed transactions back from
   Horizon and records them in an append-only, double-entry ledger (`ledger/`)
   backed by Postgres. The ledger is an index of what the chain did, never the
   authority for a balance.

A member with no wallet goes through `POST /v1/enroll` → `POST /v1/enroll/submit`,
which provisions a Stellar account for them (sponsored reserve, no custody) before
their first payment. Provisioning costs the operator real XLM, so it is off until
an admin of a workspace with a proved treasury turns it on, and capped after that;
`/reclaim` hands an account back and releases its reserve.

An admin can take a treasury's books out for reconciliation. `/statement 2026-11`
replies with a private link to a CSV of every movement in and out over the period,
with the opening and closing balance in each asset and the transaction hash on
every line. It is read from stelfin's own books, which follow a treasury from the
day it was linked. The link lasts 15 minutes and stops working if whoever asked
for it stops being an admin.

A treasury's signers can agree an approval policy on top of the account's own
thresholds: above an amount, a payment needs more different signers, or a signer
with the admin role; a payee list, with payments to anyone else refused or made
to need one more signer; and a wait before a newly listed payee can be paid.
`/policy` shows it. An admin asks for a change with `/policy tier 10000 signers 2`
and the like, and nothing changes until the signers have signed the whole new
version on the link page, with the weight a payment takes. **These rules are
enforced by stelfin, not by the network.** stelfin checks them before it proposes
a payment and again before it submits one; a signer who signs and submits with
another wallet is bound only by the account's thresholds. A treasury held by the
`dao_treasury` contract has no stelfin policy: its members' votes and its waiting
period are its rules, and the network enforces those. A guarded treasury has none
either: its rules are in its account.

## Tech stack

| Layer           | Technology                                      |
| --------------- | ----------------------------------------------- |
| Language        | Go 1.25                                         |
| Blockchain      | `github.com/stellar/go-stellar-sdk`             |
| Database        | PostgreSQL via `pgx/v5`, migrations via `goose` |
| Messaging       | Telegram Bot API; Discord Interactions (coming soon) |
| Intent decoding | Any OpenAI-compatible model, or Anthropic Claude; a fixed grammar with neither |

## Getting started

**Prerequisites:** Go 1.25+ and Node. No Postgres, no Docker — the tests and
the local server both bring up an embedded instance (see `internal/pgtest`).

```bash
git clone https://github.com/stelfin/stelfin.git
cd stelfin

# Format, vet, and run the full test suite
make check

# Run the server locally, on testnet. Reads .env if there is one, and
# generates whatever development keys it does not provide.
make dev

# Walk the whole flow against live testnet: set up a workspace, link a
# wallet, prove a 2-of-3 treasury, propose, sign, execute, check the chain.
make e2e

# The same, then every signing page walked in headless Chrome.
make e2e-browser
```

[docs/running-locally.md](docs/running-locally.md) covers connecting a real
Telegram bot and what each command does. A deployment runs `cmd/stelfind`
instead, configured entirely through its environment — see below.

Other useful targets: `make test-race`, `make cover`, `make fuzz-money`,
`make tidy`. Run `make help` for the full list.

## Environment variables

Copy `.env.example` to `.env` and fill in every required value — the server
validates configuration at boot (`internal/config`) and refuses to start rather
than run with a placeholder secret. See `.env.example` for the full list with
descriptions; the essentials:

| Variable                         | Required | Description                                                                             |
| -------------------------------- | -------- | --------------------------------------------------------------------------------------- |
| `STELFIN_BASE_URL`               | Yes      | Where the confirmation page is served from. Must be https (or `http://localhost`).      |
| `STELFIN_DATABASE_URL`           | Yes      | Postgres connection string.                                                             |
| `STELFIN_NETWORK`                | No       | `testnet` (default) or `public`.                                                        |
| `STELFIN_TREASURY_SEED`          | One of   | Operator key: pays fees, sponsors reserves. In the environment, so testnet-minded.       |
| `STELFIN_KMS_KEY`                | these    | Cloud KMS key version that signs as the operator instead. See docs/architecture.md.      |
| `STELFIN_OPERATOR_ADDRESS`       | No       | Account the KMS key signs for, if not its own (after a rotation).                        |
| `STELFIN_ASSET_CODE` / `_ISSUER` | Yes      | The asset users transact in (network-specific issuer).                                  |
| `STELFIN_ANCHOR_DOMAIN`          | No       | Anchor that pays bank accounts (SEP-24). Off when unset. See docs/running-locally.md.   |
| `STELFIN_ANCHOR_CURRENCY`        | With it  | What bank accounts are paid in, like `iso4217:USD`.                                     |
| `STELFIN_SANCTIONS_LIST`         | No       | File of addresses no payment may go to. Off when unset. See docs/architecture.md.        |
| `STELFIN_SANCTIONS_MAX_AGE`      | No       | How old that file may be before payments stop. Default `168h`; `0` for any age.          |
| `STELFIN_WEBAUTH_SEED`           | With a chat platform | Signs SEP-10 challenges. Must differ from the treasury seed. Required once Telegram or Discord is configured: without it nobody can link a wallet or a treasury. |
| `STELFIN_TELEGRAM_BOT_TOKEN`     | No       | Telegram bot token. Required together with the webhook secret.                          |
| `STELFIN_TELEGRAM_WEBHOOK_SECRET`| No       | Echoed back on every delivery — Telegram does not sign, so this authenticates it. ≥32. stelfin registers the webhook itself at start. |
| `STELFIN_TELEGRAM_API_URL`       | No       | Bot API root, for a self-hosted Bot API server. https, or this machine.                 |
| `STELFIN_SLACK_SIGNING_SECRET`   | No       | Slack app signing secret. Verifies each delivery. Required with the bot token.          |
| `STELFIN_SLACK_BOT_TOKEN`        | No       | Slack bot token (`xoxb-…`). Setup: docs/running-locally.md.                             |
| `STELFIN_SLACK_API_URL`          | No       | Overrides Slack's Web API root, for a proxy or a test.                                  |
| `STELFIN_DISCORD_PUBLIC_KEY`     | No       | Application public key. Verifies the Ed25519 signature on each delivery.                |
| `STELFIN_DISCORD_BOT_TOKEN`      | No       | Discord bot token. Required with the public key and application id.                     |
| `STELFIN_DISCORD_APPLICATION_ID` | No       | Application snowflake, for followups and command registration.                          |
| `STELFIN_READONLY`               | No       | Kill switch: reads keep working, nothing is built or submitted.                         |
| `STELFIN_MAX_PAYMENT` / `_DAILY` | Mainnet  | The deployment's own ceilings on treasury proposals. Workspaces set lower with `/limits`. |
| `STELFIN_MAINNET_ACK`            | Mainnet  | Must say `this deployment moves real funds`, or the server will not start on `public`.  |
| `STELFIN_READONLY_FILE`          | No       | While a file exists at this path, nothing is built or submitted. No restart needed.      |
| `STELFIN_CONTRACT_CALLS`         | No       | Allows calling allowlisted contracts. Off: such calls are not bounded by the ceilings.   |
| `STELFIN_SOROBAN_RPC_URL`        | No       | A Soroban RPC endpoint. With it, a treasury can be a contract its members vote in.       |
| `STELFIN_RELAY_SEED`             | No       | Sends the contract calls nobody signs for (create a treasury, carry out a passed proposal). Defaults to the treasury seed's account. The contract gives it no authority. |
| `STELFIN_CROSSCHAIN_URL`         | No       | Where `make crosschain-helper` answers. With it, a guarded treasury can pay addresses on other chains. Testnet only. |
| `STELFIN_CONNECTOR_KEY`          | No       | Seals connector endpoints and tokens at rest. Enables MCP and webhook connectors.        |
| `STELFIN_GOOGLE_SERVICE_ACCOUNT` | No       | Google service-account JSON (or `_FILE`). Enables spreadsheet connectors.                |
| `STELFIN_CONFIRM_TOKEN_SECRET`   | Yes      | Signs confirmation links. `openssl rand -hex 32`.                                       |
| `STELFIN_DECODER_API_KEY` / `_MODEL` / `_BASE_URL` | No | A model from any provider speaking the OpenAI format (Groq, OpenRouter, OpenAI…) to read sentences. |
| `ANTHROPIC_API_KEY`              | No       | The same, from Anthropic. With no model at all, a sentence is read only as `send 5 to mum`. |

## Contracts

Seven Soroban contracts, in `contracts/`, written in Rust. `dao_treasury` and
`connector_registry` come first here, and the five behind a guarded treasury after.

**`dao_treasury`** holds a DAO's policy and its proposals in one state machine:
members with voting weight, quorum and approval measured separately, a voting
period, a timelock, a rolling auto-spend allowance, and a list of recipients it
may pay. It has no admin. A payment, the policy, who is a member and who may be
paid are each a proposal, set once when the contract is created and changed
afterwards only by a vote that has passed and waited out its timelock; stopping
something during that wait is a vote too, and the one kind that does not wait.
`execute` takes no authorisation — once a proposal has passed and its timelock
has run, anyone may carry it out, because a contract whose funds need a specific
person online is a contract with a hostage.

**`connector_registry`** records what a DAO has allowed each connector to do.
It stores no credential, no token and no endpoint URL: everything in a contract
is public, so the endpoint is committed to as a salted hash. It pins the
connector's declared tool surface, which is the check a capability list cannot
make — a server granted "read a spreadsheet" that later answers with a tool
transferring funds passes every capability check and fails this one.

**`treasury_account`** is a guarded treasury: an OpenZeppelin smart account whose
signers are the members' own wallets. It is created with its rules in it. The rules
point at four policy contracts, each deployed once and shared: **`threshold_policy`**
and **`spending_policy`**, which are OpenZeppelin's, and **`payee_policy`** and
**`bridge_policy`**, for payments to other chains, which are stelfin's. See [contracts/accounts](contracts/accounts/README.md).

### What is on chain

Uploaded to **testnet**. One WASM upload per network; a contract instance per
DAO is created on demand and recorded in Postgres, not here.

| Contract             | WASM hash                                                          | Upload                                                                                                              |
| -------------------- | ------------------------------------------------------------------ | ------------------------------------------------------------------------------------------------------------------- |
| `dao_treasury`       | `e229a1d4f0fcbe5deb9abb78ed99db0c186a4254d15bf62c04e0727d9e64d14a` | [tx](https://stellar.expert/explorer/testnet/tx/16d9f08e497f778845b46e12a1d378ef573a5109912aebfa653984ad1387bc04) |
| `connector_registry` | `6cad0c30c52b95babaa4f84aa40df1418459b901acbaed57cbb3937d415bf3cf` | [tx](https://stellar.expert/explorer/testnet/tx/5d0ceaff2c884b2568c7806243d16e2b407ab2517c921e9d5bbebda587d6cf58) |

| Contract | WASM hash | Upload | Instance |
| --- | --- | --- | --- |
| `treasury_account` | `8e6a6eea75359a9a1bfff0d4c1668e739d4def66e25d65c4d20e0a35363d4082` | [tx](https://stellar.expert/explorer/testnet/tx/a8d2d754970c113c93cf5cda46ac5106f5302c1c5887527dd4caf0630904842e) | one per treasury |
| `threshold_policy` | `6d01a78b9a483baca06032151c5f586505f3a375d69631deee90f8d823487a7a` | [tx](https://stellar.expert/explorer/testnet/tx/e57c6c03d0e4d090d6cf47846fb6600ea6de4aa2a9fdeb55f9ec2c1965014c30) | [CAYOUQ…RTIM](https://stellar.expert/explorer/testnet/contract/CAYOUQNX5CTYZA32SF26EMH5SBPE4YMQ4WQMQTZAKSQS6Y5OBJAXRTIM) |
| `spending_policy` | `0d41238f009df884db5f0f591d7360f92f0aa94e598cbde518a063a03d9b99ce` | [tx](https://stellar.expert/explorer/testnet/tx/def280e82168f1aebf37cbfef24ec419f258ee1286d67bd3fb335c62484ca752) | [CA5KDG…JQ74](https://stellar.expert/explorer/testnet/contract/CA5KDGHNBGWEKZ5YOSJEORZMPHHJRCSO3QZCENIU4OATF6LFUSFDJQ74) |
| `payee_policy` | `644a87ade45ddb6d07418b6856ecd57f956b50cef324f43aeae0129c66d4757b` | [tx](https://stellar.expert/explorer/testnet/tx/531cb40ec3ba42899494f23fe0babd833e2d641cbaed3db72be634b22df254ca) | [CDHON2…V4ZF](https://stellar.expert/explorer/testnet/contract/CDHON2V7V53KHIIRMGOUJ3RA5W7QHICUNALT33VF6GNCQCPA26L2V4ZF) |
| `bridge_policy` | `4841a5a1c589dbf9795e8a5c6ebb53fc35885f22fc9a131c6b2c43a86b09bce8` | [tx](https://stellar.expert/explorer/testnet/tx/c7e65321b7d98b4979c51e8c37eaf7c0038343586522b6e41007d0a1e9638124) | [CDLMYA…N2UE](https://stellar.expert/explorer/testnet/contract/CDLMYAKK6ZCKYG2C3QVZTXPAQHMM4WUQ2W4LWPQ6Q6J65YL5ALXON2UE) |

Those hashes are not taken on trust. `contracts/deployments.json` is embedded in
the binary, one test rebuilds every contract and checks the hashes match this
source, and `go test -tags=integration ./contracts/` reads the contract-code
entry back off the network and hashes what it returns. The last of those cannot
pass unless the upload really happened.

All of them are built with rustc `1.97.1` (`contracts/rust-toolchain.toml`) and
`stellar` CLI `25.2.0` (`STELLAR_CLI_VERSION` in the `Makefile`); the WASM on
testnet names those same versions in its own metadata. Any other compiler or CLI
produces different bytes from the same source — see
[CONTRIBUTING.md](CONTRIBUTING.md#which-tools-build-the-committed-hashes).

```bash
make test-contracts    # the Rust suites, including the negative-auth tests
make build-contracts   # the release WASM the committed hashes come from
make verify-wasm       # rebuild and compare to the committed hashes (CI runs this)
make test-deploy       # prove those hashes are on testnet (needs network)
```

Mainnet is deliberately absent. A contract exists on testnet long before it
exists on mainnet, and `contracts.Lookup` reports that as an ordinary state
rather than an error.

## Project layout

| Path                | What it is                                                  |
| ------------------- | ----------------------------------------------------------- |
| `api/`              | HTTP server, webhook handling, submission, orchestration.   |
| `api/intent`        | Tokenizer, verifier, normalizer, resolver for user intents. |
| `api/decoder`       | Free text → structured intent: a model, backed by a fixed grammar. |
| `internal/money`    | Exact fixed-point money type.                               |
| `ledger/`           | Append-only, double-entry Postgres ledger and migrations.   |
| `settlement/`       | Stellar transaction building and submission.                |
| `ingestion/`        | Horizon → ledger reconciliation worker.                     |
| `chat/`             | The platform-agnostic contract every transport implements.  |
| `chat/chattest/`    | Fake transport and conformance suite for transports.        |
| `core/`             | Routing: tenancy, the delivery claim, roles, commands.      |
| `identity/`         | SEP-10 challenges, for proving control of an address.       |
| `ledger/store`      | Every query in the system, org-scoped.                      |
| `internal/telegram` | The Telegram Bot API transport.                             |
| `internal/discord`  | The Discord interactions transport.                         |
| `internal/config`   | Environment loading and validation.                         |
| `internal/pgtest`   | Embedded Postgres harness used by the test suite.           |
| `contracts/`        | The Soroban contracts, in Rust, and what is on chain.       |
| `contracts/treasuryabi` | Go ABI encoding/decoding for the Soroban treasury contract. |
| `signer/`           | The seam between stelfin and anything holding a key.        |
| `web/`              | Confirmation and enrollment pages served to the user.       |
| `marketing/`        | The public site, a separate Next.js module.                 |
| `internal/app`      | Wires everything above together and runs it.                |
| `cmd/stelfind`      | Server entrypoint, configured through the environment.      |
| `cmd/stelfin-dev`   | The same server for a laptop: embedded Postgres, `.env`.    |
| `cmd/stelfinctl`    | The operator's tool: list workspaces, suspend or resume one, check the configuration, show ingestion cursors. |
| `connector/`        | The connector model and guard (`egress`, `mcpclient`, `sheets`, `webhook`). |
| `mcp/`              | stelfin as an MCP server at `POST /mcp`: read, and a tier that can only draft. [Connecting an agent](docs/mcp.md). |
| `e2e/`              | The whole flow against live testnet (`make e2e`).           |

## Documentation

| Document                                     | What it covers                                                                                                    |
| -------------------------------------------- | ----------------------------------------------------------------------------------------------------------------- |
| [docs/running-locally.md](docs/running-locally.md) | Running it on a laptop, connecting a Telegram bot, and the flow command by command. |
| [docs/architecture.md](docs/architecture.md) | The seams, the data model, the build sequence — and everything still left to do. |
| [docs/threat-model.md](docs/threat-model.md) | Assets, actors, trust boundaries (STRIDE), enforcing code and tests, and accepted risks. |
| [docs/codebase-tour.md](docs/codebase-tour.md) | One payment walked through the code, function by function, with a glossary of the Stellar terms. |

## Contributing

Contributions are welcome. Please read [CONTRIBUTING.md](CONTRIBUTING.md)
before opening a pull request, and note that this project handles real money
movement — see the [Code Standards](CONTRIBUTING.md#code-standards) section for
what that means in practice (no shortcuts around verification, no untrusted
input treated as a signing decision).

All contributors are expected to follow the [Code of Conduct](CODE_OF_CONDUCT.md).

## License

[MIT](LICENSE)
