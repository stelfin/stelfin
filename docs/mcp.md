# Connecting an agent over MCP

stelfin is a [Model Context Protocol](https://modelcontextprotocol.io) server. You
can point Claude, or any other MCP client, at one workspace and ask it about that
workspace's treasury. The endpoint is `<base>/mcp`, where `<base>` is the
deployment's `STELFIN_BASE_URL`, for example `https://stelfin.example/mcp`.

## What an agent can do

Every token is **read** or **propose**.

| Tool                     | Tier          | What it returns |
| ------------------------ | ------------- | --------------- |
| `stelfin_balances`       | read, propose | What the workspace's treasuries hold, per account and asset, read from the network at the time of the call. |
| `stelfin_treasuries`     | read, propose | The accounts the workspace has proved control of, the signing weight each needs to spend, and when that was last read. |
| `stelfin_history`        | read, propose | Recent movements in the ledger, newest first. `limit` up to 100, 25 by default. |
| `stelfin_proposals`      | read, propose | Recent treasury proposals and where each stands. `limit` up to 50, 20 by default. |
| `stelfin_draft_payments` | propose       | Writes a draft payroll and returns its number, row count and total. |

Amounts are always decimal strings such as `"1250.50"`, never JSON numbers, in
both directions. A JSON number is a floating point value on the other side, and a
balance that comes back slightly different is a wrong answer that looks right.

`stelfin_draft_payments` takes `payments`, a list of `{to, amount, memo}`, and an
optional `memo` of at most 28 bytes for the whole payroll. Every `to` has to be a
Stellar address. Saved names such as "mum" belong to the member who saved them and
do not work for an agent.

## What an agent cannot do

Neither tier can sign, submit or execute anything, and neither can add to or edit
the address book.

- **A draft is not a payment.** A member has to look at it and propose it, and the
  treasury's signers have to sign it. That approval is what stands between an
  instruction hidden in a spreadsheet cell and your money.
- **No address book.** Adding an entry looks harmless, but an agent that could add
  "payroll" pointing at any address would move money the next time somebody paid
  payroll.
- **The workspace comes from the token.** An agent cannot name a different one.

## Tokens

These are chat commands, for workspace admins.

```text
/agent-token reporting              a read token labelled "reporting"
/agent-token payroll-bot propose    a token that may also write drafts
/agent-tokens                       list the workspace's tokens
/agent-revoke <id>                  withdraw one
```

A token is shown once, when it is made. Give each agent its own, so that one can
be revoked without breaking the others, and so that drafts show which agent wrote
them. Treat a token like a password: it can read the workspace's whole history.

## Connecting a client

Replace `https://stelfin.example/mcp` with your endpoint and `<token>` with your
token.

### Claude Code

```sh
claude mcp add --transport http stelfin https://stelfin.example/mcp \
  --header "Authorization: Bearer <token>"
claude mcp get stelfin
```

See [Claude Code's MCP documentation](https://code.claude.com/docs/en/mcp).

### Claude Desktop and claude.ai

Add a custom connector with the endpoint's URL, choose **API key** as the sign-in
method, paste the token and send it as **Authorization: Bearer**. Claude connects
from Anthropic's servers, so the deployment has to be reachable on the public
internet over HTTPS on port 443. A server on your own machine will not work. On
Team and Enterprise plans an owner adds the connector, and everyone who uses it
shares the one token.

See [custom connectors](https://support.claude.com/en/articles/11175166-get-started-with-custom-connectors-using-remote-mcp).

### MCP Inspector

Useful for trying the tools by hand, including against a local server.

```sh
npx @modelcontextprotocol/inspector --cli http://localhost:8080/mcp \
  --transport http --header "Authorization: Bearer <token>" --method tools/list
```

See [the Inspector documentation](https://modelcontextprotocol.io/docs/tools/inspector).

## Running it locally

`make dev` serves the endpoint at `http://localhost:8080/mcp` (see
[running locally](running-locally.md)). Minting a token still happens in chat, so
you need a Telegram or Discord bot configured.

A request without a valid token is answered `401`. A quick check:

```sh
curl -s http://localhost:8080/mcp \
  -H "Authorization: Bearer <token>" \
  -d '{"jsonrpc":"2.0","id":1,"method":"tools/list"}'
```

## Limits

- HTTP only. There is no stdio transport.
- Tools only: no sampling, elicitation, resources or prompts.
- A request body is limited to 64 KiB, and a draft to 90 payments.
