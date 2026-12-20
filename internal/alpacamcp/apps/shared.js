"use strict";
// A small MCP Apps client (io.modelcontextprotocol/ui, 2026-01-26): JSON-RPC
// with the host over postMessage. Everything shown goes through textContent,
// because API data is not trusted as markup.

const $ = (id) => document.getElementById(id);

function el(tag, attrs = {}, ...children) {
  const e = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs)) {
    if (k === "class") e.className = v;
    else if (k.startsWith("on")) e.addEventListener(k.slice(2), v);
    else if (v !== undefined && v !== false) e.setAttribute(k, v === true ? "" : v);
  }
  e.append(...children.filter((c) => c !== undefined && c !== null).map(toNode));
  return e;
}
const toNode = (c) => (c instanceof Node ? c : document.createTextNode(String(c)));

// --- numbers ---

const num = (v) => (v === null || v === undefined || v === "" || !Number.isFinite(Number(v)) ? null : Number(v));
const fixed = (v, digits = 2) =>
  num(v) === null ? "–" : num(v).toLocaleString("en-US", { minimumFractionDigits: digits, maximumFractionDigits: digits });
const money = (v, digits = 2) => {
  const n = num(v);
  return n === null ? "–" : (n < 0 ? "−$" : "$") + fixed(Math.abs(n), digits);
};
const signed = (v, format) => {
  const n = num(v);
  return n === null ? "–" : (n > 0 ? "+" : n < 0 ? "−" : "") + format(Math.abs(n));
};
const percent = (fraction, digits = 2) => (num(fraction) === null ? "–" : fixed(num(fraction) * 100, digits) + "%");
const direction = (v) => (num(v) > 0 ? "up" : num(v) < 0 ? "down" : "");

// --- host ---

const host = (() => {
  const pending = new Map();
  let nextId = 1;
  let capabilities = null;
  let onResult = () => {};

  const post = (m) => window.parent.postMessage({ jsonrpc: "2.0", ...m }, "*");
  const notify = (method, params = {}) => post({ method, params });

  function request(method, params, timeout = 60000) {
    const id = nextId++;
    return new Promise((resolve, reject) => {
      const timer = setTimeout(() => {
        pending.delete(id);
        reject(new Error("Your app did not answer."));
      }, timeout);
      pending.set(id, { resolve, reject, timer });
      post({ id, method, params });
    });
  }

  function applyContext(c) {
    if (!c) return;
    const root = document.documentElement;
    if (c.theme === "light" || c.theme === "dark") root.style.colorScheme = c.theme;
    for (const [k, v] of Object.entries(c.styles?.variables ?? {})) {
      if (k.startsWith("--") && typeof v === "string") root.style.setProperty(k, v);
    }
  }

  window.addEventListener("message", (event) => {
    const m = event.data;
    if (event.source !== window.parent || !m || m.jsonrpc !== "2.0") return;
    if (m.method === undefined) {
      const p = pending.get(m.id);
      if (!p) return;
      pending.delete(m.id);
      clearTimeout(p.timer);
      if (m.error) p.reject(new Error(m.error.message || "Your app refused the request."));
      else p.resolve(m.result ?? {});
      return;
    }
    if (m.id !== undefined) {
      if (m.method === "ping" || m.method === "ui/resource-teardown") post({ id: m.id, result: {} });
      else post({ id: m.id, error: { code: -32601, message: "Method not found" } });
      return;
    }
    if (m.method === "ui/notifications/tool-result") onResult(() => payload(m.params));
    else if (m.method === "ui/notifications/tool-cancelled") onResult(() => { throw new Error("The request was cancelled."); });
    else if (m.method === "ui/notifications/host-context-changed") applyContext(m.params);
  });

  // payload returns the data inside the server's envelope, or throws the
  // error the tool reported.
  function payload(result) {
    let env = result?.structuredContent;
    if (!env) {
      const t = result?.content?.find((c) => c.type === "text")?.text;
      try { env = JSON.parse(t); } catch { throw new Error(t || "The result is empty."); }
    }
    const data = env.data ?? env;
    if (result.isError || data.error) {
      const reason = data.error?.detail?.message;
      throw new Error((data.error?.message || "The request failed.") + (typeof reason === "string" ? " (" + reason + ")" : ""));
    }
    return data;
  }

  return {
    // start connects to the host. handler gets a function that returns the
    // data of the tool call this view belongs to, or throws its error.
    async start(name, handler) {
      onResult = handler;
      const r = await request("ui/initialize", {
        protocolVersion: "2026-01-26",
        appInfo: { name, version: "1" },
        appCapabilities: { availableDisplayModes: ["inline", "fullscreen"] },
      }, 10000);
      capabilities = r.hostCapabilities ?? {};
      applyContext(r.hostContext);
      notify("ui/notifications/initialized");
      let last = 0;
      new ResizeObserver(() => {
        const height = Math.ceil(document.documentElement.getBoundingClientRect().height);
        if (height !== last) {
          last = height;
          notify("ui/notifications/size-changed", { width: document.documentElement.clientWidth, height });
        }
      }).observe(document.documentElement);
    },
    async call(name, args) {
      if (!capabilities?.serverTools) throw new Error("Your app does not let this view load data.");
      return payload(await request("tools/call", { name, arguments: args }));
    },
    // note tells the model something for its next turn, without a message.
    note(text) {
      request("ui/update-model-context", { content: [{ type: "text", text }] }).catch(() => {});
    },
    async say(text) {
      const r = await request("ui/message", { role: "user", content: [{ type: "text", text }] });
      if (r.isError) throw new Error("Your app did not accept the message.");
    },
  };
})();

function showError(err) {
  $("error").textContent = err ? err.message : "";
  $("error").hidden = !err;
}
const notInClient = () => {
  $("loading").hidden = true;
  showError(new Error("This view works inside an MCP client that supports MCP Apps."));
};
