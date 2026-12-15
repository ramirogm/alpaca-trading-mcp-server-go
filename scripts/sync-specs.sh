#!/bin/bash
# Downloads Alpaca's latest OpenAPI specs into the embedded specs directory.
set -euo pipefail
SPECS_DIR="$(cd "$(dirname "$0")/../internal/alpacamcp/specs" && pwd)"
curl -fsSL https://docs.alpaca.markets/openapi/trading-api.json -o "$SPECS_DIR/trading-api.json"
curl -fsSL https://docs.alpaca.markets/openapi/market-data-api.json -o "$SPECS_DIR/market-data-api.json"
echo "Specs updated. Review with 'git diff internal/alpacamcp/specs/' and run 'go test ./...'."
