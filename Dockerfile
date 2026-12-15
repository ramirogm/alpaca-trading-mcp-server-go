FROM golang:1.27 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/alpaca-mcp-server ./cmd/alpaca-mcp-server

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/alpaca-mcp-server /alpaca-mcp-server
# stdio by default; pass --transport streamable-http --host 0.0.0.0 --allowed-hosts ... for HTTP.
ENTRYPOINT ["/alpaca-mcp-server"]
