package session

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// lateSessionWrite runs late, once, before the first write of key through it (Put, Create or
// Update) reaches the bucket - what another writer does between a registration's read and its
// write - and sends on answers what the bucket answered each write of key, so a write its caller
// abandoned is seen too. Each write of key first sends the id of the goroutine it runs on to
// workers (goroutinetest.ID), so a test can wait until every goroutine that wrote key has returned
// before it counts the writes. late's own writes go through the raw handle and are not hooked.
// Create is hooked whole: nats.go's Create updates through its own handle, not through this one.
type lateSessionWrite struct {
	natsgo.KeyValue

	key     string
	late    func()
	writes  atomic.Int32
	answers chan error
	workers chan uint64
}

func (kv *lateSessionWrite) Put(key string, value []byte) (uint64, error) {
	return kv.wrote(key, func() (uint64, error) { return kv.KeyValue.Put(key, value) })
}

func (kv *lateSessionWrite) Create(key string, value []byte) (uint64, error) {
	return kv.wrote(key, func() (uint64, error) { return kv.KeyValue.Create(key, value) })
}

func (kv *lateSessionWrite) Update(key string, value []byte, revision uint64) (uint64, error) {
	return kv.wrote(key, func() (uint64, error) { return kv.KeyValue.Update(key, value, revision) })
}

func (kv *lateSessionWrite) wrote(key string, write func() (uint64, error)) (uint64, error) {
	if key != kv.key {
		return write()
	}
	kv.workers <- goroutinetest.ID()
	if kv.writes.Add(1) == 1 {
		kv.late()
	}
	revision, err := write()
	kv.answers <- err
	return revision, err
}

// A registration's write of a session the bucket held no entry for, which its caller abandons
// (the request it answers ended: bus.BoundedOn) and which another writer's entry and its delete
// (a deregistration, a reap) overtake before it lands, is refused over that delete and writes
// nothing more, so the delete stands. The caller's retry reads the bucket again and writes its
// entry over the delete it then reads (write, readStored): each write lands only over the very
// entry its own read found.
//
// The row's write is one its caller abandons: a write its caller waits for, once refused, reads the
// delete and writes its entry over it itself (write), so it cannot show the refusal.
func TestALateSessionWriteIsRefusedOverADeleteMadeAfterItsRead(t *testing.T) {
	t.Parallel()
	// The registrations wait until the test's give-up (untilGiveUp) rather than the 10 s defaults a
	// loaded runner can pass: each read on the registry's handle (WithSessionRequestWait), and,
	// through the client (bus.WithRequestWait), the delete-marker read a registration makes where
	// the key holds no value and each write's acknowledgement.
	client := setupNATS(t, bus.WithRequestWait(untilGiveUp(t)))
	// No expiry: a write that landed over the delete must still be in the bucket when this test
	// reads it, however late.
	reg, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1), WithSessionTTL(0), WithSessionRequestWait(untilGiveUp(t)))
	if err != nil {
		t.Fatalf("open the session registry: %v", err)
	}
	const sessionID = "ses_late_entry"
	raw := reg.watcher.KV().Legacy()
	ctx, abandon := context.WithCancel(context.Background())
	defer abandon()
	abandoned := make(chan struct{})
	late := &lateSessionWrite{KeyValue: raw, key: sessionID, answers: make(chan error, 2*entryWriteLosses), workers: make(chan uint64, 2*entryWriteLosses), late: func() {
		abandon()
		<-abandoned
		if _, err := raw.Put(sessionID, []byte(`{"machine_id":"another-host"}`)); err != nil {
			t.Errorf("another writer stores %s: %v", sessionID, err)
		}
		if err := raw.Delete(sessionID); err != nil {
			t.Errorf("another writer deletes %s: %v", sessionID, err)
		}
	}}
	useKV(t, reg, late)

	_, _, err = reg.PutWithin(ctx, sessionID, SessionEntry{MachineID: "example-host", Dir: "/late"}, nil)
	close(abandoned)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("register %s answered %v, want its caller's end (context.Canceled): the row needs a write its caller abandoned before it reached the bucket", sessionID, err)
	}
	if err := testwait.Receive(t, "the abandoned write to reach the bucket after another writer's entry and delete", late.answers); !errors.Is(err, natsgo.ErrKeyExists) {
		t.Fatalf("the abandoned write planned on no entry answered %v after another writer's entry and delete, want the bucket's refusal (nats.ErrKeyExists): it landed over the delete made after its read", err)
	}
	// The caller gave up on the write, not the goroutine that sent it: until that goroutine returns
	// it can write again after the refusal, however late. So the writes are counted only once every
	// goroutine that wrote the key has returned.
	var workers []uint64
	recorded := func() {
		for {
			select {
			case id := <-late.workers:
				if !slices.Contains(workers, id) {
					workers = append(workers, id)
				}
			default:
				return
			}
		}
	}
	recorded()
	if len(workers) == 0 {
		t.Fatalf("the abandoned write of %s answered with no goroutine of it recorded: the test cannot wait for it to return", sessionID)
	}
	testwait.Until(t, "each goroutine that wrote "+sessionID+" to return", func() ([]uint64, bool) {
		recorded()
		live := slices.DeleteFunc(slices.Clone(workers), func(id uint64) bool { return !goroutinetest.Live(id) })
		return live, len(live) == 0
	})
	select {
	case err := <-late.answers:
		t.Fatalf("the abandoned write of %s, refused, wrote again (answered %v): it landed over the delete made after its read", sessionID, err)
	default:
	}
	if writes := late.writes.Load(); writes != 1 {
		t.Fatalf("%d writes of %s reached the bucket by the time each goroutine that wrote it had returned, want the abandoned write alone", writes, sessionID)
	}
	// The wait above knows only the goroutines that had written when it ended, so it cannot see a
	// replay forked onto another goroutine. This wait is the test's subject: it sees a write made
	// again within 500 ms of the refusal from any goroutine, and such a write follows two reads of a
	// local bucket, well inside it.
	select {
	case err := <-late.answers:
		t.Fatalf("the abandoned write of %s, refused, wrote again (answered %v): it landed over the delete made after its read", sessionID, err)
	case <-time.After(500 * time.Millisecond):
	}
	if stored, err := raw.Get(sessionID); err == nil {
		t.Fatalf("the bucket holds %s for %s at revision %d after the abandoned write, want the delete made after its read", stored.Value(), sessionID, stored.Revision())
	} else if !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("read %s after the abandoned write: %v", sessionID, err)
	}

	if err := reg.Put(sessionID, SessionEntry{MachineID: "example-host", Dir: "/late"}); err != nil {
		t.Fatalf("register %s again over the delete: %v", sessionID, err)
	}
	stored, err := raw.Get(sessionID)
	if err != nil {
		t.Fatalf("the bucket holds no entry of %s after the registration made again over the delete: %v", sessionID, err)
	}
	entry, err := DecodeEntry(sessionID, stored.Value())
	if err != nil || entry.MachineID != "example-host" {
		t.Fatalf("the bucket holds %s for %s (%v), want the registration's own entry", stored.Value(), sessionID, err)
	}
}

