package mergestate

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/eventline"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
)

// Writes is the Wake of a Reader. Wrote closes the channel that Changed answered last, and the next
// Changed answers a new one.
type Writes struct {
	mu sync.Mutex
	ch chan struct{}
}

func (w *Writes) Changed() <-chan struct{} {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.ch == nil {
		w.ch = make(chan struct{})
	}
	return w.ch
}

func (w *Writes) Wrote() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.ch != nil {
		close(w.ch)
		w.ch = nil
	}
}

func wakes(key string, value []byte) bool {
	if !IsKey(key) {
		return false
	}
	r, err := decode(key, value)
	if err != nil {
		return false
	}
	if r.Claim != nil && r.Claim.Seq == r.OwedSeq && r.Claim.Until > ms(time.Now()) {
		return false
	}
	return !r.Resolved && r.MovedTo == nil && !r.Closed && (r.Owed || r.First != nil)
}

// Watched is the NATS client whose merge-state bucket WatchWrites watches.
type Watched interface {
	Connection
	ConnectionChanged() <-chan struct{}
}

const (
	watchFirstRetry = time.Second
	watchLastRetry  = 30 * time.Second
)

var (
	errWatchNotConnected = errors.New("NATS is not connected")
	errWatchEnded        = errors.New("the watch of the merge-state records ended")
)

// WatchWrites calls wrote when a merge-state write leaves work owed, when the connection changes,
// and when the watch attaches. It retries a failed watch until ctx ends.
func WatchWrites(ctx context.Context, client Watched, log *slog.Logger, wrote func()) {
	wait, failing := watchFirstRetry, ""
	for ctx.Err() == nil {
		changed := client.ConnectionChanged()
		err := watchWrites(ctx, client, changed, wrote)
		if err == nil {
			wait, failing = watchFirstRetry, ""
			continue
		}
		if message := err.Error(); message != failing {
			failing = message
			if errors.Is(err, errWatchNotConnected) {
				wrote()
			}
			log.Info("merge state write watch is not attached; it tries again", slog.Duration("retry_in", wait), slog.String("error", message))
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
		case <-changed:
			wrote()
		case <-timer.C:
		}
		timer.Stop()
		wait = min(2*wait, watchLastRetry)
	}
}

func watchWrites(ctx context.Context, client Watched, changed <-chan struct{}, wrote func()) error {
	conn, js := client.Connection(), client.JS()
	if conn == nil || js == nil || !conn.IsConnected() {
		return errWatchNotConnected
	}
	opening, cancel := context.WithTimeout(ctx, bus.RequestTimeout)
	kv, err := bus.OpenKeyValue(opening, conn, js, bus.MergeStateBucket)
	cancel()
	if err != nil {
		return fmt.Errorf("open the merge-state bucket: %w", err)
	}
	watching, stop := context.WithCancel(ctx)
	defer stop()
	watcher, err := kv.WatchKeys(watching, AllKeys, jetstream.UpdatesOnly(), jetstream.IgnoreDeletes())
	if err != nil {
		return fmt.Errorf("watch the merge-state records: %w", err)
	}
	defer func() {
		eventline.APIError("watchWrites", "CONSUMER.DELETE", watcher.Stop())
		go bus.DrainWatcher(watcher)
	}()
	wrote()
	return followWrites(ctx, watcher.Updates(), changed, func() (<-chan struct{}, bool) {
		return client.ConnectionChanged(), client.Connection() == conn
	}, wrote)
}

func followWrites(ctx context.Context, updates <-chan jetstream.KeyValueEntry, changed <-chan struct{}, again func() (<-chan struct{}, bool), wrote func()) error {
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-changed:
			wrote()
			var same bool
			if changed, same = again(); !same {
				return nil
			}
		case entry, open := <-updates:
			if !open {
				return errWatchEnded
			}
			if entry != nil && entry.Operation() == jetstream.KeyValuePut && wakes(entry.Key(), entry.Value()) {
				wrote()
			}
		}
	}
}

var _ Watched = (*bus.Client)(nil)
