// The OAuth 2.1 authorization server for the Alpaca MCP server.
//
// - Clients identify themselves with Client ID Metadata Documents (CIMD).
//   Dynamic client registration stays off. Any CIMD client is accepted; the
//   person approves each one on the consent page.
// - People are added by hand (npm run users). Nobody can sign themselves up,
//   by password or by Google. A Google account gets in only if its verified
//   email belongs to a user who was added.
// - Access tokens are JWTs (RFC 9068) for exactly one resource, the MCP
//   server, and last AUTH_ACCESS_TOKEN_TTL seconds (15 minutes by default).

import { cimd } from "@better-auth/cimd";
import { fetchClientMetadataResource } from "@better-auth/cimd/node";
import { oauthProvider } from "@better-auth/oauth-provider";
import { betterAuth } from "better-auth";
import type { BetterAuthOptions, User } from "better-auth";
import { jwt } from "better-auth/plugins/jwt";
import Database from "better-sqlite3";

import { settings } from "./env.ts";

export const MCP_SCOPE = "alpaca";

type ValidateUserInfo = NonNullable<NonNullable<BetterAuthOptions["user"]>["validateUserInfo"]>;
type ValidateData = Parameters<ValidateUserInfo>[0];

/**
 * Decides whether a sign-in may go ahead. Only Google (OAuth) sign-ins are
 * checked here; email and password sign-ins never create users because
 * sign-up is disabled. A Google sign-in is accepted only when Google says the
 * email is verified and that email belongs to a user who was added by hand.
 * This runs on every Google sign-in, not only the first.
 */
export async function checkSignIn(
  data: ValidateData,
  findUserByEmail: (email: string) => Promise<unknown>,
): Promise<void | { error: string; errorDescription?: string }> {
  const { user, source } = data;
  if (source.method !== "oauth") {
    return;
  }
  const refused = {
    error: "not_approved",
    errorDescription: "This account has not been added. Ask the administrator to add it.",
  };
  if (source.action === "create-user") {
    return refused;
  }
  const profile = source.oauth?.profile ?? {};
  const verified = profile.email_verified === true || profile.email_verified === "true";
  const email = typeof user.email === "string" ? user.email.toLowerCase() : "";
  if (!verified || !email) {
    return { error: "email_not_verified", errorDescription: "The Google account's email is not verified." };
  }
  if (!(await findUserByEmail(email))) {
    return refused;
  }
}

export function buildOptions(db: Database.Database) {
  return {
    appName: "Alpaca MCP Server",
    baseURL: settings.authURL,
    basePath: "/api/auth",
    secret: process.env.BETTER_AUTH_SECRET,
    database: db,
    emailAndPassword: { enabled: true, disableSignUp: true },
    socialProviders: settings.google
      ? {
          google: {
            clientId: settings.google.clientId,
            clientSecret: settings.google.clientSecret,
            disableSignUp: true,
          },
        }
      : {},
    account: {
      accountLinking: { enabled: true, trustedProviders: ["google"] },
    },
    user: {
      validateUserInfo: (async (data, ctx) =>
        checkSignIn(data, (email) => ctx.context.internalAdapter.findUserByEmail(email))) as ValidateUserInfo,
    },
    plugins: [
      jwt({ jwt: { issuer: settings.issuer } }),
      oauthProvider({
        loginPage: "/sign-in",
        consentPage: "/consent",
        scopes: ["openid", "profile", "email", "offline_access", MCP_SCOPE],
        resources: [
          {
            identifier: settings.mcpResourceURL,
            name: "Alpaca MCP Server",
            allowedScopes: [MCP_SCOPE, "offline_access"],
            accessTokenTtl: settings.accessTokenTTL,
          },
        ],
        // The configuration is the source of truth for the one resource, so
        // a changed AUTH_ACCESS_TOKEN_TTL applies on restart.
        resourceSeedMode: "overwrite",
        // CIMD clients are discovered, not pre-linked to resources. There is
        // only one resource, so no token for anything else can be minted.
        enforcePerClientResources: false,
        accessTokenExpiresIn: settings.accessTokenTTL,
        grantTypes: ["authorization_code", "refresh_token"],
        // The MCP server writes the email into its audit log.
        customAccessTokenClaims: ({ user }) => (user?.email ? { email: user.email } : {}),
        // The approval pages show who is signed in (approval-client.ts).
        customIdTokenClaims: ({ user, scopes }) => (scopes.includes("email") ? { email: user.email } : {}),
      }),
      cimd({ fetchClientMetadataResource, metadataProfile: "mcp-2026-07-28" }),
    ],
    telemetry: { enabled: false },
  } satisfies BetterAuthOptions;
}

export function openDatabase(dbFile = settings.db): Database.Database {
  const db = new Database(dbFile);
  db.pragma("journal_mode = WAL");
  db.pragma("foreign_keys = ON");
  return db;
}

export function createAuth(dbFile = settings.db) {
  const db = openDatabase(dbFile);
  const options = buildOptions(db);
  return { auth: betterAuth(options), db, options };
}

export type Auth = ReturnType<typeof createAuth>["auth"];
export type { User };
