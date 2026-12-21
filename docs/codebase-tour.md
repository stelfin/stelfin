# Codebase tour: one payment, end to end

`docs/architecture.md` says *why* the system has the shape it has, and
`docs/running-locally.md` says how to run it. This page is the third leg: it
walks one payment through the code, naming the file and the function at every
step, so a newcomer can open two tabs and follow the same payment from the chat
message that starts it to the ledger row that records it.

Read `docs/architecture.md` first if you have not. This page assumes you know
what a workspace, a treasury and an intent are.

## The path of one payment

### 1. A webhook arrives

`POST /webhook/{channel}` is registered in `api/server.go` —

```go
mux.HandleFunc("POST /webhook/{channel}", s.handleWebhook)
```

`Routes()` (`api/server.go`) builds that mux, and `handleWebhook` (`api/server.go`)
is the handler. It does three things in a fixed order, because the order is the
security argument:

1. `chat.Channel(r.PathValue("channel"))` then `s.cfg.Transports.Lookup(channel)`
   — an unknown channel is a `404`, not an error.
2. `transport.Verify(r)` — authenticate the raw request. On failure: `403`, and
   the log line deliberately does not say which check failed.
3. `transport.Parse(body)` — turn the verified bytes into a `chat.Delivery`.
4. `writeAck(w, delivery.Ack)` (`api/server.go`) — **the acknowledgement is
   written before any work starts.** Discord fails an interaction that is not
   answered within three seconds and Telegram retries a slow response; either
   would start the same payment twice.
5. Only then does the goroutine in `handleWebhook` call `s.handleInbound(ctx,
   channel, m)` for each message.

`handleInbound` (`api/server.go`) recovers panics, calls
`s.cfg.Handler.Handle(ctx, m, out, s)` — that is the router in `core/` — and,
if the handler failed without answering, replies with `inboundFailedReply` so
the person in the chat is not left looking at a bot that is not there.

### 2. The transport authenticates and parses

`chat/transport.go` defines the contract every chat platform implements:

```go
type Transport interface {
    Channel() Channel
    Verify(r *http.Request) ([]byte, error)
    Parse(body []byte) (Delivery, error)
    Send(ctx context.Context, to Conversation, actor Actor, r Reply) error
    RegisterCommands(ctx context.Context, cmds []Command) error
}
```

The three methods that matter to a webhook are ordered by trust: nothing is
parsed that was not verified, and nothing is acted on that was not parsed.
`Delivery`, `Ack`, `Reply` and the rest of the platform-agnostic types are in
`chat/chat.go` and `chat/transport.go`.

The two implementations:

- **Telegram** — `internal/telegram/transport.go`:
  `func (t *Transport) Verify(r *http.Request) ([]byte, error)` checks the
  secret header and the exact bytes; `func (t *Transport) Parse(body []byte)
  (chat.Delivery, error)` turns an update into `chat.Inbound`. The Bot API
  client itself is `internal/telegram/api.go`.
- **Discord** — `internal/discord/transport.go`:
  `func (d *Transport) Verify(r *http.Request) ([]byte, error)` verifies the
  interaction signature, and `func (d *Transport) Parse(body []byte)
  (chat.Delivery, error)` parses the interaction (including the deferred
  acknowledgement Discord needs).

Both parsers trust the body's claims about permissions only because the body
is signed — see `TestParseTrustsPermissionsBecauseTheBodyIsSigned` in
`internal/discord/transport_test.go`.

### 3. The message reaches the router

`core/router.go` — `func (s *Service) Handle(ctx context.Context, m chat.Inbound,
out api.Replier, links api.Linker) error`:

- `s.store.OrgForSpace(ctx, m.Conversation.Channel, m.Conversation.SpaceID)` —
  tenancy is resolved before a byte of the content is interpreted.
- An unregistered space goes to `handleUnregistered` (`core/router.go`), where
  `/setup` and `/connect` are the only things that can happen.
- `s.claimDelivery(ctx, m)` (`core/router.go`) — the delivery claim; a duplicate
  delivery is dropped rather than run twice.
