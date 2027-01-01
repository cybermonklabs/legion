package mergestate

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/eventline"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch"
)

const (
	pushCatchUpWait  = time.Second
	pushCatchUpTries = 16
)

type pushBase struct {
	repository string
	branch     string
}

type pushIndex struct {
	watcher    *kvwatch.Watcher
	conn       *nats.Conn
	changed    <-chan struct{}
	refill     chan struct{}
	refillOnce sync.Once
	repair     sync.Mutex
	completed  atomic.Bool

	mu      sync.RWMutex
	read    uint64
	applied uint64
	held    map[string]struct{}
	byKey   map[string]pushBase
	byBase  map[pushBase]map[string]PullRequest
}

// WatchPushes follows the merge-state bucket for base pushes until ctx ends.
func (l *Listener) WatchPushes(ctx context.Context, client Watched) {
	l.watchPushes(ctx, client, clock.Real())
}

func (l *Listener) watchPushes(ctx context.Context, client Watched, retryClock clock.Clock, opts ...kvwatch.Option) {
	wait := watchFirstRetry
	for ctx.Err() == nil {
		changed := client.ConnectionChanged()
		conn, js := client.Connection(), client.JS()
		if conn != nil && js != nil && conn.IsConnected() {
			kv, err := bus.OpenKeyValue(ctx, conn, js, bus.MergeStateBucket)
			if err == nil {
				err = l.followPushIndex(ctx, kv, conn, changed, opts)
			}
			if err == nil {
				wait = watchFirstRetry
				continue
			}
			if ctx.Err() == nil {
				l.log().Warn("merge-state push index could not follow the bucket", "error", err, "retry_in", wait)
			}
		}
		retry := retryClock.NewTimer(wait)
		select {
		case <-ctx.Done():
		case <-changed:
			wait = watchFirstRetry
		case <-retry.C():
			wait = min(2*wait, watchLastRetry)
		}
		retry.Stop()
	}
}

func (l *Listener) followPushIndex(ctx context.Context, kv bus.KeyValue, conn *nats.Conn, changed <-chan struct{}, opts []kvwatch.Option) error {
	i := &pushIndex{conn: conn, changed: changed, refill: make(chan struct{})}
	options := append([]kvwatch.Option{kvwatch.WithLogger(l.log())}, opts...)
	i.watcher = kvwatch.New("merge-state push index", kv, i, options...)
	l.pushes.Store(i)
	i.watcher.Start()
	defer func() {
		l.pushes.Store(nil)
		end, cancel := context.WithTimeout(context.WithoutCancel(ctx), bus.RequestTimeout)
		defer cancel()
		i.watcher.End(end)
	}()

	repair := time.NewTicker(watchFirstRetry)
	defer repair.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-changed:
			return nil
		case <-i.refill:
			return nil
		case <-repair.C:
			if i.watcher.NeedsRead() {
				if i.completed.Load() {
					return nil
				}
				return errWatchEnded
			}
		}
	}
}

func (i *pushIndex) following() bool {
	select {
	case <-i.changed:
		return false
	case <-i.refill:
		return false
	default:
		return i.conn.IsConnected() && i.watcher.Following()
	}
}

func (i *pushIndex) pulls(ctx context.Context, repository, branch string) ([]PullRequest, bool) {
	if i == nil || !i.following() {
		return nil, false
	}
	waiting, cancel := context.WithTimeout(ctx, pushCatchUpWait)
	defer cancel()
	for range pushCatchUpTries {
		i.mu.RLock()
		read, before, held := i.read, i.applied, uint64(len(i.held))
		pulls := i.candidates(repository, branch)
		i.mu.RUnlock()
		progress, err := i.watcher.WaitCaughtUp(waiting, pushCatchUpWait)
		state := progress.State
		if !progress.CaughtUp && state.OneMessagePerKey && progress.Applied < state.LastSeq && ctx.Err() == nil {
			i.refillRead(read)
		}
		if err != nil || !progress.CaughtUp || !state.OneMessagePerKey {
			return nil, false
		}
		if before != state.LastSeq && (state.Msgs != 0 || before > state.LastSeq) {
			continue
		}
		if held == state.Msgs {
			// The candidates and key count were captured before the sample.
			// Later writes do not invalidate the selection at that sequence.
			i.mu.RLock()
			current := i.read == read && i.following()
			i.mu.RUnlock()
			return pulls, current
		}
		if !i.repair.TryLock() {
			return nil, false
		}
		pulls, current := i.pullsAt(waiting, read, before, state, repository, branch)
		if !current && ctx.Err() == nil {
			i.refillRead(read)
		}
		i.repair.Unlock()
		return pulls, current
	}
	return nil, false
}

