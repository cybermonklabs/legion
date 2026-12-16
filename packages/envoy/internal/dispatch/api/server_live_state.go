package api

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/metrics"
)

// serverLiveState holds live socket subscriptions and their test-hook fanout.
type serverLiveState struct {
	// liveSockets is every open GET /ws/live socket, which the test hooks close.
	liveSockets liveSocketSet
	// liveViewers is what the callers of the open live sockets see, shared by every socket of one
	// caller (refreshSightLocked).
	liveViewers liveViewerCache
	// agentFrameRelayLatency measures how long a session's published output took to reach the
	// Dispatch live socket writer.
	agentFrameRelayLatency *metrics.Histogram
	// liveKinds starts a live socket's subscriptions to the views beside the delivery views, by
	// kind (live_subscriptions.go); a kind it does not hold is refused.
	liveKinds map[string]liveKind

	natsExit natsExitWait

	// liveWriterBeforePick is each live socket's beforePick (live_socket.go): nil outside tests,
	// and set by a test before the socket it drives opens.
	liveWriterBeforePick func(socket *liveSocket, takesStream bool)
	// liveSightRechecked runs in each live socket's watchSight once it has answered an ask
	// (recheck), so a test knows the ask is answered when what it counts is that nothing was read:
	// nil outside tests, and set by a test before the sockets it drives open.
	liveSightRechecked func(socket *liveSocket)
	// testHooks carries every test hook to every process serving the database
	// (test_hooks_fanout.go); nil without Deps.TestHooksEnabled, and on a server with no Store,
	// which shares nothing with another process and runs a hook on itself.
	testHooks *testHookFanout
}

// liveViewerCache is what each caller of the open live sockets sees, so one read of a caller
// answers every socket of it. epoch counts the access changes this process has heard of
// (server.accessChanged, server.relayedSightMoves). A read is stamped with the epoch loaded before
// it began, and with the moment it began on the live sockets' heartbeat clock, so it shows every
// change counted up to its epoch, and an ask takes it only at that epoch or a later one.
type liveViewerCache struct {
	epoch atomic.Uint64

	mu       sync.Mutex
	byCaller map[liveViewerKey]*liveViewerRead
	// sweptEpoch and sweptAt are the epoch and the moment of the last sweep (sweepLocked).
	sweptEpoch uint64
	sweptAt    time.Time
}

// liveViewerRead is one read of what a caller sees: the epoch and the moment it began at, and,
// once done is closed, its viewer or the error it failed with.
type liveViewerRead struct {
	epoch  uint64
	at     time.Time
	done   chan struct{}
	viewer model.Viewer
	err    error
}

// liveViewerKey is everything access.Resolve reads of a caller, so two callers of one key are
// answered one viewer: the kind, the id and the owner, which name the person and the session;
// whether it carries an act, an agent acting for a person; and, of its credential, whether a
// broker issued it and its list of projects, nil apart from empty, in its own order. A field that
// Resolve reads in a form this keeps whole (the login before its canonical form, the order of the
// list) only splits callers Resolve would answer alike.
type liveViewerKey struct {
	kind, id, owner, projects  string
	owned, acts, broker, lists bool
}

func liveViewerKeyOf(caller model.Actor) liveViewerKey {
	key := liveViewerKey{kind: caller.Kind, id: caller.ID, acts: caller.Act != nil}
	if caller.Owner != nil {
		key.owner, key.owned = *caller.Owner, true
	}
	if credential := caller.Credential; credential != nil {
		key.broker = credential.Session != ""
		// No project key holds U+0000 (text.Storable), so the join tells every list apart.
		key.projects, key.lists = strings.Join(credential.Projects, "\x00"), credential.Projects != nil
	}
	return key
}

// viewer answers what caller sees at epoch: a read of caller's key at epoch or a later one, begun
// after since (or at any moment for a zero since), is taken, and waited for while it runs;
// otherwise this ask reads (read), stamped with epoch and now, and every ask that would take it
// waits for it. A read that fails is dropped, so an ask that waited for it asks again, and the next
// ask reads anew: an error is not kept, and an ask whose read ended with its own context does not
// end another's.
func (c *liveViewerCache) viewer(ctx context.Context, caller model.Actor, epoch uint64, since, now time.Time, keep time.Duration,
	read func(context.Context) (model.Viewer, error)) (*liveViewerRead, error) {
	key := liveViewerKeyOf(caller)
	for {
		c.mu.Lock()
		if held := c.byCaller[key]; held != nil && held.epoch >= epoch && (since.IsZero() || held.at.After(since)) {
			c.mu.Unlock()
			select {
			case <-held.done:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			if held.err == nil {
				return held, nil
			}
			continue
		}
		c.sweepLocked(epoch, now, keep)
		ran := &liveViewerRead{epoch: epoch, at: now, done: make(chan struct{})}
		if c.byCaller == nil {
			c.byCaller = map[liveViewerKey]*liveViewerRead{}
		}
		c.byCaller[key] = ran
		c.mu.Unlock()
		ran.viewer, ran.err = read(ctx)
		if ran.err != nil {
			c.mu.Lock()
			if c.byCaller[key] == ran {
				delete(c.byCaller, key)
			}
			c.mu.Unlock()
		}
		close(ran.done)
		return ran, ran.err
	}
}

// sweepLocked drops every read no ask takes any more: one of an epoch before epoch, past which
// every socket reads, and one older than keep, which no heartbeat takes, so the cache holds the
// callers that asked lately, of the sockets open now. It walks the map at most once an epoch and
// once a keep.
func (c *liveViewerCache) sweepLocked(epoch uint64, now time.Time, keep time.Duration) {
	if epoch == c.sweptEpoch && now.Sub(c.sweptAt) < keep {
		return
	}
	for key, held := range c.byCaller {
		if held.epoch < epoch || now.Sub(held.at) >= keep {
			delete(c.byCaller, key)
		}
	}
	c.sweptEpoch, c.sweptAt = epoch, now
}
