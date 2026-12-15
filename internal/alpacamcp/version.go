// Package alpacamcp implements an MCP (Model Context Protocol) server for the
// Alpaca Trading and Market Data APIs. It is a Go port of
// https://github.com/alpacahq/alpaca-mcp-server.
//
// Most tools are generated at start-up from Alpaca's bundled OpenAPI specs
// (see toolsets.go and registry.go). Endpoints that are too complex for
// generation, such as order placement and historical market data, have
// hand-written tools (orders.go, marketdata.go). Every tool result is wrapped
// in a trust-boundary envelope (envelope.go) to mitigate prompt injection.
package alpacamcp

import "fmt"

// Version is the version of this Go port.
const Version = "0.1.0"

// UpstreamVersion is the version of alpacahq/alpaca-mcp-server whose tool
// surface this port mirrors.
const UpstreamVersion = "2.4.1"

// ServerName is the MCP implementation name reported to clients.
const ServerName = "Alpaca MCP Server"

// DefaultUserAgent is the User-Agent sent to Alpaca unless overridden with
// ALPACA_MCP_USER_AGENT. It keeps the upstream APCA-MCP-TRADING prefix so that
// Alpaca can attribute traffic to an MCP client.
func DefaultUserAgent() string {
	return fmt.Sprintf("APCA-MCP-TRADING/%s (go-port/%s)", UpstreamVersion, Version)
}