- `s.store.EnsureMember(...)` and `s.store.EffectiveRole(...)` turn the `chat.
  Actor` into a domain member with a role.
- A message with **no command** goes straight to
  `s.sender.HandleSend(ctx, req.scope, m, out, links)` — that is the
  `api.Service.HandleSend` in `api/inbound.go`.
- A message **with** a command looks up `s.commands[name]` (registered by
  `registerCommands` in `core/commands.go`, exposed as `Commands()` in
  `core/core.go`) and runs `cmd.run(ctx, s, req)` after a
  `role.AtLeast(cmd.minRole)` check.

### 4. Plain English becomes an intent

`api/inbound.go` — `func (s *Service) HandleSend(...)` calls
`PrepareSend` in `api/send.go`:

```go
func (s *Service) PrepareSend(ctx context.Context, scope Scope, turns []string) (*Confirmation, error)
```

`PrepareSend` is where the intent pipeline lives, in this order:

1. `s.decoder.Decode(ctx, turns)` — the `Decoder` interface declared in
   `api/send.go`. The implementations are in `api/decoder/`:
   `Grammar.Decode` (`api/decoder/grammar.go`, the deterministic path),
   `Claude.Decode` (`api/decoder/claude.go`) and `OpenAI.Decode`
   (`api/decoder/openai.go`, the model-backed paths), with `fallback.go` and
   `shared.go` for the shared plumbing.
2. `intent.Tokenize(turn)` — `api/intent/tokenize.go`; every turn is split into
   `intent.Token`s with byte spans, so a decoded field can point back at the
   exact words that produced it.
3. `intent.Verify(conversation, decoded)` — `api/intent/verify.go`. The decoded
   values are only accepted if each one can be tied back to a span in the
   user's own text.
4. `intent.NormalizeAmount` — `api/intent/amount.go`, which turns `5`, `5.00`
   and `five` into one exact `money.Stroops`.
5. `intent.Resolver.Resolve` — `api/intent/resolve.go`, which resolves the
   destination (`G…` address, saved beneficiary, or M… address) inside the
   asking member's scope.

The result is a `Confirmation` (`api/send.go`): the amount, the from/to
addresses, the `Hash`, the `XDR` to sign, and the user's own `SaidAmount` /
`SaidDestination` (display only — they never feed the transaction).

### 5. The transaction is built, then described

`settlement/build.go` — `func (c *Client) Build(ctx context.Context, req
BuildRequest) (*txnbuild.Transaction, error)` builds the payment from the
account the treasury signs with (`buildOn` does the actual assembly).

`settlement/describe.go` — `func (c *Client) DescribeTx(tx *txnbuild.Transaction)
(*TxDescription, error)` turns that transaction back into a description: memo
(`describeMemo`), every operation (`describeOp`), SetOptions flags
(`describeSetOptions`), offers (`describeOffer`), trustlines and assets
(`describeAsset`, `describeChangeTrustAsset`, `describePath`). Fee-bump
transactions are described by `DescribeFeeBump`. `SinglePayment` at the bottom
of the file is the check that a transaction is exactly one payment and nothing
else.

`settlement/canonical.go` — `func (d *TxDescription) Canonical() string`
produces a deterministic, escaped string form of that description. It is what
the browser can compare against (see below).

### 6. The page re-derives the description

The signing pages are static files served by `web/embed.go` — `web/static/
confirm.html` and `web/static/confirm.js` for a payment.

`web/static/confirm.js`:

- `readEnvelope(xdr, networkPassphrase)` parses the XDR with
  `StellarSdk.TransactionBuilder.fromXDR` and refuses anything that is not
  exactly one payment; the server's summary is treated as a claim to be
  verified, not as the thing to display.
- `agrees(serverAmountDisplay, envelopeAmount)` compares the server's amount to
  the envelope's, numerically.

