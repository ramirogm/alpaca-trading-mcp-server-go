package alpacamcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// DefaultHTTPTimeout matches the upstream server's 30 second client timeout.
const DefaultHTTPTimeout = 30 * time.Second

// maxResponseBytes bounds how much of an API response is read into memory.
const maxResponseBytes = 64 << 20

// apiClient sends authenticated requests to one Alpaca API base URL.
type apiClient struct {
	baseURL string
	headers http.Header
	http    *http.Client
}

func newAPIClient(baseURL string, cfg Config, hc *http.Client) *apiClient {
	h := http.Header{}
	h.Set("APCA-API-KEY-ID", cfg.APIKey)
	h.Set("APCA-API-SECRET-KEY", cfg.SecretKey)
	if cfg.UserAgent != "" {
		h.Set("User-Agent", cfg.UserAgent)
	}
	return &apiClient{baseURL: strings.TrimRight(baseURL, "/"), headers: h, http: hc}
}

// apiResponse is a raw API response.
type apiResponse struct {
	Status int
	Body   []byte
}

// do sends a request. path must already be escaped. body, when non-nil, is
// sent as JSON.
func (c *apiClient) do(ctx context.Context, method, path string, query url.Values, body any, headers map[string]string) (*apiResponse, error) {
	u := c.baseURL + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("encoding request body: %w", err)
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return nil, err
	}
	for k, v := range c.headers {
		req.Header[k] = v
	}
	if c.headers.Get("User-Agent") == "" {
		// Opt out of Go's default User-Agent as well.
		req.Header["User-Agent"] = []string{""}
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return nil, fmt.Errorf("reading response: %w", err)
	}
	return &apiResponse{Status: resp.StatusCode, Body: data}, nil
}

// isTimeout reports whether err is a client-side timeout.
func isTimeout(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

// decodeJSON decodes data keeping numbers exact (as json.Number), so prices
// and quantities are passed through without float rounding.
func decodeJSON(data []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	if dec.More() {
		return nil, errors.New("trailing data after JSON value")
	}
	return v, nil
}

// successPayload converts a successful response into a tool payload. Objects
// are returned as is; other JSON values are wrapped as {"result": value}.
func successPayload(r *apiResponse) any {
	if len(bytes.TrimSpace(r.Body)) == 0 {
		return map[string]any{"success": true, "http_status": r.Status}
	}
	v, err := decodeJSON(r.Body)
	if err != nil {
		return map[string]any{"raw_response": string(r.Body), "http_status": r.Status}
	}
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return map[string]any{"result": v}
}

// errorDetail returns the API's error body, decoded when it is JSON.
func errorDetail(r *apiResponse) any {
	if v, err := decodeJSON(r.Body); err == nil {
		return v
	}
	return map[string]any{"raw": string(r.Body)}
}

// apiErrorPayload builds an error payload for a non-2xx response.
func apiErrorPayload(message string, r *apiResponse) map[string]any {
	return errorPayload(message, "http_status", r.Status, "detail", errorDetail(r))
}
