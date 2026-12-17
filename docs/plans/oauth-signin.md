# Plan: optional OAuth sign-in for the Go Alpaca MCP server

## Context

Today the HTTP transports have no login, so anyone who can reach the port can trade with the configured Alpaca keys. The spec (Dec 15, 2026) asks for optional sign-in for this Go port (you chose the Go port over a Python fork). Sign-in is handled by a separate, self-hosted authorization server on the same machine.

How it works:
- Clients identify themselves with CIMD.
- Users are added by hand, and Google accounts can sign in if they're on the approved list.
- Users approve each client the first time it connects.
- Every tool call is logged with its user and client.
- With sign-in off, and always over stdio, nothing changes.

The work splits into two parts:
- **Go MCP server (resource server).** Checks access tokens and serves protected-resource metadata (RFC 9728). Returns the standard `401` + `WWW-Authenticate: Bearer resource_metadata=…` so clients start sign-in themselves, and writes the audit log.
- **`authserver/` (new, Node 22 + Better Auth).** The OAuth 2.1 authorization server: CIMD, login and consent pages, password and Google sign-in, a users CLI, and SQLite storage.

Facts the design relies on (checked during planning):
- **Go SDK v1.9.1:**
  - `auth.RequireBearerToken(verifier, opts)` returns the 401 + `resource_metadata` challenge.
  - `auth.ProtectedResourceMetadataHandler` serves the RFC 9728 metadata.
  - `oauthex.MatchesResource` compares audiences.
  - `RequestExtra.TokenInfo` reaches tool handlers. The streamable handler ties each session to `TokenInfo.UserID`, which blocks session hijacking.
- **Better Auth:**
  - **CIMD:** the `@better-auth/cimd` plugin, used with `@better-auth/oauth-provider`. It advertises `client_id_metadata_document_supported`, and DCR is off by default.
  - **Login and consent:** `loginPage` and `consentPage` options. Consent is remembered per user and client.
  - **Tokens:** JWT access tokens (RFC 9068, `typ: at+jwt`, `aud` = requested resource) when `resource` is sent and the `jwt()` plugin is on.
  - **Other resources:** a `resource` it doesn't know gets `invalid_target`.
  - **Sign-up and Google:** `emailAndPassword.disableSignUp` and `socialProviders.google.disableSignUp`. `user.validateUserInfo` runs on every Google sign-in.
  - **Storage:** SQLite through better-sqlite3 and the built-in Kysely adapter, with `npm run migrate` (`src/migrate.ts`; the installed packages have no `auth` CLI).
- **Claude Code:** uses CIMD (`https://claude.ai/oauth/claude-code-client-metadata`) when the server's metadata advertises CIMD and `"none"` in `token_endpoint_auth_methods_supported`.
- **OpenCode:** uses CIMD (`https://opencode.ai/oauth/opencode/client.json`, native app, loopback `/callback` and `/mcp/oauth/callback` redirects) under the same two conditions, and only when its config has no `oauth.client_id`.
  - Known OpenCode bug: a 401 on `tools/call` doesn't trigger sign-in (anomalyco/opencode#53942). Our server returns 401 from the very first request (`initialize`), so sign-in should start at connect time. `opencode mcp auth alpaca` is the manual fallback.
- **Unclear in Better Auth's docs:** whether a ban or delete invalidates OAuth refresh tokens. The plan doesn't rely on it: removal deletes the rows itself and access tokens are short-lived (see step 3).

## Design

### Go server (`internal/signin/`, new package, plus wiring in `cmd/alpaca-mcp-server/main.go`)

**Turning it on:**
- Sign-in turns on when `ALPACA_MCP_AUTH_ISSUER` or `--auth-issuer` is set (e.g. `http://localhost:3000/api/auth`).
- `ALPACA_MCP_PUBLIC_URL` / `--public-url` is the resource identifier (default `http://localhost:<port>/mcp`).
- `ALPACA_MCP_AUTH_JWKS_URL` is optional (default `<issuer>/jwks`).
- Not set means exactly today's behaviour. Stdio ignores these settings and logs one info line saying so.
- Startup refuses to run if the public URL is `http://` on a host that isn't loopback (OAuth needs HTTPS there).

