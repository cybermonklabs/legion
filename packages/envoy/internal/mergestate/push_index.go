package mergestate

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
)

const pushCatchUpWait = time.Second

type pushBase struct {
	repository string
	branch     string
}

type pushPull struct {
	pull     PullRequest
	revision uint64
}

type pushIndex struct {
	watcher *kvwatch.Watcher
	conn    *nats.Conn
	changed <-chan struct{}

	mu     sync.RWMutex
	read   uint64
	byKey  map[string]pushBase
	byBase map[pushBase]map[string]pushPull
}

// WatchPushes follows the merge-state bucket for base pushes until ctx ends.
func (l *Listener) WatchPushes(ctx context.Context, client Watched) {
	wait := watchFirstRetry
	for ctx.Err() == nil {
		changed := client.ConnectionChanged()
		conn, js := client.Connection(), client.JS()
		if conn != nil && js != nil && conn.IsConnected() {
			kv, err := bus.OpenKeyValue(ctx, conn, js, bus.MergeStateBucket)
			if err == nil {
				l.followPushIndex(ctx, kv, conn, changed)
				wait = watchFirstRetry
				continue
			}
			if ctx.Err() == nil {
				l.log().Warn("merge-state push index could not open the bucket", "error", err, "retry_in", wait)
			}
		}
		retry := time.NewTimer(wait)
		select {
		case <-ctx.Done():
		case <-changed:
			wait = watchFirstRetry
		case <-retry.C:
			wait = min(2*wait, watchLastRetry)
		}
		retry.Stop()
	}
}

func (l *Listener) followPushIndex(ctx context.Context, kv bus.KeyValue, conn *nats.Conn, changed <-chan struct{}) {
	i := &pushIndex{conn: conn, changed: changed}
	i.watcher = kvwatch.New("merge-state push index", kv, i, kvwatch.WithLogger(l.log()))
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
			return
		case <-changed:
			return
		case <-repair.C:
			if i.watcher.NeedsRead() {
				return
			}
		}
	}
}

func (i *pushIndex) following() bool {
	select {
	case <-i.changed:
		return false
	default:
		return i.conn.IsConnected() && i.watcher.Following()
	}
}

func (i *pushIndex) pulls(ctx context.Context, repository, branch string) ([]PullRequest, bool) {
	if i == nil || !i.following() {
		return nil, false
	}
	i.mu.RLock()
	read := i.read
	i.mu.RUnlock()
	waiting, cancel := context.WithTimeout(ctx, pushCatchUpWait)
	defer cancel()
	progress, err := i.watcher.WaitCaughtUp(waiting, pushCatchUpWait)
	if err != nil || !progress.CaughtUp {
		return nil, false
	}
	candidates, current := i.candidates(read, repository, branch)
	if !current || len(candidates) == 0 {
		return nil, current
	}
	return i.storedPulls(waiting, read, progress.LastSeq, candidates)
}

func (i *pushIndex) candidates(read uint64, repository, branch string) ([]pushPull, bool) {
	i.mu.RLock()
	defer i.mu.RUnlock()
	if i.read != read || !i.following() {
		return nil, false
	}
	matching := i.byBase[pushBase{repository, branch}]
	unknown := i.byBase[pushBase{repository, ""}]
	var candidates []pushPull
	for _, set := range []map[string]pushPull{matching, unknown} {
		for _, pull := range set {
			candidates = append(candidates, pull)
		}
	}
	return candidates, true
}

func (i *pushIndex) storedPulls(ctx context.Context, read, through uint64, candidates []pushPull) ([]PullRequest, bool) {
	// A physical purge emits no watch entry and may remove a merge before the watch sees it.
	// Check the selected subjects at the leader before reading their records.
	kv := i.watcher.KV()
	reads, ctx := errgroup.WithContext(ctx)
	reads.SetLimit(keysAtOnce)
	held := make([]bool, len(candidates))
	for n, candidate := range candidates {
		reads.Go(func() error {
			keys, err := kv.StoredKeys(ctx, Key(candidate.pull), through)
			held[n] = len(keys) != 0
			return err
		})
	}
	if err := reads.Wait(); err != nil {
		return nil, false
	}

	i.mu.Lock()
	defer i.mu.Unlock()
	if i.read != read || !i.following() {
		return nil, false
	}
	var pulls []PullRequest
	for n, candidate := range candidates {
		if held[n] {
			pulls = append(pulls, candidate.pull)
			continue
		}
		key := Key(candidate.pull)
		if base, exists := i.byKey[key]; exists && i.byBase[base][key].revision == candidate.revision {
			i.remove(key, base)
		}
	}
	return pulls, true
}

func (i *pushIndex) BeginRead(read kvwatch.Read) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.read = read.StreamRead
	i.byKey = make(map[string]pushBase)
	i.byBase = make(map[pushBase]map[string]pushPull)
}

func (i *pushIndex) CompleteRead(kvwatch.Read) {}

func (i *pushIndex) Apply(entry kvwatch.Entry, _ kvwatch.Read) {
	if !strings.HasPrefix(entry.Key, KeyPrefix+".") || !IsKey(entry.Key) {
		return
	}
	var r Record
	var err error
	if entry.Op == kvwatch.OpPut {
		r, err = decode(entry.Key, entry.Value)
	}
	open := entry.Op == kvwatch.OpPut && err == nil && !r.Closed
	pull := pushPull{pull: r.PullRequest, revision: entry.Revision}
	i.mu.Lock()
	defer i.mu.Unlock()
	if previous, kept := i.byKey[entry.Key]; kept {
		if open && previous.branch == r.Base {
			i.byBase[previous][entry.Key] = pull
			return
		}
		i.remove(entry.Key, previous)
	}
	if !open {
		return
	}
	base := pushBase{RepositoryKeys(r.Owner, r.Repo), r.Base}
	if i.byBase[base] == nil {
		i.byBase[base] = make(map[string]pushPull)
	}
	i.byKey[entry.Key] = base
	i.byBase[base][entry.Key] = pull
}

func (i *pushIndex) remove(key string, base pushBase) {
	delete(i.byKey, key)
	delete(i.byBase[base], key)
	if len(i.byBase[base]) == 0 {
		delete(i.byBase, base)
	}
}