// OnChange runs inside the successful write's return path. Its callback writes a later entry
// before the first PutWithin can return. The first call must return its own Update revision, not
// the later revision a cache lookup would find; a subsequent delete must report its marker's
// revision even though GetRevision finds no entry.
func TestPutWithinReturnsItsOwnRevisionWhenALaterWriteOvertakesItsReturn(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	reg, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1), WithSessionTTL(0))
	if err != nil {
		t.Fatalf("open the session registry: %v", err)
	}
	t.Cleanup(reg.StopWatch)
	if err := reg.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("wait for the session cache: %v", err)
	}
	// Only the write-through callback runs below, so the second write happens synchronously
	// before the first call returns, not on a watcher goroutine.
	reg.StopWatch()
	const sessionID = "ses_exact_write_revision"
	if _, revision, err := reg.GetRevision(sessionID); !errors.Is(err, natsgo.ErrKeyNotFound) || revision != 0 {
		t.Fatalf("an unseen entry has revision %d, error %v; want 0, ErrKeyNotFound", revision, err)
	}
	var first, later uint64
	var callbackErr error
	stop := reg.OnChange(func(change Change) {
		if change.SessionID != sessionID || change.Entry == nil || change.Entry.Title != "first" {
			return
		}
		_, first, callbackErr = reg.GetRevision(sessionID)
		if callbackErr == nil {
			later, _, callbackErr = reg.PutWithin(testwait.Context(t), sessionID, SessionEntry{MachineID: "second-machine", Title: "second"}, nil)
		}
	})
	t.Cleanup(stop)
	written, _, err := reg.PutWithin(testwait.Context(t), sessionID, SessionEntry{MachineID: "first-machine", Title: "first"}, nil)
	if err != nil || callbackErr != nil || written == 0 || written != first || later <= written {
		t.Fatalf("first call returned %d (%v), its callback read %d and wrote %d (%v); want its own nonzero revision before the later write", written, err, first, later, callbackErr)
	}
	entry, revision, err := reg.GetRevision(sessionID)
	if err != nil || revision != later || entry.Title != "second" {
		t.Fatalf("cache entry %+v, revision %d, error %v; want the later write at %d", entry, revision, err, later)
	}
	if err := reg.Delete(testwait.Context(t), sessionID); err != nil {
		t.Fatalf("delete the later entry: %v", err)
	}
	if _, revision, err := reg.GetRevision(sessionID); !errors.Is(err, natsgo.ErrKeyNotFound) || revision <= later {
		t.Fatalf("deleted entry has revision %d, error %v; want its marker after %d, ErrKeyNotFound", revision, err, later)
	}
	if revision, _, err := reg.PutWithin(testwait.Context(t), sessionID, SessionEntry{}, nil); err == nil || revision != 0 {
		t.Fatalf("failed write returned revision %d, error %v; want 0 and an error", revision, err)
	}
}
