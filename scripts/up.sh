#!/usr/bin/env bash
# Runs the authorization server (authserver/) and the MCP server with sign-in,
# each line of output prefixed with [auth] or [mcp]. Ctrl-C stops both.
# Run it through `make up`, which builds and migrates first.
#
# Settings (environment):
#   AUTH_PORT                default 3000
#   MCP_PORT                 default 8000
#   AUTH_URL                 default http://localhost:$AUTH_PORT
#   ALPACA_MCP_PUBLIC_URL    default http://localhost:$MCP_PORT/mcp
#   ALPACA_MCP_AUTH_ISSUER   default $AUTH_URL/api/auth
#   ALPACA_MCP_WEB_APPROVAL  approve orders on a web page (also read from .env)
#   SIGNIN=off               run the MCP server alone, without sign-in
# Alpaca keys come from .env in the repository root, as without sign-in.
set -euo pipefail

cd "$(dirname "$0")/.."

AUTH_PORT="${AUTH_PORT:-3000}"
MCP_PORT="${MCP_PORT:-8000}"
AUTH_URL="${AUTH_URL:-http://localhost:${AUTH_PORT}}"
PUBLIC_URL="${ALPACA_MCP_PUBLIC_URL:-http://localhost:${MCP_PORT}/mcp}"
ISSUER="${ALPACA_MCP_AUTH_ISSUER:-${AUTH_URL}/api/auth}"

mcp_args=(--transport streamable-http --port "$MCP_PORT")
if [[ -f .env ]]; then
  mcp_args+=(--env-file .env)
fi

# setting NAME prints a setting from the environment or, as the MCP server
# reads it, from .env.
setting() {
  if [[ -n "${!1+x}" ]]; then
    printf '%s' "${!1}"
  elif [[ -f .env ]]; then
    sed -n -E "s/^[[:space:]]*(export )?$1[[:space:]]*=[[:space:]]*//p" .env | head -n 1 |
      sed -E -e 's/[[:space:]]+#.*$//' -e 's/[[:space:]]+$//' -e "s/^\"(.*)\"$/\1/" -e "s/^'(.*)'$/\1/"
  fi
}
# The authorization server needs these two as well, to let the MCP server's
# approval pages sign people in. It gets nothing else from .env.
WEB_APPROVAL="$(setting ALPACA_MCP_WEB_APPROVAL)"
APPROVAL_URL="$(setting ALPACA_MCP_APPROVAL_URL)"

prefix() { awk -v p="$1" '{ print p $0; fflush() }'; }

# The PIDs are the servers' own (output goes through process substitution,
# not a pipeline), so killing them stops the servers.
pids=()
cleanup() {
  trap - INT TERM EXIT
  for pid in "${pids[@]}"; do
    kill "$pid" 2>/dev/null || true
  done
  wait 2>/dev/null || true
}
# Ctrl-C or kill is the normal way to stop: exit 0 then.
trap 'cleanup; exit 0' INT TERM
trap cleanup EXIT

if [[ "${SIGNIN:-}" == "off" ]]; then
  echo "Sign-in off: MCP server only, at http://localhost:${MCP_PORT}/mcp"
  # An empty --auth-issuer overrides one in the environment or .env.
  bin/alpaca-mcp-server "${mcp_args[@]}" --auth-issuer "" > >(prefix "[mcp]  ") 2>&1 &
  pids+=($!)
else
  # Run node directly rather than through npm, so the PID is the server's.
  (
    cd authserver
    export PORT="$AUTH_PORT" AUTH_URL MCP_RESOURCE_URL="$PUBLIC_URL"
    export ALPACA_MCP_WEB_APPROVAL="$WEB_APPROVAL" ALPACA_MCP_APPROVAL_URL="$APPROVAL_URL"
    exec node --import tsx src/server.ts
  ) > >(prefix "[auth] ") 2>&1 &
  pids+=($!)

  # Start the MCP server once the authorization server answers, so it finds
  # the signing keys at once (it would also cope without them for now).
  for _ in $(seq 1 30); do
    if curl -fs -o /dev/null "${AUTH_URL}/.well-known/oauth-authorization-server/api/auth" 2>/dev/null; then
      break
    fi
    kill -0 "${pids[0]}" 2>/dev/null || exit 1
    sleep 1
  done

  bin/alpaca-mcp-server "${mcp_args[@]}" --auth-issuer "$ISSUER" --public-url "$PUBLIC_URL" > >(prefix "[mcp]  ") 2>&1 &
  pids+=($!)

  echo "Sign-in on. MCP server: ${PUBLIC_URL}  Sign-in: ${AUTH_URL}/sign-in"
  echo "Add a user:  (cd authserver && npm run users -- add you@example.com)"
fi

# Stop everything when either server exits.
while true; do
  for pid in "${pids[@]}"; do
    if ! kill -0 "$pid" 2>/dev/null; then
      exit 1
    fi
  done
  sleep 1
done
