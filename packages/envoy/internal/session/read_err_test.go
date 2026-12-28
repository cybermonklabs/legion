package session

import (
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch/kvwatchtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// The registry's ReadErr is its watcher's: once every read of the session bucket for longer than
// the copy's stale bound has failed to read the newest record of its keys, ReadErr says so. Ping
// reads only the bucket's stream and the watcher's terminal error, and both stay healthy
// throughout.
func TestReadErrReportsSessionReadsThatCannotReadTheirNewestRecord(t *testing.T) {
	t.Parallel()
	reg := givenUpRegistry(t, setupNATS(t))
	cacheReady(t, "the session cache's first read to end", reg)
	value, err := json.Marshal(SessionEntry{MachineID: "test-machine", UpdatedAt: time.Now().UnixMilli()})
	if err != nil {
		t.Fatalf("encode the row: %v", err)
	}
	sessionCache{reg}.Apply(kvwatch.Entry{Key: "ses_held_by_the_copy", Value: value, Revision: 1, Created: time.Now(), Op: kvwatch.OpPut}, kvwatch.Read{})

	kv := reg.watcher.KV()
	reg.watcher.Stop()
	unread := newLeaderUnread(t, kv)
	replacement := kvwatch.New("session registry", unread.handle, sessionCache{reg}, append(unread.options(), kvwatch.WithRequestWait(reg.watcher.RequestWait()))...)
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

type leaderUnread struct {
	window *kvwatchtest.WindowWatch
	handle bus.KeyValue
	waits  kvwatchtest.HeldWaits
	mu     sync.Mutex
	now    time.Time
}

func newLeaderUnread(t *testing.T, kv bus.KeyValue) *leaderUnread {
	t.Helper()
	u := &leaderUnread{window: kvwatchtest.NewWindowWatch(kv.WatchHandle()), now: time.Now()}
	u.handle = bus.NewKeyValue(kvwatchtest.ClosedLeaderReads(t, kv), u.window, kv.Streams())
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

func (u *leaderUnread) options() []kvwatch.Option {
	return []kvwatch.Option{kvwatch.WithNow(u.clock), kvwatch.WithStreamProbeInterval(0), kvwatch.WithAfterFunc(u.waits.After)}
}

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
