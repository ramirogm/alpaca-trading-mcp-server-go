# Alpaca MCP Server (Go)

A Go port of [alpacahq/alpaca-mcp-server](https://github.com/alpacahq/alpaca-mcp-server):
an [MCP](https://modelcontextprotocol.io) server that lets AI assistants trade stocks,
options and crypto, manage the portfolio, and read market data through Alpaca's
Trading and Market Data APIs.

It exposes the same 72 tools, with the same names, descriptions and toolsets, as the
upstream Python server (v2.4.1). It ships as a single static binary with no
Python runtime. It is built on the official
[MCP Go SDK](https://github.com/modelcontextprotocol/go-sdk).

> **Paper trading is the default.** Set `ALPACA_PAPER_TRADE=false` only when you mean
> to trade real money. Order tools are marked `destructiveHint: true` so clients can
> ask for confirmation.

## How it works

The Go port follows the upstream architecture:

- **Generated tools.** Most tools are generated at start-up from Alpaca's OpenAPI
  specs, which are embedded in the binary (`internal/alpacamcp/specs/`). Path, query
  and header parameters become tool arguments, and JSON request-body properties are
  flattened into further arguments. `toolsets.go` lists the endpoints that are
  exposed. `registry.go` gives each one its tool name and curated description.
- **Hand-written tools** replace endpoints that are too complex to generate well:
  - `place_stock_order`, `place_crypto_order` and `place_option_order` split
    `POST /v2/orders` by asset class. They infer bracket and multi-leg orders, and they
    report timeouts as "the order MAY have been placed".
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

Check that it is connected with `opencode mcp list`.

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
| `ALPACA_PAPER_TRADE`         | No       | `true`                        | Set to `false` for live trading                                   |
| `ALPACA_TOOLSETS`            | No       | all                           | Comma-separated list of toolsets to enable                        |
| `DATA_API_URL`               | No       | `https://data.alpaca.markets` | Market data base URL (e.g. the sandbox)                           |
| `TRADING_API_URL`            | No       | paper/live by `ALPACA_PAPER_TRADE` | Trading API base URL override (Go port only)                 |
| `ALPACA_MCP_USER_AGENT`      | No       | `APCA-MCP-TRADING/2.4.1 (go-port/0.1.0)` | User-Agent sent to Alpaca; set to empty to send none   |
| `ALPACA_MCP_ALLOWED_HOSTS`   | No       | loopback + `--host`           | Same as `--allowed-hosts`                                         |
| `ALPACA_MCP_ALLOWED_ORIGINS` | No       | origins on allowed hosts      | Same as `--allowed-origins`                                       |
| `ALPACA_CONFIRM_ORDERS`      | No       | `true`                        | Ask the person before money-moving tools run (Go port only); see [Confirming orders](#confirming-orders) |
| `ALPACA_MCP_CONFIRM_KEY`     | No       | random per process            | Base64 key (16+ bytes) that signs confirmation state; set the same value on every instance behind a load balancer |
| `ALPACA_MCP_LOG_MESSAGES`    | No       | off                           | Same as `--log-messages`                                          |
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
  --version          print the version
```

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

The HTTP transports have **no authentication** of their own, and anyone who can
reach the port can trade with your keys. Expose them only behind an authenticating
proxy, or on a trusted network.

On `SIGTERM` or `Ctrl-C` the server shuts down gracefully, within 20 seconds:

- It stops accepting connections.
- It ends open event streams, so clients see a clean close and reconnect.
  - `subscriptions/listen` streams end with their closing response.
  - The GET streams of older clients end when their sessions close.
- It lets tool calls already running finish.

20 seconds fits inside the 30 seconds that ECS and Kubernetes allow before they
kill a container. Behind a load balancer, set its connection-draining delay to
about the same time.

## Confirming orders

Before a tool that moves money runs, the server asks **the person** (not the model)
to confirm, using MCP [elicitation](https://modelcontextprotocol.io/specification/2026-07-28/client/elicitation).
The client shows a short form with a summary and a checkbox. Nothing is sent to
Alpaca until the person ticks it and submits.

These tools ask:

- `place_stock_order`, `place_crypto_order`, `place_option_order` (buys and sells)
- `replace_order_by_id`
- `close_position`, `close_all_positions`
- `exercise_options_position`

The summary says whether the account is paper or live, and describes the request in
plain words, with an estimate where the server can make one. For example:

```
[PAPER] Buy 500 AAPL at market (time in force: day).
Estimated cost about $95,000 (last trade $190.00).
```

Estimates come from the order's limit price, or from the latest trade, the current
position or the order being replaced. If a lookup fails, the summary says
"Estimate unavailable" and the prompt is still shown.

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

**Clients that can't show forms** (they don't declare the `elicitation` capability)
run these tools without asking, as before, and the server logs a warning:
`tool ran without human confirmation`. To turn confirmations off everywhere, set
`ALPACA_CONFIRM_ORDERS=false`.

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

## Differences from the Python server

- **Errors set `isError`.** Every error result (API rejection, validation failure,
  timeout) is wrapped in the envelope and sets MCP's `isError: true`. Upstream, the
  hand-written tools return error objects as successful results.
- **Annotations on generated tools.** Generated tools carry read-only, destructive and
  idempotent hints derived from their HTTP method.
- **Per-toolset history tools.** The stock history tools are registered with
  `stock-data` and the crypto ones with `crypto-data`. Upstream registers all six when
  either toolset is enabled.
- **Decimals as strings or numbers.** Order quantities and prices accept JSON strings
  or numbers, and are always sent to Alpaca as strings.
- **Exact numbers.** API responses are passed through with exact decimal numbers; no
  float rounding.
- **Order confirmation.** Money-moving tools ask the person to confirm through
  elicitation before they run (see [Confirming orders](#confirming-orders)). Upstream
  places them straight away.
- **Extra settings.** `TRADING_API_URL`, `ALPACA_CONFIRM_ORDERS`,
  `ALPACA_MCP_CONFIRM_KEY`, `--log-messages`, `--allowed-hosts` and
  `--allowed-origins` exist only in this port.

## Development

```bash
go test ./...          # unit tests: specs ↔ toolsets ↔ registry, tool construction, requests
go vet ./...
```

The tests need no network or credentials. Alpaca's API is faked with `httptest`,
and the documentation MCP with an in-process fake.

### Syncing the OpenAPI specs

```bash
./scripts/sync-specs.sh
git diff internal/alpacamcp/specs/
go test ./...
```

`TestEveryToolsetOperationExistsInItsSpec` and its neighbours fail when an
allowlisted endpoint is renamed or removed. To expose a new endpoint, add its
operationId to a toolset in `toolsets.go` and a `ToolDefinition` to `registry.go`.
Set `OutputRisk: RiskExternalText` if it returns third-party prose. Endpoints with
hand-written tools (`OverrideOperationIDs`) do not pick up spec changes
automatically; update `orders.go` or `marketdata.go` by hand.

### Layout

```
cmd/alpaca-mcp-server/      CLI: flags, transports, signal handling
internal/alpacamcp/
  toolsets.go registry.go   which endpoints are exposed, and how they are named
  openapi.go                spec loading, $ref inlining, tool generation and execution
  orders.go marketdata.go   hand-written tools
  docs.go                   ReadMe documentation MCP proxy
  envelope.go               trust-boundary envelope
  confirm.go preview.go     human confirmation for money-moving tools
  messagelog.go             --log-messages JSON interaction log
  httpguard.go              Host/Origin protection for HTTP transports
  specs/                    embedded Alpaca OpenAPI specs
```

## License

MIT. This project ports [alpacahq/alpaca-mcp-server](https://github.com/alpacahq/alpaca-mcp-server)
(MIT, © Alpaca) and bundles Alpaca's OpenAPI specs from that project. See [LICENSE](LICENSE).

This project is not affiliated with Alpaca. Trading involves risk; nothing here is
investment advice.
