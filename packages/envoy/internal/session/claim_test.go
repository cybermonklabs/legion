package session

import (
	"context"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Session routes are keyed by session ID, but a harness can keep session state on shared disk, so
// several live processes can hold the same session at once: the process explicitly driving it,
// plus any process that merely has it loaded. Every such process heartbeats a claim, and the
// route follows whichever claim was written last.

func TestSessionRegistry_PutWritesTheLatestClaimThrough(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	reg, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1), WithSessionTTL(10*time.Minute))
	if err != nil {
		t.Fatalf("failed to open session registry: %v", err)
	}

	if err := reg.Put("ses_rehomed", SessionEntry{MachineID: "m", Dir: "/work/bystander"}); err != nil {
		t.Fatalf("bystander put failed: %v", err)
	}
	if err := reg.Put("ses_rehomed", SessionEntry{MachineID: "m", Dir: "/work/driver"}); err != nil {
		t.Fatalf("driver put failed: %v", err)
	}

	got, err := reg.Get("ses_rehomed")
	if err != nil {
		t.Fatalf("get failed: %v", err)
	}
	if got.Dir != "/work/driver" {
		t.Fatalf("expected the latest claim to take the route, got %+v", got)
	}
	if got.UpdatedAt == 0 {
		t.Fatalf("expected the write to stamp the entry with the moment of the claim, got %+v", got)
	}
}

// stampSeam is a session bucket handle (WithSessionBucketWrap) that runs a case's hooks around
// the next write through it, a put, create or update through the legacy handle or its jetstream
// twin: before just before that write is sent, and after once a write has landed. Each runs once.
type stampSeam struct {
	natsgo.KeyValue

	mu     sync.Mutex
	before func()
	after  func()
	writes int
}

func (s *stampSeam) wrap(kv bus.KeyValue) bus.KeyValue {
	s.KeyValue = kv.Legacy()
	return bus.NewKeyValue(s, watchHandleFor(s, kv.WatchHandle()), kv.Streams())
}

// arm sets the hooks for the next write and answers how many writes the seam has seen.
func (s *stampSeam) arm(before, after func()) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.before, s.after = before, after
	return s.writes
}

func (s *stampSeam) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.writes
}

func (s *stampSeam) write(call func() (uint64, error)) (uint64, error) {
	s.mu.Lock()
	before := s.before
	s.before = nil
	s.writes++
	s.mu.Unlock()
	if before != nil {
		before()
	}
	revision, err := call()
	if err != nil {
		return revision, err
	}
	s.mu.Lock()
	after := s.after
	s.after = nil
	s.mu.Unlock()
	if after != nil {
		after()
	}
	return revision, nil
}

func (s *stampSeam) Put(key string, value []byte) (uint64, error) {
	return s.write(func() (uint64, error) { return s.KeyValue.Put(key, value) })
}

func (s *stampSeam) Create(key string, value []byte) (uint64, error) {
	return s.write(func() (uint64, error) { return s.KeyValue.Create(key, value) })
}

func (s *stampSeam) Update(key string, value []byte, last uint64) (uint64, error) {
	return s.write(func() (uint64, error) { return s.KeyValue.Update(key, value, last) })
}

func (s *stampSeam) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return &stampSeamJS{KeyValue: inner, s: s}
}

// stampSeamJS is stampSeam's jetstream twin: its writes run the same hooks and count with the
// wrapper's.
type stampSeamJS struct {
	jetstream.KeyValue
	s *stampSeam
}

func (j *stampSeamJS) Put(ctx context.Context, key string, value []byte) (uint64, error) {
	return j.s.write(func() (uint64, error) { return j.KeyValue.Put(ctx, key, value) })
}

func (j *stampSeamJS) Create(ctx context.Context, key string, value []byte, opts ...jetstream.KVCreateOpt) (uint64, error) {
	return j.s.write(func() (uint64, error) { return j.KeyValue.Create(ctx, key, value, opts...) })
}

