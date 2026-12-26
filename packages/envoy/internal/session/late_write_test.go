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

// If this test fails because it is brittle, delete it.
func TestALateSessionWriteIsRefusedOverADeleteMadeAfterItsRead(t *testing.T) {
	t.Parallel()
	client := setupNATS(t, bus.WithRequestWait(untilGiveUp(t)))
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

func TestASessionWriteRefusedOverAnotherWritersCreateAndDeleteIsMadeAgain(t *testing.T) {
	t.Parallel()
	for name, write := range map[string]func(ctx context.Context, reg *SessionRegistry, sessionID string) error{
		"a registration": func(ctx context.Context, reg *SessionRegistry, sessionID string) error {
			_, _, err := reg.PutWithin(ctx, sessionID, SessionEntry{MachineID: "example-host"}, nil)
			return err
		},
		"a role claim's refresh": func(ctx context.Context, reg *SessionRegistry, sessionID string) error {
			_, _, _, err := reg.PutClearingGap(ctx, sessionID, "example-host", true)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			reg := openBindingRegistry(t, setupNATS(t))
			const sessionID = "ses_overtaken_create"
			raw := reg.watcher.KV().Legacy()
			late := &lateSessionWrite{KeyValue: raw, key: sessionID, answers: make(chan error, entryWriteLosses), workers: make(chan uint64, entryWriteLosses), late: func() {
				if _, err := raw.Put(sessionID, []byte(`{"machine_id":"another-host"}`)); err != nil {
					t.Errorf("another writer stores %s: %v", sessionID, err)
				}
				if err := raw.Delete(sessionID); err != nil {
					t.Errorf("another writer deletes %s: %v", sessionID, err)
				}
			}}
			useKV(t, reg, late)

			err := write(testwait.Context(t), reg, sessionID)
			if refused := testwait.Receive(t, "the first write's answer", late.answers); !errors.Is(refused, natsgo.ErrKeyExists) {
				t.Fatalf("the first write of %s answered %v, want the bucket's refusal (nats.ErrKeyExists) over another writer's create and delete", sessionID, refused)
			}
			if err != nil {
				t.Fatalf("write %s after the refused write: %v", sessionID, err)
			}
			stored, err := raw.Get(sessionID)
			if err != nil {
				t.Fatalf("read %s from the bucket: %v", sessionID, err)
			}
			if entry, err := DecodeEntry(sessionID, stored.Value()); err != nil || entry.MachineID != "example-host" {
				t.Fatalf("the bucket holds %s for %s (%v), want this write's entry", stored.Value(), sessionID, err)
			}
		})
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
