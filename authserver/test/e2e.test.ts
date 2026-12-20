// End-to-end test: the real auth server on a temp database, the real Go MCP
// server, and a fake Alpaca API. Run with `npm test`.
//
// It uses a client stored directly in the database, because Better Auth
// rejects loopback CIMD client_id URLs. Real CIMD clients (Claude Code,
// opencode) are checked by hand; see the README.
//
// Set E2E_REQUIRE_GO=1 to fail instead of skipping the Go server checks when
// the Go binary cannot be built.

import assert from "node:assert/strict";
import { randomBytes } from "node:crypto";
import { mkdtempSync, rmSync } from "node:fs";
import { createServer } from "node:http";
import type { Server } from "node:http";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { after, before, describe, it } from "node:test";

import { CookieJar, MCPClient, Proc, decodeJWT, freePort, pkce, run } from "./helpers.ts";

const authDir = resolve(import.meta.dirname, "..");
const repoDir = resolve(authDir, "..");
const tsx = join(authDir, "node_modules", ".bin", "tsx");

const TTL = 5;
const CLIENT_ID = "e2e-test-client";
const CLIENT_NAME = "E2E Test Client";
const REDIRECT_URI = "http://127.0.0.1:9/callback";
const EMAIL = "e2e-user@example.com";
const PASSWORD = randomBytes(18).toString("base64url");

let tmp: string;
let authPort: number;
let mcpPort: number;
let authURL: string;
let issuer: string;
let resource: string;
let env: NodeJS.ProcessEnv;
let authServer: Proc;
let mcpServer: Proc | undefined;
let fakeAlpaca: Server;
let goSkipReason: string | undefined;
let ordersSent = 0;

function origin(): Record<string, string> {
  return { Origin: authURL };
}

async function users(...args: string[]): Promise<{ code: number | null; output: string }> {
  return run(tsx, ["src/users.ts", ...args], { env, cwd: authDir, input: `${PASSWORD}\n` });
}

interface AuthorizeResult {
  /** The final redirect to the client: carries code or error. */
  callback: URL;
  /** Pages visited on the way. */
  visited: string[];
}

/**
 * Runs one authorization in the browser's place: follow the authorize
 * redirect, sign in on /sign-in if asked, answer /consent if asked.
 */
async function authorize(
  jar: CookieJar,
  opts: { challenge: string; scope?: string; resource?: string; prompt?: string; consent?: boolean },
): Promise<AuthorizeResult> {
  const q = new URLSearchParams({
    response_type: "code",
    client_id: CLIENT_ID,
    redirect_uri: REDIRECT_URI,
    scope: opts.scope ?? "alpaca offline_access",
    state: randomBytes(8).toString("hex"),
    code_challenge: opts.challenge,
    code_challenge_method: "S256",
    resource: opts.resource ?? resource,
  });
  if (opts.prompt) q.set("prompt", opts.prompt);
  const visited: string[] = [];
  const res = await fetch(`${issuer}/oauth2/authorize?${q}`, {
    redirect: "manual",
    headers: { Cookie: jar.header(), Accept: "text/html" },
  });
  jar.store(res);
  let next = await redirectOf(res);

  for (let step = 0; step < 4; step++) {
    if (next.origin + next.pathname === new URL(REDIRECT_URI).origin + new URL(REDIRECT_URI).pathname) {
      return { callback: next, visited };
    }
    visited.push(next.pathname);
    const page = await fetch(next, { headers: { Cookie: jar.header() } });
    assert.equal(page.status, 200, `${next.pathname}: HTTP ${page.status}`);
    const html = await page.text();
    const oauthQuery = signedQuery(next);
    let body: Record<string, unknown>;
    let path: string;
    if (next.pathname === "/sign-in") {
      assert.match(html, /Sign in to the Alpaca MCP Server/);
      path = "/api/auth/sign-in/email";
      body = { email: EMAIL, password: PASSWORD, oauth_query: oauthQuery };
    } else if (next.pathname === "/consent") {
      assert.match(html, new RegExp(CLIENT_NAME));
      assert.match(html, /Alpaca MCP Server/);
      path = "/api/auth/oauth2/consent";
      body = { accept: opts.consent ?? true, oauth_query: oauthQuery };
    } else {
      throw new Error(`unexpected page ${next}`);
    }
    const r = await fetch(`${authURL}${path}`, {
      method: "POST",
      headers: { ...origin(), "Content-Type": "application/json", Accept: "application/json", Cookie: jar.header() },
      body: JSON.stringify(body),
    });
    jar.store(r);
    const data = (await r.json()) as { url?: string };
    assert.equal(r.status, 200, `${path}: HTTP ${r.status}: ${JSON.stringify(data)}`);
    assert.ok(data.url, `${path}: no url in ${JSON.stringify(data)}`);
    next = new URL(data.url, authURL);
  }
  throw new Error("authorization did not finish");
}

