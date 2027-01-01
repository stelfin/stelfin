# Running stelfin locally

Everything here is testnet. Nothing needs installing but Go and Node.

## Start it

```bash
make dev
```

That runs `cmd/stelfin-dev`, which is the real server (`internal/app`) with the
three things a laptop lacks supplied for it:

- **A database.** An embedded Postgres on port 54329, with its data under
  `.dev/postgres`, so a restart resumes where it stopped. Set
  `STELFIN_DATABASE_URL` yourself and it uses yours instead.
- **The environment.** `.env` is read, and anything already set in your shell
  wins over it. The server proper never reads `.env`.
- **Throwaway keys.** Any of the confirm secret, the operator seed and the
  web-auth seed that `.env` does not provide is generated once and kept under
  `.dev/`. An operator account Horizon has never seen is funded by friendbot.

It refuses to run against the public network. Delete `.dev/` to start over.

With no chat platform configured the server still comes up and serves the
signing pages; it says at startup that nothing can reach the bot.

## Prove the whole flow works

```bash
make e2e
```

This is the end-to-end bar from [architecture.md](architecture.md), with the
chat platform replaced by a local stand-in for the Telegram Bot API and
everything else real: the `stelfind` binary as a separate process, a real
Postgres, and Stellar testnet through the public Horizon and friendbot. It takes
two or three minutes and needs network access.

It sets a workspace up, links a wallet by SEP-10 signature, proves a 2-of-3
treasury with two signatures, proposes a payment, is refused execution at one
signature, grants a second member a role, collects the second signature,
executes, and checks the balances on chain. Then the other path: a member with
no wallet writes "send 3 to G…", is told provisioning is off, an admin turns it
on, she is refused for being too new, is set up a wallet that holds no XLM,
pays from it twice with the operator carrying the fee, and hands it back.
After that: a workspace limit refuses a proposal, a payment to an account that
does not exist is refused before anyone signs, a member pays from a wallet she
linked and signs in, an agent reads over MCP with a token minted in chat and is
shut out when it is revoked; a spreadsheet connector is refused until two
signers sign its grant and stopped the moment it is revoked, and a webhook is
refused an address on this machine or inside the network — and then a Discord
server is connected to the same
workspace, where the same person is recognised as the same member, grants a
role from Discord's member picker, and signs the proposal opened on Telegram.
Last, the asset's own contract is deployed for the run's USDC, allowed, and
paid through: a contract call from the 2-of-3 treasury, refused at one
signature and executed at two.

The Go test plays the browser by calling the JSON endpoints the pages call.
To have the pages themselves walked, in headless Chrome:

```bash
make e2e-browser        # CHROME=chromium to pick a different binary
```

It opens every link the bot handed out and presses what a person would press,
on all five pages: enroll, approve, link (a wallet, then a treasury), confirm
and reclaim. To walk them yourself instead:

```bash
E2E_HOLD=10m make e2e
```

That leaves the server up and writes links, and the signers' throwaway testnet
seeds, to `e2e/e2e-hold.txt` — more are appended as each becomes possible.
That file is gitignored. The seeds in it are for testnet accounts made for the
run, and the next held run writes it afresh.

`make e2e` runs every end-to-end test. To run one on its own:

```bash
go test -tags=e2e ./e2e/ -run '^TestContractTreasuryEndToEnd$' -count=1 -v
```

The others are `TestTreasuryPaymentEndToEnd`, `TestGuardedTreasuryEndToEnd`,
`TestBankPayoutEndToEnd` and `TestCrosschainTreasuryEndToEnd`. The last is skipped
until `make crosschain-deps` has installed the helper's packages.

Only `TestTreasuryPaymentEndToEnd` reads `E2E_HOLD`. Go stops a test run after 10
minutes unless told otherwise, so holding that test on its own needs a longer
`-timeout`:

```bash
E2E_HOLD=10m go test -tags=e2e ./e2e/ -run '^TestTreasuryPaymentEndToEnd$' -count=1 -v -timeout 20m
```

`make e2e` passes `-timeout 15m`, which has to cover the hold and the rest of the run.

### Knobs

Read by the tests, so they work with `make e2e` and with `go test`:

