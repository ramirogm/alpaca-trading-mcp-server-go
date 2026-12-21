# Alpaca MCP Server (Go)

A Go port of [alpacahq/alpaca-mcp-server](https://github.com/alpacahq/alpaca-mcp-server):
an [MCP](https://modelcontextprotocol.io) server that lets AI assistants trade stocks,
options and crypto, manage the portfolio, and read market data through Alpaca's
Trading and Market Data APIs.

It has the same 72 tool names and the same toolsets as the upstream Python server
(v2.4.1), plus two tools that open an [interactive view](#interactive-views-mcp-apps).
The same names don't mean the same behaviour: this port checks arguments more
strictly, asks before more tools run, and reports results differently (see
[Parity with the Python server](#parity-with-the-python-server)). It ships as a single
static binary with no Python runtime. It is built on the official
[MCP Go SDK](https://github.com/modelcontextprotocol/go-sdk).

> **Paper trading is the default.** Set `ALPACA_PAPER_TRADE=false` only when you mean
> to trade real money. Tools that can cost money ask you to confirm before they run
> (see [Confirming orders](#confirming-orders)).

## What this project adds

On top of upstream's tools, this port adds features for letting an AI assistant
near a trading account more safely, and for sharing one server between people and
clients. All of them are optional, except order confirmation, which is on by default.

| Feature | What it does | Turn it on |
|---|---|---|
| [Order confirmation](#confirming-orders) | Before an order, a replacement, a close, an exercise or another step that can cost money or protection, the client shows **you** a form with a plain-language summary and a cost estimate. Nothing reaches Alpaca until you confirm. The answer is checked by the server, so the model can't confirm for you or reuse an approval for another order | On by default; `ALPACA_CONFIRM_ORDERS=false` turns it off |
| [Approval on a web page](#approving-orders-on-a-web-page) | You approve or reject each order on a page served by this server, after signing in, so the client can't answer for you either. An approval is for one exact call and expires after 5 minutes | `ALPACA_MCP_WEB_APPROVAL=true`, with sign-in |
| [Sign-in (OAuth)](#sign-in-oauth) | The HTTP server only answers people you added, signed in with a password or Google. Clients such as Claude Code, OpenCode, VS Code and Codex sign in by themselves, and you approve each client once | `make up` |
| [Audit log](#audit-log) | One line per tool call: who, through which client, and the outcome | With sign-in |
| [Interactive views](#interactive-views-mcp-apps) | A portfolio dashboard and an option chain explorer inside the chat, in clients with MCP Apps support such as VS Code. Read-only, and the bulky data stays out of the model's context | Always available |
| [Message log](#logging-client-interactions) | Every MCP message in both directions as JSON, to see exactly what a client does | `--log-messages` |
| [Usage analytics](#usage-analytics-posthog) | One PostHog event per tool call: which tools are used, how long they take, and why the agent called them | `ALPACA_MCP_POSTHOG_TOKEN` |
| [Safer HTTP serving](#http-transports) | Protection against DNS rebinding and cross-site requests, and a graceful shutdown that lets running calls finish | Always on |
| One-command setup | `make up` runs the MCP server and the sign-in server together; Docker Compose does the same in containers | [Start it](#start-it) |

It also fixes small differences in behavior, such as errors that set `isError` and
exact decimal numbers: see
[Differences from the Python server](#differences-from-the-python-server).
The [Showcase](#showcase) below shows how to try each feature.

## Showcase

A tour of what the server can do, with steps to try each feature on a **paper**
account.

| Feature | Try it in | Step |
|---|---|---|
| Account, market and options data in plain language | any client | [1](#1-get-data-from-opencode) |
| Stock, option and crypto orders | any client | [2](#2-buy-a-stock-from-opencode) |
| The server asks you to confirm an order in a form | OpenCode, Claude Code | [3](#3-confirm-orders-in-a-form-elicitation) |
| You approve an order on a web page, after signing in | OpenCode, Claude Code | [4](#4-approve-orders-on-a-web-page) |
| Interactive portfolio and option chain inside the chat | VS Code | [5](#5-interactive-views-in-vs-code-mcp-app) |
| One local server shared by several clients, with sign-in | all of them | [6](#6-add-the-local-http-server-to-each-client) |

### Before you start

You need Go, Node 22.12 or later, and
[paper API keys](https://app.alpaca.markets/) from Alpaca.

1. Create `.env` from the example, then put your paper keys in it. Keep
   `ALPACA_PAPER_TRADE=true`.

   ```bash
   cp -n .env.example .env
   ```

2. Start the servers, and leave them running:

   ```bash
   make up
   ```

3. In another terminal, add yourself as a user. It asks for a password of 12 or more
   characters:

   ```bash
   cd authserver && npm run users -- add you@example.com
   ```

The MCP server is now at `http://localhost:8000/mcp`. After any change to `.env`, stop
`make up` with Ctrl-C and start it again.

### 1. Get data from OpenCode

1. [Add the server to OpenCode](#add-it-to-opencode) and sign in.
2. Check that it is connected:

   ```bash
   opencode mcp list
   ```

3. Start `opencode` and ask, for example:
   - "How much buying power do I have in Alpaca?"
   - "What are the latest price and today's change for NVDA and AAPL?"
   - "Show my open positions and which one is losing the most."
   - "List AAPL calls expiring next month near the current price."

**What to expect:** OpenCode calls tools such as `get_account_info` and
`get_stock_snapshot`, then answers from their results. These tools only read, so
nothing asks for confirmation. The `make up` terminal shows a `tool call` line for each
one, with your email and the client.

### 2. Buy a stock from OpenCode

1. Ask: "Buy 1 share of NVDA at market on my Alpaca paper account."
2. The server asks you to confirm before it sends anything, in a form
   ([step 3](#3-confirm-orders-in-a-form-elicitation)) or on a web page
   ([step 4](#4-approve-orders-on-a-web-page)). Check that it says **PAPER**, then
   confirm.
3. Ask: "What is the status of that order?" It also appears in the
   [Alpaca dashboard](https://app.alpaca.markets/), under the paper account.

Outside market hours, the order is accepted and waits for the next session. To undo
that, ask: "Cancel that order."

### 3. Confirm orders in a form (elicitation)

*Elicitation* is how an MCP server asks the person, not the model, for input.
Confirming orders this way is **on by default**. Check that `.env` has neither of these
lines, because the first turns confirmation off and the second moves it to a web page:

```bash
ALPACA_CONFIRM_ORDERS=false
ALPACA_MCP_WEB_APPROVAL=true
```

To test it:

1. Ask for an order, as in step 2. The client shows a form with a summary and a
   checkbox:

   ```
   [PAPER] Buy 1 NVDA at market (time in force: day).
   Estimated cost about $141.03 (last trade $141.03).
   ```

2. Decline it first. The tool returns an error saying that nothing was sent to Alpaca.
3. Ask again, tick the box and submit. The order is placed.

> **Warning:** on a paper account, a client that can't show forms places the order
> **without asking**, and the server only logs `tool ran without human confirmation`.
> On a live account it refuses instead. Use the web page in step 4 if you need every
> order approved.

More detail: [Confirming orders](#confirming-orders).

### 4. Approve orders on a web page

Here you decide on a page served by the MCP server, so the client can't answer for you.
It needs sign-in, which `make up` turns on.

1. Add this to `.env`, then restart `make up`:

   ```bash
   ALPACA_MCP_WEB_APPROVAL=true
   ```

2. Ask for an order, as in step 2. The client shows a link to the approval page.
3. Open the link and sign in if asked. The page shows whether the account is paper or
   live, the order, the current price and which client asked.
4. Approve or reject it, then go back to the client. OpenCode continues by itself;
   in other clients you may have to confirm that you are done.

To test the safeguards, reject an order, or leave one undecided for 5 minutes: neither
reaches Alpaca. If a client doesn't show the link, open
[`http://localhost:8000/approvals`](http://localhost:8000/approvals), approve the order
there, and ask the agent to try again.

More detail: [Approving orders on a web page](#approving-orders-on-a-web-page).

### 5. Interactive views in VS Code (MCP App)

1. [Add the server to VS Code](#add-it-to-vs-code) and sign in.
2. Open Copilot Chat in agent mode and ask: "Show my Alpaca portfolio." The view shows
   your account value over time, buying power, and positions you can sort.
3. Ask: "Show me the AAPL option chain." Change the expiration, filter by delta, spread
   or volume, and click a contract to see its Greeks, cost and break-even.
4. With a contract selected, click **Ask about this contract**, or ask "what is the most
   I could lose on this one?" The model knows which contract you picked.

If you only get text, check that the VS Code setting `chat.mcp.apps.enabled` is on. The
views can't place orders. Without a paid options data plan, Alpaca's option prices are
delayed and indicative.

More detail: [Interactive views](#interactive-views-mcp-apps).

### 6. Add the local HTTP server to each client

`make up` must be running. Use `http://localhost:8000/mcp` exactly, not `127.0.0.1`,
because sign-in is tied to that address. The first time, each client opens a browser to
sign in with the user you added. Check the client's name on the consent screen, then
approve.

If a client already has an `alpaca` entry that starts the binary itself (stdio), disable
it. That copy has its own settings and doesn't use the approval page.

#### Add it to OpenCode

Add this to `~/.config/opencode/opencode.json`, or to `opencode.json` in a project:

```json
{
  "$schema": "https://opencode.ai/config.json",
  "mcp": {
    "alpaca": { "type": "remote", "url": "http://localhost:8000/mcp", "enabled": true }
  }
}
```

If sign-in doesn't start by itself:

```bash
opencode mcp auth alpaca
```

#### Add it to VS Code

1. Open the Command Palette and run **MCP: Add Server**.
2. Choose **HTTP**, enter `http://localhost:8000/mcp`, and name it `alpaca`.
3. Sign in when the browser opens. To check the server or see its log, run
   **MCP: List Servers**.

Or put it in `.vscode/mcp.json` in a project:

```json
{
  "servers": {
    "alpaca": { "type": "http", "url": "http://localhost:8000/mcp" }
  }
}
```

#### Add it to Claude Desktop

**Recommended: run the binary over stdio.** Claude Desktop starts the server itself. You
get the same tools and interactive views, without sign-in or the approval page. Build it
with `make build`, then open **Settings > Developer > Edit Config** and add:

```json
{
  "mcpServers": {
    "alpaca": {
      "command": "/absolute/path/to/bin/alpaca-mcp-server",
      "args": ["--env-file", "/absolute/path/to/claude-desktop.env"]
    }
  }
}
```

Quit Claude Desktop completely and open it again after editing the file.

Use a separate env file with only your keys and `ALPACA_PAPER_TRADE=true`. The server
refuses to start over stdio if the file has `ALPACA_MCP_WEB_APPROVAL=true`. We haven't
confirmed that Claude Desktop shows the form from step 3, and without it orders are
placed unasked. To leave out the tools that place orders, add
`ALPACA_TOOLSETS=account,assets,stock-data,options-data` to the file. That also removes
the portfolio view, which needs the `trading` toolset.

**Over HTTP: use a tunnel.** Claude Desktop can't add `http://localhost:8000/mcp`
directly. Its custom connectors connect from Anthropic's servers, which need a public
HTTPS address. A tunnel such as [ngrok](https://ngrok.com) or
[Cloudflare Tunnel](https://developers.cloudflare.com/cloudflare-one/connections/connect-networks/)
gives your local server one. We haven't tested this setup.

1. Open two tunnels, one for the MCP server and one for sign-in, for example:

   ```bash
   ngrok http 8000
   ```

   ```bash
   ngrok http 3000
   ```

2. Start the servers with the public addresses. Replace the two host names with the
   ones your tunnels print:

   ```bash
   ALPACA_MCP_PUBLIC_URL=https://mcp-example.ngrok.app/mcp \
   AUTH_URL=https://auth-example.ngrok.app \
   ALPACA_MCP_ALLOWED_HOSTS=mcp-example.ngrok.app \
   make up
   ```

3. In Claude Desktop, open **Settings > Connectors**, add a custom connector with the URL
   `https://mcp-example.ngrok.app/mcp`, and sign in.

Keep sign-in on, and preferably web approval too: anyone who finds the address can reach
the server. Claude must also be able to register as a client. Sign-in here accepts only
clients with a [CIMD](#sign-in-oauth) document, so if Claude's connector can't use one,
sign-in fails. Close the tunnels when you are done.

#### Add it to ChatGPT desktop

The ChatGPT desktop app shares its MCP settings with Codex, in `~/.codex/config.toml`.
ChatGPT on the web can't reach a local server. We haven't tested these steps yet.

1. Add the server to that file:

   ```toml
   [mcp_servers.alpaca]
   url = "http://localhost:8000/mcp"
   default_tools_approval_mode = "prompt"
   ```

   The last line makes the app ask before every Alpaca tool call.

2. Sign in. `codex` comes with the app, so on macOS you can run:

   ```bash
   /Applications/ChatGPT.app/Contents/Resources/codex-cli/bin/codex mcp login alpaca
   ```

3. Restart the app and ask for your Alpaca account information.

Turn on [web approval](#4-approve-orders-on-a-web-page) before you let it place orders:
we haven't confirmed that the app shows the form from step 3. Codex doesn't open
`http://` approval links, so use the `/approvals` page, or set up
[HTTPS](#approving-orders-on-a-web-page).

## How it works

The Go port follows the upstream architecture. From upstream come the allowlist of
exposed endpoints and its toolsets, the tool names and most descriptions, and the
split of order placement into one tool per asset class. The rest is this port's own:
the Go mapping from OpenAPI to tools below, the per-tool policy and approvals, sign-in,
the approval page, the interactive views and the process lifecycle.

- **Generated tools.** Most tools are generated at start-up from Alpaca's OpenAPI
  specs, which are embedded in the binary (`internal/alpacamcp/specs/`). Path, query
  and header parameters become tool arguments, and JSON request-body properties are
  flattened into further arguments. `toolsets.go` lists the endpoints that are
  exposed. `registry.go` gives each one its tool name and curated description.
- **Hand-written tools** replace endpoints that are too complex to generate well:
  - `place_stock_order`, `place_crypto_order` and `place_option_order` split
    `POST /v2/orders` by asset class. They infer bracket and multi-leg orders. An
    order whose answer is lost is reported as `unknown` and looked up by its client
    order ID (see [When Alpaca's answer is lost](#when-alpacas-answer-is-lost)).
  - `get_stock_bars|quotes|trades` and `get_crypto_bars|quotes|trades` accept
    relative lookbacks (`days`, `hours`, `minutes`), so the model never has to compute
    timestamps.
- **Docs tools** (`search_alpaca_docs` and others) proxy Alpaca's ReadMe
  documentation MCP server. They are restricted to the Trading, Market Data and
  Authentication API specs; the Broker API is excluded.
- **Trust-boundary envelope.** Every result is wrapped as
  `{"_alpaca_mcp_security": {...}, "data": ...}`, with a warning that tells the model
  to treat `data` as data, not instructions. News and docs results get a stronger
  prompt-injection warning.

## Install

```bash
go install github.com/ramirogm/alpaca-trading-mcp-server-go/cmd/alpaca-mcp-server@latest
```

Or build from source:

```bash
go build -o bin/alpaca-mcp-server ./cmd/alpaca-mcp-server
```

Get API keys from the [Alpaca dashboard](https://app.alpaca.markets/) (paper keys
are under the Paper account).

## Configure your MCP client

### Claude Desktop / Cursor / any stdio client

```json
{
  "mcpServers": {
    "alpaca": {
      "command": "/absolute/path/to/alpaca-mcp-server",
      "env": {
        "ALPACA_API_KEY": "your_alpaca_api_key",
        "ALPACA_SECRET_KEY": "your_alpaca_secret_key"
      }
    }
  }
}
```

### Claude Code

```bash
claude mcp add alpaca --scope user --transport stdio /absolute/path/to/alpaca-mcp-server \
  --env ALPACA_API_KEY=your_alpaca_api_key \
  --env ALPACA_SECRET_KEY=your_alpaca_secret_key
```

To share one server over HTTP with sign-in instead, see
[Connect Claude Code](#connect-claude-code).

### opencode

Add the server under `mcp` in `~/.config/opencode/opencode.json` (global) or in an
`opencode.json` at a project's root:

```json
{
  "$schema": "https://opencode.ai/config.json",
  "mcp": {
    "alpaca": {
      "type": "local",
      "command": ["/absolute/path/to/alpaca-mcp-server"],
      "enabled": true,
      "environment": {
        "ALPACA_API_KEY": "{env:ALPACA_API_KEY}",
        "ALPACA_SECRET_KEY": "{env:ALPACA_SECRET_KEY}",
        "ALPACA_PAPER_TRADE": "true"
      }
    }
  }
}
```

`{env:...}` reads the value from the environment opencode was started in, so the
keys stay out of the file. Export them first:

```bash
export ALPACA_API_KEY=your_alpaca_api_key ALPACA_SECRET_KEY=your_alpaca_secret_key
```

Alternatively, put the values in `environment` directly, or append
`"--env-file", "/path/to/.env"` to `command`.

To cut down the number of tools the model sees, add for example
`"ALPACA_TOOLSETS": "account,trading,stock-data"` to `environment` (see
[Toolset filtering](#toolset-filtering)). For read-only use you can also turn the order tools
off in opencode itself with `"tools": { "alpaca_place_*": false }`.

To use the HTTP transport instead, start the server yourself
(`alpaca-mcp-server --transport streamable-http --port 8000`) and point opencode at it:

```json
{
  "$schema": "https://opencode.ai/config.json",
  "mcp": {
    "alpaca": { "type": "remote", "url": "http://127.0.0.1:8000/mcp", "enabled": true }
  }
}
```

Check that it is connected with `opencode mcp list`. With [sign-in](#sign-in-oauth) on,
see [Connect opencode](#connect-opencode).

### Docker

```bash
docker build -t alpaca-mcp-server-go .
```

```json
{
  "mcpServers": {
    "alpaca": {
      "command": "docker",
      "args": ["run", "--rm", "-i",
               "-e", "ALPACA_API_KEY=your_key",
               "-e", "ALPACA_SECRET_KEY=your_secret",
               "-e", "ALPACA_PAPER_TRADE=true",
               "alpaca-mcp-server-go"]
    }
  }
}
```

## Configuration

| Variable                     | Required | Default                       | Description                                                       |
| ---------------------------- | -------- | ----------------------------- | ----------------------------------------------------------------- |
| `ALPACA_API_KEY`             | Yes      | —                             | Your Alpaca API key                                               |
| `ALPACA_SECRET_KEY`          | Yes      | —                             | Your Alpaca secret key                                            |
| `ALPACA_PAPER_TRADE`         | No       | `true`                        | Set to `false` for live trading. Must be true or false (1/0, yes/no and on/off also work); any other value stops the server |
| `ALPACA_TOOLSETS`            | No       | all                           | Comma-separated list of toolsets to enable                        |
| `DATA_API_URL`               | No       | `https://data.alpaca.markets` | Market data base URL (e.g. the sandbox)                           |
| `TRADING_API_URL`            | No       | paper/live by `ALPACA_PAPER_TRADE` | Trading API base URL override (Go port only). Alpaca's paper or live URL must match `ALPACA_PAPER_TRADE`, or the server stops; any other URL (a proxy or a test server) is allowed, and prompts label the account from `ALPACA_PAPER_TRADE` |
| `ALPACA_MCP_USER_AGENT`      | No       | `APCA-MCP-TRADING/2.4.1 (go-port/0.1.0)` | User-Agent sent to Alpaca; set to empty to send none   |
| `ALPACA_MCP_ALLOWED_HOSTS`   | No       | loopback + `--host`           | Same as `--allowed-hosts`                                         |
| `ALPACA_MCP_ALLOWED_ORIGINS` | No       | origins on allowed hosts      | Same as `--allowed-origins`                                       |
| `ALPACA_CONFIRM_ORDERS`      | No       | `true`                        | Ask the person before money-moving tools run (Go port only); see [Confirming orders](#confirming-orders). Must be true or false, like `ALPACA_PAPER_TRADE` |
| `ALPACA_MCP_CONFIRM_KEY`     | No       | random per process            | Base64 key (16+ bytes) that signs confirmation state. Leave it unset unless you need confirmations to survive a restart: which ones were used is kept in memory only, so with a fixed key a restart lets one approved in the last 10 minutes be used again. It does not make several processes safe; see [One server process](#one-server-process) |
| `ALPACA_MCP_WEB_APPROVAL`    | No       | `false`                       | Approve orders on a web page instead of in the client; needs sign-in. See [Approving orders on a web page](#approving-orders-on-a-web-page) |
| `ALPACA_MCP_APPROVAL_URL`    | No       | origin of the public URL      | Where browsers reach that page, e.g. `https://localhost:8443`     |
| `ALPACA_MCP_APPROVAL_TLS_CERT`, `ALPACA_MCP_APPROVAL_TLS_KEY` | No | unset        | PEM files; serve that page over HTTPS on the port in `ALPACA_MCP_APPROVAL_URL` |
| `ALPACA_MCP_LOG_MESSAGES`    | No       | off                           | Same as `--log-messages`                                          |
| `ALPACA_MCP_AUTH_ISSUER`     | No       | off                           | Same as `--auth-issuer`; see [Sign-in](#sign-in-oauth)            |
| `ALPACA_MCP_PUBLIC_URL`      | No       | `http://localhost:<port>/mcp` | Same as `--public-url`                                            |
| `ALPACA_MCP_AUTH_JWKS_URL`   | No       | `<issuer>/jwks`               | Same as `--auth-jwks-url`                                         |
| `ALPACA_MCP_POSTHOG_TOKEN`   | No       | off                           | PostHog project token; turns on [usage analytics](#usage-analytics-posthog) |
| `ALPACA_MCP_POSTHOG_HOST`    | No       | `https://us.i.posthog.com`    | PostHog host; use `https://eu.i.posthog.com` for an EU project     |
| `ALPACA_MCP_POSTHOG_PAYLOADS` | No      | `false`                       | Also send tool arguments, results and error text to PostHog       |
| `PORT`                       | No       | `8000`                        | Default HTTP port                                                 |

### Toolset filtering

All toolsets are enabled by default. The documentation tools are always on.

```json
"env": {
  "ALPACA_API_KEY": "...",
  "ALPACA_SECRET_KEY": "...",
  "ALPACA_TOOLSETS": "stock-data,crypto-data"
}
```

| Toolset             | Tools                                                                     |
| ------------------- | ------------------------------------------------------------------------- |
| `account`           | Account info, configuration, portfolio history, activities                |
| `trading`           | Orders (incl. `place_*_order`), positions, option exercise                |
| `watchlists`        | Watchlist CRUD                                                            |
| `assets`            | Assets, option contracts, calendar, clock, corporate action announcements |
| `stock-data`        | Stock bars/quotes/trades, latest data, snapshots, screeners               |
| `crypto-data`       | Crypto bars/quotes/trades, latest data, snapshots, orderbooks             |
| `options-data`      | Option bars/trades, latest data, snapshots, chains, exchange codes        |
| `corporate-actions` | Corporate actions (market data)                                           |
| `news`              | News                                                                      |
| `fixed-income-data` | Latest fixed income quotes                                                |
| `locates`           | Short-sale locates (not available in paper trading)                       |

## Command-line flags

```
alpaca-mcp-server [flags]

  --transport        stdio (default), streamable-http, or sse
  --host             bind host for HTTP transports (default 127.0.0.1)
  --port             bind port for HTTP transports (default $PORT or 8000)
  --env-file         load variables from a .env file (existing variables win)
  --allowed-hosts    comma-separated Host header values accepted over HTTP; "*" = any
  --allowed-origins  comma-separated browser Origins accepted over HTTP; "*" = any
  --log-messages     log every MCP message as indented JSON to this file ("-" = stderr)
  --auth-issuer      turn on OAuth sign-in (HTTP only): the authorization server's issuer
  --public-url       with sign-in, this server's public MCP URL (default http://localhost:<port>/mcp)
  --auth-jwks-url    with sign-in, the issuer's signing keys (default <issuer>/jwks)
  --version          print the version
```

Variables in the `--env-file` also set the flags that read the environment
(`ALPACA_MCP_ALLOWED_HOSTS`, `ALPACA_MCP_LOG_MESSAGES`, `ALPACA_MCP_AUTH_ISSUER` and so
on). Flags given on the command line win.

A leading `serve` argument is accepted and ignored, for compatibility with older
upstream Docker and Helm configs.

### HTTP transports

```bash
alpaca-mcp-server --transport streamable-http --port 8000   # http://127.0.0.1:8000/mcp
alpaca-mcp-server --transport sse --port 8000               # http://127.0.0.1:8000/sse
```

Both HTTP transports are protected against DNS rebinding and cross-site requests:

- A request whose `Host` header is not allowed gets `421 Misdirected Request`.
- A request with a disallowed `Origin` header gets `403 Forbidden Origin`.

By default only loopback hosts (and `--host`, if it is a specific address) are
allowed. When you serve behind a reverse proxy or bind to `0.0.0.0`, list your public
host names:

```bash
alpaca-mcp-server --transport streamable-http --host 0.0.0.0 \
  --allowed-hosts mcp.example.com --allowed-origins https://app.example.com
```

Without [sign-in](#sign-in-oauth), the HTTP transports have **no
authentication**, and anyone who can reach the port can trade with your keys. Turn
sign-in on, or expose them only behind an authenticating proxy or on a trusted
network.

On `SIGTERM` or `Ctrl-C` the server shuts down gracefully, within 20 seconds:

- It stops accepting connections.
- It ends open event streams, so clients see a clean close and reconnect.
  - `subscriptions/listen` streams end with their closing response.
  - The GET streams of older clients end when their sessions close.
- It lets tool calls already running finish.

20 seconds fits inside the 30 seconds that ECS and Kubernetes allow before they
kill a container. Behind a load balancer, set its connection-draining delay to
about the same time.

A request to Alpaca that is still running when the server is killed has no result,
and the client sees the call fail. If that call placed an order or changed
something, check the account (`get_orders` with `status=all`, `get_all_positions`)
before doing it again: it may have taken effect.

### One server process

Run **one server process** per Alpaca account. Several processes behind a load
balancer, or several replicas, are not supported. Each process keeps in its own
memory:

- which confirmations were already used,
- the requests waiting on the [approval page](#approving-orders-on-a-web-page),
  and which approvals were already claimed,
- the MCP sessions of the streamable HTTP and SSE transports.

So with several processes, even with the same `ALPACA_MCP_CONFIRM_KEY`, one
confirmation can be accepted once by each process, and an approval made on one
process is unknown to the others. `TestSharedKeyIsNotSharedState` pins this down.

A restart forgets the same things:

- With the default random key, every pending confirmation and approval becomes
  invalid, and the person is asked again.
- With a fixed `ALPACA_MCP_CONFIRM_KEY`, confirmations signed before the restart
  still verify, but the record of which ones were used is gone, so one approved in
  the last 10 minutes could be accepted a second time. The server logs a warning at
  startup when the key is set.

**One approval is not one execution at Alpaca.** An approval lets the server send
the request once, and the server never sends it again by itself. But if Alpaca's
answer is lost, the outcome is `unknown` (see
[When Alpaca's answer is lost](#when-alpacas-answer-is-lost)), and a new call with a
new approval can place a second order. Alpaca refuses a second order with the same
`client_order_id`, so a caller that reuses its own ID is protected; the ID the
server makes is new for each call.

Making several processes safe would need shared storage that consumes each
confirmation and approval atomically, with expiry. This port doesn't have it.

## Sign-in (OAuth)

The HTTP transports can require people to sign in. This is off by default, and stdio
never uses it. With sign-in on:

- Every request to `/mcp` (or `/sse`) needs an OAuth access token issued for this
  server. Without one, the server answers `401` with a `WWW-Authenticate` header
  pointing to its [protected-resource metadata](https://datatracker.ietf.org/doc/rfc9728).
  MCP clients such as Claude Code and opencode then start sign-in by themselves.
- Only people you add can sign in, with a password or with Google. Nobody can sign
  themselves up.
- The first time a client connects for a person, a consent screen asks that person to
  approve the client.
- Every tool call is logged with the person and the client (see [Audit log](#audit-log)).
- Access tokens last 15 minutes and are only valid for this server.
- All signed-in people share the one Alpaca account whose keys the server has.

Sign-in is handled by a small authorization server in [`authserver/`](authserver/)
(Node 22, [Better Auth](https://www.better-auth.com), SQLite). Clients identify
themselves with [Client ID Metadata Documents](https://modelcontextprotocol.io/specification/2026-07-28/basic/authorization/client-registration#client-id-metadata-documents)
(CIMD), the MCP standard: a client's ID is a URL, such as
`https://claude.ai/oauth/claude-code-client-metadata`, that serves its name and
redirect URLs. Any CIMD client is accepted, and the consent screen is where a person
decides. Dynamic client registration is off.

### Start it

You need Go and Node 22.12 or later. Put your Alpaca keys in `.env` at the
repository root, as without sign-in. Then:

```bash
make up
```

This builds the server, installs the authorization server's packages, creates its
database in `authserver/data/`, and runs both servers until you press Ctrl-C:

- MCP server: `http://localhost:8000/mcp`
- Sign-in: `http://localhost:3000`

On first run it generates `BETTER_AUTH_SECRET` into `authserver/.env`. Keep that
file together with `authserver/data/`, because the secret also encrypts the
token-signing keys stored in the database.

`make up SIGNIN=off` runs the MCP server alone without sign-in, as before. The
ports and URLs can be changed with `AUTH_PORT`, `MCP_PORT`, `AUTH_URL` and
`ALPACA_MCP_PUBLIC_URL` (see `scripts/up.sh`).

With Docker, `docker compose up --build` runs the same two services. The database
lives in a volume. Add users with
`docker compose exec authserver npx tsx src/users.ts add you@example.com`.

### Add and remove people

```bash
cd authserver
npm run users -- add you@example.com --name "Your Name"   # asks for a password twice (12+ characters)
npm run users -- add friend@gmail.com --google            # signs in only with that Google account
npm run users -- list
npm run users -- remove friend@gmail.com
```

The users command works on the database directly, so the server doesn't need to be
running. A person added with a password can also use Google with the same email.

`remove` deletes the person's sessions, consents and refresh tokens. Their client can
no longer refresh, and the access token it already holds stops working within
15 minutes (plus 30 seconds of allowed clock skew). `AUTH_ACCESS_TOKEN_TTL` (in
seconds, at most 3600) sets the access-token lifetime.

### Google sign-in (optional)

1. In the [Google Cloud Console](https://console.cloud.google.com/apis/credentials),
   create an OAuth client ID of type **Web application**.
2. Add the authorized redirect URI `http://localhost:3000/api/auth/callback/google`.
   With another `AUTH_URL`, use `$AUTH_URL/api/auth/callback/google`.
3. Put the client's ID and secret in `authserver/.env`:

   ```
   GOOGLE_CLIENT_ID=...apps.googleusercontent.com
   GOOGLE_CLIENT_SECRET=...
   ```

4. Restart. The sign-in page now has a **Sign in with Google** button.

Google can only be used by people you added. On every Google sign-in, the email must
be verified by Google and must belong to a user in the database. Any other Google
account is refused.

### Connect Claude Code

```bash
claude mcp add --transport http alpaca http://localhost:8000/mcp
```

On its first request Claude Code gets the `401` and opens the sign-in page in your
browser. If it doesn't, run `/mcp` in Claude Code and choose the server to
authenticate. Sign in, check that the consent screen names **Claude Code**, and
approve.

Use exactly the server's public URL (`http://localhost:8000/mcp` by default, not
`127.0.0.1`). Tokens are issued for that URL, and clients check that it matches the
server's metadata.

### Connect opencode

Add the server as `remote`, without an `oauth` block. opencode uses CIMD only when no
`oauth.client_id` is configured:

```json
{
  "$schema": "https://opencode.ai/config.json",
  "mcp": {
    "alpaca": { "type": "remote", "url": "http://localhost:8000/mcp", "enabled": true }
  }
}
```

opencode starts sign-in when it connects; the consent screen names **opencode**. If
it doesn't start, run:

```bash
opencode mcp auth alpaca
```

### The consent screen

The consent screen shows:

- the client's name, logo and home page, taken from its CIMD document;
- the host of its client ID URL, so a look-alike name on another domain stands out;
- the scopes requested, and that access is to **Alpaca MCP Server**.

**Approve** finishes sign-in. **Decline** sends the client an `access_denied` error.
An approval is remembered for that person and that client, so the screen appears
once per client.

### Audit log

With sign-in on, the server writes one line to stderr for each tool call:

```
time=2026-12-17T16:03:24.118Z level=INFO msg="tool call" tool=place_stock_order user=6f1c9e2a email=you@example.com client=https://claude.ai/oauth/claude-code-client-metadata outcome=ok duration_ms=212
```

| Field         | Meaning                                                                    |
| ------------- | -------------------------------------------------------------------------- |
| `user`        | the person's ID in the authorization server (the token's `sub`)            |
| `email`       | the person's email                                                         |
| `client`      | the client's ID: its CIMD URL                                              |
| `outcome`     | `ok`, `tool_error`, `protocol_error`, `input_required` (the person was asked to [confirm](#confirming-orders); the confirmed retry is logged on its own line), `mixed` (a batch with some items accepted and some rejected) or `unknown` (a call that changes something whose answer was lost, or a batch item whose result isn't known; see [When Alpaca's answer is lost](#when-alpacas-answer-is-lost)) |
| `items_accepted`, `items_rejected`, `items_unknown` | for [batch tools](#results-of-close-all-and-cancel-all) only: how many items had each outcome. Symbols, order IDs and messages are never logged |

Requests that are turned away are logged too, with the path and reason:

```
level=INFO msg="rejected access token" path=/mcp reason="token expired"
level=INFO msg="sign-in required: request without a bearer token" method=POST path=/mcp
```

Neither server's normal log ever shows passwords, API keys, tokens, authorization
codes, cookies, `Authorization` headers or tool arguments. `--log-messages` records
the MCP messages themselves, tool arguments included, but never HTTP headers, so
tokens never appear in it. It runs inside the token check, so a request without a
valid token isn't logged there at all. The authorization server logs only each
request's method, path and status.

Order confirmations are tied to the signed-in person and client too: one person's
approval can't authorize a call made by someone else, or by another of their clients.

### Settings

MCP server (flag, or environment variable):

| Flag              | Variable                   | Default                       | Meaning                                         |
| ----------------- | -------------------------- | ----------------------------- | ----------------------------------------------- |
| `--auth-issuer`   | `ALPACA_MCP_AUTH_ISSUER`   | off                           | Turns sign-in on: the authorization server's issuer, e.g. `http://localhost:3000/api/auth` |
| `--public-url`    | `ALPACA_MCP_PUBLIC_URL`    | `http://localhost:<port>/mcp` | This server's URL as clients see it; tokens must be issued for it |
| `--auth-jwks-url` | `ALPACA_MCP_AUTH_JWKS_URL` | `<issuer>/jwks`               | Where the issuer publishes its signing keys     |

Authorization server (`authserver/.env`, see `authserver/.env.example`):

| Variable                | Default                      | Meaning                                              |
| ----------------------- | ---------------------------- | ---------------------------------------------------- |
| `AUTH_URL`              | `http://localhost:3000`      | Its public URL; the issuer is `$AUTH_URL/api/auth`   |
| `MCP_RESOURCE_URL`      | `http://localhost:8000/mcp`  | The MCP server's public URL; must equal `--public-url` |
| `PORT`, `HOST`          | `3000`, `127.0.0.1`          | Where it listens                                     |
| `AUTH_DB`               | `data/auth.db`               | SQLite file                                          |
| `AUTH_ACCESS_TOKEN_TTL` | `900`                        | Access-token lifetime in seconds (at most 3600)      |
| `GOOGLE_CLIENT_ID`, `GOOGLE_CLIENT_SECRET` | unset     | Turn on Google sign-in                               |

The MCP server checks every token's signature (EdDSA, ES256 or RS256 only), its
type (`at+jwt`), issuer, audience, expiry, subject and client, and requires the
`alpaca` scope. A token without that scope gets `403 insufficient_scope`.

The authorization server doesn't have to be up when the MCP server starts. The MCP
server warns if it can't reach it, and fetches the signing keys when the first token
arrives.

### Exposing it on a network

OAuth needs HTTPS off your own machine. The MCP server refuses to start with an
`http://` public URL or issuer on a host other than localhost. Put both servers
behind a TLS reverse proxy, then set their public URLs:

```bash
# authserver/.env
AUTH_URL=https://auth.example.com
MCP_RESOURCE_URL=https://mcp.example.com/mcp

# MCP server
alpaca-mcp-server --transport streamable-http --env-file .env \
  --auth-issuer https://auth.example.com/api/auth \
  --public-url https://mcp.example.com/mcp \
  --allowed-hosts mcp.example.com
```

Update the Google redirect URI to `https://auth.example.com/api/auth/callback/google`.
Connect clients to `https://mcp.example.com/mcp`.

## Confirming orders

Before a tool that moves money runs, the server asks **the person** (not the model)
to confirm, using MCP [elicitation](https://modelcontextprotocol.io/specification/2026-07-28/client/elicitation).
The client shows a short form with a summary and a checkbox. Nothing is sent to
Alpaca until the person ticks it and submits.

Every tool that changes something has its own rule, set by hand in
[`policy.go`](internal/alpacamcp/policy.go). The rule decides whether the person is
asked, and the hints the tool advertises: *destructive* (it can remove, overwrite or
commit money) and *repeat-safe* (MCP's `idempotentHint`: repeating the same call does
nothing more). Whether a tool asks depends only on this table, never on the hints.
A new endpoint that changes something stops the server at startup until it has a
rule, and a test fails.

| Tool | Asks | Repeat-safe | Why |
|---|---|---|---|
| `place_stock_order`, `place_crypto_order`, `place_option_order` | yes | no | Buys or sells: spends cash or margin, or opens a short |
| `replace_order_by_id` | yes | no | Changes a live order; each replacement is a new order |
| `close_position` | yes | no | Repeating a partial close closes more |
| `close_all_positions` | yes | no | A closing order for every position, and optionally cancels every order first |
| `exercise_options_position` | yes | no | Pays or delivers the strike price for every share |
| `do_not_exercise_options_position` | yes | yes | An in-the-money contract is not exercised, so its value can be lost |
| `cancel_all_orders` | yes | yes | Removes every order at once, including protective stops |
| `update_account_config` | yes | yes | Margin, shorting, options level, overnight trading, or blocking all orders |
| `create_locate` | yes | no | Charges a fee per share (live accounts only) |
| `cancel_order_by_id` | no | yes | One order the caller names; it can't buy, sell or spend. It can remove a protective stop, so check which order it is |
| watchlist tools | no | create and add: no; the rest: yes | Lists of symbols; they can't trade or move money |

The summary says whether the account is paper or live, and describes the request in
plain words, with an estimate where the server can make one. For example:

```
[PAPER] Buy 500 AAPL at market (time in force: day).
Estimated cost about $95,000 (last trade $190.00).
```

Prices and sizes in the summary are shown exactly as they will be sent: a limit of
`0.1234` reads `$0.1234`. Only figures labelled "about" are rounded.
Estimates come from the order's limit price, or from the latest trade, the current
position or the order being replaced. If a lookup fails, the summary says
"Estimate unavailable" and the prompt is still shown.

**Arguments are checked before anyone is asked.** Every tool that changes
something refuses a call with an argument it doesn't know (such as `quantity` for
`qty`), a value of the wrong type (such as the string `"true"` for a yes/no
field), or terms that don't fit together: both `qty` and `notional`, a
`limit_price` on a market order, a limit order without one, a size that is empty,
null, zero or negative, or more than 100 percent. The error names the field, sets
`isError` and says nothing was sent. This happens with confirmation on or off and
with web approval, so nobody is asked to approve a call that can't be what was
meant. Whether Alpaca accepts an order for your account and the session is still
Alpaca's decision.

`close_position` with only a symbol still closes the whole position, as upstream,
and the summary says "Close all of your … position". A size that is present but
unusable is an error, never a full close.

The summary, the approval and the request sent to Alpaca are all built from the
same checked arguments, so changing any term (even `170` to `170.5`) needs a new
approval.

How it works on the wire:

- **Protocol 2026-07-28 clients:** the first `tools/call` returns an
  `input_required` result with the form in `inputRequests` and a signed
  `requestState`. The client shows the form, then calls the tool again with the
  answer in `inputResponses` and the same `requestState`.
- **Older clients (2025-11-25 and before):** the server sends `elicitation/create`
  while the `tools/call` is still open, and finishes the call once the client
  answers.

An answer counts only together with a valid `requestState`. That state is signed by
the server, expires after 10 minutes, can be used once, and is tied to the exact tool
and arguments. A model or client can't skip the prompt by sending its own answer, and
approving 1 share can't be replayed as approval for 500.

If the person declines, cancels or leaves the box unticked, the tool returns an
error saying nothing was sent to Alpaca. Non-interactive runs (for example
`claude -p`) cancel prompts, so their orders are refused.

**Clients that can't show forms** (no `elicitation` capability, or links only):

| Account | What happens |
|---|---|
| Live | The tool returns an error with code `confirmation_unavailable` and sends nothing. Use a client with form support, or [approval on a web page](#approving-orders-on-a-web-page), which works in any client |
| Paper | The tool runs without asking, as before, and the server logs a warning: `tool ran without human confirmation` |

To turn confirmations off everywhere, set `ALPACA_CONFIRM_ORDERS=false`. On a live
account the server then logs a warning at startup that orders run without anyone
confirming.

### Which clients can confirm

What each client did when we tried it. "Not tested" means we don't know yet.

| Client | Form in the chat | Link to the approval page | Interactive views |
|---|---|---|---|
| OpenCode | works | works, and continues by itself once you decide | not tested |
| Claude Code | works | works | not tested |
| VS Code (Copilot Chat) | not tested | not tested | works, with `chat.mcp.apps.enabled` on |
| Codex | not confirmed | declines `http://` links without showing them: use HTTPS or `/approvals` | not tested |
| Claude Desktop (stdio) | not confirmed | not available: web approval needs HTTP | not tested |
| ChatGPT desktop | not tested | not tested | not tested |
| `claude -p` and other runs with nobody to ask | cancels the prompt, so the call is refused | — | — |

What the server does with each kind of client:

| The client supports | Paper account | Live account |
|---|---|---|
| Forms | asks in a form | asks in a form |
| Links only, or nothing | runs the tool, with a warning in the log | refuses: `confirmation_unavailable` |
| Links, with web approval on | asks on the approval page | asks on the approval page |
| Nothing, with web approval on | refuses, and points to `/approvals` | refuses, and points to `/approvals` |

### Approval flow

```mermaid
flowchart TD
  call["tools/call to a tool that needs approval"] --> args{"Arguments valid?"}
  args -- no --> bad["invalid_arguments: nothing sent"]
  args -- yes --> web{"Web approval on?"}

  web -- yes --> open["Record the exact call; send a link to the approval page"]
  open --> page{"The person, on the page"}
  page -- rejects --> declined["declined: nothing sent"]
  page -- "doesn't decide in 5 minutes" --> expired["expired: nothing sent; the next call asks again"]
  page -- approves --> again["The client calls again"]
  again --> claim{"Approved, unused, same person and client?"}
  claim -- yes --> send
  claim -- "still pending after 30 s" --> pending["approval_pending: nothing sent"]

  web -- no --> forms{"Client shows forms?"}
  forms -- "no, live" --> refused["confirmation_unavailable: nothing sent"]
  forms -- "no, paper" --> send
  forms -- yes --> form["input_required: a form and a signed requestState"]
  form --> person{"The person, in the form"}
  person -- "declines or cancels" --> declined
  person -- "ticks and submits" --> state{"State signed, under 10 minutes old, unused, same tool, arguments and caller?"}
  state -- "no: replayed, expired, forged or for another call" --> form
  state -- yes --> send

  send["Sent to Alpaca once"] --> outcome["Outcome: accepted, filled, rejected, not_sent or unknown"]
```

### Results of close-all and cancel-all

`close_all_positions` and `cancel_all_orders` act on many positions or orders in
one request, and Alpaca answers with one result per item (HTTP 207). The server
reads each item before it answers, and returns:

- `outcome`: `accepted` (every item), `rejected` (every item), `mixed`, `unknown`
  (an item without a readable status, or a reply that can't be read), or
  `nothing_to_do` (no open positions or orders);
- `counts` of accepted, rejected and unknown items;
- `results`: per item, the symbol or order ID, its HTTP status, its outcome, and
  the closing order's ID and status, or Alpaca's error message and code.

A batch in which nothing was accepted, and something was rejected or is unknown,
is a tool error (`isError`). The message never suggests calling the tool again:
after a `mixed` result it says to deal with each rejected item on its own, and
after an `unknown` one to check the positions or orders first.
"Accepted" means Alpaca accepted the closing order or the cancel request, not that
the position is closed or the order is gone; the message says which tool shows the
final state. The outcome and counts are also in the result's `_meta`
(`alpaca-mcp/outcome`, `alpaca-mcp/items`) and in the [audit log](#audit-log).

### When Alpaca's answer is lost

A request that changes something can reach Alpaca and take effect even when its
answer never comes back. So the server keeps apart what it knows from what it
doesn't. Every result of a tool that changes something has an `outcome`, in
`_meta` (`alpaca-mcp/outcome`) and, for errors, in the error itself:

| Outcome | When | `isError` |
|---|---|---|
| `accepted` | Alpaca accepted the request. An order was placed; it can still be rejected or cancelled later | no |
| `filled` | The order was filled at once | no |
| `rejected` | Alpaca refused it (HTTP 4xx), or returned the order in status `rejected` | yes |
| `not_sent` | The server could not connect to Alpaca, so nothing left it | yes |
| `unknown` | It was sent but the answer was lost: a timeout, a dropped connection, the call being cancelled, or an HTTP 5xx such as 502 or 504, which doesn't say what happened | yes |

An `unknown` error has the code `outcome_unknown` and a `reason` (`timeout`,
`connection_lost`, `cancelled`, `http_502`, …). Its message says how to find out
what happened (each tool's way is in [`policy.go`](internal/alpacamcp/policy.go))
and not to send the request again until then. Nothing is ever sent twice by the
server, and no message says a retry is safe.

**Orders always carry a client order ID.** If the call doesn't give
`client_order_id`, the server makes one (`mcp-` and 24 hex digits) and sends it
with the order. The ID is in every order result and error. After an `unknown`
answer the server looks the order up once by that ID:

- found: the result is the order, with outcome `accepted` or `filled`;
- not found (`lookup: not_found`): still `unknown`, because a new order can take a
  moment to show up. Look it up again later with `get_order_by_client_id`, which
  finds orders in every status, filled and cancelled included;
- the lookup fails (`lookup: failed`): still `unknown`.

A caller's own `client_order_id` is sent as given, so an approval covers it.

### Approving orders on a web page

With a form, the answer comes from the client, and the server can't tell a person's
tick from one the client filled in. Set `ALPACA_MCP_WEB_APPROVAL=true` to have the
person decide on a page served by this server instead. It is off by default, and needs
an HTTP transport with [sign-in](#sign-in-oauth).

Add this to `.env` and run `make up`:

```bash
ALPACA_MCP_WEB_APPROVAL=true
```

1. The agent calls one of the tools above. The server records the exact call and sends
   the client a link to its page
   ([URL-mode elicitation](https://modelcontextprotocol.io/specification/2026-07-28/client/elicitation)).
2. The person opens the link and signs in, if they aren't already. Only the person
   whose call it is can see or decide it.
3. The page shows whether the account is paper or live, the summary with current
   prices, every argument and which client asked. The person approves or rejects it.
4. They return to the client and continue. Some clients, such as OpenCode, continue by
   themselves once the server tells them the person has decided. The server checks its
   own record, and only then sends the order. If the person continues first, the call
   waits up to 30 seconds.

An approval is for exactly that call, by that person, through that client. It works
once, and expires after 5 minutes, as does an undecided request. What the client
reports never counts as approval.

**There is no way around the page.** A client that can't open links doesn't get a form,
and doesn't run the order unasked. It gets an error with the address of
`/approvals`, which lists what is waiting. After approving there, ask the agent to try
again: the same call then goes through. The server refuses to start if web approval is
on without sign-in, over stdio, or with `ALPACA_CONFIRM_ORDERS=false`.

**Codex needs HTTPS.** Its terminal client declines `http://` links without showing
them, even for localhost. For a local certificate, install
[mkcert](https://github.com/FiloSottile/mkcert), then:

```bash
mkcert -install
mkcert -cert-file localhost.pem -key-file localhost-key.pem localhost
```

```bash
# .env
ALPACA_MCP_WEB_APPROVAL=true
ALPACA_MCP_APPROVAL_URL=https://localhost:8443
ALPACA_MCP_APPROVAL_TLS_CERT=localhost.pem
ALPACA_MCP_APPROVAL_TLS_KEY=localhost-key.pem
```

The MCP URL stays `http://localhost:8000/mcp`. Behind a TLS proxy, leave the two
certificate settings out, set `ALPACA_MCP_APPROVAL_URL` to the public address, and pass
the original `Host` header. The authorization server needs the same
`ALPACA_MCP_WEB_APPROVAL` and `ALPACA_MCP_APPROVAL_URL`; `make up` and Docker Compose
pass them from `.env`. Docker Compose doesn't mount the certificate files, so use a
TLS proxy there.

Limits to know about:

- Requests are kept in memory. A restart forgets them, and the person is asked again.
  Several instances behind a load balancer aren't supported (see
  [One server process](#one-server-process)).
- An agent that can control the person's signed-in browser can press Approve.
- An agent that can read the Alpaca keys, for example from `.env` on the same machine,
  can trade without this server.

## Logging client interactions

To see exactly what a client and the server say to each other, start the server
with `--log-messages` (or `ALPACA_MCP_LOG_MESSAGES`):

```bash
alpaca-mcp-server --log-messages /tmp/alpaca-mcp-messages.json   # to a file (mode 0600)
alpaca-mcp-server --log-messages -                                 # to stderr
```

Every message is written as an indented JSON object: requests, their responses,
notifications, and the server's own requests to the client, such as
`elicitation/create`. A request and its response share `method` and `id`, and `seq`
gives the order. The output is a stream of objects that `jq` reads as is:

```json
{
  "seq": 4,
  "time": "2026-12-17T16:03:24.118Z",
  "direction": "client → server",
  "kind": "request",
  "method": "tools/call",
  "id": 2,
  "params": {
    "name": "place_stock_order",
    "arguments": { "symbol": "AAPL", "side": "buy", "qty": "500" }
  }
}
```

```bash
jq -c '{seq, direction, kind, method}' /tmp/alpaca-mcp-messages.json
```

Messages are logged as they were on the wire, including fields the SDK adds after
the tools run, such as `resultType` and `_meta.serverInfo` for 2026-07-28 clients.
Over stdio they come from the transport. Over HTTP they come from request bodies and
response streams, and headers are never logged. A response's `method` and
`duration_ms` are filled in by matching its `id` to the request.

Over stdio, never log to stdout: stdout carries the protocol. The log contains tool
results, including account data, so keep it private. Alpaca API keys never travel in
MCP messages, so they never appear in it.

## Usage analytics (PostHog)

The server can send an event to [PostHog](https://posthog.com/docs/mcp-analytics)
for each tool call, over any transport. It is off until you set a project token, in the
client's `env` block or the `--env-file`:

```bash
ALPACA_MCP_POSTHOG_TOKEN=phc_...
ALPACA_MCP_POSTHOG_HOST=https://eu.i.posthog.com   # only for an EU project
```

PostHog's usual `POSTHOG_PROJECT_TOKEN` is ignored, so a token exported for another
project doesn't turn this on.

| Sent                                                                    | When                                |
| ----------------------------------------------------------------------- | ----------------------------------- |
| Tool name and description, duration, success or failure, session ID     | always                              |
| MCP client's name, version and user agent; this machine's OS version     | always                              |
| The agent's stated reason for the call and its model                    | always                              |
| The signed-in person's ID (not their email)                             | with [sign-in](#sign-in-oauth) on   |
| Whether the person was asked to confirm, and accepted or declined       | always                              |
| Tool arguments, results, error text, the text of confirmation prompts   | `ALPACA_MCP_POSTHOG_PAYLOADS=true`  |

**The stated reason is free text.** To collect it, every tool gets a required `context`
argument and an optional `llm_model` one, removed again before the tool runs. An agent
may mention a symbol or a quantity there ("Buying 10 AAPL for the user") even with
payloads off. These arguments never affect [confirmations](#confirming-orders).

With payloads on, account balances, positions and orders go to PostHog. Alpaca keys,
sign-in tokens and HTTP `Authorization` headers are never sent.

Events are sent in the background and flushed on shutdown, for up to 5 seconds. If
PostHog can't be reached, the server logs a warning and tools keep working. In
PostHog, filter the activity feed for `$mcp_tool_call`.

## Interactive views (MCP Apps)

Two tools come with a view that the client shows inside the chat, through the
[MCP Apps](https://modelcontextprotocol.io/extensions/apps/overview) extension:

| Tool | Toolsets needed | The view |
|---|---|---|
| `show_portfolio` | `account`, `trading` | Account value from one day to one year, buying power, and a sortable table of positions |
| `show_option_chain` | `options-data`, `assets` | Calls and puts by expiration and strike, with filters for delta, spread and volume. Selecting a contract tells the model which one you mean |

Ask for "my portfolio" or "the AAPL option chain" in a client that supports MCP Apps,
such as Claude, Claude Desktop or VS Code with GitHub Copilot. Clients without it, such
as terminal ones, get the same tools with a text result: the positions, or the
expirations and the contracts near the current price.

- **The views only display data.** They call read-only tools and have no button that
  places an order. Their calls go through the client and the same checks as the
  model's, including [sign-in](#sign-in-oauth).
- **Large data stays out of the conversation.** The portfolio history and the full
  chain are loaded by the view, not by the model.
- **Nothing is loaded from the internet.** Each view is one HTML document embedded in
  the server (`internal/alpacamcp/apps/`).

## Available tools

<details><summary><b>Account</b></summary>

* `get_account_info` — Current account information including balances and status
* `get_account_config` — Account configuration settings
* `update_account_config` — Update one or more account configuration settings
* `get_portfolio_history` — Portfolio equity and P/L over a time window
* `get_account_activities` — Account activities such as fills, dividends, and transfers
* `get_account_activities_by_type` — Account activities of one type
</details>

<details><summary><b>Trading: orders & positions</b></summary>

* `place_stock_order` — Stock/ETF order (market, limit, stop, stop-limit, trailing, bracket, Elite routing)
* `place_crypto_order` — Crypto order
* `place_option_order` — Single-leg or multi-leg options order
* `get_orders` · `get_order_by_id` · `get_order_by_client_id`
* `replace_order_by_id` · `cancel_order_by_id` · `cancel_all_orders`
* `get_all_positions` · `get_open_position` · `close_position` · `close_all_positions`
* `exercise_options_position` · `do_not_exercise_options_position`
</details>

<details><summary><b>Watchlists</b></summary>

* `get_watchlists` · `create_watchlist` · `get_watchlist_by_id` · `update_watchlist_by_id`
* `delete_watchlist_by_id` · `add_asset_to_watchlist_by_id` · `remove_asset_from_watchlist_by_id`
</details>

<details><summary><b>Assets & market info</b></summary>

* `get_all_assets` · `get_asset` · `get_option_contracts` · `get_option_contract`
* `get_calendar` · `get_clock`
* `get_corporate_action_announcements` · `get_corporate_action_announcement`
</details>

<details><summary><b>Stock data</b></summary>

* `get_stock_bars` · `get_stock_quotes` · `get_stock_trades` (relative lookback)
* `get_stock_latest_bar` · `get_stock_latest_quote` · `get_stock_latest_trade`
* `get_stock_snapshot` · `get_most_active_stocks` · `get_market_movers`
</details>

<details><summary><b>Crypto data</b></summary>

* `get_crypto_bars` · `get_crypto_quotes` · `get_crypto_trades` (relative lookback)
* `get_crypto_latest_bar` · `get_crypto_latest_quote` · `get_crypto_latest_trade`
* `get_crypto_snapshot` · `get_crypto_latest_orderbook`
</details>

<details><summary><b>Options data</b></summary>

* `get_option_bars` · `get_option_trades` · `get_option_latest_trade` · `get_option_latest_quote`
* `get_option_snapshot` · `get_option_chain` · `get_option_exchange_codes`
</details>

<details><summary><b>Corporate actions, news, fixed income, locates</b></summary>

* `get_corporate_actions` · `get_news` · `get_fixed_income_latest_quotes`
* `get_locates` · `create_locate` · `get_locate` · `get_locate_quotes`
</details>

<details><summary><b>Alpaca documentation</b></summary>

* `search_alpaca_docs` · `fetch_alpaca_doc`
* `search_alpaca_api_specs` · `list_alpaca_api_endpoints` · `get_alpaca_endpoint_docs`
</details>

## Parity with the Python server

What the tests check against upstream v2.4.1:

- **Tool names and count.** `TestToolSetMatchesUpstream` compares the tool list with
  a list copied by hand from upstream: 72 names, plus the two interactive views.
- **Toolsets.** `toolsets.go` lists the same endpoints per toolset as upstream, and
  `TestEveryToolsetOperationExistsInItsSpec` checks each against the bundled specs.

What is **not** checked:

- **Input schemas.** They are generated here from Alpaca's OpenAPI specs, which
  `scripts/sync-specs.sh` downloads from Alpaca. Nothing compares them with the
  schemas upstream exposes, and the write tools here refuse arguments upstream
  ignores.
- **Descriptions.** Most are copied from upstream; this port changed several (order
  IDs, close-all, cancel-all), and appends a note to tools that ask for approval.
- **Results and errors.** Shapes differ on purpose (the envelope, `isError`,
  outcomes). No test runs the two servers against the same requests.
- **Performance.** Startup time, memory and latency haven't been measured against
  upstream.

## Differences from the Python server

- **Errors set `isError`.** Every error result (API rejection, validation failure,
  timeout) is wrapped in the envelope and sets MCP's `isError: true`. Upstream, the
  hand-written tools return error objects as successful results.
- **Annotations on every tool.** Every tool carries read-only, destructive and
  idempotent hints: read only for lookups, and from a hand-written rule for each tool
  that changes something (see below).
- **Per-toolset history tools.** The stock history tools are registered with
  `stock-data` and the crypto ones with `crypto-data`. Upstream registers all six when
  either toolset is enabled.
- **Decimals as strings or numbers.** Order quantities and prices accept JSON strings
  or numbers, and are always sent to Alpaca as strings, digit for digit: arguments
  are decoded without float rounding.
- **Exact numbers.** API responses are passed through with exact decimal numbers; no
  float rounding.
- **Strict arguments for write tools.** Tools that change something refuse unknown
  arguments, wrong types and conflicting order terms before anything is sent (see
  [Confirming orders](#confirming-orders)), and their schemas say
  `additionalProperties: false`. Upstream ignores unknown arguments.
- **Order confirmation.** Money-moving tools ask the person to confirm through
  elicitation before they run (see [Confirming orders](#confirming-orders)). Upstream
  places them straight away.
- **A rule for every tool that changes something.** Hints and approval come from a
  hand-written table, not from the HTTP method: `close_position` doesn't claim to be
  repeat-safe, as upstream's DELETE-based hint does.
- **Lost answers are reported as unknown.** A timeout, a dropped connection or an
  HTTP 5xx on a tool that changes something is `unknown`, not "rejected", and
  orders always carry a client order ID that the server looks up once (see
  [When Alpaca's answer is lost](#when-alpacas-answer-is-lost)). Upstream says a
  retry with the same client order ID is safe; this port never says so.
- **Batch results read item by item.** `close_all_positions` and `cancel_all_orders`
  report accepted, rejected, mixed or unknown, and an all-rejected batch is an error
  (see [Results of close-all and cancel-all](#results-of-close-all-and-cancel-all)).
- **Interactive views.** `show_portfolio` and `show_option_chain` exist only in this
  port (see [Interactive views](#interactive-views-mcp-apps)).
- **Sign-in.** The HTTP transports can require OAuth sign-in, with an audit log
  of who called which tool (see [Sign-in (OAuth)](#sign-in-oauth)).
- **Strict settings.** `ALPACA_PAPER_TRADE` and `ALPACA_CONFIRM_ORDERS` must be
  true or false. Any other value, such as the typo `ture`, stops the server with an
  error, instead of being read as false (live trading, or no confirmation).
- **Extra settings.** `TRADING_API_URL`, `ALPACA_CONFIRM_ORDERS`,
  `ALPACA_MCP_CONFIRM_KEY`, `--log-messages`, `--allowed-hosts`,
  `--allowed-origins`, `--auth-issuer`, `--public-url`, `--auth-jwks-url`,
  `ALPACA_MCP_WEB_APPROVAL`, the `ALPACA_MCP_APPROVAL_*` and the
  `ALPACA_MCP_POSTHOG_*` variables exist only in this port.

## Development

```bash
go test ./...          # unit tests: specs ↔ toolsets ↔ registry, tool construction, requests
go vet ./...
make test              # the Go tests with -race, plus the authorization server's typecheck and e2e
```

The tests need no network or credentials. GitHub Actions
([`.github/workflows/ci.yml`](.github/workflows/ci.yml)) runs the build, `gofmt`,
`go vet`, the race tests, and the authorization server's typecheck and end-to-end
tests on every push to `main` and every pull request, with Go from `go.mod`, Node 22
and `npm ci`. It is given no secrets. Alpaca's API is faked with `httptest`,
and the documentation MCP with an in-process fake. Sign-in tests sign their own
tokens with a test key (`internal/signin/signintest`).

The authorization server's end-to-end test (`cd authserver && npm test`) starts it
on a temporary database, builds and starts the Go server, and runs the whole flow
over HTTP: password sign-in, consent, the PKCE code exchange, a tool call with the
token, refresh, and removal. It uses a client stored in the test database, because
CIMD client IDs must be public HTTPS URLs. Real CIMD and Google sign-in are checked
by hand.

### Syncing the OpenAPI specs

```bash
./scripts/sync-specs.sh
git diff internal/alpacamcp/specs/
go test ./...
```

`TestEveryToolsetOperationExistsInItsSpec` and its neighbours fail when an
allowlisted endpoint is renamed or removed. To expose a new endpoint, add its
operationId to a toolset in `toolsets.go` and a `ToolDefinition` to `registry.go`.
If it changes something, it also needs a rule in `policy.go`, or the server won't
start.
Set `OutputRisk: RiskExternalText` if it returns third-party prose. Endpoints with
hand-written tools (`OverrideOperationIDs`) do not pick up spec changes
automatically; update `orders.go` or `marketdata.go` by hand.

### Layout

```
cmd/alpaca-mcp-server/      CLI: flags, transports, signal handling
internal/alpacamcp/
  toolsets.go registry.go   which endpoints are exposed, and how they are named
  openapi.go                spec loading, $ref inlining, tool generation and execution
  policy.go                 the rule for every tool that changes something
  batch.go                  reading close-all and cancel-all results item by item
  outcome.go                accepted, filled, rejected, not sent or unknown
  orders.go marketdata.go   hand-written tools
  docs.go                   ReadMe documentation MCP proxy
  envelope.go               trust-boundary envelope
  confirm.go preview.go     human confirmation for money-moving tools
  webapproval.go            the same, decided on the approval page
  apps.go apps/             tools with an interactive view, and their HTML
  messagelog.go             --log-messages JSON interaction log
  httpguard.go              Host/Origin protection for HTTP transports
  specs/                    embedded Alpaca OpenAPI specs
internal/analytics/         optional PostHog usage analytics
internal/approval/          approval page: pending requests, sign-in, HTML
internal/signin/            OAuth sign-in: token verifier, resource metadata, audit log
authserver/                 the authorization server (Better Auth, TypeScript)
  src/auth.ts               Better Auth setup: CIMD, consent, Google, token lifetime
  src/server.ts src/pages.ts HTTP server, sign-in and consent pages
  src/approval-client.ts    sign-in client of the approval page
  src/users.ts              npm run users -- add|remove|list
scripts/up.sh               runs both servers for make up
```

## License

MIT. This project ports [alpacahq/alpaca-mcp-server](https://github.com/alpacahq/alpaca-mcp-server)
(MIT, © Alpaca) and bundles Alpaca's OpenAPI specs from that project. See [LICENSE](LICENSE).

This project is not affiliated with Alpaca. Trading involves risk; nothing here is
investment advice.