/**
 * Where an authorize response sends the browser: a 302, or the JSON
 * {redirect, url} Better Auth sends to fetch requests.
 */
async function redirectOf(res: Response): Promise<URL> {
  if (res.status === 302) return new URL(res.headers.get("location")!, authURL);
  const text = await res.text();
  assert.equal(res.status, 200, `authorize: HTTP ${res.status}: ${text}`);
  const data = JSON.parse(text) as { url?: string };
  assert.ok(data.url, `authorize: no url in ${text}`);
  return new URL(data.url, authURL);
}

/** Same as the page script: the signature and the parameters it covers. */
function signedQuery(u: URL): string {
  const names = u.searchParams.getAll("ba_param");
  const out = new URLSearchParams();
  u.searchParams.forEach((v, k) => {
    if (k === "sig" || k === "ba_param" || names.includes(k)) out.append(k, v);
  });
  return out.toString();
}

async function token(params: Record<string, string>): Promise<{ status: number; body: any }> {
  const r = await fetch(`${issuer}/oauth2/token`, {
    method: "POST",
    headers: { "Content-Type": "application/x-www-form-urlencoded", Accept: "application/json" },
    body: new URLSearchParams({ client_id: CLIENT_ID, ...params }),
  });
  return { status: r.status, body: await r.json() };
}

async function exchange(code: string, verifier: string, res = resource) {
  return token({
    grant_type: "authorization_code",
    code,
    redirect_uri: REDIRECT_URI,
    code_verifier: verifier,
    resource: res,
  });
}

async function signInFresh(): Promise<{ jar: CookieJar; tokens: any }> {
  const jar = new CookieJar();
  const { verifier, challenge } = pkce();
  const { callback } = await authorize(jar, { challenge });
  const code = callback.searchParams.get("code");
  assert.ok(code, `no code in ${callback}`);
  const t = await exchange(code, verifier);
  assert.equal(t.status, 200, JSON.stringify(t.body));
  return { jar, tokens: t.body };
}