**`verifier.go`:** a `auth.TokenVerifier` built on `github.com/golang-jwt/jwt/v5` + `github.com/MicahParks/keyfunc/v3`. The JWKS is cached and refetched when an unknown `kid` arrives. It accepts a token only if:
- `alg` is in an allow-list (EdDSA/ES256/RS256; never `none` or HMAC);
- the header has `typ: at+jwt`;
- `iss` equals the configured issuer exactly;
- `aud` matches the public URL (`oauthex.MatchesResource`);
- `exp`/`nbf` are valid, with 30 s skew;
- `sub` and `azp`/`client_id` are present;
- `scope` contains `alpaca`.

It returns `TokenInfo{UserID: sub, Scopes, Expiration, Extra: {client_id, email}}`. Failures wrap `auth.ErrInvalidToken` → 401 `invalid_token`.

**`metadata.go`:** `Protect(h http.Handler) http.Handler` wraps the MCP handler with `auth.RequireBearerToken(verifier, {ResourceMetadataURL, Scopes: ["alpaca"]})`. `Routes(mux)` serves `auth.ProtectedResourceMetadataHandler` at `/.well-known/oauth-protected-resource/mcp` and `/.well-known/oauth-protected-resource` with:
- `resource`;
- `authorization_servers: [issuer]`;
- `scopes_supported: [alpaca, offline_access]`;
- `bearer_methods_supported: [header]`;
- `resource_name: "Alpaca MCP Server"`.

**`main.go`:**
- Wraps both `/mcp` (streamable) and `/sse` as `guard.Wrap(signin.Protect(handler))`. The existing `HostOriginGuard` (`internal/alpacamcp/httpguard.go`) stays outermost.
- Uses `auth.GetAuthServerMetadata` at startup to warn early if the auth server can't be reached. A warning, not an exit, so start order doesn't matter.

**`audit.go`:**
- `AuditMiddleware(logger)` is an `mcp.Middleware` added with `server.AddReceivingMiddleware` in `run()`, only when sign-in is on. That leaves `addTool` in `internal/alpacamcp/envelope.go` untouched and today's output unchanged.
- For `tools/call` it logs one line: `tool`, `user` (sub), `email`, `client` (client_id URL), `outcome` (ok / tool_error / protocol_error), `duration_ms`.
- It never logs arguments, headers or tokens.
- A 401 is also logged (path, reason; never the header).

### Auth server (`authserver/`, TypeScript run with `tsx`, Hono + `@hono/node-server`)

**`src/auth.ts`:** `betterAuth({...})` with:
- `baseURL: AUTH_URL` (default `http://localhost:3000`);
- `database: new Database(AUTH_DB)`;
- `emailAndPassword: { enabled: true, disableSignUp: true }`;
- `socialProviders.google`, only when `GOOGLE_CLIENT_ID`/`SECRET` are set, with `disableSignUp: true`;
- `account.accountLinking: { enabled: true, trustedProviders: ["google"] }`, so Google links to a user the admin pre-added by email;
- `user.validateUserInfo` that rejects Google sign-ins without `email_verified` or with an email not already in the users table. That is the approved list, and it runs on every sign-in;
- plugins:
  - `jwt()`;
  - `oauthProvider({ loginPage: "/sign-in", consentPage: "/consent", scopes: [openid, profile, email, offline_access, alpaca], resources: [{ identifier: MCP_RESOURCE_URL, allowedScopes: ["alpaca", "offline_access"], accessTokenTtl: 900 }], enforcePerClientResources: false, accessTokenExpiresIn: 900 })`. `enforcePerClientResources: false` is needed because CIMD clients aren't pre-linked to resources. Only one resource exists, so no token for anything else can be minted;
  - `cimd({ fetchClientMetadataResource, metadataProfile: "mcp-…" })`, with `fetchClientMetadataResource` from `@better-auth/cimd/node`, which includes SSRF protection;
  - no allow-list hook, so any CIMD client is accepted (requirement 3).

