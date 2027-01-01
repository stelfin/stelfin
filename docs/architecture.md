# stelfin — architecture plan

## Context

stelfin is a non-custodial bot a DAO runs its Stellar treasury through, from
Telegram and Discord, with a connector layer so the other tools a community
touches on-chain are reachable from the same place.

This document is the plan being built from, and the record of what building
it found.

## Settled decisions

| Decision | Choice | Rationale |
|---|---|---|
| Chain | Stellar | native M-of-N multisig, sponsored reserves, fee-bump, SEP standards, ~5s finality, no reorgs |
| Server language | Go | `stellar/go-stellar-sdk` is first-party and ships both Horizon and Soroban RPC clients; Go is the payments-infra norm |
| Contracts | Rust / Soroban | one memory-safe language for everything key-adjacent |
| Custody | Non-custodial, adaptive | the bot builds and routes; the DAO's existing signing authority decides |
| Platforms | Telegram **and** Discord | one channel-agnostic core, two transports, from the start |
| Tenancy | Multi-tenant | one deployment, many DAOs; `(channel, space_id)` → exactly one org |
| Identity | SEP-10 + an identity table | one human, many handles, one proved address |
| Member wallets | Connect an existing address, or be provisioned | provisioning is rate-limited and off by default |
| Commands | Slash commands primary, free text as fallback | the existing decoder is kept, and both paths converge on the same verified instruction |
| Ledger role | Index of on-chain state | not authoritative for balances |
| Network | Mainnet-capable, hard-gated | the operator key in an environment variable refuses to start on the public network without an explicit acknowledgement |
| Web | Static pages served from the binary | nothing in the signing path has a build step |

## Target architecture

```
Telegram ─┐                                   ┌─ Horizon  (classic)
          ├─ chat.Transport ─ core ─ settlement┤
Discord  ─┘        │           │              └─ Soroban RPC (contracts)
                   │           ├─ ledger  (Postgres, double-entry, org-scoped)
                   │           ├─ identity (SEP-10, roles)
                   │           ├─ signer   (operator / external)
                   │           └─ connector (Sheets, MCP client, webhook, egress)
                   │
                   └─ web  ── the browser that verifies and signs
                              (confirm · enroll · link · approve · reclaim · call)

mcp       ── read-only and propose-only tools, for agents outside
contracts ── dao-treasury · connector-registry · treasuryabi  (Rust workspace + Go ABI)
```

Package layout:

| Path | What it is |
|---|---|
| `chat/` | the platform-agnostic contract: `Actor`, `Conversation`, `Inbound`, `Reply`, `Transport`, `Registry` |
| `chat/chattest/` | the fake transport and the conformance suite every transport must pass |
| `internal/telegram`, `internal/discord` | the two transports |
| `internal/app` | wires the server components together and runs them |
| `internal/config` | environment loading and validation |
| `internal/money` | exact fixed-point money type |
| `internal/pgtest` | embedded Postgres harness for tests |
| `cmd/stelfind` | production server entrypoint, configured through the environment |
| `cmd/stelfin-dev` | local development server: embedded Postgres, `.env`, testnet defaults |
| `cmd/stelfinctl` | operator CLI: list, suspend, and resume workspaces; show ingestion cursors |
| `core/` | orchestration: org resolution, role checks, command dispatch, treasuries/proposals, free-text fallback |
| `api/` | HTTP only: webhooks, the signing endpoints, the token types |
| `api/intent`, `api/decoder` | tokenizer, verifier, normalizer, resolver; the Claude decoder |
| `identity/` | SEP-10 challenges, identity linking, roles |
| `signer/` | the signing seam and its implementations |
| `connector/` | the connector model and guard |
| `connector/egress` | SSRF-checked outbound HTTP client for connectors |
| `connector/mcpclient` | outbound MCP client adapter |
| `connector/sheets` | Google Sheets connector adapter |
| `connector/webhook` | outbound webhook connector adapter |
| `mcp/` | stelfin as an MCP server at `POST /mcp` |
| `ledger/`, `ledger/store/` | the double-entry engine, migrations, and every org-scoped query in the system |
| `crosschain/` | payments to other chains: the client that checks what the helper says, and `crosschain/helper`, which runs Xebra's SDK |
| `settlement/` | transaction construction, description, submission — classic and Soroban |
| `ingestion/` | Horizon and Soroban event ingestion |
| `contracts/` | the Rust Soroban workspace (`dao-treasury`, `connector-registry`) and deployment metadata; `contracts/accounts/` is a separate workspace for the guarded treasury: a smart account and its policy contracts |
| `contracts/treasuryabi` | Go ABI encoding/decoding for the Soroban treasury contract |
| `web/` | the static pages that verify and sign |
| `marketing/` | the public site (a separate Next.js module) |
| `e2e/` | end-to-end tests against live testnet (`make e2e`, `make e2e-browser`) |

## The seams

**Transport.** `Verify(*http.Request) ([]byte, error)` → `Parse([]byte)
(Delivery, error)` → `Send`. Ordered by trust: nothing is parsed that was not
authenticated, nothing acted on that was not parsed. `Delivery.Ack` is computed
from the verified body and written before any work — Discord declares an
interaction failed after three seconds, and Telegram retries a slow response,
which would start one payment flow twice.

Verification differs in kind between the two platforms and the difference is
recorded rather than smoothed over: Discord signs `timestamp || rawBody` with
Ed25519; Telegram echoes a shared secret in a header, which proves the caller
knew the secret and says nothing about the body. On Telegram, therefore, nothing
inside the body may establish privilege — admin status is fetched from the API,
not read from the update.

**Reply.** Every outbound message suppresses link previews unconditionally, and
the registry refuses to deliver a reply containing an authority link unless it
is private to the actor. Telegram has no ephemeral messages in groups, so
"private" there means a DM — which requires the member to have started a chat
with the bot, and the setup flow has to walk them through that or the first
payout blocks on a dead end.

**Identity.** `(channel, channel_user_id)` → member; member → one address, proved
by a SEP-10 challenge signed in the browser. The challenge is built with
sequence zero and is structurally unsubmittable. Proving control of an M-of-N
treasury uses `VerifyChallengeTxThreshold`, so it takes the same signatures a
payment would.

**Signing.** One interface: the operator's key, and an *external* signer that
contributes nothing and reports how much weight is still needed. The router has
no branch that returns a key-holding signer for a DAO treasury. A treasury held
by a contract does not come through it at all — nobody collects signatures for
one; see "Treasuries held by a contract" below.

**Description.** The server sends a canonical description of a transaction and
the browser re-derives the same description from the XDR, comparing bytes. The
shape rules — "an enrolment is exactly these four operations in this order" —
live in the browser, not in what the server sends, because the server is the
thing being checked.

## Data model

Beyond the existing double-entry core:

- `orgs` — one per DAO, plus one `platform` row for the operator's own float,
  reserves and fees. Carries policy: spend ceilings, proposal TTL, enrolment
  budget (zero by default).
- `org_spaces` — `(channel, space_id)` primary key. The tenant lookup.
- `members`, `user_identities`, `member_roles`, `role_bindings` — one human, many
  handles, one proved address. Composite foreign keys `(member_id, org_id)` make
  tenant containment a database property.