before(async () => {
  tmp = mkdtempSync(join(tmpdir(), "alpaca-authserver-e2e-"));
  [authPort, mcpPort] = [await freePort(), await freePort()];
  authURL = `http://127.0.0.1:${authPort}`;
  issuer = `${authURL}/api/auth`;
  resource = `http://127.0.0.1:${mcpPort}/mcp`;
  env = {
    PATH: process.env.PATH,
    HOME: process.env.HOME,
    AUTH_ENV_FILE: join(tmp, "auth.env"),
    BETTER_AUTH_SECRET: randomBytes(32).toString("base64url"),
    AUTH_DB: join(tmp, "auth.db"),
    AUTH_URL: authURL,
    PORT: String(authPort),
    MCP_RESOURCE_URL: resource,
    ALPACA_MCP_WEB_APPROVAL: "true",
    AUTH_ACCESS_TOKEN_TTL: String(TTL),
    NODE_ENV: "test",
  };

  const migrate = await run(tsx, ["src/migrate.ts"], { env, cwd: authDir });
  assert.equal(migrate.code, 0, migrate.output);

  // The test client, stored as an administrator would.
  Object.assign(process.env, env);
  const { createAuth } = await import("../src/auth.ts");
  const { auth, db } = createAuth();
  const ctx = await auth.$context;
  await ctx.adapter.create({
    model: "oauthClient",
    data: {
      clientId: CLIENT_ID,
      name: CLIENT_NAME,
      redirectUris: [REDIRECT_URI],
      tokenEndpointAuthMethod: "none",
      grantTypes: ["authorization_code", "refresh_token"],
      responseTypes: ["code"],
      applicationType: "native",
      requirePKCE: true,
      scopes: ["alpaca", "offline_access", "openid", "profile", "email"],
      disabled: false,
      createdAt: new Date(),
      updatedAt: new Date(),
    },
  });
  db.close();

  authServer = new Proc(tsx, ["src/server.ts"], { env, cwd: authDir });
  await authServer.waitFor(/auth server on/);

  // Fake Alpaca: answers the account endpoint.
  fakeAlpaca = createServer((req, res) => {
    res.setHeader("Content-Type", "application/json");
    if (req.method === "POST" && req.url === "/v2/orders") {
      ordersSent++;
      res.end(JSON.stringify({ id: "fake-order", status: "accepted" }));
    } else if (req.url?.startsWith("/v2/account")) {
      res.end(JSON.stringify({ id: "fake-account", status: "ACTIVE", currency: "USD", cash: "1000" }));
    } else {
      res.statusCode = 404;
      res.end(JSON.stringify({ message: "not found" }));
    }
  });
  await new Promise<void>((r) => fakeAlpaca.listen(0, "127.0.0.1", r));
  const alpacaPort = (fakeAlpaca.address() as { port: number }).port;

  const bin = join(tmp, "alpaca-mcp-server");
  const build = await run("go", ["build", "-o", bin, "./cmd/alpaca-mcp-server"], { env: process.env, cwd: repoDir });
  if (build.code !== 0) {
    goSkipReason = `go build failed:\n${build.output}`;
  } else {
    mcpServer = new Proc(
      bin,
      [
        "--transport", "streamable-http", "--host", "127.0.0.1", "--port", String(mcpPort),
        "--auth-issuer", issuer, "--public-url", resource,
      ],
      {
        cwd: tmp,
        env: {
          PATH: process.env.PATH,
          HOME: process.env.HOME,
          ALPACA_API_KEY: "test-key",
          ALPACA_SECRET_KEY: "test-secret",
          ALPACA_PAPER_TRADE: "true",
          TRADING_API_URL: `http://127.0.0.1:${alpacaPort}`,
          DATA_API_URL: `http://127.0.0.1:${alpacaPort}`,
          ALPACA_MCP_WEB_APPROVAL: "true",
        },
      },
    );
    try {
      await mcpServer.waitFor(/serving MCP/, 15000);
    } catch (err) {
      goSkipReason = `Go server did not start: ${(err as Error).message}`;
    }
  }
  if (goSkipReason) {
    if (process.env.E2E_REQUIRE_GO) throw new Error(goSkipReason);
    console.error(`\n*** skipping Go MCP server checks: ${goSkipReason}\n`);
  }
  const r = await users("add", EMAIL, "--name", "E2E User");
  assert.equal(r.code, 0, r.output);
});

after(async () => {
  await mcpServer?.stop();
  await authServer?.stop();
  await new Promise((r) => fakeAlpaca?.close(r));
  if (tmp) rmSync(tmp, { recursive: true, force: true });
});