`web/static/describe.js` is the same description logic in the browser:
`describeTx(xdr, networkPassphrase)` re-derives a full `TxDescription` from the
envelope, and `canonical(d)` produces the same canonical string as
`settlement/canonical.go`. The approval and contract-call pages use it —
`web/static/approve.js` and `web/static/call.js` both call
`StelfinDescribe.describeTx(...)` and compare
`StelfinDescribe.canonical(d)` with the server's `canonical`. The tests next to
the file (`web/static/describe.test.js`, `pages.test.js`) run under Node.

`web/embed.go` embeds `web/static/` and is handed to the server as
`s.cfg.Assets` (`api/server.go` serves it at `/confirm`, `/approve`, `/call`,
`/static/` and the rest of the routes listed in `Routes()`).

### 7. Submission

The user signs the envelope in their own wallet and posts the signed XDR to
`POST /v1/submit` — `handleSubmit` in `api/server.go` — which calls
`func (s *Service) Submit(...)` in `api/submit.go`.

- `api/confirm.go` — `func (s *Service) LoadConfirmation(ctx context.Context,
  scope Scope, hash string) (*Confirmation, error)` loads the confirmation the
  link belongs to.
- `api/submit.go` — `recordPending` records the send before it is broadcast;
  `authorise` and `explainRefusal` check the hash against what was actually
  described; `Pending` lists what is still in flight.
- `settlement/settlement.go` — `func (c *Client) Submit(ctx context.Context,
  tx *txnbuild.Transaction) (Result, error)` (and `SubmitFeeBump` for the
  fee-bump path) sends it to Horizon/Soroban and resolves the ambiguous
  submission error with `resolveAmbiguous`.

### 8. Ingestion picks it up

`ingestion/ingestion.go` — `Ingester.Run` polls a `Source` and `Once` runs one
pass; `applyMovement` writes what it saw. The sources are
`ingestion/horizon.go` (classic payments) and `ingestion/soroban.go` (contract
events), behind `ingestion/source.go`. Anything the ingestion worker does not
recognise does not become a ledger row.

### 9. The ledger records the result

`ledger/ledger.go` — `func (s *Store) Post(ctx context.Context, req PostRequest)
(TxID, error)` is the only way a transaction enters the books. It is
idempotent: `resolveReplay` checks a replayed idempotency key against the
fingerprint of the request, `validate` rejects malformed postings, and
`Balance` reads the resulting balance. Every query lives in `ledger/store/`,
org-scoped.

## Sequence diagram

```mermaid
sequenceDiagram
    autonumber
    participant P as Chat platform
    participant API as api/server.go
    participant T as internal/telegram or internal/discord
    participant C as core (router)
    participant D as api/decoder
    participant I as api/intent
    participant S as settlement
    participant W as web/static
    participant G as ingestion
    participant L as ledger

    P->>API: POST /webhook/{channel}
    API->>T: Verify(r)
    T-->>API: authenticated bytes
    API->>T: Parse(body)
    T-->>API: chat.Delivery (Ack + Inbound)
    API-->>P: writeAck() before any work
    API->>C: Service.Handle(ctx, m, out, links)
    C->>C: claimDelivery, EnsureMember, EffectiveRole
    C->>D: HandleSend → PrepareSend → Decode(turns)
    D-->>C: intent.Decoded
    C->>I: Tokenize, Verify, NormalizeAmount, Resolve
    I-->>C: intent.Grounded
    C->>S: Client.Build(ctx, BuildRequest)
    S-->>C: *txnbuild.Transaction
    C->>S: DescribeTx(tx) → Canonical()
    S-->>C: TxDescription
    C-->>P: reply with a /confirm link
    P->>W: the user opens /confirm
    W->>API: GET /v1/confirm
    API-->>W: Confirmation {Hash, XDR}
    W->>W: readEnvelope(xdr) · agrees() · (approve/call: describeTx + canonical)
    W->>API: POST /v1/submit (signed XDR)
    API->>S: Client.Submit(tx)
    S-->>API: Result {hash}
    API-->>W: hash + explorer link
    G->>L: Ingester.Once → applyMovement → Store.Post
```

## Stellar terms you will meet in the code

