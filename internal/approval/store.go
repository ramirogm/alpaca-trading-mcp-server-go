package approval

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"sort"
	"sync"
	"time"
)

// TTL is how long a person has to decide and, once they approve, how long the
// approval stays usable.
const TTL = 5 * time.Minute

const (
	// keepAfterExpiry keeps finished requests readable for a while, so the
	// page can say what happened instead of "not found".
	keepAfterExpiry = 10 * time.Minute
	// maxPerUser bounds the open requests one person's clients can create.
	maxPerUser = 50
)

// Status is where a request stands.
type Status string

const (
	Pending   Status = "pending"
	Approved  Status = "approved"
	Rejected  Status = "rejected"
	Withdrawn Status = "withdrawn" // the client declined or dismissed the link
	Used      Status = "used"      // approved, and the tool has run
	Expired   Status = "expired"
)

// Key is what an approval is valid for: one exact call by one person through
// one client.
type Key struct {
	Tool     string
	ArgsHash string
	User     string
	Client   string
}

// Request is one tool call waiting for, or past, a person's decision.
type Request struct {
	Key
	ID   string
	Args map[string]any
	// Paper is false for a live account.
	Paper bool
	// Summary describes the call in plain words, as of CreatedAt.
	Summary string
	// Refresh describes the call again, with current prices. May be nil.
	Refresh   func(context.Context) string
	Status    Status
	CreatedAt time.Time
	// ExpiresAt is when a pending request can no longer be decided, or an
	// approved one no longer used.
	ExpiresAt time.Time
}

var (
	ErrNotFound = errors.New("no such approval request")
	ErrDecided  = errors.New("the request is no longer waiting for a decision")
	ErrTooMany  = errors.New("too many requests are already waiting for approval")
)

// Store holds approval requests in memory. A restart forgets them, which is
// safe: an order without a recorded approval is not sent.
type Store struct {
	now func() time.Time

	mu      sync.Mutex
	reqs    map[string]*entry
	closed  chan struct{}
	closing sync.Once
}

type entry struct {
	Request
	changed chan struct{} // closed when Status changes from Pending
}

// NewStore returns an empty store. now defaults to time.Now.
func NewStore(now func() time.Time) *Store {
	if now == nil {
		now = time.Now
	}
	return &Store{now: now, reqs: map[string]*entry{}, closed: make(chan struct{})}
}

// Close ends every Wait, so a shutdown is not held up by people deciding.
func (s *Store) Close() { s.closing.Do(func() { close(s.closed) }) }

// view is e as of now: a pending or approved request past its time is
// expired. The caller holds s.mu.
func (s *Store) view(e *entry) Request {
	r := e.Request
	if (r.Status == Pending || r.Status == Approved) && !s.now().Before(r.ExpiresAt) {
		r.Status = Expired
	}
	return r
}

// Open returns the request waiting for r.Key, creating it from r when there
// is none. Reusing it keeps an agent that repeats a call from filling the
// page with copies of it.
func (s *Store) Open(r Request) (Request, error) {
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return Request{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	open := 0
	for id, e := range s.reqs {
		if now.After(e.ExpiresAt.Add(keepAfterExpiry)) {
			delete(s.reqs, id)
			continue
		}
		if v := s.view(e); v.Status == Pending && v.User == r.User {
			if v.Key == r.Key {
				return v, nil
			}
			open++
		}
	}
	if open >= maxPerUser {
		return Request{}, ErrTooMany
	}
	r.ID = base64.RawURLEncoding.EncodeToString(raw)
	r.Status, r.CreatedAt, r.ExpiresAt = Pending, now, now.Add(TTL)
	s.reqs[r.ID] = &entry{Request: r, changed: make(chan struct{})}
	return r, nil
}

// Find returns the request with this ID if it is for exactly this call.
func (s *Store) Find(id string, k Key) (Request, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.reqs[id]; e != nil && e.Key == k {
		return s.view(e), true
	}
	return Request{}, false
}

// ClaimApproved uses up an approval for k and returns it. Each approval can be
// claimed once. id picks one request; empty means any for k.
func (s *Store) ClaimApproved(id string, k Key) (Request, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, e := range s.reqs {
		if e.Key == k && (id == "" || e.ID == id) && s.view(e).Status == Approved {
			e.Status = Used
			return e.Request, true
		}
	}
	return Request{}, false
}

// Withdraw ends a request whose client declined the link. An approval that
// was already given is withdrawn too.
func (s *Store) Withdraw(id string, k Key) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.reqs[id]; e != nil && e.Key == k && (e.Status == Pending || e.Status == Approved) {
		if e.Status == Pending {
			close(e.changed)
		}
		e.Status = Withdrawn
	}
}

// Get returns a request to the person whose call it is. To anyone else it
// does not exist.
func (s *Store) Get(id, user string) (Request, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.reqs[id]; e != nil && user != "" && e.User == user {
		return s.view(e), nil
	}
	return Request{}, ErrNotFound
}

// List returns user's requests that wait for a decision, oldest first.
func (s *Store) List(user string) []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Request
	for _, e := range s.reqs {
		if v := s.view(e); user != "" && v.User == user && v.Status == Pending {
			out = append(out, v)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.Before(out[j].CreatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// Decide records user's decision on a pending request. A decision is final.
func (s *Store) Decide(id, user string, approve bool) (Request, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.reqs[id]
	if e == nil || user == "" || e.User != user {
		return Request{}, ErrNotFound
	}
	if v := s.view(e); v.Status != Pending {
		return v, ErrDecided
	}
	e.Status = Rejected
	if approve {
		e.Status = Approved
		e.ExpiresAt = s.now().Add(TTL)
	}
	close(e.changed)
	return e.Request, nil
}

// Wait returns once the request is no longer pending, or after d, when ctx is
// done or when the store closes, whichever is first.
func (s *Store) Wait(ctx context.Context, id string, d time.Duration) {
	s.mu.Lock()
	e := s.reqs[id]
	s.mu.Unlock()
	if e == nil {
		return
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-e.changed:
	case <-t.C:
	case <-ctx.Done():
	case <-s.closed:
	}
}