describe("authorization server", () => {
  it("advertises CIMD and public clients, and no registration endpoint", async () => {
    for (const path of ["/.well-known/oauth-authorization-server/api/auth", "/.well-known/openid-configuration/api/auth"]) {
      const r = await fetch(`${authURL}${path}`);
      assert.equal(r.status, 200, path);
      const meta = (await r.json()) as Record<string, any>;
      assert.equal(meta.issuer, issuer);
      assert.equal(meta.client_id_metadata_document_supported, true);
      assert.ok(meta.token_endpoint_auth_methods_supported.includes("none"));
      assert.equal(meta.registration_endpoint, undefined);
      assert.equal(meta.jwks_uri, `${issuer}/jwks`);
      assert.deepEqual(meta.code_challenge_methods_supported, ["S256"]);
    }
  });

  it("lists the added user", async () => {
    const r = await users("list");
    assert.equal(r.code, 0, r.output);
    assert.match(r.output, new RegExp(`${EMAIL}\\s+password`));
  });

  it("refuses self sign-up", async () => {
    const r = await fetch(`${issuer}/sign-up/email`, {
      method: "POST",
      headers: { ...origin(), "Content-Type": "application/json" },
      body: JSON.stringify({ email: "stranger@example.com", password: randomBytes(16).toString("hex"), name: "x" }),
    });
    assert.ok(r.status >= 400, `sign-up answered HTTP ${r.status}`);
    const list = await users("list");
    assert.doesNotMatch(list.output, /stranger@example\.com/);
  });

  it("refuses a wrong password", async () => {
    const r = await fetch(`${issuer}/sign-in/email`, {
      method: "POST",
      headers: { ...origin(), "Content-Type": "application/json" },
      body: JSON.stringify({ email: EMAIL, password: "not-the-password" }),
    });
    assert.equal(r.status, 401);
  });

  it("refuses Google accounts that were not added or are not verified", async () => {
    const { checkSignIn } = await import("../src/auth.ts");
    const known = async (email: string) => (email === EMAIL ? { id: "u1", email } : null);
    const google = (action: "create-user" | "link-account" | "sign-in", email: string, verified: unknown) =>
      checkSignIn(
        {
          user: { email },
          source: { method: "oauth", action, oauth: { providerId: "google", profile: { email, email_verified: verified } } },
        },
        known,
      );
    assert.equal((await google("create-user", "stranger@gmail.com", true))?.error, "not_approved");
    assert.equal((await google("sign-in", "stranger@gmail.com", true))?.error, "not_approved");
    assert.equal((await google("link-account", EMAIL, false))?.error, "email_not_verified");
    assert.equal((await google("create-user", EMAIL, true))?.error, "not_approved");
    assert.equal(await google("link-account", EMAIL, true), undefined);
    assert.equal(await google("sign-in", EMAIL.toUpperCase(), true), undefined);
    // Password sign-ins are not this hook's business (sign-up is off).
    assert.equal(
      await checkSignIn({ user: { email: "x@example.com" }, source: { method: "email-password", action: "create-user" } }, known),
      undefined,
    );
  });
});

