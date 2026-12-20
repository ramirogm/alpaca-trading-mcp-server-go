// The OAuth client of the MCP server's approval pages.
//
// With ALPACA_MCP_WEB_APPROVAL on, the MCP server shows a page where a person
// approves each order, and signs them in here to know who they are. That page
// is an ordinary OpenID Connect client: public, with PKCE and one exact
// redirect URI. It may only ask who the person is. Without the alpaca scope,
// it can never get a token that calls tools.

import type { Auth } from "./auth.ts";

export const APPROVAL_CLIENT_ID = "alpaca-mcp-approvals";

/**
 * Stores the client for the approval pages at approvalURL (an origin), or
 * disables it when approvalURL is undefined.
 */
export async function syncApprovalClient(auth: Auth, approvalURL: string | undefined): Promise<void> {
  const { adapter } = await auth.$context;
  const where = [{ field: "clientId", value: APPROVAL_CLIENT_ID }];
  const existing = await adapter.findOne<{ disabled?: boolean }>({ model: "oauthClient", where });
  if (!approvalURL) {
    if (existing && !existing.disabled) {
      await adapter.update({ model: "oauthClient", where, update: { disabled: true, updatedAt: new Date() } });
    }
    return;
  }
  const client = {
    name: "Alpaca MCP Server approvals",
    redirectUris: [`${approvalURL}/approvals/callback`],
    tokenEndpointAuthMethod: "none",
    grantTypes: ["authorization_code"],
    responseTypes: ["code"],
    // Better Auth lets only "native" clients use http, and only on loopback.
    applicationType: approvalURL.startsWith("https://") ? "web" : "native",
    requirePKCE: true,
    scopes: ["openid", "email"],
    // Part of the MCP server itself, so there is nothing to consent to.
    skipConsent: true,
    disabled: false,
    updatedAt: new Date(),
  };
  if (existing) {
    await adapter.update({ model: "oauthClient", where, update: client });
  } else {
    await adapter.create({
      model: "oauthClient",
      data: { ...client, clientId: APPROVAL_CLIENT_ID, createdAt: new Date() },
    });
  }
}
