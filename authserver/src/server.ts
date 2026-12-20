// HTTP server: Better Auth under /api/auth, the sign-in and consent pages, and
// the authorization-server metadata at the RFC 8414 path-insertion URLs.

import { serve } from "@hono/node-server";
import {
  oauthProviderAuthServerMetadata,
  oauthProviderOpenIdConfigMetadata,
} from "@better-auth/oauth-provider";
import { Hono } from "hono";
import { resolve } from "node:path";
import { fileURLToPath } from "node:url";

import { syncApprovalClient } from "./approval-client.ts";
import { createAuth } from "./auth.ts";
import type { Auth } from "./auth.ts";
import { settings } from "./env.ts";
import { consentPage, signInPage } from "./pages.ts";

export function createApp(auth: Auth) {
  const app = new Hono();

  // Method, path and status only: the query string carries authorization
  // codes and state, and headers carry cookies and tokens.
  app.use(async (c, next) => {
    await next();
    console.error(`${c.req.method} ${new URL(c.req.url).pathname} ${c.res.status}`);
  });

  const asMetadata = oauthProviderAuthServerMetadata(auth);
  const oidcMetadata = oauthProviderOpenIdConfigMetadata(auth);
  app.get("/.well-known/oauth-authorization-server/api/auth", (c) => asMetadata(c.req.raw));
  app.get("/.well-known/openid-configuration/api/auth", (c) => oidcMetadata(c.req.raw));
  // Some clients look for the OpenID document under the issuer instead.
  app.get("/api/auth/.well-known/openid-configuration", (c) => oidcMetadata(c.req.raw));

  app.on(["GET", "POST"], "/api/auth/*", (c) => auth.handler(c.req.raw));

  app.get("/sign-in", (c) => c.html(signInPage({ google: Boolean(settings.google) }), 200, pageHeaders));
  app.get("/consent", async (c) => {
    const clientId = c.req.query("client_id") ?? "";
    const scopes = (c.req.query("scope") ?? "").split(" ").filter(Boolean);
    const ctx = await auth.$context;
    const client = clientId
      ? await ctx.adapter.findOne<Record<string, unknown>>({
          model: "oauthClient",
          where: [{ field: "clientId", value: clientId }],
        })
      : null;
    return c.html(
      consentPage({
        clientId,
        name: str(client?.name),
        uri: str(client?.uri),
        icon: str(client?.icon),
        scopes,
        known: Boolean(client),
      }),
      200,
      pageHeaders,
    );
  });
  app.get("/", (c) => c.text("Alpaca MCP Server sign-in. Connect an MCP client to start.", 200));
  return app;
}

function str(v: unknown): string | undefined {
  return typeof v === "string" && v !== "" ? v : undefined;
}

const pageHeaders = {
  "Content-Security-Policy":
    "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src https:; " +
    "connect-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'",
  "Referrer-Policy": "no-referrer",
  "X-Frame-Options": "DENY",
  "X-Content-Type-Options": "nosniff",
  "Cache-Control": "no-store",
};

/** Fails fast when the metadata would not let MCP clients use CIMD. */
async function checkMetadata(auth: Auth): Promise<void> {
  const res = await oauthProviderAuthServerMetadata(auth)(
    new Request(`${settings.authURL}/.well-known/oauth-authorization-server/api/auth`),
  );
  const meta = (await res.json()) as Record<string, unknown>;
  const methods = meta.token_endpoint_auth_methods_supported;
  if (!Array.isArray(methods) || !methods.includes("none")) {
    throw new Error('authorization server metadata must list "none" in token_endpoint_auth_methods_supported');
  }
  if (meta.client_id_metadata_document_supported !== true) {
    throw new Error("authorization server metadata does not advertise client_id_metadata_document_supported");
  }
  if (meta.issuer !== settings.issuer) {
    throw new Error(`issuer is ${String(meta.issuer)}, want ${settings.issuer}`);
  }
}

if (process.argv[1] && resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  const { auth } = createAuth();
  await checkMetadata(auth);
  await syncApprovalClient(auth, settings.approvalURL);
  serve({ fetch: createApp(auth).fetch, port: settings.port, hostname: settings.host }, (info) => {
    console.error(
      `auth server on http://${info.address}:${info.port} (issuer ${settings.issuer}, resource ${settings.mcpResourceURL}, ` +
        `access tokens ${settings.accessTokenTTL}s, Google sign-in ${settings.google ? "on" : "off"}, ` +
        `approval pages ${settings.approvalURL ?? "off"})`,
    );
  });
}