**`src/server.ts`:**
- Mounts `auth.handler` at `/api/auth/*`.
- Serves `oauthProviderAuthServerMetadata(auth)` and the OpenID variant at the root path-insertion URLs (`/.well-known/oauth-authorization-server/api/auth`, `/.well-known/openid-configuration/api/auth`).
- Checks the metadata includes `"none"` in `token_endpoint_auth_methods_supported` (both clients need it).
- Its request log has method, path and status only. No query strings, since they carry `code`/`state`.

**`src/pages.ts`:** server-rendered HTML plus a few lines of vanilla JS, no bundler.
- `/sign-in`: email + password form, and a "Sign in with Google" button when Google is configured. It carries the signed `oauth_query` through so the OAuth flow continues afterwards.
- `/consent`: shows the client's `client_name`, logo, `client_uri` and client_id host from its CIMD document, the scopes, and "Alpaca MCP Server". **Approve**/**Decline** call `POST /api/auth/oauth2/consent` (`accept: true/false`). Decline returns `access_denied` to the client.

**`src/users.ts`** (`npm run users -- …`, runs in-process with DB access; no admin session or HTTP needed):
- `add <email> [--name N]`: prompts twice for a password (hidden input) and creates a user with a credential account.
- `add <email> --google`: user with no password who can only sign in with that Google account.
- `remove <email>`: in one transaction, deletes the user's sessions, accounts, `oauthConsent`, `oauthRefreshToken` and `oauthAccessToken` rows, then the user.
- `list`.

**Other `authserver/` files:**
- `.env.example`: `AUTH_URL`, `MCP_RESOURCE_URL`, `GOOGLE_CLIENT_ID`/`SECRET`, `AUTH_DB`.
- `BETTER_AUTH_SECRET` is generated into the gitignored `authserver/.env` on first run.
- `Dockerfile`.

### Revocation (requirement 9)

- Access tokens last 15 min. `remove` deletes refresh tokens, sessions and consents, so the next refresh fails and the current access token dies within 15 min. That's well inside the one-hour limit and doesn't depend on Better Auth's undocumented ban behaviour.
- The e2e test checks this with a short TTL (`AUTH_ACCESS_TOKEN_TTL=5`).

### One command (requirement 13)

- **`make up`:** builds the Go binary, runs `npm ci` in `authserver/` if needed, runs `npm run migrate` (SQLite in `authserver/data/`), then `scripts/up.sh` starts both with prefixed output and stops both on Ctrl-C.
- **Defaults:** auth on `:3000`, MCP on `:8000` with sign-in on. Alpaca keys come from the root `.env` as today.
- **`docker-compose.yml`:** two services and a volume for the SQLite file, written for machines with Docker (not testable here).
- **`.gitignore` additions:** `authserver/node_modules/`, `authserver/data/`, `authserver/.env`.

### README (requirement 14)

A new "Sign-in (OAuth)" section covering:
- what it protects;
- `make up`;
- the env vars and flags;
- `npm run users -- add/remove/list`;
- **Google setup:** a Cloud Console OAuth client, redirect URI `http://localhost:3000/api/auth/callback/google`, env vars;
- **connecting Claude Code:** `claude mcp add --transport http alpaca http://localhost:8000/mcp`;
- **connecting OpenCode:** a `remote` config with no `oauth` block, plus the `opencode mcp auth alpaca` fallback;
- what the consent screen shows;
- the audit log format;
- removal timing;
- exposing it on a network (HTTPS reverse proxy, `--public-url`, `AUTH_URL`, allowed hosts).

