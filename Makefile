.PHONY: build up test test-go test-authserver migrate authserver-deps

BIN := bin/alpaca-mcp-server

## build: build the MCP server into bin/
build:
	go build -o $(BIN) ./cmd/alpaca-mcp-server

## authserver-deps: install the authorization server's packages when needed
authserver-deps: authserver/node_modules/.package-lock.json

authserver/node_modules/.package-lock.json: authserver/package.json authserver/package-lock.json
	cd authserver && npm ci

## migrate: create or update the authorization server's SQLite tables
migrate: authserver-deps
	cd authserver && npm run migrate

## up: run the authorization server and the MCP server with sign-in
##     (SIGNIN=off runs the MCP server alone, without sign-in)
up: build
ifneq ($(SIGNIN),off)
up: migrate
endif
up:
	SIGNIN=$(SIGNIN) scripts/up.sh

## test: run all tests
test: test-go test-authserver

test-go:
	go test -race ./...

test-authserver: authserver-deps
	cd authserver && npm run typecheck && E2E_REQUIRE_GO=1 npm test
