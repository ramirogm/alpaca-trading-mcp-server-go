// Creates or updates the SQLite tables (npm run migrate).
//
// It uses the Better Auth options without starting Better Auth, which would
// begin seeding the oauthResource table while the tables are being made.
// The server seeds it when it starts.

import { getMigrations } from "better-auth/db/migration";

import { buildOptions, openDatabase } from "./auth.ts";
import { settings } from "./env.ts";

const db = openDatabase();
// Errors only: the schema check warns that SQLite stores string arrays as
// TEXT, which is how Better Auth's Kysely adapter stores them.
const options = { ...buildOptions(db), logger: { level: "error" as const } };
const { toBeCreated, toBeAdded, runMigrations } = await getMigrations(options);
if (toBeCreated.length === 0 && toBeAdded.length === 0) {
  console.error(`database is up to date (${settings.db})`);
} else {
  await runMigrations();
  console.error(
    `migrated ${settings.db}: created ${toBeCreated.map((t) => t.table).join(", ") || "no tables"}` +
      (toBeAdded.length ? `; added columns to ${toBeAdded.map((t) => t.table).join(", ")}` : ""),
  );
}
db.close();