The opencode and Claude Code sections in "Configure your MCP client" get a pointer to it.

## Steps

1. **Spike (½ day).** Pin Better Auth versions. Confirm these against the installed packages and fix the plan if any differ:
   - the JWT `alg`/`typ`/claims;
   - the sign-in → authorize continuation used by the login page;
   - the exact `metadataProfile` value;
   - whether `validateUserInfo` sees the pre-added user;
   - the oauth table names used by `remove`.
2. **Go:** `internal/signin` (verifier, metadata, audit) + `main.go` flags and wiring + unit tests.
3. **Auth server:** `authserver/` (auth, server, pages, users CLI) + e2e test.
4. **Glue:** Makefile, `scripts/up.sh`, compose file, `.gitignore`, `.env.example`.
5. **README.**
6. **Verify** (below), then commit on a branch.

## Verification

**Automated:**
- `go test -race ./...`: all 40 existing tests pass unchanged (sign-in off).
- New Go tests in `internal/signin`, using an in-test JWKS server and signer:
  - a valid token passes, and `TokenInfo` carries sub and client;
  - each of these gets 401 with `WWW-Authenticate: Bearer error="invalid_token", resource_metadata="…"`: wrong `aud` (token for another service), wrong `iss`, expired, missing `typ`, `alg: none`, HS256 with the public key as secret, unknown `kid`;
  - missing scope → 403 with `error="insufficient_scope"` (changed from 401 during implementation; see below);
  - no token → 401 with `resource_metadata` and no `error`;
  - the protected-resource metadata JSON is correct at both paths;
  - the audit line holds user + client and never the token or arguments (log captured and searched for the token string);
  - stdio with `ALPACA_MCP_AUTH_ISSUER` set behaves like today;
  - with sign-in off, `/mcp` works without a token.
- `authserver` e2e (`node --test`, real server on a temp DB and port; the MCP side uses a fake Alpaca via `TRADING_API_URL`):
  - The users CLI adds a user.
  - The test logs in over HTTP with a cookie jar, approves consent, swaps the code (PKCE) for a JWT with `resource=http://127.0.0.1:<port>/mcp`, and calls `tools/call get_account_info` on the Go server.
  - The audit line appears.
  - `resource=https://other.example/api` → `invalid_target`.
  - Decline → `access_denied`.
  - A second authorization skips consent.
  - After `remove`, refresh → `invalid_grant`, and with a 5 s TTL the old access token gets 401 once it expires.
  - Self-sign-up attempts on `/sign-up/email` and for an unknown Google email are refused.
  - The e2e uses a client stored directly in the test DB, because Better Auth rejects loopback CIMD URLs. Real CIMD is covered by the manual checks below.

**Manual acceptance (your keys and accounts; done together after the code is in):**
1. `make up`, then `npm run users -- add you@…`.
2. `claude mcp add --transport http alpaca http://localhost:8000/mcp`. Claude Code gets a 401 and opens the sign-in page by itself. You sign in, the consent screen shows "Claude Code", you approve, and `get_account_info` works.
3. The same with OpenCode, whose consent screen shows "opencode".
4. **You** place a paper-trading order from one of the clients. I won't place orders myself. Then check that the audit log shows your user and that client.
5. Google: with `GOOGLE_CLIENT_ID`/`SECRET` set, an added Google account gets in, and an account that wasn't added is refused at sign-in.
6. `npm run users -- remove you@…`. The client is refused within 15 min.
7. `make up SIGNIN=off`, or `--transport stdio`: no sign-in, as today.

## Implementation notes (Dec 17, 2026)

What changed from the plan while building it, and why.

