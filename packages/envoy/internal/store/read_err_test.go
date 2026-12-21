package store

import (
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/kvwatch/kvwatchtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Registry.ReadErr, which cmd/listener's main_test.go fixtures read where they use a Registry as a
// kvCache, names the role claim watcher and its bucket when that watcher's reads fail, not the
// interest registry: here the interest reads complete, and only the role claim reads fail, unable
// to read the newest record of their keys from the stream's leader.
func TestReadErrNamesTheRoleClaimWatcherAndItsBucket(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	reg := openRegistry(t, conn)

	// The role claim watcher is replaced by one whose read is held in its window
	// (kvwatchtest.WindowWatch), where the test stores a record the read's scan does not deliver,
	// so the read reads the newest record of its keys from the stream's leader once its scan has
	// ended, on a closed connection. It runs on a clock the test moves and counts the re-reads its
	// failed reads arm.
	roles := reg.roles()
	reg.roleWatcher.Stop()
	var (
		clockMu sync.Mutex
		now     = time.Now()
		rereads atomic.Int32
	)
	clock := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	closed := testnats.Connect(t, testnats.URL(t))
	closed.Close()
	window := kvwatchtest.NewWindowWatch(roles.WatchHandle())
	handle := bus.NewKeyValue(roles.Legacy(), window, closedLeaderConn{JetStream: roles.Streams(), closed: closed})
	reg.roleWatcher = kvwatch.New("role claims", handle, roleCache{reg}, kvwatch.WithNow(clock), kvwatch.WithStreamProbeInterval(0),
		kvwatch.WithAfterFunc(func(d time.Duration, _ func()) kvwatch.Timer {
			if d == 5*time.Second {
				rereads.Add(1)
			}
			return neverFires{}
		}))
	t.Cleanup(window.LetThrough)
	reg.roleWatcher.Start()
	testwait.Receive(t, "the role claim read's consumer to be made", window.Made())
	if _, err := roles.Put("in-the-window", []byte("{}")); err != nil {
		t.Fatalf("put a record in the role claim read's window: %v", err)
	}
	window.Release()
	testwait.Until(t, "the failed role claim read's re-read to be armed", func() (int32, bool) {
		armed := rereads.Load()
		return armed, armed > 0
	})

	if err := reg.ReadErr(); err != nil {
		t.Fatalf("ReadErr after the first failed role claim read = %v, want nil within the stale bound", err)
	}
	clockMu.Lock()
	now = now.Add(2*time.Minute + time.Second)
	clockMu.Unlock()
	err := reg.ReadErr()
	want := "role claims (KV bucket " + bus.RoleClaimBucket + "): "
	if !errors.Is(err, kvwatch.ErrReadIncomplete) || !strings.HasPrefix(err.Error(), want) || strings.Contains(err.Error(), "interest") {
		t.Fatalf("ReadErr past the role claim watcher's stale bound = %v, want %v under %q, and no interest name", err, kvwatch.ErrReadIncomplete, want)
	}
	if !errors.Is(err, natsgo.ErrConnectionClosed) {
		t.Fatalf("ReadErr past the stale bound = %v, want it to wrap the reads' own %v", err, natsgo.ErrConnectionClosed)
	}
}

// closedLeaderConn is a bucket's jetstream context whose connection, the one a read of the newest
// record of its keys from the stream's leader sends on (bus.KeyValue.LastRevisionFromLeader), is
// closed, while its stream reads and watches go through the open one it embeds.
type closedLeaderConn struct {
	jetstream.JetStream
	closed *natsgo.Conn
}

func (s closedLeaderConn) Conn() *natsgo.Conn { return s.closed }

// neverFires is a wait that never fires.
type neverFires struct{}

func (neverFires) Stop() bool { return true }