- `org_treasuries`, `treasury_signers` — the DAO's accounts and their signer
  sets. The signer set is a **cache, never an authority**; it is refreshed from
  Horizon when a proposal opens and again before submission, and if it is stale
  the bot's "two more signatures needed" message is wrong while the network's
  answer is still right.
- `proposals`, `proposal_signatures`, `proposal_events` — the base envelope is
  immutable and unsigned; signatures are rows, and the submittable envelope is
  rebuilt from them each time. Read-modify-write on a stored envelope loses one
  of two simultaneous approvals.
- `tracked_addresses` — one address, one ledger account, so an incoming payment
  posts to exactly one place.
- `connectors`, `connector_grants`, `drafts` — the connector layer. A
  connector's address and token are sealed against `(org, name)`, so a row moved
  between orgs decrypts to nothing. A grant is in force only with the signed
  envelope that put it there, which the table itself requires.

## Contracts

One Cargo workspace at `contracts/`, two contracts.

**`dao_treasury`** merges treasury policy and proposals/voting. They are one
state machine over one pot of money; splitting them buys a cross-contract
authorization dance and a window in which each disagrees about whether a
proposal passed. Members with weights, quorum and approval thresholds in basis
points, a voting window, a timelock, a rolling-window auto-spend limit, and a
recipient allowlist.

It has no admin. All of that is set once, by the constructor, in the
transaction that creates the contract, and changed afterwards only by a
proposal: a payment, the policy, a member's weight and the allowlist are the
same kind of thing, decided the same way. A proposal is settled as soon as the
votes not yet cast could not change it, and the timelock then runs in full.
Two actions skip the timelock because they can only stop something — removing a
recipient and revoking another proposal — and they are how members use it.

`execute` deliberately takes no authorization: anyone may execute a proposal
that has passed and cleared its timelock. Restricting it to the bot would make
our uptime a treasury liveness dependency, which is the worst property a
treasury tool can have.

#### How big a `dao_treasury` can grow