| Term | One line | Where it matters |
| --- | --- | --- |
| **XDR** | Stellar's canonical binary encoding of transactions and ledger keys; the `XDR` field of a `Confirmation` is exactly what the user signs. | `settlement/describe.go` (`DescribeTx`), `settlement/scval.go`, `web/static/describe.js` (`describeTx`) |
| **Envelope** | The signed wrapper around a transaction (transaction + signatures); `fromXDR` gives you the whole envelope. | `web/static/confirm.js` (`readEnvelope`), `settlement/describe.go` |
| **Fee bump** | An outer transaction that pays the fee for an inner one, so a treasury can be the fee source for someone else's transaction. | `settlement/describe.go` (`DescribeFeeBump`), `settlement/settlement.go` (`SubmitFeeBump`), `api/server.go` (`ServerConfig.SignFeeBump`) |
| **Sponsored reserve** | The minimum XLM balance an account must hold; a sponsor can pay it for another account instead of the account paying its own way. | `settlement/provision.go`, `api/enroll.go`, `api/reclaim.go`, `ledger/store/enrollment.go` |
| **SEP-10** | The Stellar authentication handshake: the server issues a challenge, the wallet signs it, and the proof of key control becomes a token. | `identity/sep10.go`, `api/link_token.go`, `api/send.go` (`Challenges` interface), `api/reclaim_http.go` |
| **Signer weight and thresholds** | Multi-sig: every signer has a weight and an account has low/medium/high thresholds; a transaction is accepted when the signing weights reach the threshold. | `settlement/ops_multisig.go`, `settlement/describe.go` (`describeSetOptions`), `identity/sep10.go` |
| **Trustline** | An account's explicit opt-in line for a non-native asset (with a limit); without one the account cannot hold that asset. | `settlement/ops_trustline.go`, `api/assets.go`, `api/enroll.go` |
| **SAC** | Stellar Asset Contract: the built-in Soroban contract that wraps a classic asset, so contract code and classic balances agree. | `settlement/soroban.go`, `api/batch.go`, `ledger/` |
| **Footprint** | The ledger keys a Soroban transaction declares it will read and write; the network rejects a transaction whose actual accesses are not covered by it. | `settlement/soroban.go`, `settlement/assemble.go`, `api/invoke.go` |
| **TTL and archival** | Soroban ledger entries expire after a TTL; an expired ("archived") entry must be restored before a call can use it again. | `settlement/lifetime.go`, `settlement/describe_restore.go`, `api/invoke.go` (`ArchivedStateError`), `api/keeper.go` |
| **Muxed address** | An `M…` address that packs a 64-bit id alongside the underlying `G…` account, so one account can be addressed as many payers. | `identity/sep10.go`, `settlement/soroban.go`, `core/link.go` |

## Where to start

Four ways in, depending on what you want to touch. Each one links the documents
that already exist rather than repeating them.

- **Go (the server and its packages)** — read
  [`docs/architecture.md`](architecture.md) for the seams and the data model,
  then [`docs/running-locally.md`](running-locally.md) to run it, and look at
  the "Project layout" table in the [README](../README.md#project-layout) to
  find the package you want. `make check` is the gate: `gofumpt` (via
  `make fmt`), `go vet`, the Go test suite and `test-js`.
- **Contracts (Rust/Soroban)** — start in [`contracts/`](../contracts), which
  holds the two contracts, `dao-treasury` and `connector-registry`, and
  `treasuryabi`, a Go package that carries their ABI (it is not a contract);
  `contracts/deployments.json` records what is on chain. The README's
  [Contracts](../README.md#contracts) section explains the two contracts and
  what each one owns.
- **Web pages** — `web/static/` is plain browser JavaScript with no build step.
  The tests beside it run under Node, but not every page script has one of its
  own: `describe.js` has `describe.test.js` and `confirm.js` has no
  `confirm.test.js`. `pages.test.js` pins which scripts each page loads.
  `web/embed.go` embeds the directory, and the
  route table in `api/server.go` lists every page the server serves.
- **Marketing** — [`marketing/`](../marketing) is a separate Next.js app with
  its own [README](../marketing/README.md); it is deployed independently and is
  not embedded in the Go binary.
