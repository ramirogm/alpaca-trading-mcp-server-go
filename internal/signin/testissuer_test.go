package signin

import (
	"context"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/ramirogm/alpaca-trading-mcp-server-go/internal/signin/signintest"
)

// lockedBuffer is a log destination safe for concurrent writes.
type lockedBuffer struct {
	mu sync.Mutex
	b  []byte
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.b = append(l.b, p...)
	return len(p), nil
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return string(l.b)
}

func newTestAuth(t *testing.T, iss *signintest.Issuer, resource string, logs io.Writer) *Auth {
	t.Helper()
	if logs == nil {
		logs = io.Discard
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	a, err := New(ctx, Config{
		Issuer:    iss.IssuerURL(),
		Resource:  resource,
		Logger:    slog.New(slog.NewTextHandler(logs, nil)),
		jwksLimit: 10 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	return a
}