func (i *pushIndex) refillRead(read uint64) {
	i.mu.RLock()
	defer i.mu.RUnlock()
	if i.read == read {
		i.refillOnce.Do(func() { close(i.refill) })
	}
}

func (i *pushIndex) current(read, applied uint64) bool {
	return i.read == read && i.applied == applied && i.following()
}

func (i *pushIndex) candidates(repository, branch string) []PullRequest {
	var pulls []PullRequest
	for _, base := range []pushBase{{repository, branch}, {repository, ""}} {
		for _, pull := range i.byBase[base] {
			pulls = append(pulls, pull)
		}
	}
	return pulls
}

func (i *pushIndex) pullsAt(ctx context.Context, read, applied uint64, state bus.StreamState, repository, branch string) ([]PullRequest, bool) {
	i.mu.RLock()
	if !i.current(read, applied) {
		i.mu.RUnlock()
		return nil, false
	}
	if uint64(len(i.held)) == state.Msgs {
		pulls := i.candidates(repository, branch)
		i.mu.RUnlock()
		return pulls, true
	}
	i.mu.RUnlock()

	var keys []string
	if state.Msgs != 0 {
		kv := i.watcher.KV()
		var err error
		keys, err = kv.StoredKeys(ctx, ">", state.LastSeq)
		if err != nil || uint64(len(keys)) != state.Msgs {
			return nil, false
		}
		after, err := kv.ReadStreamState(ctx)
		eventline.APIError("pushIndex.pullsAt", "STREAM.INFO", err)
		if err != nil || !after.FromLeader || !after.OneMessagePerKey || !state.Unchanged(after) {
			return nil, false
		}
	}

	i.mu.Lock()
	defer i.mu.Unlock()
	if !i.current(read, applied) {
		return nil, false
	}
	held := make(map[string]struct{}, len(keys))
	for _, key := range keys {
		if _, seen := i.held[key]; !seen {
			return nil, false
		}
		held[key] = struct{}{}
	}
	for key := range i.byKey {
		if _, kept := held[key]; !kept {
			i.remove(key, i.byKey[key])
		}
	}
	i.held = held
	return i.candidates(repository, branch), true
}

func (i *pushIndex) BeginRead(kvwatch.Read) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.read++
	i.applied = 0
	i.held = make(map[string]struct{})
	i.byKey = make(map[string]pushBase)
	i.byBase = make(map[pushBase]map[string]PullRequest)
}

func (i *pushIndex) CompleteRead(read kvwatch.Read) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.applied = max(i.applied, read.LastSeq)
	i.completed.Store(true)
}

func (i *pushIndex) Apply(entry kvwatch.Entry, _ kvwatch.Read) {
	var open bool
	var r Record
	var err error
	if entry.Op == kvwatch.OpPut && strings.HasPrefix(entry.Key, KeyPrefix+".") && IsKey(entry.Key) {
		r, err = decode(entry.Key, entry.Value)
		open = err == nil && !r.Closed
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	i.applied = max(i.applied, entry.Revision)
	i.held[entry.Key] = struct{}{}
	if previous, kept := i.byKey[entry.Key]; kept {
		if open && previous.branch == r.Base {
			i.byBase[previous][entry.Key] = r.PullRequest
			return
		}
		i.remove(entry.Key, previous)
	}
	if !open {
		return
	}
	base := pushBase{RepositoryKeys(r.Owner, r.Repo), r.Base}
	if i.byBase[base] == nil {
		i.byBase[base] = make(map[string]PullRequest)
	}
	i.byKey[entry.Key] = base
	i.byBase[base][entry.Key] = r.PullRequest
}

func (i *pushIndex) remove(key string, base pushBase) {
	delete(i.byKey, key)
	delete(i.byBase[base], key)
	if len(i.byBase[base]) == 0 {
		delete(i.byBase, base)
	}
}
