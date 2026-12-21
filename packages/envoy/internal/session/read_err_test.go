package session

import (
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/kvwatch/kvwatchtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The registry's ReadErr is its watcher's: once every read of the session bucket for longer than
// the copy's stale bound has failed to read the newest record of its keys, ReadErr says so. Ping
// reads only the bucket's stream and the watcher's terminal error, and both stay healthy
// throughout.
func TestReadErrReportsSessionReadsThatCannotReadTheirNewestRecord(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	reg, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1), WithSessionTTL(10*time.Second))
	if err != nil {
		t.Fatalf("open the session registry: %v", err)
	}
	t.Cleanup(reg.StopWatch)
	if err := reg.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("wait for the session cache: %v", err)
	}
	// A row the bucket does not hold, as a delete the copy missed leaves one.
	value, err := json.Marshal(SessionEntry{MachineID: "test-machine", UpdatedAt: time.Now().UnixMilli()})
	if err != nil {
		t.Fatalf("encode the row: %v", err)
	}
	sessionCache{reg}.Apply(kvwatch.Entry{Key: "ses_held_by_the_copy", Value: value, Revision: 1, Created: time.Now(), Op: kvwatch.OpPut}, kvwatch.Read{})

	// The registry's watcher is replaced by one whose reads cannot read the newest record of their
	// keys from the stream's leader (leaderUnread).
	kv := reg.watcher.KV()
	reg.watcher.Stop()
	unread := newLeaderUnread(t, kv)
	replacement := kvwatch.New("session registry", unread.handle, sessionCache{reg}, unread.options()...)
	reg.mu.Lock()
	reg.watcher = replacement
	reg.mu.Unlock()
	replacement.Start()
	unread.failed(t, kv, "ses_in_the_window", value)

	if err := reg.ReadErr(); err != nil {
		t.Fatalf("ReadErr after the first failed read = %v, want nil within the stale bound", err)
	}
	if err := reg.Ping(); err != nil {
		t.Fatalf("Ping after the first failed read = %v, want nil: the bucket's stream answers", err)
	}
	unread.advance(2*time.Minute + time.Second)
	if err := reg.ReadErr(); !errors.Is(err, kvwatch.ErrReadIncomplete) || !errors.Is(err, natsgo.ErrConnectionClosed) {
		t.Fatalf("ReadErr past the 2m stale bound = %v, want %v wrapping %v", err, kvwatch.ErrReadIncomplete, natsgo.ErrConnectionClosed)
	}
	if err := reg.Ping(); err != nil {
		t.Fatalf("Ping past the stale bound = %v, want nil: only ReadErr reports the failed reads", err)
	}
}

// The known-session store's reads that fail to read the newest record of their keys are reported
// too, by its own ReadErr, which names the store's watcher and its bucket: it is none of the
// listener's caches, so the listener reads this one to report them.
func TestKnownSessionsReadErrReportsReadsThatCannotReadTheirNewestRecord(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	known, err := OpenKnownSessions(t.Context(), client.Conn, WithKnownSessionReplicas(1))
	if err != nil {
		t.Fatalf("open the known-session store: %v", err)
	}
	t.Cleanup(known.StopWatch)
	if err := known.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("wait for the known-session cache: %v", err)
	}
	if err := known.ReadErr(); err != nil {
		t.Fatalf("ReadErr of an open store = %v, want nil", err)
	}

	// The store's watcher is replaced by one whose reads cannot read the newest record of their
	// keys from the stream's leader (leaderUnread).
	kv := known.watch().KV()
	known.watch().Stop()
	unread := newLeaderUnread(t, kv)
	replacement := kvwatch.New("known session store", unread.handle, knownCache{known}, unread.options()...)
	known.openMu.Lock()
	known.watcher = replacement
	known.openMu.Unlock()
	replacement.Start()
	unread.failed(t, kv, "ses_in_the_window", []byte("{}"))

	if err := known.ReadErr(); err != nil {
		t.Fatalf("ReadErr after the first failed read = %v, want nil within the stale bound", err)
	}
	unread.advance(2*time.Minute + time.Second)
	err = known.ReadErr()
	want := "known session store (KV bucket " + bus.KnownSessionBucket + "): "
	if !errors.Is(err, kvwatch.ErrReadIncomplete) || !errors.Is(err, natsgo.ErrConnectionClosed) || !strings.HasPrefix(err.Error(), want) {
		t.Fatalf("ReadErr past the 2m stale bound = %v, want %v under %q wrapping %v", err, kvwatch.ErrReadIncomplete, want, natsgo.ErrConnectionClosed)
	}
	var nothing *KnownSessions
	if err := nothing.ReadErr(); err != nil {
		t.Fatalf("ReadErr of a nil store = %v, want nil", err)
	}
}

// leaderUnread holds a watcher's read in its window (kvwatchtest.WindowWatch), where the test
// stores a record the read's scan does not deliver (failed), so the read's stream read once its
// scan has ended finds that record past what the read applied, and the read then reads the newest
// record of its keys from the stream's leader (kvwatch's completeRead) on a closed connection
// (kvwatchtest.ClosedLeaderReads), which fails. The watcher's clock is the test's (advance), and
// waits keeps its waits unfired, counting the re-reads its failed reads arm.
type leaderUnread struct {
	window *kvwatchtest.WindowWatch
	handle bus.KeyValue
	waits  kvwatchtest.HeldWaits
	mu     sync.Mutex
	now    time.Time
}

// newLeaderUnread is a leaderUnread over kv's bucket, its window let through as the test ends.
func newLeaderUnread(t *testing.T, kv bus.KeyValue) *leaderUnread {
	t.Helper()
	u := &leaderUnread{window: kvwatchtest.NewWindowWatch(kv.WatchHandle()), now: time.Now()}
	u.handle = bus.NewKeyValue(kv.Legacy(), u.window, kvwatchtest.ClosedLeaderReads(t, kv.Streams()))
	t.Cleanup(u.window.LetThrough)
	return u
}

func (u *leaderUnread) clock() time.Time {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.now
}

func (u *leaderUnread) advance(d time.Duration) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.now = u.now.Add(d)
}

// options are the watcher's: its clock, no stream probe, and waits.
func (u *leaderUnread) options() []kvwatch.Option {
	return []kvwatch.Option{kvwatch.WithNow(u.clock), kvwatch.WithStreamProbeInterval(0), kvwatch.WithAfterFunc(u.waits.After)}
}

// failed stores value under key in kv's bucket in the read's window, lets the read begin, and
// returns once the read has failed and armed its re-read.
func (u *leaderUnread) failed(t *testing.T, kv bus.KeyValue, key string, value []byte) {
	t.Helper()
	testwait.Receive(t, "the read's consumer to be made", u.window.Made())
	if _, err := kv.Put(key, value); err != nil {
		t.Fatalf("put %s in the read's window: %v", key, err)
	}
	u.window.Release()
	testwait.Until(t, "the failed read's re-read to be armed", func() (int, bool) {
		armed := u.waits.Rereads()
		return armed, armed > 0
	})
}