func (j *stampSeamJS) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	return j.s.write(func() (uint64, error) { return j.KeyValue.Update(ctx, key, value, revision) })
}

// A registration's write answers the registration time it stamped (PutWithin), and so does a role
// claim's refresh (PutClearingGap): the time the record its write left carries, which a role
// lookup judges the session by. cmd/listener stamps the renewal and the claim that follow in the
// same request with it. The registry's clock stands still but where a case moves it: a second
// after each write lands, so an answer read off the clock after the write differs from the stored
// time, and, where the first write is made to lose to a record stored just before it is sent, a
// second before the second pass, so the first pass's time differs from the stored time too.
// PutClearingGap's answer when every write loses is held by
// TestPutClearingGapThatLosesEveryWriteAnswersTheOwnRecordCarryingTheChange.
func TestTheRegistrationWritesAnswerTheTimeTheyStamped(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	now := clocktest.New(time.Date(2026, 11, 6, 9, 30, 0, 0, time.UTC))
	seam := &stampSeam{}
	wait := time.Duration(1 << 60)
	if end, bounded := testwait.GiveUpAt(t); bounded {
		wait = time.Until(end)
	}
	r, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1), WithSessionTTL(time.Minute), WithSessionClock(now.Now),
		WithSessionRequestWait(wait), WithSessionBucketWrap(seam.wrap))
	if err != nil {
		t.Fatalf("open session registry: %v", err)
	}
	t.Cleanup(r.StopWatch)
	ctx := testwait.Context(t)
	if err := r.WaitForCacheReady(ctx); err != nil {
		t.Fatalf("wait for the session cache: %v", err)
	}
	later := func() { now.Advance(time.Second) }
	// raced stores a record the server writes at sessionID's key, through a stream of its own and
	// so past the seam, and moves the clock a second.
	raced := func(sessionID string) func() {
		return func() {
			testnats.RepublishesKey(t, client.Conn, bus.SessionBucket, sessionID, forgedSessionBody(t, sessionID))
			later()
		}
	}
	answers := func(what, sessionID string, wantWrites int, before func(), write func() (int64, error)) {
		t.Helper()
		written := seam.arm(before, later)
		answered, err := write()
		if err != nil {
			t.Fatalf("%s of %s: %v", what, sessionID, err)
		}
		if writes := seam.count() - written; writes != wantWrites {
			t.Fatalf("%s of %s sent %d writes, want %d", what, sessionID, writes, wantWrites)
		}
		stored, found, err := r.StoredByWriter(ctx, sessionID)
		if err != nil || !found {
			t.Fatalf("read %s after %s: found=%t err=%v", sessionID, what, found, err)
		}
		if answered <= 0 || answered != stored.UpdatedAt {
			t.Fatalf("%s of %s answered the registration time %d, want the %d its record carries (the clock now reads %d)",
				what, sessionID, answered, stored.UpdatedAt, now.Now().UnixMilli())
		}
	}
	register := func(sessionID string) func() (int64, error) {
		return func() (int64, error) {
			_, updatedAt, err := r.PutWithin(ctx, sessionID, SessionEntry{MachineID: "edge-a", Projects: []string{"PRIV"}}, nil)
			return updatedAt, err
		}
	}
	refresh := func(sessionID string) func() (int64, error) {
		return func() (int64, error) {
			_, _, updatedAt, err := r.PutClearingGap(ctx, sessionID, "edge-a", true, []string{"PRIV"})
			return updatedAt, err
		}
	}

	const settled, contended = "ses_stamp_settled", "ses_stamp_contended"
	answers("the registration", settled, 1, nil, register(settled))
	answers("the claim's refresh", settled, 1, nil, refresh(settled))
	answers("the registration", contended, 1, nil, register(contended))
	answers("the registration whose first write lost", contended, 2, raced(contended), register(contended))
	answers("the claim's refresh whose first write lost", contended, 2, raced(contended), refresh(contended))
}
