package roles

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
)

const readTimeout = 2 * time.Second

// KeyReads is the connection Buckets reads its buckets on: a *bus.Client's, or a *bus.ReplyPath's
// own.
type KeyReads interface {
	OpenKeyReader(ctx context.Context, bucket string) (*bus.KeyReader, error)
	BoundKeyRead(ctx context.Context, read func() (nats.KeyValueEntry, error)) (nats.KeyValueEntry, bool, error)
}

type keyReader interface {
	Current() bool
	Get(string) (nats.KeyValueEntry, error)
	GetFromLeader(context.Context, string) (nats.KeyValueEntry, error)
	ReadKeySnapshot(context.Context, string, func(jetstream.KeyValueEntry) error) error
}

type Buckets struct {
	Windows

	reads KeyReads
	clock clock.Clock

	mu       sync.Mutex
	roles    keyReader
	sessions keyReader
}

func NewBuckets(reads KeyReads, windows Windows) *Buckets {
	return &Buckets{Windows: windows, reads: reads}
}

var openBucketHook atomic.Pointer[func()]

func (b *Buckets) bucket(ctx context.Context, name string) (keyReader, error) {
	cached := &b.roles
	if name == bus.SessionBucket {
		cached = &b.sessions
	}
	b.mu.Lock()
	reader := *cached
	b.mu.Unlock()
	if reader != nil && reader.Current() {
		return reader, nil
	}
	if hook := openBucketHook.Load(); hook != nil {
		(*hook)()
	}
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

func (b *Buckets) read(ctx context.Context, what, bucket, key string, leader bool) (nats.KeyValueEntry, error) {
	ctx, cancel := b.timeouts().WithTimeout(ctx, readTimeout)
	defer cancel()
	for {
		entry, answered, err := b.reads.BoundKeyRead(ctx, func() (nats.KeyValueEntry, error) {
			reader, err := b.bucket(ctx, bucket)
			if err != nil {
				return nil, err
			}
			if leader {
				return reader.GetFromLeader(ctx, key)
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

func (b *Buckets) ReadControllerHolders(ctx context.Context) (map[string]struct{}, error) {
	ctx, cancel := b.timeouts().WithTimeout(ctx, readTimeout)
	defer cancel()
	reader, err := b.bucket(ctx, bus.RoleClaimBucket)
	if errors.Is(err, nats.ErrBucketNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var holders map[string]struct{}
	err = reader.ReadKeySnapshot(ctx, ">", func(entry jetstream.KeyValueEntry) error {
		if _, controller := bus.ControllerNoticeLane(entry.Key()); !controller {
			return nil
		}
		claim, err := store.DecodeRoleClaim(entry.Value())
		if err != nil {
			return fmt.Errorf("read claim of %s: %w", entry.Key(), err)
		}
		if claim.HolderSessionID != "" {
			if holders == nil {
				holders = make(map[string]struct{})
			}
			holders[claim.HolderSessionID] = struct{}{}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return holders, nil
}

func (b *Buckets) RoleClaim(ctx context.Context, role string) (store.RoleClaim, error) {
	return b.readRoleClaim(ctx, role, false)
}

type leaderBucketClaims struct{ *Buckets }

func (b leaderBucketClaims) RoleClaim(ctx context.Context, role string) (store.RoleClaim, error) {
	return b.readRoleClaim(ctx, role, true)
}

// ResolveHolderFromLeader reads the current claim from its leader and checks the holder's session.
func (b *Buckets) ResolveHolderFromLeader(ctx context.Context, role string) (Resolution, error) {
	return ResolveHolder(ctx, leaderBucketClaims{b}, b, role)
}

func (b *Buckets) readRoleClaim(ctx context.Context, role string, leader bool) (store.RoleClaim, error) {
	entry, err := b.read(ctx, "read role "+role+"'s claim", bus.RoleClaimBucket, role, leader)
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
	entry, err := b.read(ctx, "read session "+sessionID, bus.SessionBucket, sessionID, false)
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

func (b *Buckets) LastSeen(string) int64 { return 0 }
