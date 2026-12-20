package approval

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

var aliceKey = Key{Tool: "place_stock_order", ArgsHash: "h", User: "alice", Client: "c"}

func open(t *testing.T, s *Store, k Key) Request {
	t.Helper()
	r, err := s.Open(Request{Key: k})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestDecisionExpires(t *testing.T) {
	c := &clock{time.Unix(1000, 0)}
	s := NewStore(c.now)
	r := open(t, s, aliceKey)

	c.t = c.t.Add(TTL - time.Second)
	if _, err := s.Decide(r.ID, "alice", true); err != nil {
		t.Fatal(err)
	}
	// Approving at the last moment still leaves time to use it...
	c.t = c.t.Add(TTL - time.Second)
	if got, _ := s.Get(r.ID, "alice"); got.Status != Approved {
		t.Fatalf("status %s, want approved", got.Status)
	}
	// ...but not forever.
	c.t = c.t.Add(time.Second)
	if _, ok := s.ClaimApproved(r.ID, aliceKey); ok {
		t.Fatal("claimed an expired approval")
	}

	late := open(t, s, aliceKey)
	c.t = c.t.Add(TTL)
	if got, err := s.Decide(late.ID, "alice", true); !errors.Is(err, ErrDecided) || got.Status != Expired {
		t.Fatalf("deciding late: %v %v", got.Status, err)
	}
	if len(s.List("alice")) != 0 {
		t.Error("expired request still listed")
	}
	c.t = c.t.Add(keepAfterExpiry + time.Second)
	open(t, s, aliceKey)
	if len(s.reqs) != 1 {
		t.Errorf("%d requests kept, want old ones forgotten", len(s.reqs))
	}
}

func TestDecisionIsFinalAndPersonal(t *testing.T) {
	s := NewStore(nil)
	r := open(t, s, aliceKey)
	for _, user := range []string{"bob", ""} {
		if _, err := s.Decide(r.ID, user, true); !errors.Is(err, ErrNotFound) {
			t.Errorf("Decide by %q: %v", user, err)
		}
		if _, err := s.Get(r.ID, user); !errors.Is(err, ErrNotFound) {
			t.Errorf("Get by %q: %v", user, err)
		}
	}
	if _, err := s.Decide(r.ID, "alice", false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Decide(r.ID, "alice", true); !errors.Is(err, ErrDecided) {
		t.Errorf("a rejected request was approved afterwards: %v", err)
	}
	if _, ok := s.ClaimApproved("", aliceKey); ok {
		t.Error("claimed a rejected request")
	}
}

func TestApprovalClaimedOnce(t *testing.T) {
	s := NewStore(nil)
	r := open(t, s, aliceKey)
	if _, err := s.Decide(r.ID, "alice", true); err != nil {
		t.Fatal(err)
	}
	var claimed atomic.Int32
	var wg sync.WaitGroup
	for range 50 {
		wg.Go(func() {
			if _, ok := s.ClaimApproved("", aliceKey); ok {
				claimed.Add(1)
			}
		})
	}
	wg.Wait()
	if claimed.Load() != 1 {
		t.Fatalf("claimed %d times, want once", claimed.Load())
	}
}

func TestOpenReusesAndLimits(t *testing.T) {
	s := NewStore(nil)
	a := open(t, s, aliceKey)
	if b := open(t, s, aliceKey); b.ID != a.ID {
		t.Error("the same call was recorded twice")
	}
	for i := 1; i < maxPerUser; i++ {
		k := aliceKey
		k.ArgsHash = fmt.Sprint(i)
		open(t, s, k)
	}
	k := aliceKey
	k.ArgsHash = "one too many"
	if _, err := s.Open(Request{Key: k}); !errors.Is(err, ErrTooMany) {
		t.Errorf("Open over the limit: %v", err)
	}
	k.User = "bob" // others are not affected
	open(t, s, k)
}

func TestCloseEndsWait(t *testing.T) {
	s := NewStore(nil)
	r := open(t, s, aliceKey)
	done := make(chan struct{})
	go func() { s.Wait(context.Background(), r.ID, time.Hour); close(done) }()
	s.Close()
	s.Close()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Wait did not end")
	}
}