| Variable | Default | What it changes |
|---|---|---|
| `E2E_HOLD` | unset: nothing is held (`15m` under `make e2e-browser`) | How long `TestTreasuryPaymentEndToEnd` keeps the server up for the pages to be walked, as a Go duration such as `10m`. The other tests ignore it. Keep it well under the run's `-timeout`. |
| `E2E_HOLD_FILE` | `e2e-hold.txt`, in `e2e/` | Where the links and throwaway seeds are written. A relative path is taken from `e2e/`. When this and `E2E_HOLD` are both set, the server's log goes to the same path with `.server.log` added. `make e2e-browser` sets its own, in a temporary directory. |
| `E2E_DECODER` | unset: the OpenAI format | `anthropic` has the server speak Anthropic's wire format to the stand-in model. |
| `E2E_FAKE_KMS` | unset: the server is given the operator's seed | Any value gives it a Cloud KMS key name instead, served by a stand-in, so the operator signs remotely. `TestBankPayoutEndToEnd` always uses the seed. |
| `STELFIN_CHROME` | unset: the test signs without a browser | A Chrome binary for `TestCrosschainTreasuryEndToEnd` to sign its five-chain payment on the page with. |
| `STELFIN_DEMO_RECORD` | unset: nothing is written | A file for the guarded and cross-chain tests to record each step and transaction hash in. `make demo-treasury` and `make demo-crosschain` set it. |

Read by `make e2e-browser`:

| Variable | Default | What it changes |
|---|---|---|
| `CHROME` | `google-chrome` | The browser that walks the pages. |
| `E2E_DEVTOOLS_PORT` | `9333` | The port Chrome is driven through. Change it if something else is listening there. |
| `GO` | `go` | The Go binary that runs the test. |
| `NODE` | `node` | The Node binary that runs the walk. |

## Connectors

A spreadsheet needs `STELFIN_GOOGLE_SERVICE_ACCOUNT` (the key JSON from a Google
Cloud service account with the Sheets API enabled). A workspace shares its sheet
with that account's address, as a viewer, and `/connector add` says which address.

An MCP server or a webhook needs `STELFIN_CONNECTOR_KEY`, which seals its address
and token at rest. Both are entered on a page, never in chat, and the address has
to be https on the public internet: stelfin resolves it once, refuses anything
private, and connects to the address it checked.

Nothing is called until the treasury's signers have signed the grant. A payroll
sheet is read with headings `address` and `amount` (and optionally `memo`), or
by position in that order when it has no headings.

## Operating it

```bash
STELFIN_DATABASE_URL=… go run ./cmd/stelfinctl orgs
STELFIN_DATABASE_URL=… go run ./cmd/stelfinctl suspend 7     # and: resume 7
STELFIN_DATABASE_URL=… go run ./cmd/stelfinctl ingestion   # how far each stream has read
go run ./cmd/stelfinctl config check   # validate the environment, print it redacted
```

`config check` loads the configuration exactly as the server does and prints it
with every secret reduced to whether it is set. It exits 1 with the validation
error when something is wrong, and it never connects to the database, so it can
run in a deploy pipeline before the database is reachable.

Or, without a restart: set `STELFIN_READONLY_FILE=/run/stelfin/readonly`, and
`touch` that file to stop everything, `rm` it to resume.

A suspended workspace keeps its history readable and moves nothing through this
deployment. It takes effect on the next message. To stop everything at once, set
`STELFIN_READONLY=true` in the server's environment and restart it.

## Connect a real Telegram bot

### Local development without a tunnel (long polling)

For local development with your own throwaway bot, you can opt into Telegram's
`getUpdates` long polling instead of setting up a public https tunnel:

1. Create a throwaway bot with [@BotFather](https://t.me/BotFather) and copy its token.
   Leave **group privacy on**.
2. In `.env` (keeping the default `STELFIN_BASE_URL=http://localhost:8080`):

   ```bash
   STELFIN_TELEGRAM_BOT_TOKEN=<token>
   STELFIN_TELEGRAM_POLL=true
   ```

3. `make dev`. At start stelfin clears any webhook on that bot (`deleteWebhook`),
   pulls updates with `getUpdates`, and feeds each update through the same
   parsing and command pipeline as webhooks.

**Development aid only.** `STELFIN_TELEGRAM_POLL=true` is refused on the public
network (`STELFIN_NETWORK=public`) and refused whenever `STELFIN_BASE_URL` is
an `https://` URL (webhook mode). Do not share a bot token between a polling
laptop and a deployed webhook server — calling `deleteWebhook` clears the
deployment's webhook.

### With a webhook (staging or tunnel)

A webhook needs a public https URL, so this needs a tunnel to your machine.

1. Create a bot with [@BotFather](https://t.me/BotFather) and copy its token.
   Leave **group privacy on**, which is how BotFather creates it. stelfin does
   not want a group's conversation, only what is said to it.
2. Start a tunnel to port 8080 and note its https URL.
3. In `.env`:

   ```bash
   STELFIN_BASE_URL=https://<your-tunnel>
   STELFIN_TELEGRAM_BOT_TOKEN=<token>
   STELFIN_TELEGRAM_WEBHOOK_SECRET=<openssl rand -hex 32>
   ```

4. `make dev`. At start stelfin asks Telegram who the bot is, tells it to
   deliver to `<STELFIN_BASE_URL>/webhook/telegram` with that secret, and
   publishes the command menu, then logs `chat platforms ready`. There is no
   `setWebhook` to run by hand, and none to forget when the secret is rotated.
   It is skipped when the base URL is not https, since Telegram could not
   reach it.
5. Add the bot to a group. **Every member who will use it must open a private
   chat with the bot and press Start once.** Telegram has no private replies in
   a group, so stelfin answers in a direct message, and a bot cannot message
   someone who has never started a chat with it. Pressing Start gets an
   introduction, not silence.

In a group, stelfin acts on a slash command, and on words only when they are
said to it: a reply to one of its messages, or a message that opens with its
`@name`. Anything else is other people's conversation and is not read. With
privacy on, Telegram delivers commands and replies to the bot; whether it
delivers a bare `@name` message depends on the group, so `/send 5 to mum` is
the way that always works.

## Connect a real Discord application

1. Create an application in the Discord developer portal and add a bot to it.
2. In `.env`: `STELFIN_DISCORD_PUBLIC_KEY`, `STELFIN_DISCORD_BOT_TOKEN` and
   `STELFIN_DISCORD_APPLICATION_ID`, all three from the portal.
3. `make dev`, then set the application's **Interactions Endpoint URL** to
   `https://<your-tunnel>/webhook/discord`. Discord checks it on save by
   sending a signed ping, so the server has to be running.
4. Invite the application to a server with the `applications.commands` scope.

Discord delivers a bot nothing but slash commands, so a sentence is sent with
`/send`. Every reply is visible only to whoever asked.

`STELFIN_BASE_URL` is the origin every signing link is minted under. If it
points anywhere other than where this server is reachable, the links in the
bot's replies open somebody else's page.

## Pay a bank account

Set `STELFIN_ANCHOR_DOMAIN` to an anchor that offers SEP-24 withdrawals of the
deployment's asset. For testnet that is `testanchor.stellar.org`, with
`STELFIN_ASSET_CODE=USDC` and
`STELFIN_ASSET_ISSUER=GBBD47IF6LWK7P7MDEVSCWR7DPUWV3NY3DTQEVFL4NAT4AQH3ZLLFLA5`.
`STELFIN_ANCHOR_CURRENCY` is what the bank account is paid in (`iso4217:USD`),
and is required. `STELFIN_ANCHOR_DELIVERY_METHOD` (`WIRE`) and
`STELFIN_ANCHOR_COUNTRY` (`US`) go with the quote when the anchor wants them.

A firm SEP-38 quote is taken when the payout starts. On the test anchor, the
transaction record states a different payout and fee from that quote; stelfin
shows both, so do not treat the test anchor's figures as meaningful.

1. A proposer runs `/payout 5`. stelfin takes a quote, opens a withdrawal and gives them the
   anchor's own form for the bank details, which stelfin never sees.
2. They run `/payout #1`. The signing page shows what the payee receives, the
   fee and the quoted rate, and the treasury's signers approve it like any
   payment. The anchor is a payee and never a signer.
3. stelfin reports the anchor's status in the chat as it changes.

The envelope expires no later than the anchor's quote, and an expired quote is
never replaced: start the payout again.

**Tested:** only `testanchor.stellar.org`, USDC on testnet, to a US wire
(`iso4217:USD`). No other anchor, asset or corridor has been tried, and SEP-31
is not implemented: the test anchor does not offer it.

The server signs in to the anchor (SEP-10) as the operator account, so anchors
see one customer account for every workspace. An anchor that requires the
payment to come from the account that signed in will not work.
## Connect a Slack app

1. In [docs/slack-manifest.yaml](slack-manifest.yaml), replace
   `YOUR_STELFIN_HOST` with the https host of your tunnel.
2. At api.slack.com/apps choose **Create New App**, **From a manifest**, paste
   the file, and install the app to your workspace.
3. In `.env`: `STELFIN_SLACK_SIGNING_SECRET` (Basic Information) and
   `STELFIN_SLACK_BOT_TOKEN` (OAuth & Permissions, starts `xoxb-`).
4. `make dev`. If Slack could not verify the events URL while creating the app,
   press **Retry** under Event Subscriptions once the server is up.
5. In a channel, a workspace admin runs `/setup Acme`.

`/pay`, `/send` and the rest work as slash commands anywhere. To write a
sentence instead, invite stelfin to the channel and start the message with
`@stelfin`. An app may declare only 50 slash commands, so the ones the manifest
leaves out are run as `/stelfin <command>`.

## The flow, in chat

| Who | Types | What happens |
|---|---|---|
| a group admin | `/setup Acme DAO` | The group becomes a workspace and they become its admin. |
| anyone | `/whoami` | Their member number, role and linked wallet. |
| anyone | `/link G…` | A link to a page where they sign a challenge proving the address is theirs. |
| an admin | `/grant 12 approver` | Member #12 gets a role. Roles: observer, proposer, approver, admin. On Discord, pick the person instead. A role decides what the bot offers somebody, never whether their signature counts. Approvers are also who the first voters are in a treasury made with `/create_treasury`. |
| an admin | `/link_treasury G…` | A link to a page where the account's signers prove control, with the weight a payment needs. |
| a proposer | `/pay 250 to G… march invoice` | A proposal, and their own link to sign it. An exchange's muxed `M…` deposit address works too. |
| any signer | `/approve` | Their own link to sign the open proposal. |
| anyone with a role | `/execute` | Submits it, once it has the signatures. |
| whoever made it, or an admin | `/cancel` | Withdraws the open proposal. One account holds one at a time, so this is how a mistyped one is taken back. |
| anyone | `/balance` | What the treasury and their own wallet hold, read from the network. The treasury is shown to members with a role. |
| a proposer | `/trust EURC:G…`, `/untrust EURC` | Proposes that the treasury can hold an asset, or stop. An asset is named with its issuer; a bare code works only for one the treasury already holds. |
| a proposer | `/swap 100 XLM to USDC` | What the market offers now. Proposes nothing. |
| a proposer | `/swap 100 XLM to USDC min:12` or `slippage:1%` | Proposes the swap, with the least it will accept. There is no default floor. |
| an admin | `/provisioning on` | Members with no wallet can be set one up. Needs a linked treasury. Off by default. |
| any member | `send 5 to G…` | From the wallet stelfin set up for them: a link to confirm exactly that payment. |
| its owner | `/reclaim` | A link to hand a provisioned wallet back, once it is empty. |
| anyone | `/save mum G…`, `/saved`, `/forget mum` | Names for addresses, private to whoever saved them: "send 5 to mum". |
| anyone | `/send 5 to mum` | The same as writing the sentence. On Discord, the only way to. |
| an admin | `/statement`, `/statement 2026-11`, `/statement 2026-Q4`, `/statement 2026-11-01 to 2026-11-15` | A link to download the treasury's statement for the period as CSV: each movement in and out, and the opening and closing balance in each asset. Last month if no period is given. The link lasts 15 minutes, and stops working if the admin who asked stops being one. |
| an admin | `/history`, `/history before:…` | The treasury's ten latest movements, newest first: when, in or out, how much of what, who was on the other side (named as `/statement` names them) and the start of the transaction hash. A full page ends with the `before:` that pages back. |
| an admin | `/limits payment 5000 daily 20000` | Ceilings on what is put to this treasury's signers. `/limits` shows them. |
| anyone with a role | `/policy` | The treasury's approval policy: tiers, the payee list and when each payee can be paid, the rule for anyone not listed, the hold on new payees, and where it is enforced. |
| an admin | `/policy tier 10000 signers 2`, `/policy tier 50000 role admin`, `/policy tier 10000 off` | Asks the treasury's signers to put a tier in force, or drop one. A link to a page where they sign the whole new version; nothing changes until they have, with the weight a payment takes. |
| an admin | `/policy payee add acme G…`, `/policy payee remove acme` | The same, for the payee list. A new payee waits out the hold from when the version listing them is in force. |
| an admin | `/policy outside refuse` (or `extra`, `allow`), `/policy hold 2d` (or `12h`, `none`) | The same, for a payment to anyone not listed, and for the wait on a new payee. |
| an admin | `/connect` | A code that adds another server or group to this workspace. |
| a space admin | `/connect <code>` | In the new space: joins it to the workspace the code came from. |
| a member with two accounts | `/link_code`, then `/claim <code>` | From the account with a wallet, then the other: one member, both platforms. |
| an admin | `/agent-token <label>` | A read-only token for an outside agent, over MCP at `POST /mcp`. Shown once. [Connecting an agent](mcp.md). |
| an admin | `/agent-tokens`, `/agent-revoke <n>` | List them, and withdraw one. |
| an admin | `/connector add payroll sheets` | Registers a connector. Grants it nothing. Kinds: sheets, mcp, webhook. |
| an admin | `/connector setup rates` | A page where an MCP server's or webhook's address and token are entered — never in chat. |
| an admin | `/connector grant payroll` | A page where the treasury's signers sign a statement of what it may do. |
| an admin | `/connector revoke payroll` | Stops it at once. Takes no signatures, on purpose. |
| anyone with a role | `/connectors`, `/read payroll <sheet id>!A1:C20` | List them; show what one returns. |
| a proposer | `/payroll payroll <sheet id>!A2:C40 memo:March` | Reads a payroll into a draft. Proposes nothing. |
| a proposer | `/drafts`, `/propose 3`, `/discard 3` | Look at drafts; put one to the signers as it was drafted; drop one. |
| an admin | `/contract allow C… usdc`, `/contract remove usdc` | Allow a contract, pinned to the code it runs now. Authorises no call. |
| a proposer | `/invoke usdc transfer address:G… address:G… i128:50000000` | Propose a call from the treasury. Arguments are typed. |
| a proposer | `/restore usdc transfer …` | When a call needs archived state, propose the restore on its own. |
| an admin | `/agent-token payroll-bot propose` | A token that may also write drafts, marked as the agent's, for a member to propose. |
| an admin | `/grant approver` as a reply | On Telegram, grant the person whose message you reply to. |

A treasury can also be a contract its members vote in. These need
`STELFIN_SOROBAN_RPC_URL`, and are not in the menu without it. Every one that
changes anything ends with a link for whoever typed it, to a page where they
sign their own call; stelfin pays the fee.

| Who | Types | What happens |
|---|---|---|
| an admin | `/create_treasury ops` | Creates a treasury contract. Its voters are the approvers here who have a wallet, one vote each. Options: `voting:3d timelock:1d quorum:50 approval:60 recipients:G…,G…`. |
| an admin with a vote in it | `/link_treasury C…` | Adds a treasury contract that already exists, if it runs this deployment's code and the contract says they are a voter. |
| anyone with a wallet | `/deposit 100 XLM` | Moves their own money into it. |
| a proposer | `/pay 250 to G… asset:XLM march invoice` | Proposes a payment, to an address on the treasury's list. |
| a voter | `/approve 3`, `/reject 3` | Votes for or against proposal 3. Once each. |
| anyone with a role | `/execute 3` | Carries it out, once it has passed and its timelock has run. Says why not, otherwise. |
| whoever proposed it | `/cancel 3` | Withdraws it while it is open. Nobody else can. |
| a proposer | `/stop 3` | Proposes stopping a proposal that has passed. Takes effect when it passes, with no timelock. |
| a proposer | `/allow G…`, `/disallow G…` | Proposes adding or removing an address the treasury may pay. |
| a proposer | `/voter #12 weight:2` | Proposes giving member #12 a vote of that weight. `weight:0` takes it away. An address works in place of the number. |
| anyone with a role | `/rules` | The rules, the voters and the recipients, read from the contract. |
| a proposer | `/rules timelock:2d limit:50 window:1d` | Proposes changing the rules. What is not named stays as it is. |
| a voter | `/spend 20 to G…` | Pays out on their signature alone, up to the allowance the voters set. None, by default. |
| anyone with a role | `/proposals` | Each treasury's proposals. A contract numbers its own. |
| anyone with a role | `/proposals 12` | What happened to proposal #12, in order: who created it, who signed, and how it ended. |

A guarded treasury is not voted on. Its members sign for payments, and the
network checks each one against rules the treasury carries itself. It needs
two approvers with a wallet.

| Who | Types | What happens |
|---|---|---|
| an admin | `/create_treasury ops alone:500 together:2 recipients:G…` | Creates it. Any one member may pay up to 500 in all over a day, and only to those recipients. Anything else takes two of them. `asset:XLM` sets the asset the 500 is in, and `also:XLM=100,EURC:G…=50` adds others, each with its own amount; leave out `recipients:` and one member may pay anybody. |
| anyone with a wallet | `/deposit 100 XLM` | Moves their own money into it. |
| a proposer who is a signer | `/pay 20 to G… asset:XLM` | One link and one signature, if the rules allow it. If not, the reply says which rule refused it, and nothing is built. |
| anyone with a role | `/rules` | The signers, the limit, what is left of it now and the recipients, read from the network. |

### Paying other chains

A guarded treasury can also pay addresses on Base, Arc, Avalanche, Optimism and
Polygon, on their testnets, in Circle's USDC. That needs a helper running beside
stelfin, and Node 22:

```bash
make crosschain-helper          # in a terminal of its own; listens on 127.0.0.1:8090
```

Set `STELFIN_CROSSCHAIN_URL=http://127.0.0.1:8090`, and set `STELFIN_ASSET_ISSUER` to
`GBBD47IF6LWK7P7MDEVSCWR7DPUWV3NY3DTQEVFL4NAT4AQH3ZLLFLA5`, Circle's issuer on
testnet, since no other USDC can go. `HELPER_ADDR` moves the helper. Then:

| Who | Types | What happens |
|---|---|---|
| an admin | `/create_treasury ops alone:500 together:2 recipients:G…,base:0x…` | As above, and any one member may pay that address on Base too, out of the same 500. |
| a proposer who is a signer | `/pay 5 to base:0x…` | One link, to sign within four minutes. The page says what it costs and when it has arrived. The least is 1 USDC. |
| the same | `/pay 5 to base:0x…, 3 to arc:0x…` | Up to five payments to other chains on one signature. All of them go or none does. |

`make demo-crosschain` does all of it on testnet with throwaway accounts.

A payment that takes two of them, and a change to the rules, cannot be made from
the chat yet. `make demo-treasury` makes a payment signed by two, on testnet.

With both kinds of treasury in one workspace, a command about a numbered
proposal is asked which: `treasury:ops`. On Discord that is an option of the
command, as `asset` is on `/pay`.

What a contract treasury receives and pays is recorded in the workspace's
books from the token contract's own events, which needs
`STELFIN_SOROBAN_START_LEDGER` set once, to the ledger the books should begin
at. A wallet that had money before it was linked is given an opening balance
the first time it spends some.

A role decides what the bot will offer someone. It never decides whether a
signature counts — that is the treasury account's own signer list, enforced by
the network.

On Telegram a command cannot contain a hyphen, so the menu offers
`/link_treasury` and `/link_code`. Typing them with a hyphen works too.

Writing in your own words needs a language model: it finds the amount and the
recipient in the sentence, and what it finds is checked against the words
before anything is built. Any provider that speaks the OpenAI format will do
(`STELFIN_DECODER_API_KEY`, `STELFIN_DECODER_MODEL`, and
`STELFIN_DECODER_BASE_URL` unless it is OpenAI's own), or Anthropic
(`ANTHROPIC_API_KEY`). With neither, a sentence is still read in the one form
`send 5 to mum`, and that form keeps working when a model's provider is down.
The slash commands need no model at all.

The treasury pays its own transaction fee, so it needs a little XLM, and the
destination needs a trustline to the asset in `STELFIN_ASSET_CODE` /
`STELFIN_ASSET_ISSUER` or the network refuses the payment.
