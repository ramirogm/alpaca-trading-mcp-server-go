// Users CLI: npm run users -- add|remove|list
//
//   add <email> [--name N]   create a user who signs in with a password
//                            (asked twice, hidden; or read from stdin when
//                            stdin is not a terminal, or AUTH_USER_PASSWORD)
//   add <email> --google     create a user who signs in only with that
//                            Google account
//   remove <email>           delete the user with their sessions, accounts,
//                            consents and OAuth tokens, in one transaction
//   list                     list users
//
// It works on the database directly, so the server need not be running.

import { createInterface } from "node:readline";

import { createAuth } from "./auth.ts";

type Row = Record<string, unknown> & { id: string };

const MIN_PASSWORD = 12;

function usage(): never {
  console.error("usage: npm run users -- add <email> [--name NAME] [--google] | remove <email> | list");
  process.exit(2);
}

async function readHidden(prompt: string): Promise<string> {
  const stdin = process.stdin;
  process.stderr.write(prompt);
  return new Promise((resolve, reject) => {
    let value = "";
    stdin.setRawMode(true);
    stdin.resume();
    stdin.setEncoding("utf8");
    const onData = (chunk: string) => {
      for (const ch of chunk) {
        if (ch === "\r" || ch === "\n") {
          done();
          resolve(value);
          return;
        }
        if (ch === "\u0003") {
          done();
          reject(new Error("cancelled"));
          return;
        }
        if (ch === "\u007f" || ch === "\b") value = value.slice(0, -1);
        else value += ch;
      }
    };
    const done = () => {
      stdin.off("data", onData);
      stdin.setRawMode(false);
      stdin.pause();
      process.stderr.write("\n");
    };
    stdin.on("data", onData);
  });
}

async function readLine(): Promise<string> {
  const rl = createInterface({ input: process.stdin });
  for await (const line of rl) {
    rl.close();
    return line;
  }
  return "";
}

async function askPassword(): Promise<string> {
  let password: string;
  if (process.env.AUTH_USER_PASSWORD) {
    password = process.env.AUTH_USER_PASSWORD;
  } else if (process.stdin.isTTY) {
    password = await readHidden("Password: ");
    const again = await readHidden("Password again: ");
    if (password !== again) throw new Error("the passwords do not match");
  } else {
    password = await readLine();
  }
  if (password.length < MIN_PASSWORD) throw new Error(`the password must have at least ${MIN_PASSWORD} characters`);
  return password;
}

function parseArgs(argv: string[]) {
  const [command, ...rest] = argv;
  const positional: string[] = [];
  let name: string | undefined;
  let google = false;
  for (let i = 0; i < rest.length; i++) {
    const a = rest[i];
    if (a === "--google") google = true;
    else if (a === "--name") name = rest[++i];
    else if (a.startsWith("--name=")) name = a.slice("--name=".length);
    else if (a.startsWith("--")) usage();
    else positional.push(a);
  }
  return { command, email: positional[0]?.trim().toLowerCase(), name, google };
}

async function main(): Promise<void> {
  const args = parseArgs(process.argv.slice(2));
  const { auth, db } = createAuth();
  const ctx = await auth.$context;
  const adapter = ctx.adapter;
  try {
    switch (args.command) {
      case "add": {
        if (!args.email || !/^[^@\s]+@[^@\s]+$/.test(args.email)) usage();
        if (await adapter.findOne({ model: "user", where: [{ field: "email", value: args.email }] })) {
          throw new Error(`${args.email} already exists`);
        }
        const password = args.google ? undefined : await askPassword();
        const hash = password ? await ctx.password.hash(password) : undefined;
        const now = new Date();
        await adapter.transaction(async (trx) => {
          const user = await trx.create<Record<string, unknown>, Row>({
            model: "user",
            data: {
              email: args.email,
              name: args.name ?? args.email!.split("@")[0],
              // Verified by the administrator adding it. Google sign-in also
              // needs Google to say the address is verified.
              emailVerified: true,
              createdAt: now,
              updatedAt: now,
            },
          });
          if (hash) {
            await trx.create({
              model: "account",
              data: {
                userId: user.id,
                accountId: user.id,
                providerId: "credential",
                password: hash,
                createdAt: now,
                updatedAt: now,
              },
            });
          }
        });
        console.log(`added ${args.email} (${args.google ? "Google sign-in only" : "password"})`);
        break;
      }
      case "remove": {
        if (!args.email) usage();
        const user = await adapter.findOne<Row>({ model: "user", where: [{ field: "email", value: args.email }] });
        if (!user) throw new Error(`${args.email} not found`);
        const byUser = [{ field: "userId", value: user.id }];
        await adapter.transaction(async (trx) => {
          for (const model of ["oauthAccessToken", "oauthRefreshToken", "oauthConsent", "session", "account"]) {
            await trx.deleteMany({ model, where: byUser });
          }
          await trx.delete({ model: "user", where: [{ field: "id", value: user.id }] });
        });
        console.log(
          `removed ${args.email}: sessions, consents and refresh tokens are gone; ` +
            "an access token already issued stops working when it expires (15 minutes by default)",
        );
        break;
      }
      case "list": {
        const users = await adapter.findMany<Row>({ model: "user", sortBy: { field: "createdAt", direction: "asc" } });
        for (const u of users) {
          const accounts = await adapter.findMany<Row>({ model: "account", where: [{ field: "userId", value: u.id }] });
          const methods = accounts.map((a) => (a.providerId === "credential" ? "password" : String(a.providerId)));
          console.log(`${String(u.email)}\t${methods.join(",") || "google (not yet linked)"}`);
        }
        if (users.length === 0) console.error("no users");
        break;
      }
      default:
        usage();
    }
  } finally {
    db.close();
  }
}

main().catch((err: unknown) => {
  console.error(`error: ${err instanceof Error ? err.message : String(err)}`);
  process.exit(1);
});
