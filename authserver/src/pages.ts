// Server-rendered sign-in and consent pages, with a few lines of plain JS.
//
// Better Auth redirects to these pages with a signed copy of the
// authorization request in the query string. The pages send that signed
// query back as `oauth_query`, so after sign-in or consent Better Auth
// resumes the same authorization and answers with the URL to go to next.

const RESOURCE_NAME = "Alpaca MCP Server";

const scopeText: Record<string, string> = {
  alpaca: `Use the ${RESOURCE_NAME} with your access: read the trading account, market data and orders, and place, change or cancel orders (you confirm each order)`,
  offline_access: "Stay connected without asking you to sign in again (until you are removed)",
  openid: "Confirm who you are",
  profile: "See your name",
  email: "See your email address",
};

export function escapeHTML(s: string): string {
  return s.replace(/[&<>"']/g, (c) => `&#${c.charCodeAt(0)};`);
}

const style = `
  body { font: 16px/1.45 system-ui, sans-serif; background: #f5f5f4; color: #1c1917; margin: 0; }
  main { max-width: 26rem; margin: 4rem auto; background: #fff; padding: 2rem; border-radius: 12px;
         box-shadow: 0 1px 3px rgba(0,0,0,.12); }
  h1 { font-size: 1.3rem; margin: 0 0 1rem; }
  label { display: block; margin: .8rem 0 .3rem; font-weight: 600; }
  input { width: 100%; box-sizing: border-box; padding: .55rem; font: inherit; border: 1px solid #a8a29e; border-radius: 6px; }
  button { font: inherit; padding: .6rem 1rem; border-radius: 6px; border: 1px solid #1c1917; cursor: pointer; }
  .primary { background: #1c1917; color: #fff; }
  .row { display: flex; gap: .6rem; margin-top: 1.4rem; }
  .row button { flex: 1; }
  .error { color: #b91c1c; min-height: 1.4em; margin-top: .8rem; }
  .muted { color: #57534e; font-size: .9rem; }
  .client { display: flex; gap: .8rem; align-items: center; margin-bottom: 1rem; }
  .client img { width: 48px; height: 48px; border-radius: 8px; object-fit: contain; }
  ul { padding-left: 1.2rem; }
  hr { border: 0; border-top: 1px solid #e7e5e4; margin: 1.4rem 0; }
`;

// buildSignedOAuthQuery mirrors @better-auth/oauth-provider's client plugin:
// it keeps the signature and exactly the parameters it covers.
const signedQueryScript = `
  function signedQuery() {
    var params = new URLSearchParams(location.search);
    if (!params.has("sig")) return undefined;
    var names = params.getAll("ba_param");
    if (!names.length) return undefined;
    var out = new URLSearchParams();
    params.forEach(function (value, key) {
      if (key === "sig" || key === "ba_param" || names.indexOf(key) !== -1) out.append(key, value);
    });
    return out.toString();
  }
  async function post(path, body) {
    var res = await fetch(path, {
      method: "POST",
      headers: { "Content-Type": "application/json", "Accept": "application/json" },
      credentials: "same-origin",
      body: JSON.stringify(Object.assign({ oauth_query: signedQuery() }, body)),
    });
    var data = await res.json().catch(function () { return {}; });
    if (!res.ok) throw new Error(data.message || data.error_description || data.error || ("HTTP " + res.status));
    return data;
  }
  function go(data) {
    if (data && data.url) { location.href = data.url; return true; }
    return false;
  }
`;

function layout(title: string, body: string, script: string): string {
  return `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>${escapeHTML(title)} · ${RESOURCE_NAME}</title>
<style>${style}</style>
</head>
<body>
<main>
${body}
</main>
<script>${signedQueryScript}${script}</script>
</body>
</html>`;
}

export function signInPage(opts: { google: boolean }): string {
  const google = opts.google
    ? `<hr><button type="button" id="google" style="width:100%">Sign in with Google</button>`
    : "";
  return layout(
    "Sign in",
    `<h1>Sign in to the ${RESOURCE_NAME}</h1>
<p class="muted">Only people the administrator has added can sign in.</p>
<form id="form">
  <label for="email">Email</label>
  <input id="email" name="email" type="email" autocomplete="username" required>
  <label for="password">Password</label>
  <input id="password" name="password" type="password" autocomplete="current-password" required>
  <div class="row"><button class="primary" type="submit">Sign in</button></div>
</form>
${google}
<p class="error" id="error" role="alert"></p>`,
    `
  var errorEl = document.getElementById("error");
  if (!signedQuery()) errorEl.textContent = "Start from your MCP client: this page only continues a sign-in it began.";
  document.getElementById("form").addEventListener("submit", async function (e) {
    e.preventDefault();
    errorEl.textContent = "";
    try {
      var data = await post("/api/auth/sign-in/email", {
        email: document.getElementById("email").value,
        password: document.getElementById("password").value,
      });
      if (!go(data)) errorEl.textContent = "Signed in. You can close this page.";
    } catch (err) {
      errorEl.textContent = "Sign-in failed: " + err.message;
    }
  });
  var g = document.getElementById("google");
  if (g) g.addEventListener("click", async function () {
    errorEl.textContent = "";
    try {
      go(await post("/api/auth/sign-in/social", { provider: "google", callbackURL: "/", errorCallbackURL: "/sign-in" }));
    } catch (err) {
      errorEl.textContent = "Google sign-in failed: " + err.message;
    }
  });
  var err = new URLSearchParams(location.search).get("error");
  if (err) errorEl.textContent = "Sign-in refused: " + err.replace(/_/g, " ");
`,
  );
}

export interface ConsentInfo {
  clientId: string;
  name?: string;
  uri?: string;
  icon?: string;
  scopes: string[];
  known: boolean;
}

function safeHttpURL(s?: string): string | undefined {
  if (!s) return undefined;
  try {
    const u = new URL(s);
    return u.protocol === "https:" || u.protocol === "http:" ? u.toString() : undefined;
  } catch {
    return undefined;
  }
}

function hostOf(s: string): string {
  try {
    return new URL(s).host;
  } catch {
    return s;
  }
}

export function consentPage(info: ConsentInfo): string {
  const name = info.name ?? hostOf(info.clientId);
  const icon = safeHttpURL(info.icon);
  const uri = safeHttpURL(info.uri);
  const scopes = info.scopes.length ? info.scopes : ["alpaca"];
  const items = scopes
    .map((s) => `<li>${escapeHTML(scopeText[s] ?? s)}</li>`)
    .join("\n");
  return layout(
    "Allow access",
    `<div class="client">
  ${icon ? `<img src="${escapeHTML(icon)}" alt="" referrerpolicy="no-referrer">` : ""}
  <div>
    <h1 id="client-name">${escapeHTML(name)}</h1>
    <div class="muted">wants to use the <strong>${RESOURCE_NAME}</strong></div>
  </div>
</div>
<p class="muted">Client ID from <strong id="client-host">${escapeHTML(hostOf(info.clientId))}</strong>${
      uri ? ` · <a href="${escapeHTML(uri)}" rel="noreferrer noopener" target="_blank">${escapeHTML(hostOf(uri))}</a>` : ""
    }${info.known ? "" : " · not a known client"}</p>
<p>If you allow it, it can:</p>
<ul>
${items}
</ul>
<p class="muted">The name and logo come from the client's own metadata document. Only allow clients you started yourself.</p>
<div class="row">
  <button type="button" id="decline">Decline</button>
  <button type="button" class="primary" id="approve">Allow</button>
</div>
<p class="error" id="error" role="alert"></p>`,
    `
  var errorEl = document.getElementById("error");
  async function answer(accept) {
    errorEl.textContent = "";
    try {
      if (!go(await post("/api/auth/oauth2/consent", { accept: accept }))) errorEl.textContent = "Done. You can close this page.";
    } catch (err) {
      errorEl.textContent = "Could not send your answer: " + err.message;
    }
  }
  document.getElementById("approve").addEventListener("click", function () { answer(true); });
  document.getElementById("decline").addEventListener("click", function () { answer(false); });
`,
  );
}