Some calls cost more as a treasury grows. Settling a proposal, on a vote or a
tally, reads every member's weight. `bump` renews every member and every
allowed recipient. The constructor writes an entry for each. Each of those is a
ledger entry in the transaction's footprint, and a transaction may hold at most
400 entries and write at most 200 (Stellar's per-transaction limits,
[Resource limits & fees](https://developers.stellar.org/docs/networks/resource-limits-fees),
the same numbers soroban-sdk 27 checks in tests). Past that the call fails for
everyone, and a treasury that cannot settle a vote cannot vote to shrink itself
either.

Measured by `capacity` in `contracts/dao-treasury/src/test.rs`, keeping half of
every storage limit and three quarters of the compute ones spare:

| | The most, counted together | Why |
|---|---|---|
| Members and allowed recipients a treasury holds | **192** | `bump` needs one footprint entry for each plus three; settling, one per member plus about six |
| Founders and recipients it is created with | **96** | the constructor writes one entry for each plus two; a treasury grows past that by vote, one entry at a time |

With no margin at all, `bump` stops fitting at 397 members and recipients
together, and settling at about 394 members. Instructions and memory are far
from binding: `bump` at 192 uses about 25 million of the 400 million
instructions a transaction may. `propose`, `execute` and `spend` read the same
few entries at any size. The contract refuses nothing past these numbers yet;
the tests fail if a change makes the numbers stop fitting.

The numbers assume the treasury's entries are live, which is what `bump` is
for. Restoring archived ones is a transaction of its own, with its own limit of
200 entries read from disk.

### Treasuries held by a contract

A workspace's treasury is one of two kinds, and they are signed for in
different ways. A classic account is one envelope that enough of its signers
sign. A `dao_treasury` has no envelope to pass round: each member makes their
own call to it — propose, vote, withdraw, spend, deposit — from their own
wallet, and the contract counts.

So the server collects nothing and decides nothing. For each command it builds
the one call that member asked for, with their address as its source; proves by
simulation that the contract would take it, so that what the contract refuses is
refused before anybody signs and with the contract's own reason; records it by
its hash; and hands that member a link. The page (`/call`) derives the
description from the envelope like every other, then reads the call against the
contract's interface, which is pinned in the page, and says in words what it
does — or refuses, for any call other than one a member makes to this treasury
from this wallet. The member signs; the server wraps the signed call in a fee
bump the operator pays, and sends it. A call is accepted only if it hashes to
one this server built for whoever is submitting it, and is sent once.

The server holds one key in this and it is not a member's. A *relay* account —
the operator's, unless `STELFIN_RELAY_SEED` names another — sends the calls
nobody has to sign for: creating a treasury, and carrying out a proposal the
members have passed. The contract gives it no authority; it takes `execute`
from anybody.

Nothing about a treasury is cached. Who its voters are, what it may pay, and
whether a proposal passed are read from the contract each time they are needed,
by simulation. The one thing stored is a proposer's note, and it is shown only
when it hashes to the commitment the contract holds for that proposal.

What a page cannot check is said to be unchecked. A vote names a proposal by
its number; what that proposal does is on the ledger and not in the transaction
being signed. The page shows what stelfin says about it in a box of its own,
and nothing the page asserts depends on it.

Three programs have to agree about how the contract's values look on the wire:
the contract, the Go that builds calls (`contracts/treasuryabi`), and the page
that reads them (`web/static/treasury.js`). Each is tested against one file,
`contracts/dao-treasury/testdata/abi.tsv`, which the contract's own suite
writes from its real types.

A guarded treasury's values are held to the same rule, against
`contracts/accounts/treasury-account/testdata/abi.tsv`. Changes to its rules
get the same treatment, ahead of there being a way to make one from the chat. `web/static/smartaccount.js` pins the seven rule-changing functions of
OpenZeppelin `stellar-accounts` v0.8.0, says each in words from the call's
values, and refuses anything else. It reads a policy's setting only for a
policy contract whose address is pinned in that file: the threshold and spending
policies stelfin has deployed. A payee policy reads as one it does not know. Its table is tested against the signatures copied from
the tag into `web/testdata/stellar-accounts-v0.8.0.txt`. The signing page does
not load it yet.

**Lifetime.** Ledger entries are rented by the byte and archived when the rent
runs out; on testnet a new entry gets seven days. A treasury renews its own
small state as it is used. It does not renew its code, which is tens of
kilobytes shared by every treasury: doing that inside a member's call put a
thirty-five XLM bid in the transaction that creates a treasury. The server
keeps the code and each treasury's instance alive from outside instead — at
start and every six hours, topping up whatever has under three days left, a
little at a time, with a ceiling of two XLM on any one extension. What it
spends is logged. A deployment that stops running stops paying, and its code is
archived within the week; uploading it again brings it back.

**`connector_registry`** holds capability grants — connector id, capabilities, a
digest of the approved surface, limits, a validity window, and revocation as a
positive fact. It never holds a credential or a bearer URL, because everything
in a contract is public; it stores a salted hash of the endpoint and the
endpoint itself lives off-chain.

Deployment is proved rather than claimed. `contracts/deployments.json` commits
the WASM hash and upload transaction per network; a hermetic test asserts the
rebuilt WASM matches the committed source hash, and an integration test reads
the on-chain contract-code entry — it cannot pass unless the upload actually
happened.

## Build sequence

Every phase ends with `make check` green and something demonstrable.

| Phase | Contents |
|---|---|
| 0 | Introduce `chat/` and the conformance suite; route `POST /webhook/{channel}` |
| 1 | Telegram transport |
| 2 | Discord transport |
| 3 | Multi-tenant schema (fresh migration set) and `ledger/store` |
| 4 | Identity, SEP-10, roles, the enrolment limiter |
| 5 | Generalised transaction description and browser verification |
| 6 | Classic operations, treasuries, proposals, the signer seam |
| 7 | Soroban RPC |
| 8 | The contracts, deployed and pinned |
| 9 | Ingestion: Horizon operations, Soroban events, SAC transfers |
| 10 | Connectors and the Sheets adapter |
| 11 | MCP server with read and propose tiers; MCP client, reachable as a connector |
| 12 | Mainnet rails; the marketing rebuild; the generic webhook connector |

## Verification

- `make check` (fmt, vet, test) at every phase boundary; `make test-race` and
  `make fuzz-money` before a deploy. Tests bring their own Postgres, so none of
  this needs Docker or a local database.
- A cross-language golden corpus for transaction description: the same bytes
  asserted by a Go test and a Node test. Without it the two implementations
  drift and the guarantee disappears silently.
- `make e2e`: the end-to-end bar below, run against live testnet with the chat
  platform and the model replaced by local stand-ins and everything else real —
  the `stelfind` binary, Postgres, Horizon. `make e2e-browser` is the same run
  with every signing page then walked in headless Chrome, because the Go half
  plays the browser by calling the JSON endpoints and so proves nothing about
  the pages. What these two found is under *Found by running it end to end*.
- `go test -tags=integration ./settlement/` against live testnet and friendbot,
  creating its own dependencies rather than relying on a third party's account.
- `cargo test` including negative-authorization cases run *without*
  `mock_all_auths` — a contract suite that only runs under mocked auth proves
  nothing about authorization.
- The end-to-end bar: a stranger adds the bot to their own Discord server and
  Telegram group, runs setup, links a wallet by signature, links a treasury,
  proposes a payment, approves it in the browser, and watches it land on
  testnet — recognised as the same member on both platforms.

## What is left

Phases 0 to 10 and the mainnet rails are built, and the path from a chat message
to money on chain is exercised end to end on both platforms. What follows is
everything that is not, written down so it survives the session it was decided
in.

### Connectors: decided, built, and where they differ from the plan

Connectors are reachable from chat: registered by an admin, set up on a page,
granted by the treasury's signers, read through `connector.Guard`, and turned
into payroll drafts a proposer puts to the signers.

**The grant is not on chain, and that is a decision, not a gap.** The plan put
it in `connector_registry`. What was built instead is a statement in plain text
— connector, kind, host, endpoint digest, pinned surface, capabilities, rate —
whose SHA-256 rides in a SEP-10 challenge the treasury's signers sign at the
weight a payment takes. The signed envelope is kept with the grant
(`connector_grants.signed_xdr`), so the authorisation can be re-verified by
anyone holding the row, without this deployment.

`stelfinctl verify-grant` performs that offline check (`identity.VerifyStoredStatement`)
without a database connection, without the web-auth seed, and without SEP-10's
live time-bound check: pass `--statement <file>`, `--xdr <file>`, `--network`,
and `--server-account`, plus either an explicit `--signer G...:weight` /
`--threshold` snapshot or Horizon lookup (`--horizon-url`) for the `treasury`
named in the statement (noting that live Horizon signers reflect today's
account state and can differ if signers rotated after the grant was signed).
Because `approval_policies` (`ledger/migrations/00017_approval_policy.sql`)
commit to policy text in the exact same `BuildStatement` challenge envelope,
`identity.VerifyStoredStatement` and `stelfinctl verify-grant` re-verify stored
policy rows unchanged as well.

The reasoning: the guard that enforces a grant is this deployment's code
wherever the grant is stored, so on-chain storage adds a public record and not a
control; a connector can only read and draft, so a bad grant costs noise and not
funds; and the on-chain path needed a contract instance per DAO, rent that must
be kept paid, a slot in the one-open-proposal queue, and the still-undesigned
page for confirming a contract call. What it gives up is the public audit trail.
The stored envelope can be mirrored to `connector_registry` later if that is
wanted; nothing about the grant format would change.

The browser checks what it is asked to sign. `link.js` hashes the statement it
is shown and refuses unless the envelope commits to exactly that digest — and
refuses any envelope that commits to a statement it is not showing, whatever the
server labels it.

**What each piece still does not do**, written where it lives and repeated here:

- `mcpclient` has been run against stelfin's own MCP server
  (`TestStelfinsMCPClientReadsStelfinsMCPServer`) and never against a third
  party's. It refuses a paginated `tools/list`, ends a call on any
  server-originated request including a ping, and does not pin `annotations` or
  `outputSchema`.
- `egress` refuses NAT64, 6to4 and Teredo wholesale rather than decoding the
  IPv4 address inside, so a deployment on an IPv6-only network with DNS64 could
  not reach IPv4-only endpoints.
- The Sheets exchange has never met Google's real token endpoint with a real
  key. `make e2e` gets as far as Google refusing a throwaway one.

**Agents drafting payments (the propose tier)** is built, on a decision made
here: a propose-tier token can write a draft and nothing more, the draft is
marked as the agent's everywhere it is shown, and its destinations must be
addresses — a saved name belongs to the member who saved it. A member proposes
it; the signers sign that.

### Contract calls

Built, behind three rules. `STELFIN_CONTRACT_CALLS` is off by default, because a
contract call moves money in ways the spend ceilings cannot see. Only contracts
on the workspace's allowlist, and only while they run the code they were
allowed with — the pin (a WASM hash, or the fact of being an asset's own
contract) is checked when the call is built and again before it is submitted.
And a call is a proposal like any other, described from its own envelope and
executed only at the treasury's spending weight. `make e2e` deploys the test
asset's own contract and pays through it.

A call that finds its state archived is refused, and the restore is offered as
a proposal of its own (`/restore`): it costs money and is not folded quietly
into the call. Restores are described by both renderers and pinned in the
golden corpus; none has been run on chain, because a test cannot make testnet
archive something on demand.

`settlement.Assemble` writes the footprint into an `ExtendFootprintTtl` or a
`RestoreFootprint` as it does into a contract call, under the same rules: a
signed envelope refused, a footprint over the ceiling refused, the sequence
and time bounds kept. `PrepareExtension` (with its own, lower ceiling checked
first) and `BuildRestore` both go through it, so those rules live in one
place. Nothing extends or restores on its own account: extending is paying
ahead of time to avoid a restore, and a restore is still a proposal of its own.

### Smaller things, each reachable today

- **Limits are read without a lock.** Two proposals racing can together exceed a
  daily ceiling by one payment. Every proposal still needs its signatures; the
  alternative is serialising every proposal in the deployment behind one row.
- **A linked wallet is booked in one workspace.** It has its own ledger account
  beside any provisioned one, so ingestion records its payments — in the first
  workspace that linked it. The network has one history and each payment is
  posted once.
- **Spend ceilings do not bound contract calls.** Stated where calls are turned
  on and in every `/invoke` reply.
- **Older statement lines have no outside address or memo.** Lines booked from
  classic operations carry both, and token transfer events the address only.
  Movements booked before these were recorded name their counterparty in words;
  the transaction hash is on every line, and the network has the rest. What a treasury held before it was linked is one opening line, "held
  before these books began", not the history behind it.
- **A statement link is short-lived rather than single-use.** It lasts 15
  minutes, and on every fetch the server checks that the admin who asked for it
  still is one. Within those minutes it is a bearer link, like every link here:
  whoever holds it can download the statement. The reply says not to forward
  it, and arrives where only the asker sees it.

### Found by running it end to end

Each of these passed every unit test. They are fixed; they are listed because
the way they were found says where the next ones are.

- **The enrolment limiter was written and never called.** `GrantEnrollment` —
  the budget, the daily caps, the float floor, one account per member — had no
  caller, and neither did `SetEnrollmentPolicy`. As wired, anybody who added the
  bot to a group could have the operator pay account reserves without limit. It
  is now taken in `SubmitEnrollment` before the operator's signature goes on,
  provisioning is off until an admin of a workspace with a proved treasury runs
  `/provisioning on`, and a chat message says so rather than a link that leads
  to a refusal.
- **A provisioned account could never be handed back.** It holds no XLM by
  design, and the hand-back transaction asked it to pay its own fee. `/reclaim`
  also looked for the wallet in the wrong place — at the address a member proved
  with `/link`, not the one provisioned for them. The operator now fee-bumps a
  hand-back as it does a payment.
- **Four of the five signing pages threw before rendering**, on
  `new StellarSdk.TransactionBuilder.fromXDR(…)`, and the enroll page then
  refused every provisioning transaction for a starting balance of
  `"0.0000000"` where it expected `"0"`. `web/static/*.test.js` runs the modules
  under Node and never loads a page. `make e2e-browser` now does.
- **`/pay`, `/link-treasury` and `/link-code` could not be invoked from
  Telegram**, which has no structured options and no hyphens in command names.
- **Nothing could grant a role after `/setup`**, so only whoever installed the
  bot could ever be offered a link.
- **Every payment logged a tamper warning**, by comparing the hash the user
  signed against the hash of the fee-bump around it.
- **A command that failed internally answered with silence.**

Found in the second pass, the same way:

- **`/send` handed the decoder a sentence with no verb in it**, so the one way
  to write a sentence on Discord could never be read as a payment.
- **A member with a wallet of their own met a red dead end** on the confirm
  page, which treated "the key is not on this device" as an error and not as an
  ordinary way to hold a wallet.
- **Nothing could attach a second chat space, save a recipient, set a limit,
  mint an agent token or suspend a workspace**, though the store had a method
  for each.
- **The connector layer was written and unreachable**: the guard, the sealer,
  the Sheets reader and batch payroll were tested packages that nothing in the
  running application constructed.
- **A multisig treasury was never in the books.** Linking one recorded it and
  did not watch its address, so its payments were read off the network and
  skipped as nobody's; only a treasury held by a contract was followed. Linking
  now watches it in the same transaction, a treasury linked before that is
  caught up at start, and two treasuries a workspace gave one name each get an
  account of their own (the second used to share the first's and go unwatched).
  Found while building statements, which would have been empty.

What end-to-end still does not cover:

- **A live model.** `make e2e` stands in for the Messages API with something
  that can only point at tokens. That exercises everything that checks the
  decoder and nothing about the decoder's own judgement.
- **The real platforms.** Telegram's Bot API and Discord's interactions are
  both stood in for, faithfully to their documented shapes, and neither has
  been driven against the real service from this tree.

### Smaller gaps, each stated where it lives

- `connector`'s rate limiter is in-process, so two instances of stelfin each
  allow the full rate. Making it shared costs a round trip to Postgres on the
  hot path of every connector call.
- Restoring archived Soroban state is surfaced (`ErrArchivedState`) and never
  done automatically, because restoring costs money and changes what the
  transaction does.

### Found by reading the paths a stranger walks

A third pass, after the two above, made by following what somebody who has never
seen the bot would actually do. Fixed; listed for the same reason as the others.

- **A treasury could be locked out of proposing.** One open proposal per
  account, no cancel, an expiry sweep that was never started, and a transaction
  the network included and failed left its proposal open for good. `/cancel`
  now exists, expiry happens when a proposal is created, read and on a timer,
  and a refusal from the network closes the proposal or leaves it open
  according to whether the envelope is spent.
- **First contact was silence.** A direct message is an unregistered space, and
  it is where the bot sends people; it ignored the Start it had asked for. A
  command before `/setup` got nothing, which on Discord is a spinner that never
  stops. The person is now answered and the room still is not.
- **Every message in a group was read as a payment.** The documentation said to
  turn Telegram's privacy mode off. Words now count only when they are said to
  the bot, and the transport registers its own webhook at start.
- **A handler that panicked took the server down**, and one that failed before
  answering answered nothing.
- **Nine commands could only refuse** on a deployment with the defaults, and
  replies over a platform's length limit were refused whole.
- **Setting a wallet up could strand a browser.** The key was stored before the
  wallet existed, so any failed attempt left a key that made every later one
  stop at "this device already has a wallet". The limiter's age rule was met
  only after a link had been handed out.
- **A signing page could not be reloaded**, an empty paste took the form away on
  two of the five, and nothing offered to copy the envelope a signer has to
  carry to their wallet.

### Approval policies

A classic treasury's signers can hold themselves to more than the account's
thresholds: tiers that ask a payment over an amount for more different signers
or for a signer with a role, a payee list, what a payment to anyone else gets
(allowed, one more signer, or refused), and a hold on newly listed payees.

A policy is stored per treasury, in versions (`approval_policies`), and a change
is never made by one person. An admin asks for it in chat; the server applies
it to the version in force and writes the whole of the next version out as a
statement, the way a connector grant is written. The treasury's signers sign a
challenge whose memo commits to that statement's digest, on the link page,
which hashes the text itself before it offers to sign. It is put in force only
with the medium threshold's weight, which is what a payment takes, and only if
it is still the next version: two requests built on one version cannot both
land. Each payee's hold runs from when the version that first listed them came
into force (`policy_payees`), so an unrelated change does not restart it, and a
payee taken off and listed again waits again.

The policy is read twice. When a payment is proposed, its destinations are
checked against the payee list and the hold, so a refused payee is refused
before anybody signs. When it is submitted, the whole policy is checked again
against the signatures it has, after the network's weight: a policy changed
while it was being signed applies.

**Where it is enforced.** On a classic multisig the network does not know any
of this. stelfin enforces it, before it proposes and before it submits; a
signer who signs the same envelope in another wallet and submits it is bound
only by the account's thresholds. `/policy` and the signing page both say so.
Making the network enforce it would mean a treasury held by a contract, and
those have rules of their own: a `dao_treasury`'s members vote, and it waits
before it pays. stelfin keeps no policy for one, and does not put these rules
into the contract, because a second set of rules beside the contract's own
votes would be two authorities over one treasury.

What it does not cover, stated so nobody finds it out:

- A role is read from roles granted to a member directly, matched by the
  address that signed. A signer whose address is linked to no member, or who
  holds a role only through a binding (a Discord role, or being a Telegram
  group's admin), counts as a signer but not as having a role.
- Payees are matched by account. A payment to a muxed `M…` address is checked
  as the `G…` account it belongs to: listed if that account is, and held as long.
  So listing an exchange's account allows every deposit address under it, and
  the policy cannot tell one customer's from another's. The envelope and the
  signing page carry the whole `M…` address, beside the account.
- A contract call the treasury signs (`/invoke`) names no payee and no amount
  the policy can read, so neither the payee list nor the tiers apply to it. The
  contract has to be allowed first (`/contract allow`), which only an admin can do.
- `/limits` is still set by an admin alone, with no signatures. It caps what is
  put to the signers; the policy decides who must sign.
- The approve page shows the network's weight. Whether the policy is met is
  said in chat: `/approve`, and `/execute` when it holds a payment back.
  `GET /v1/proposal` already returns it, as a `policy` object sent only when
  the treasury has one: the version, the signers and role it asks for and has,
  the unlisted payees, whether it is met, and in `blocked` a sentence saying
  why it refuses the payment outright. The page does not show it yet.

#### On chain, for a smart-account treasury

**What is built** is the narrowest useful part of what follows, on testnet and
not audited. `/create-treasury ops alone:500 together:2 recipients:G…` creates
a third kind of treasury, `guarded`:

- a `Default` rule that needs `together` of the members, for everything;
- one rule for one asset, under which any one member may pay up to `alone` in
  all over a rolling day, and only the recipients when some are named
  (`AssetRules` compiles it, `smartaccount.Constructor` encodes it, and the
  account's constructor writes it).

A payment under the second rule is one signature on the ordinary call page.
The member's wallet is the transaction's source, so their approval of the
account's `__check_auth` is covered by the signature on the transaction
(`settlement.PrepareSmartCall`). That answers question 8 below for one signer.
`web/static/treasury.js` refuses such a call unless the member's authority
covers that check, on that treasury, and nothing beneath it. A refusal by the
rules is found in simulation, before anybody signs. The host reports it only as
a failed authorisation, and the policy's code is read from the diagnostic
events (`accountRefusal` in `settlement/soroban.go`).

stelfin is not a signer. It creates the account, pays fees and builds calls.
`make demo-treasury` takes the server's own key and a member's and sends the
payments the rules forbid, straight to the network, which refuses each one.
What it did last is in `docs/evidence/guarded-treasury.json`.

**Holding several assets.** `also:XLM=100,EURC:G…=50` gives the treasury a rule for
each, beside the one `alone:` makes. Each has its own allowance, up to five in all,
and each pays the Stellar addresses in `recipients:`. A rule holds only its token's
contract, and stelfin has to say which asset that is, including one it was never
configured with. It asks the contract for its name and works out the address that
asset's contract would have. The name is used only if the two match
(`namedToken` in `api/guarded.go`), and the signing page does the same sum. Once a
rule names an asset, its code alone is enough: `/pay 5 to G… asset:EURC`.

**Paying other chains.** `recipients:G…,base:0x…` names addresses on other
chains beside those on Stellar, and `/pay 5 to base:0x…` sends USDC there. The
chains are Base, Arc, Avalanche, Optimism and Polygon, on their testnets. The
money goes through [Xebra](https://github.com/xebra-org/xebra)'s bridge
contract, which has Circle burn it on Stellar and mint it on the other chain, so
no wrapped token and no pool is involved.

Xebra's SDK checks the address, prices the payment and encodes the request. It
is TypeScript and stelfin is one static binary, so it runs beside stelfin in
`crosschain/helper`, and a deployment without `STELFIN_CROSSCHAIN_URL` has none
of this. The helper holds no key and is not believed. Four things check what it
says, and each has its own copy of what it checks against:

1. `crosschain/crosschain.go` reads the request back and refuses one that is not
   for this treasury, this amount, this address and this chain, or that offers
   more than a fifth in fees.
2. `api.SendGuarded` takes the bridge's address from the policy on chain, and
   refuses a call that would have the treasury authorise more than four calls for
   each payment.
3. `web/static/treasury.js` reads the calls the treasury authorises under the
   request, which are what moves the money, and refuses unless they are the same
   payment. The bridge's address is pinned there.
4. `bridge-policy` decides, on the network
   ([contracts/accounts](../contracts/accounts/README.md)).

**Several at once.** `/pay 5 to base:0x…, 3 to arc:0x…` is one transaction and one
signature. It calls Xebra's batch router, which calls the bridge once for each
payment and holds nothing. The treasury authorises every call under it, so
`bridge-policy` checks each payment on its own and counts them all, and one that is
refused undoes the rest. The signing page reads each payment out of the list, and
refuses unless the calls the treasury authorises are those payments, in that order.

Five is the most. The network caps what one transaction publishes in events at 16,384
bytes, and five payments came to 16,200, at 3,240 each. A payment of more than about
500 USDC pays the bridge a fee of its own and publishes more, so fewer of those fit.
Simulation does not apply the cap, so `settlement.PrepareSmartCall` counts the bytes
and refuses a call the network would have failed. Payments on Stellar go one at a
time: the router is only for the bridge.

**Only USDC crosses.** Xebra's SDK also has routes for USDT0, PYUSD, USDe and sUSDe,
over LayerZero. They are on mainnet only, and guarded treasuries are on testnet
only, so there is nothing here to try them against. Those assets would also need a
policy of their own, because they leave by a different call.

The allowance inside the request ends after about five minutes, so the link is to
be signed within four. It stays good for an hour after that, for the page to say
when the payment has arrived. That is Circle's word, read through the helper. A
payment that has left cannot be called back, and one to a wrong address is gone.

`make demo-crosschain` makes a treasury that holds three assets, pays in each, sends
USDC to one address on Base and then to five addresses on five chains on one
signature, waits for all of it to arrive, and then tries to send the rest elsewhere. What it did last is in
`docs/evidence/crosschain-treasury.json`. The policy, the bridge and stelfin are
not audited, and there is no mainnet version.

**What is not built:** collecting a second member's signature in the chat, so a
payment that needs `together` cannot be made from there, and nor can a change
to the rules. The account takes both, and the same command shows a payment
signed by two. There are no tiers beyond the first, no roles and no hold, and a
member who joins or leaves is not carried over. The rest of this section is the
mapping those would follow, and it is still a proposal, because the two models
do not line up one to one.

The plan is that each treasury gets its own smart
account built from OpenZeppelin `stellar-accounts` v0.8.0, whose context rules
mirror the approval policy in force. Members stay `Delegated` signers, using
the wallets they already have. **`dao_treasury` is unchanged.** It keeps no
approval policy, and none of this goes into it, for the reason given in
"Where it is enforced" above.

**What OpenZeppelin gives.** Every path below is in
[`OpenZeppelin/stellar-contracts` at tag `v0.8.0`](https://github.com/OpenZeppelin/stellar-contracts/tree/v0.8.0/packages/accounts)
(commit `ddc327e`), under `packages/accounts/`, unless it says *main*.

- **Rules and scopes.** A context rule binds a set of signers and policies to
  one scope: `Default` (any call), `CallContract(address)`, or a contract
  deployment (`ContextRuleType` in `src/smart_account/storage.rs`). It can
  expire at `valid_until`, which is a ledger sequence and not a time
  (`ContextRuleEntry`, same file).
- **The caller picks the rule.** For each call it authorises, the caller names
  the rule to check it against (`AuthPayload::context_rule_ids`). No rule is
  searched for ("Authorization Matching Algorithm" in
  `src/smart_account/mod.rs`). So every rule that matches a payment is a way to
  make it, and the weakest such rule is the treasury's real policy on chain.
- **How a rule passes.** Every policy on a rule must pass. A rule with no
  policies needs all of its signers (same section of `src/smart_account/mod.rs`).
- **Limits.** A rule holds at most 15 signers and 5 policies (`MAX_SIGNERS` and
  `MAX_POLICIES` in `src/smart_account/mod.rs`). An account can hold any number
  of rules (`README.md`). A classic account allows 20 signers.
- **The three policies v0.8.0 ships** (`src/policies/`):
  - `simple_threshold.rs`: N of the rule's signers.
  - `weighted_threshold.rs`: a weight per signer and a threshold. A signer
    missing from the weight map weighs nothing (`calculate_weight`).
  - `spending_limit.rs`: installed only on a `CallContract` rule. It admits
    only `transfer`, reads only the amount (the third argument, never the
    recipient), and caps the total over the last `period_ledgers` ledgers.
    It allows at most 815 transfers in a window (`MAX_HISTORY_ENTRIES`), and
    needs one authenticated signer of the rule but counts no more.
- **A payee allowlist is only on main.** `recipient_guard` is on *main*
  (`src/policies/recipient_guard.rs` at `239b89c`, 2026-12-22) and in no
  release. It admits only `transfer` to a listed `to`, matched exactly,
  muxed ID included. Its own warning says a signer who is also in another
  rule, such as a `Default` rule without the guard, can pay anyone through
  that rule.
- **stelfin has a payee list of its own, on testnet.**
  `contracts/accounts/payee-policy` does the same job on v0.8.0, and has not
  been audited. It differs from `recipient_guard` in two ways: it holds 200
  payees, as an approval policy can, and not 20, and a listed account covers
  its muxed addresses. The same warning about other rules applies to it.
- **Thresholds don't follow signer changes.** Threshold policies are not told
  when their rule's signers change ("Security Warning: Signer Set Divergence"
  in `src/policies/simple_threshold.rs` and `src/policies/weighted_threshold.rs`;
  "Caveats" in `README.md`).
- **The account can lock itself.** Every management call (rules, signers,
  policies) is authorised by the account itself, so it needs a valid `Default`
  rule or a `CallContract` rule for the account's own address. If the last one
  is removed or lapses, the account is locked for good ("Losing the Last
  Administrative Rule" in `README.md`; `remove_context_rule` in
  `src/smart_account/mod.rs`).
- **Clients build delegated signers' entries.** A `Delegated` signer
  authorises a nested `__check_auth` entry that simulation does not return.
  The client builds it (`Signer::Delegated` in `src/smart_account/storage.rs`).

**The mapping.** Sort the tiers by `Above`, so A₁ < A₂ < … < Aₙ. A payment of
amount p needs R(p) signers: the largest `Signers` of any tier with Aₜ < p, as
`evaluatePolicy` takes it. That splits payments into bands:

- band 0 is p ≤ A₁;
- band k is Aₖ < p ≤ Aₖ₊₁;
- band n is p > Aₙ.

Each band gets one rule, scoped to `CallContract(asset)`. Here `asset` is the
contract of the deployment's asset, which is what a proposal's `Amount` is
counted in. Its signers are the members.

| `store.ApprovalRules` | On chain | What differs |
|---|---|---|
| `Tiers[].Above` | Band k < n's rule carries `spending_limit` with a limit of Aₖ₊₁ over a window. Band n's rule has none. | The cap is a rolling total, not a cap on each payment (see below). |
| `Tiers[].Signers` | `simple_threshold` with Rₖ on band k's rule, the largest `Signers` among the tiers that apply to it. | Band 0 has no tier. A classic treasury falls back to the account's own thresholds, and a smart account has none (question 1). |
| `Tiers[].Role` | `weighted_threshold` on the same rule: weight 1 for each member holding the role or a higher one (`Role.AtLeast`), 0 for the rest, threshold 1. With `simple_threshold` beside it, both must pass, which is exactly "Rₖ different signers, one of them with the role". | Today the role is read from stelfin's database when the payment is submitted. On chain it is whoever held the role when the weights were last written. |
| `Payees[].Address` | v0.8.0: nothing. *main*: `recipient_guard` listing them, on every band's rule. Or stelfin's `payee-policy`, in the same place. | `Payees[].Name` stays off chain. |
| `Outside` = `allow` | No guard. | None. |
| `Outside` = `refuse` | v0.8.0: nothing. *main*: the guard on every band's rule. Or `payee-policy`, in the same place. | The `Default` rule still pays anyone. |
| `Outside` = `extra` | v0.8.0: nothing. *main*: each band twice. One rule carries the guard and needs Rₖ. One doesn't and needs max(Rₖ, 1) + 1, as `evaluatePolicy` adds. | Twice the rules to keep in step. |
| `Hold` | Nothing. | No OZ policy has a start time, and `valid_until` is only an end. |
| *(no field)* | One `Default` rule: the members as signers, and `simple_threshold` at least Rₙ and at least what a policy change needs. | It matches any call, payments included, and it is the rule every management call needs. So it is the true ceiling (question 6). |
| `valid_until` | Not used: no field of `ApprovalRules` expires. It would fit a time-limited budget, a band rule that lapses, counted in ledgers. | Question 2. |

**Compiled so far.** `AssetRules` in `contracts/smartaccount` writes the first
band's rule, for each asset it is given. Nothing calls it yet. It answers two of
the open questions below for now, and either can change:

- Below every tier it asks for one signature (question 1). If the first tier
  starts at zero, there is no such band. The rule then takes that tier's signers,
  up to the next tier.
- Each asset gets its own rule with the same limit (question 9), so two assets
  are two allowances.

It writes one rule for each asset, and not two with `Outside` = `extra`: a
payment to somebody unlisted goes to the `Default` rule. A policy it cannot
follow without being looser than it gets no rule, and its payments go to the
`Default` rule as well. `Rule.CapSentence` is how the limit is said to signers.

**Not enforced on chain; stelfin keeps enforcing it.** So nobody is told the
network enforces more than it does:

- **The hold**, always.
- **The payee list and `Outside`**, entirely on v0.8.0. With main's
  `recipient_guard`, or stelfin's `payee-policy`, they hold only for transfers
  through guarded rules, and never through the `Default` rule.
- **Each payment's own tier.** On chain a band's cap is a rolling total, so
  stelfin still checks every payment against its own amount.
- **Roles as they are now.** The chain knows the holders as of the last
  sync.
- **Payee names, and the statement text** the signers agreed to.
- **What a classic treasury's policy doesn't cover either:** contract calls
  through `/invoke`, and `/limits`. The list above applies to both kinds.

**Per payment, or a rolling total.** A tier is per payment: "a payment over
1,000 needs 3 signers". Band k's rule instead lets Rₖ signers move at most
Aₖ₊₁ *in total* over the window. That is never looser for a single payment: a
payment over Aₖ₊₁ cannot pass band k's rule at all, and a smaller one can
always be signed under a higher band. It is stricter on a busy day. Once a
band's allowance is used up, the next payment in that band needs the next
band's signers, however small it is.

The window would be a day, 17,280 ledgers at the five seconds a ledger that
OZ's own example in `src/policies/spending_limit.rs` assumes. Ledgers are not a
fixed length of time.

What signers are told:

- `/policy` and the signing page would say both rules. For example: "stelfin
  asks each payment over 1,000 for 3 of you. On chain, payments that 2 of you
  sign may add up to 1,000 in any day (17,280 ledgers); past that, the next
  needs 3 of you." The chain's rule is the one a signer who submits elsewhere
  is held to.
- When stelfin builds a payment it picks the lowest band whose window has
  room, reading the policy's stored total for that rule. If that pushes a
  payment up a band, it says so before anyone signs: "this needs 3 signatures,
  not 2, because today's 2-signer allowance is used".

**When a member joins or leaves.** Every rule lists the members, so every
change touches every rule. There are n + 2 rules, or 2(n + 1) + 1 with
`Outside` = `extra`. All of them change in one management transaction, signed
under the `Default` rule.

- **Joining.** `add_signer` on every rule. stelfin's tiers are absolute counts
  ("N different signers"), not fractions, so a threshold of N still means what
  the tier meant. OZ's warning that a 3-of-3 silently becomes a 3-of-5 is about
  fractions, which no stelfin tier is. The new member gets a role weight only
  on rules whose role they hold.
- **Leaving.** Before `remove_signer`, check that every rule stays reachable:
  each threshold is no more than the signers left, and each role rule keeps a
  holder. Lower a threshold before the removal, in the same transaction, as
  OZ says. Remove the member's weight from the role maps too. A removal that
  would leave the `Default` rule unreachable is refused, the way the classic
  lockout check refuses one, because it would lock the account for good.
- **A role changing in chat.** The weights are rewritten in a management
  transaction. Until it lands, the chain holds the old holders and stelfin
  checks the new ones, so a payment has to satisfy both.

**Open questions for the maintainers.**

1. **The base.** What does band 0, below every tier, need? A classic treasury
   has the account's medium threshold. A smart account would need a base
   signer count set when the treasury is created.
2. **Windows and expiry.** Is a day the right window, and should a treasury
   choose its own? How are ledger counts, for windows and for any
   `valid_until`, shown as time?
3. **More than 15 members.** A rule holds 15 signers. Choose a signing group of
   up to 15, or refuse a smart-account treasury with more members?
4. **The payee list.** Wait for `recipient_guard` in an audited release, have
   `contracts/accounts/payee-policy` audited and use that, or
   ship with the payee list and `Outside` enforced by stelfin only, and say
   so?
5. **The hold.** Keep it off chain, or add a payee to the guard only when their
   hold ends? That needs a management transaction, signed under the `Default`
   rule, at that moment.
6. **The `Default` rule.** Should its threshold be the top band's Rₙ, or a
   separate admin threshold, as a policy change takes the medium threshold
   today? It authorises any call, so whatever it is, it is the most any
   payment really needs.
7. **Keeping rules in step.** After each policy version, member change or role
   change, stelfin would propose the management transaction. Should payments
   be refused while one is pending, or only flagged?
8. **Wallets.** Can the wallets members use sign the nested `__check_auth`
   entry a `Delegated` signer needs? If not, are `External` signers (an
   ed25519 or passkey verifier) acceptable instead, at the cost of a key per
   member that is not their wallet?
9. **Other assets.** Only the deployment's asset gets band rules, so a payment
   in any other asset the account holds falls to the `Default` rule. Refuse
   other assets, or give each one its own bands?

### Signing from a phone (SEP-7)

A phone has no browser extension, so the approve page also offers a SEP-7
`web+stellar:tx` link, and a QR code of it for a phone looking at a laptop.
The wallet app signs and POSTs the envelope back to a callback instead of
submitting it: a multisig treasury gathers every signature on one envelope, so
no single wallet may send it to the network.

The page offers the link only after its own checks on the envelope have
passed, and builds it itself from the envelope it checked. From the server it
asks for one thing:

- `POST /v1/proposal/wallet-link`, with the approve token as `Bearer`, mints a
  **wallet callback** and returns `{callback_url, expires_at}`.
- `POST /v1/proposal/wallet-callback?c=<capability>` is where the wallet sends
  the signed envelope, form-encoded as `xdr`, as SEP-7 has it.

The callback cannot carry the approve token, because SEP-7 callbacks are plain
URLs and URLs are logged by wallets, proxies and servers. So it carries its own
capability, made worth little once logged:

- 32 random bytes. Only its SHA-256 is stored, in `wallet_callbacks`, so a
  database read hands out no working callbacks.
- One proposal, one person (an audit note, as with the approve token), one use.
  It is claimed by a conditional `UPDATE`, as a SEP-10 challenge is, so two
  deliveries of it cannot both pass. Minting another for the same proposal
  supersedes the live one.
- Ten minutes, and never past the proposal's own expiry.
- It grants offering a signature and nothing else: it cannot read the proposal
  or execute it. The envelope goes through exactly the checks
  `POST /v1/proposal/approve` makes — same hash as the proposal, signatures
  counted only from keys on the treasury now.
- It is claimed before the envelope is looked at, so one that delivers the
  wrong envelope is spent too. The page mints another; a logged URL cannot be
  retried.

The page learns of the signature by reading `GET /v1/proposal` every few
seconds while the code is shown, and stops when the signer list grows or the
capability expires. Logs carry the org, the proposal, the owner and the first
eight hex characters of the capability's hash — never the capability, the
envelope or a token. An envelope too large for any QR code (a big batch) gets
no QR; the link and the paste box stay.

`origin_domain` and a request `signature` are not sent yet. Wallets that
require them will show the request as unverified.

### What is next

Nothing on this list is waiting to be built. What is left is what no test here
can be: the bot driven from a real Telegram group and a real Discord server,
with real wallets, by people who did not write it.

Built since this list was first written, and no longer on it: signing with
Freighter beside paste; a decoder for any provider speaking the OpenAI format,
with a fixed grammar behind it; `/balance`; treasury trustlines and swaps as
proposals; and treasuries held by a contract its members vote in.

Three things about contract treasuries are limits rather than gaps, and are
said here so that nobody finds them out. Only assets this deployment can name —
XLM and the one it is configured with — are shown in such a treasury's balance:
a contract has no list of what it holds, so each token has to be asked, and a
token nobody asked about is not shown as zero, it is not shown. A treasury that
is archived for want of rent is brought back by the first call to it, at that
call's expense, which may be more than the ceiling the server will bid. And the
events the treasury contract itself publishes — proposed, voted, decided — are
not read into the ledger here: that history is on the network, and `/proposals`
reads it from there. What is read is the money: a contract treasury's address
is watched, and the token contract's `transfer` events to and from it are
booked like any other movement.

Two things about the books are worth knowing before reading them. They begin
when an address is first watched, so an account that held money before then is
given an **opening balance** the first time it is seen to spend some — an entry
of its own kind, for exactly what the network showed it must have held. And the
token-event source reads every transfer on the network to find the few that are
somebody's here; one it cannot read is passed over when it is between
strangers, and stops the source only when it involves a watched address, where
skipping it would leave the books wrong by an amount nobody knows.

Three things about swaps are decisions rather than gaps. A swap is a path
payment the treasury makes to itself, and nothing else is called one. It has no
default floor: asked without one, the bot answers with what the market offers
and proposes nothing, because the floor is the whole of a swap's risk and a
default would be a number chosen here about somebody else's money. And it is
checked against the market again just before it is submitted, since a swap that
cannot meet its floor fails on the ledger and takes its signatures with it; one
that would is held, not sent.

### Not code

- **`DESIGN.md` is gitignored.** Nothing tracked links to it any more; it is the
  owner's to publish or keep.
- **No chat transport is registered on the deployment** until its Telegram and
  Discord variables are set. `POST /webhook/{any}` returns 404 until then, and
  the server now refuses to start with a platform configured and no web-auth
  key, since such a bot could be spoken to and could finish nothing.
- **The deployment sleeps.** On the free plan it stops after fifteen idle
  minutes and takes about thirteen seconds to wake, which Telegram tolerates and
  Discord's three-second limit does not. An external ping to `/health` keeps it
  up; nothing in the code can.
- **Testnet is reset from time to time**, which removes every account and
  contract. Recovery is a fresh database, a re-funded operator, and the
  contract uploads again; see [docs/testnet-reset.md](testnet-reset.md) for the
  symptoms and step-by-step recovery runbook.

### Roadmap — decided against, for now

These were settled as roadmap items when the rebuild was scoped, not as
oversights:

- Bot-provisioned DAO treasuries (provisioning one from chat).
- Opt-in custodial mode.
- An AI-model connector.
- A trading and DEX connector.
- Per-org Google OAuth, rather than one service account.

## The operator key in a key service

Set `STELFIN_KMS_KEY` instead of `STELFIN_TREASURY_SEED` and the operator's key
never leaves Google Cloud KMS. Setting both, or neither, stops the server at
start.

**Which service.** Cloud KMS, algorithm `EC_SIGN_ED25519`, which is pure
Ed25519 as Stellar needs. Google offers it at the software protection level, not
in an HSM: the key cannot be exported, but it is not held in dedicated
hardware. No SDK is added; the server calls `asymmetricSign` over REST and
checks each signature against the public key before using it.

**Identity.** On Google Cloud the metadata server supplies it and no secret is
stored. Elsewhere set `GOOGLE_APPLICATION_CREDENTIALS` to a service account key
file. The account needs `roles/cloudkms.signer` and
`roles/cloudkms.publicKeyViewer` on this one key.

**Cost.** About $0.06 a month for each active software key version and $0.03 per
10,000 operations, at the prices in force in 2026. Check
https://cloud.google.com/kms/pricing.

**Rotation.** KMS does not rotate signing keys by itself, and a new key is a new
public key. To keep the operator's account, and the reserves it sponsors, add an
offline recovery signer to the account when you create it. To rotate: create a
new key version, use the recovery key to add the new version's public key as a
signer and remove the old one (setting the master weight to 0 if the old key was
the account's own), then point `STELFIN_KMS_KEY` at the new version and set
`STELFIN_OPERATOR_ADDRESS` to the account. Restart, then disable the old
version.

**While the service is unreachable.** A running server keeps answering reads;
anything that needs the operator's signature fails and nothing is submitted. A
server cannot start, because it asks for the public key first.

A relay key set with `STELFIN_RELAY_SEED` is still a seed in the environment;
leave it unset to have the operator relay through KMS.

## Payee screening and KYC

### Screening

**Which list.** The operator supplies it: `STELFIN_SANCTIONS_LIST` names a file
of Stellar addresses, one a line, with anything after `#` as a note. No list is
bundled and none is fetched, because which lists bind an institution depends on
where it is, and a list shipped with the code would be stale the day after. A
typical source is the digital-currency addresses in the OFAC SDN list and the
institution's own block list. Screening is by address only: stelfin does not
know a payee's legal name, so it cannot screen names.

**Refresh.** Whatever updates the file does so on the institution's schedule;
daily is sensible. The server rereads it when it changes, with no restart. If
the file is older than `STELFIN_SANCTIONS_MAX_AGE` (default a week, `0` for no
limit), cannot be read, or has a line that is not an address, every payment
stops until it is fixed. A list that silently went stale would look exactly like
one that was working.

**Where it is checked.** Before a proposal or a send is built, so a listed payee
never reaches a signer; and again when a signature is submitted and when the
payment is executed, because the list may have changed. For a contract treasury,
on proposing, voting for, spending and executing, and on adding a recipient. A
muxed address is checked as the account under it.

**What a signer sees.** Normally nothing, since the proposal is never made. If
the payee is listed afterwards, their signature is refused with "this payee is on
the sanctions list and cannot be paid", and `/execute` says the same in chat
with the list's note.

**Not covered.** Third-party contract calls made with `/invoke`, whose
arguments stelfin does not interpret; the destinations of a trustline or swap,
which are the treasury itself; and payments signed outside stelfin, which the
network accepts whatever this server thinks.

### KYC

When a payout goes through an anchor, the anchor is the regulated party and
collects KYC itself over SEP-12, in its own interface or from the payee.
stelfin stores the anchor's customer id and transaction id and nothing else: no
names, documents or bank details. Holding them would make every deployment a
store of identity documents for no gain.

### Travel Rule

It applies to transfers between virtual asset service providers above a
threshold that varies by jurisdiction. A payment between two wallets that their
owners control is not such a transfer. A payout through an anchor is, and the
anchor, as the provider that receives the originator's details, meets it through
the fields it requires over SEP-31 or SEP-24. stelfin neither collects nor
relays those details.

### Out of scope

Name and fuzzy screening, transaction monitoring, risk scoring of addresses,
following funds past the first payee, filing reports, and deciding whether an
institution is obliged to do any of this. Screening here is a guard against a
known address, not a compliance programme.

## Not yet designed

- Confirming an arbitrary Soroban contract call honestly in a browser that
  cannot, in general, re-derive what the call will do. Done for one contract,
  `dao_treasury`, whose interface the page pins; a third-party contract called
  with `/invoke` is still shown value by value and not interpreted.
- Concurrent proposals against one treasury (CAP-21 preconditions).
- Compliance beyond payee screening: see [Payee screening and KYC](#payee-screening-and-kyc).
- Self-hosted Horizon and Soroban RPC rather than the public instances.