describe("sign-in flow", () => {
  let jar: CookieJar;
  let tokens: any;

  it("signs in, asks for consent, and issues a JWT for the MCP server", async () => {
    jar = new CookieJar();
    const { verifier, challenge } = pkce();
    const { callback, visited } = await authorize(jar, { challenge });
    assert.deepEqual(visited, ["/sign-in", "/consent"]);
    assert.equal(callback.searchParams.get("iss"), issuer);
    const code = callback.searchParams.get("code");
    assert.ok(code, `no code in ${callback}`);

    const t = await exchange(code, verifier);
    assert.equal(t.status, 200, JSON.stringify(t.body));
    tokens = t.body;
    assert.equal(tokens.token_type, "Bearer");
    assert.ok(tokens.refresh_token, "no refresh token");
    assert.ok(tokens.expires_in <= TTL, `expires_in ${tokens.expires_in}`);

    const { header, payload } = decodeJWT(tokens.access_token);
    console.error(`JWT header ${JSON.stringify(header)}\nJWT claims ${JSON.stringify(Object.keys(payload))}`);
    assert.equal(header.typ, "at+jwt");
    assert.ok(["EdDSA", "ES256", "RS256"].includes(String(header.alg)), `alg ${header.alg}`);
    assert.ok(header.kid);
    assert.equal(payload.iss, issuer);
    assert.deepEqual([payload.aud].flat(), [resource]);
    assert.equal(payload.azp, CLIENT_ID);
    assert.equal(payload.client_id, CLIENT_ID);
    assert.equal(payload.scope, "alpaca offline_access");
    assert.ok(typeof payload.sub === "string" && payload.sub);
    assert.equal(payload.email, EMAIL);
    assert.equal(Number(payload.exp) - Number(payload.iat), TTL);
  });

  it("calls a tool on the Go server with the token, and audits it", async (t) => {
    if (goSkipReason) return t.skip(goSkipReason.split("\n")[0]);
    // A fresh token: the first one may be close to its 5 s expiry.
    const r = await token({ grant_type: "refresh_token", refresh_token: tokens.refresh_token, resource });
    assert.equal(r.status, 200, JSON.stringify(r.body));
    tokens = r.body;
    const sub = String(decodeJWT(tokens.access_token).payload.sub);

    const mcp = new MCPClient(resource, tokens.access_token);
    await mcp.initialize();
    const res = await mcp.request("tools/call", { name: "get_account_info", arguments: {} });
    assert.equal(res.result?.isError, undefined, JSON.stringify(res));
    assert.match(JSON.stringify(res.result), /fake-account/);

    await mcpServer!.waitFor(/msg="tool call"[^\n]*tool=get_account_info/, 5000);
    const line = mcpServer!.output.split("\n").find((l) => l.includes('msg="tool call"'))!;
    assert.match(line, new RegExp(`user=${sub}\\b`));
    assert.match(line, new RegExp(`client=${CLIENT_ID}\\b`));
    assert.match(line, new RegExp(`email=${EMAIL}\\b`));
    assert.match(line, /outcome=ok/);
    assert.ok(!mcpServer!.output.includes(tokens.access_token), "the Go server logged the access token");
  });

  it("refuses a missing or foreign token on the Go server", async (t) => {
    if (goSkipReason) return t.skip(goSkipReason.split("\n")[0]);
    const noToken = await fetch(resource, {
      method: "POST",
      headers: { "Content-Type": "application/json", Accept: "application/json, text/event-stream" },
      body: "{}",
    });
    assert.equal(noToken.status, 401);
    const challenge = noToken.headers.get("www-authenticate") ?? "";
    assert.match(challenge, /^Bearer /);
    assert.match(challenge, new RegExp(`resource_metadata="http://127\\.0\\.0\\.1:${mcpPort}/\\.well-known/oauth-protected-resource/mcp"`));
    assert.doesNotMatch(challenge, /error=/);

    const meta = await fetch(`http://127.0.0.1:${mcpPort}/.well-known/oauth-protected-resource/mcp`);
    assert.equal(meta.status, 200);
    const prm = (await meta.json()) as Record<string, any>;
    assert.equal(prm.resource, resource);
    assert.deepEqual(prm.authorization_servers, [issuer]);

    const forged = new MCPClient(resource, `${tokens.access_token.slice(0, -4)}AAAA`);
    const bad = await forged.post({ jsonrpc: "2.0", id: 1, method: "initialize", params: {} });
    assert.equal(bad.status, 401);
    assert.match(bad.headers.get("www-authenticate") ?? "", /error="invalid_token"/);
  });

  it("skips consent the second time", async () => {
    const { verifier, challenge } = pkce();
    const { callback, visited } = await authorize(jar, { challenge });
    assert.deepEqual(visited, []);
    const code = callback.searchParams.get("code");
    assert.ok(code, `no code in ${callback}`);
    const t = await exchange(code, verifier);
    assert.equal(t.status, 200, JSON.stringify(t.body));
  });

  it("returns access_denied when the person declines", async () => {
    const { challenge } = pkce();
    const { callback, visited } = await authorize(jar, { challenge, prompt: "consent", consent: false });
    assert.deepEqual(visited, ["/consent"]);
    assert.equal(callback.searchParams.get("error"), "access_denied");
    assert.equal(callback.searchParams.get("code"), null);
  });

  it("refuses a token for another service", async () => {
    const other = "https://other.example/api";
    const { challenge } = pkce();
    // At the authorize endpoint...
    const res = await fetch(
      `${issuer}/oauth2/authorize?${new URLSearchParams({
        response_type: "code",
        client_id: CLIENT_ID,
        redirect_uri: REDIRECT_URI,
        scope: "alpaca",
        state: "s",
        code_challenge: challenge,
        code_challenge_method: "S256",
        resource: other,
      })}`,
      { redirect: "manual", headers: { Cookie: jar.header() } },
    );
    const where = await redirectOf(res);
    assert.equal(where.searchParams.get("error"), "invalid_target", `authorize sent the browser to ${where}`);

    // ...and at the token endpoint, with a code issued for the MCP server.
    const p = pkce();
    const { callback } = await authorize(jar, { challenge: p.challenge });
    const t = await exchange(callback.searchParams.get("code")!, p.verifier, other);
    assert.equal(t.body.error, "invalid_target", JSON.stringify(t.body));
  });

  describe("web approval", () => {
    /** Follows redirects as a browser does, signing in when asked. */
    async function open(jar: CookieJar, url: string): Promise<{ url: URL; status: number; html: string; signIns: number }> {
      let next = new URL(url);
      let signIns = 0;
      for (let step = 0; step < 10; step++) {
        const res = await fetch(next, { redirect: "manual", headers: { Cookie: jar.header(), Accept: "text/html" } });
        jar.store(res);
        if (next.pathname === "/api/auth/oauth2/authorize") {
          next = await redirectOf(res);
          continue;
        }
        if (res.status >= 300 && res.status < 400) {
          next = new URL(res.headers.get("location")!, next);
          continue;
        }
        const html = await res.text();
        assert.notEqual(next.pathname, "/consent", "the approval page must not ask for consent");
        if (next.pathname !== "/sign-in") return { url: next, status: res.status, html, signIns };
        signIns++;
        const r = await fetch(`${issuer}/sign-in/email`, {
          method: "POST",
          headers: { ...origin(), "Content-Type": "application/json", Accept: "application/json", Cookie: jar.header() },
          body: JSON.stringify({ email: EMAIL, password: PASSWORD, oauth_query: signedQuery(next) }),
        });
        jar.store(r);
        const data = (await r.json()) as { url?: string };
        assert.ok(data.url, JSON.stringify(data));
        next = new URL(data.url, authURL);
      }
      throw new Error("too many redirects");
    }

    it("sends an order only after its person approves it on the page", async (t) => {
      if (goSkipReason) return t.skip(goSkipReason.split("\n")[0]);
      const { tokens } = await signInFresh();
      const mcp = new MCPClient(resource, tokens.access_token);
      await mcp.initialize();
      const order = { name: "place_stock_order", arguments: { symbol: "AAPL", side: "buy", qty: "1" } };
      const asked = await mcp.request("tools/call", order);
      assert.equal(asked.result?.isError, true, JSON.stringify(asked));
      assert.match(JSON.stringify(asked.result), /approval_required/);
      assert.equal(ordersSent, 0);

      const jar = new CookieJar();
      const base = new URL(resource).origin;
      const list = await open(jar, `${base}/approvals`);
      assert.equal(list.status, 200, list.html);
      assert.equal(list.signIns, 1);
      assert.match(list.html, new RegExp(`Signed in as ${EMAIL}`));
      const link = /href="(\/approvals\/[\w-]{22})"/.exec(list.html)?.[1];
      assert.ok(link, list.html);

      const page = await open(jar, base + link);
      assert.equal(page.signIns, 0);
      const csrf = /name="csrf" value="([^"]+)"/.exec(page.html)?.[1];
      assert.ok(csrf, page.html);
      const r = await fetch(base + link, {
        method: "POST",
        redirect: "manual",
        headers: { Origin: base, "Content-Type": "application/x-www-form-urlencoded", Cookie: jar.header() },
        body: new URLSearchParams({ csrf, decision: "approve" }),
      });
      assert.equal(r.status, 303);
      assert.equal(ordersSent, 0, "approving alone must not send the order");

      // The first token may be past its 5 s by now.
      const again = new MCPClient(resource, (await signInFresh()).tokens.access_token);
      await again.initialize();
      const sent = await again.request("tools/call", order);
      assert.equal(sent.result?.isError, undefined, JSON.stringify(sent));
      assert.match(JSON.stringify(sent.result), /fake-order/);
      assert.equal(ordersSent, 1);

      // "Use another account" asks for the password again.
      assert.equal((await open(jar, `${base}/approvals/sign-in`)).signIns, 1);
    });

    it("registers the client for https pages, and disables it when approval is off", async () => {
      const { syncApprovalClient, APPROVAL_CLIENT_ID } = await import("../src/approval-client.ts");
      const { createAuth } = await import("../src/auth.ts");
      const { auth, db } = createAuth();
      const base = new URL(resource).origin;
      const authorizeAt = async (origin: string) => {
        const { challenge } = pkce();
        const res = await fetch(
          `${issuer}/oauth2/authorize?${new URLSearchParams({
            response_type: "code",
            client_id: APPROVAL_CLIENT_ID,
            redirect_uri: `${origin}/approvals/callback`,
            scope: "openid email",
            state: "s",
            code_challenge: challenge,
            code_challenge_method: "S256",
          })}`,
          { redirect: "manual", headers: { Accept: "text/html" } },
        );
        return (await redirectOf(res)).pathname;
      };
      try {
        await syncApprovalClient(auth, "https://localhost:8443");
        assert.equal(await authorizeAt("https://localhost:8443"), "/sign-in");
        assert.notEqual(await authorizeAt(base), "/sign-in");
        await syncApprovalClient(auth, undefined);
        assert.notEqual(await authorizeAt("https://localhost:8443"), "/sign-in");
      } finally {
        await syncApprovalClient(auth, base);
        db.close();
      }
      assert.equal(await authorizeAt(base), "/sign-in");
    });

    it("cannot be used to get a token for the tools", async () => {
      const { challenge } = pkce();
      const base = new URL(resource).origin;
      for (const params of [
        { scope: "openid alpaca", redirect_uri: `${base}/approvals/callback` },
        { scope: "openid", redirect_uri: "https://evil.example/callback" },
      ]) {
        const res = await fetch(
          `${issuer}/oauth2/authorize?${new URLSearchParams({
            response_type: "code",
            client_id: "alpaca-mcp-approvals",
            state: "s",
            code_challenge: challenge,
            code_challenge_method: "S256",
            ...params,
          })}`,
          { redirect: "manual", headers: { Accept: "text/html" } },
        );
        const where = `${res.headers.get("location") ?? ""} ${await res.text()}`;
        assert.match(where, /error|invalid/i, where);
        assert.doesNotMatch(where, /\/sign-in\?/);
        assert.ok(!(res.headers.get("location") ?? "").startsWith("https://evil.example"), where);
      }
    });
  });

  it("cuts off a removed user: refresh fails, and the access token dies at expiry", async () => {
    const fresh = await signInFresh();
    const access = fresh.tokens.access_token as string;
    const exp = Number(decodeJWT(access).payload.exp);

    const removed = await users("remove", EMAIL);
    assert.equal(removed.code, 0, removed.output);

    const r = await token({ grant_type: "refresh_token", refresh_token: fresh.tokens.refresh_token, resource });
    assert.equal(r.body.error, "invalid_grant", JSON.stringify(r.body));
    const old = await token({ grant_type: "refresh_token", refresh_token: tokens.refresh_token, resource });
    assert.equal(old.body.error, "invalid_grant", JSON.stringify(old.body));

    const signIn = await fetch(`${issuer}/sign-in/email`, {
      method: "POST",
      headers: { ...origin(), "Content-Type": "application/json" },
      body: JSON.stringify({ email: EMAIL, password: PASSWORD }),
    });
    assert.equal(signIn.status, 401);

    if (goSkipReason) return;
    // The Go server checks tokens locally, so the access token keeps working
    // until it expires (plus the verifier's clock-skew allowance).
    const deadline = (exp + 45) * 1000;
    let status = 0;
    while (Date.now() < deadline) {
      const res = await new MCPClient(resource, access).post({
        jsonrpc: "2.0", id: 1, method: "initialize",
        params: { protocolVersion: "2025-11-25", capabilities: {}, clientInfo: { name: "e2e", version: "0" } },
      });
      status = res.status;
      await res.body?.cancel();
      if (status === 401) break;
      await new Promise((r) => setTimeout(r, 1000));
    }
    assert.equal(status, 401, "the removed user's access token still works after expiry");
    assert.ok(Date.now() / 1000 >= exp, "the access token was refused before it expired");
  });
});

describe("logs", () => {
  it("never contain passwords, codes, tokens or cookies", () => {
    assert.ok(!authServer.output.includes(PASSWORD), "password in the auth server log");
    assert.ok(!authServer.output.includes(String(env.BETTER_AUTH_SECRET)), "secret in the auth server log");
    assert.doesNotMatch(authServer.output, /[?&](code|state|sig)=/, "query string in the auth server log");
    assert.doesNotMatch(authServer.output, /eyJ[\w-]+\.[\w-]+\./, "JWT in the auth server log");
    if (mcpServer) assert.doesNotMatch(mcpServer.output, /eyJ[\w-]+\.[\w-]+\./, "JWT in the MCP server log");
  });
});
