// Settings for the authorization server, read once from the environment.
//
// authserver/.env is loaded first when it exists (values already in the
// environment win). On first run BETTER_AUTH_SECRET is generated and written
// there, readable only by its owner. The secret is never printed.

import { randomBytes } from "node:crypto";
import { appendFileSync, existsSync, mkdirSync } from "node:fs";
import { dirname, isAbsolute, resolve } from "node:path";
import { fileURLToPath } from "node:url";

/** The authserver/ directory. */
export const rootDir = resolve(dirname(fileURLToPath(import.meta.url)), "..");

function loadEnv(): void {
  const file = process.env.AUTH_ENV_FILE ?? resolve(rootDir, ".env");
  if (existsSync(file)) {
    process.loadEnvFile(file);
  }
  if (!process.env.BETTER_AUTH_SECRET) {
    const secret = randomBytes(32).toString("base64url");
    appendFileSync(file, `BETTER_AUTH_SECRET=${secret}\n`, { mode: 0o600 });
    process.env.BETTER_AUTH_SECRET = secret;
    console.error(`generated BETTER_AUTH_SECRET in ${file}`);
  }
}

loadEnv();

function positiveInt(name: string, fallback: number): number {
  const raw = process.env[name];
  if (raw === undefined || raw === "") return fallback;
  const n = Number(raw);
  if (!Number.isInteger(n) || n <= 0) {
    throw new Error(`${name} must be a positive whole number of seconds`);
  }
  return n;
}

function dbPath(): string {
  const p = process.env.AUTH_DB ?? "data/auth.db";
  const abs = isAbsolute(p) ? p : resolve(rootDir, p);
  mkdirSync(dirname(abs), { recursive: true });
  return abs;
}

const authURL = (process.env.AUTH_URL ?? "http://localhost:3000").replace(/\/+$/, "");

export const settings = {
  /** Public origin of this server, e.g. http://localhost:3000. */
  authURL,
  /** OAuth issuer: where Better Auth is mounted. */
  issuer: `${authURL}/api/auth`,
  /** The one protected resource tokens are minted for. */
  mcpResourceURL: process.env.MCP_RESOURCE_URL ?? "http://localhost:8000/mcp",
  port: positiveInt("PORT", 3000),
  host: process.env.HOST ?? "127.0.0.1",
  db: dbPath(),
  /** Access-token lifetime in seconds; at most an hour. */
  accessTokenTTL: Math.min(positiveInt("AUTH_ACCESS_TOKEN_TTL", 900), 3600),
  google:
    process.env.GOOGLE_CLIENT_ID && process.env.GOOGLE_CLIENT_SECRET
      ? { clientId: process.env.GOOGLE_CLIENT_ID, clientSecret: process.env.GOOGLE_CLIENT_SECRET }
      : undefined,
};