**Spike findings (Better Auth 1.7.30, checked against the installed packages):**
- Access token header: `{"typ":"at+jwt","alg":"EdDSA","kid":…}`. Claims: `email` (added with `customAccessTokenClaims` for the audit log), `sub`, `aud`, `client_id`, `azp`, `scope` (space-separated), `sid`, `iss`, `iat`, `exp`, `jti`. There is no `nbf`, and the verifier doesn't require one.
- `aud` is the resource, or `[resource, <issuer>/oauth2/userinfo]` when `openid` is also requested. `oauthex.MatchesResource` over the list handles both.
- A JWT is minted only when `resource` is sent. Without it the token is opaque and gets 401.
- `metadataProfile` is `"mcp-2026-07-28"`. The `cimd` plugin already adds `"none"` to `token_endpoint_auth_methods_supported`, and `server.ts` refuses to start if that, CIMD support, or the issuer is wrong.
- No `npx auth migrate`: it's `npm run migrate`. It builds the Better Auth options without starting Better Auth, which would start seeding tables mid-migration.
- `resourceSeedMode: "overwrite"`, so a changed `AUTH_ACCESS_TOKEN_TTL` applies on restart (the default seeds once).
- `validateUserInfo` sees `source.action` (`create-user` / `link-account` / `sign-in`) and the raw Google profile. `checkSignIn` refuses `create-user`, unverified emails and emails not in the users table, on every Google sign-in.
- The users CLI writes `user`/`account` rows directly, because Better Auth's `createUser` runs `validateUserInfo` and needs a request context.
- The sign-in continuation is the signed `oauth_query` (`sig`, `ba_param` and the parameters it lists). The answer is JSON `{redirect, url}`.
- `remove` deletes from `oauthAccessToken`, `oauthRefreshToken`, `oauthConsent`, `session`, `account`, `user`.
- `BETTER_AUTH_SECRET` also encrypts the JWKS private keys in the database, so it must be kept with the database. In Docker both live in the volume.

**Go side:**
- **Missing scope gets 403 `insufficient_scope`, not 401.** The SDK's `RequireBearerToken` checks scopes itself, and 403 with `scope="alpaca"` is what RFC 6750 and the MCP spec's step-up flow expect: it tells the client which scope to ask for.
- **SSE needed extra work.** The SDK's SSE handler doesn't pass `TokenInfo` to tool handlers and doesn't tie a session to its user. `signin.ProtectSSE` records the session ID from the endpoint event with the caller and refuses posts from anyone else (403). Tool handlers find the caller in the context of the GET that opened the session.
- **Audit outcome `input_required`** was added for a call answered with a confirmation request. The confirmed retry is logged on its own line.
- **Confirmation state is bound to the caller.** `confirmState` now also signs `user` (sub) and `client` (client_id). A state issued to one user or client, or without sign-in, is refused for any other; tested in `internal/alpacamcp` and over HTTP in `cmd/alpaca-mcp-server`.
- **`--env-file` now also sets env-backed flags** (`ALPACA_MCP_AUTH_ISSUER`, `ALPACA_MCP_ALLOWED_HOSTS`, …) that weren't given on the command line. Before this, flag defaults were read before the file was loaded, so an issuer in `.env` would have left sign-in silently off.
- **Clock skew of 30 s** applies to `exp` both in the JWT parser and in `RequireBearerToken`, so a removed user's last access token works for up to TTL + 30 s.
- **Token logging.** Tokens never reach `--log-messages`: it records JSON-RPC bodies, never HTTP headers. Its HTTP wrapper sits inside the token check (guard → token check → message log → MCP handler), so requests without a valid token aren't logged. `TestSignInOn` searches both logs for the token, `Bearer` and `Authorization`, and checks that the refused requests are absent from the message log.

**Glue:**
- `make up SIGNIN=off` runs the MCP server alone, without sign-in. `scripts/up.sh` waits for the authorization server before starting the MCP server.
- `docker-compose.yml` runs the MCP container in the auth container's network namespace. That way `http://localhost:3000` is the same issuer for clients, browsers and the token check, and no `http://` hop between containers is needed (the Go server refuses `http://` off loopback). Validated with `docker compose config`; the images weren't built or run.

