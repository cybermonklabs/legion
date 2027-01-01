package roles

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/eventline"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
)

const readTimeout = 2 * time.Second

// KeyReads is the connection Buckets reads its buckets on: a *bus.Client's, or a *bus.ReplyPath's
// own.
type KeyReads interface {
	OpenKeyReader(ctx context.Context, bucket string) (*bus.KeyReader, error)
	BoundKeyRead(ctx context.Context, read func() (nats.KeyValueEntry, error)) (nats.KeyValueEntry, bool, error)
}

type Buckets struct {
	Windows

	reads KeyReads
	clock clock.Clock

	mu       sync.Mutex
	roles    *bus.KeyReader
	sessions *bus.KeyReader
}

func NewBuckets(reads KeyReads, windows Windows) *Buckets {
	return &Buckets{Windows: windows, reads: reads}
}

func (b *Buckets) bucket(ctx context.Context, name string) (*bus.KeyReader, error) {
	cached := &b.roles
	if name == bus.SessionBucket {
		cached = &b.sessions
	}
	b.mu.Lock()
	reader := *cached
	b.mu.Unlock()
	if reader.Current() {
		return reader, nil
	}
	beforeOpenBucket()
	opened, err := b.reads.OpenKeyReader(ctx, name)
	if err != nil {
		return nil, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if *cached == reader {
		*cached = opened
	}
	return opened, nil
}

func (b *Buckets) read(ctx context.Context, what, bucket, key string) (nats.KeyValueEntry, error) {
	ctx, cancel := b.timeouts().WithTimeout(ctx, readTimeout)
	defer cancel()
	for {
		entry, answered, err := b.reads.BoundKeyRead(ctx, func() (nats.KeyValueEntry, error) {
			reader, err := b.bucket(ctx, bucket)
			if err != nil {
				return nil, err
			}
			entry, err := reader.Get(key)
			eventline.APIError("Buckets.read", "DIRECT.GET", err)
			return entry, err
		})
		if answered {
			return entry, err
		}
		if bus.Reconnected(ctx, err) {
			continue
		}
		return nil, fmt.Errorf("%s: %w", what, err)
	}
}

func (b *Buckets) timeouts() clock.Clock {
	if b.clock == nil {
		return clock.Real()
	}
	return b.clock
}

// WatchControllerClaims calls wake with a project for each claim of that project's controller role
// that client's role bucket holds or takes and that names a holder, until ctx ends or the watch
// does.
func WatchControllerClaims(ctx context.Context, client *bus.Client, wake func(project string)) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	js, conn := client.JS(), client.Connection()
	kv, err := bus.OpenKeyValue(ctx, conn, js, bus.RoleClaimBucket)
	if err != nil {
		return err
	}
	watcher, err := kv.WatchKeys(ctx, ">")
	if err != nil {
		return err
	}
	defer func() { eventline.APIError("WatchControllerClaims", "CONSUMER.DELETE", watcher.Stop()) }()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case entry, open := <-watcher.Updates():
			if !open {
				return nil
			}
			if entry == nil || entry.Operation() != jetstream.KeyValuePut {
				continue
			}
			role := entry.Key()
			project := contracts.RoleProject(role)
			if project == contracts.NoProject || role != contracts.ControllerRoleToken(strings.ToLower(project)) {
				continue
			}
			if claim, err := store.DecodeRoleClaim(entry.Value()); err == nil && claim.HolderSessionID != "" {
				wake(project)
			}
		}
	}
}

func (b *Buckets) RoleClaim(ctx context.Context, role string) (store.RoleClaim, error) {
	entry, err := b.read(ctx, "read role "+role+"'s claim", bus.RoleClaimBucket, role)
	if errors.Is(err, nats.ErrBucketNotFound) || errors.Is(err, nats.ErrKeyNotFound) {
		return store.RoleClaim{}, nil
	}
	if err != nil {
		return store.RoleClaim{}, err
	}
	claim, err := store.DecodeRoleClaim(entry.Value())
	if err != nil {
		return store.RoleClaim{}, err
	}
	claim.Revision = entry.Revision()
	return claim, nil
}

func (b *Buckets) Holder(ctx context.Context, sessionID string) (session.SessionEntry, error) {
	entry, err := b.read(ctx, "read session "+sessionID, bus.SessionBucket, sessionID)
	if errors.Is(err, bus.ErrRefused) {
		return session.SessionEntry{}, fmt.Errorf("%w: %w", nats.ErrKeyNotFound, err)
	}
	if err != nil {
		return session.SessionEntry{}, err
	}
	holder, err := session.DecodeEntry(sessionID, entry.Value())
	if err != nil {
		return session.SessionEntry{}, fmt.Errorf("%w: session %s's record is not read as its registration: %w", nats.ErrKeyNotFound, sessionID, err)
	}
	return holder, nil
}

func (b *Buckets) LastSeenEntry(context.Context, string) session.SessionEntry {
	return session.SessionEntry{}
}
