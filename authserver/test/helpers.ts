// Helpers for the end-to-end test: free ports, child processes, a cookie
// jar, PKCE and a tiny MCP-over-HTTP client.

import { spawn } from "node:child_process";
import type { ChildProcess } from "node:child_process";
import { createHash, randomBytes } from "node:crypto";
import { createServer } from "node:net";

export async function freePort(): Promise<number> {
  return new Promise((resolve, reject) => {
    const srv = createServer();
    srv.unref();
    srv.on("error", reject);
    srv.listen(0, "127.0.0.1", () => {
      const addr = srv.address();
      const port = typeof addr === "object" && addr ? addr.port : 0;
      srv.close(() => resolve(port));
    });
  });
}

/** A child process whose output is collected. */
export class Proc {
  readonly child: ChildProcess;
  output = "";
  private exited: Promise<number | null>;

  constructor(cmd: string, args: string[], opts: { env: NodeJS.ProcessEnv; cwd: string; input?: string }) {
    this.child = spawn(cmd, args, { env: opts.env, cwd: opts.cwd, stdio: ["pipe", "pipe", "pipe"] });
    this.child.stdout!.on("data", (d) => (this.output += d));
    this.child.stderr!.on("data", (d) => (this.output += d));
    if (opts.input !== undefined) this.child.stdin!.end(opts.input);
    else this.child.stdin!.end();
    this.exited = new Promise((resolve) => this.child.on("exit", (code) => resolve(code)));
  }

  wait(): Promise<number | null> {
    return this.exited;
  }

  async waitFor(re: RegExp, timeoutMs = 20000): Promise<void> {
    const deadline = Date.now() + timeoutMs;
    while (!re.test(this.output)) {
      if (this.child.exitCode !== null) throw new Error(`process exited (${this.child.exitCode}):\n${this.output}`);
      if (Date.now() > deadline) throw new Error(`timed out waiting for ${re}:\n${this.output}`);
      await new Promise((r) => setTimeout(r, 50));
    }
  }

  stop(): Promise<number | null> {
    if (this.child.exitCode === null && this.child.signalCode === null) this.child.kill("SIGTERM");
    return this.exited;
  }
}

/** Runs a command to completion. */
export async function run(
  cmd: string,
  args: string[],
  opts: { env: NodeJS.ProcessEnv; cwd: string; input?: string },
): Promise<{ code: number | null; output: string }> {
  const p = new Proc(cmd, args, opts);
  const code = await p.wait();
  return { code, output: p.output };
}

export class CookieJar {
  private cookies = new Map<string, string>();

  store(res: Response): void {
    for (const c of res.headers.getSetCookie()) {
      const [pair, ...attrs] = c.split(";");
      const eq = pair.indexOf("=");
      const name = pair.slice(0, eq).trim();
      const value = pair.slice(eq + 1).trim();
      const expired = attrs.some((a) => /^\s*max-age=0\s*$/i.test(a)) || value === "";
      if (expired) this.cookies.delete(name);
      else this.cookies.set(name, value);
    }
  }

  header(): string {
    return [...this.cookies].map(([k, v]) => `${k}=${v}`).join("; ");
  }
}

export function pkce(): { verifier: string; challenge: string } {
  const verifier = randomBytes(32).toString("base64url");
  const challenge = createHash("sha256").update(verifier).digest("base64url");
  return { verifier, challenge };
}

/** Decodes a JWT's header and payload without checking it. */
export function decodeJWT(token: string): { header: Record<string, unknown>; payload: Record<string, unknown> } {
  const [h, p] = token.split(".");
  return {
    header: JSON.parse(Buffer.from(h, "base64url").toString()),
    payload: JSON.parse(Buffer.from(p, "base64url").toString()),
  };
}

/** Reads a JSON-RPC response from a JSON or SSE body. */
async function readRPC(res: Response): Promise<any> {
  const text = await res.text();
  if ((res.headers.get("content-type") ?? "").includes("text/event-stream")) {
    for (const line of text.split("\n")) {
      if (line.startsWith("data:")) {
        const msg = JSON.parse(line.slice(5));
        if ("result" in msg || "error" in msg) return msg;
      }
    }
    throw new Error(`no JSON-RPC response in stream: ${text}`);
  }
  return text ? JSON.parse(text) : undefined;
}

/** A minimal streamable-HTTP MCP client speaking protocol 2025-11-25. */
export class MCPClient {
  private session = "";
  private nextID = 1;

  constructor(
    private url: string,
    private token: string,
  ) {}

  async post(body: unknown): Promise<Response> {
    const headers: Record<string, string> = {
      "Content-Type": "application/json",
      Accept: "application/json, text/event-stream",
      Authorization: `Bearer ${this.token}`,
    };
    if (this.session) {
      headers["Mcp-Session-Id"] = this.session;
      headers["MCP-Protocol-Version"] = "2025-11-25";
    }
    return fetch(this.url, { method: "POST", headers, body: JSON.stringify(body) });
  }

  async request(method: string, params: unknown): Promise<any> {
    const res = await this.post({ jsonrpc: "2.0", id: this.nextID++, method, params });
    if (res.status !== 200) throw new Error(`${method}: HTTP ${res.status}: ${await res.text()}`);
    const sid = res.headers.get("mcp-session-id");
    if (sid) this.session = sid;
    return readRPC(res);
  }

  async initialize(): Promise<void> {
    await this.request("initialize", {
      protocolVersion: "2025-11-25",
      capabilities: {},
      clientInfo: { name: "authserver-e2e", version: "0" },
    });
    const res = await this.post({ jsonrpc: "2.0", method: "notifications/initialized" });
    await res.body?.cancel();
  }
}
