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

type Buckets struct {
	Windows

	client *bus.Client
	clock  clock.Clock

	mu       sync.Mutex
	js       nats.JetStreamContext
	roles    *bus.KeyValue
	sessions *bus.KeyValue
}

func NewBuckets(client *bus.Client, windows Windows) *Buckets {
	return &Buckets{Windows: windows, client: client}
}

var openBucketHook atomic.Pointer[func()]

func (b *Buckets) bucket(ctx context.Context, name string) (bus.KeyValue, error) {
	js := b.client.JS()
	b.mu.Lock()
	if js != b.js {
		b.js, b.roles, b.sessions = js, nil, nil
	}
	handle := &b.roles
	if name == bus.SessionBucket {
		handle = &b.sessions
	}
	if *handle != nil {
		kv := **handle
		b.mu.Unlock()
		return kv, nil
	}
	b.mu.Unlock()
	conn := b.client.Connection()
	if hook := openBucketHook.Load(); hook != nil {
		(*hook)()
	}
	kv, err := bus.OpenKeyValue(ctx, conn, js, name)
	if err != nil {
		return bus.KeyValue{}, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if js == b.js && *handle == nil {
		*handle = &kv
	}
	return kv, nil
}

func within[T any](ctx context.Context, b *Buckets, what string, read func() (T, error)) (T, error) {
	ctx, cancel := b.timeouts().WithTimeout(ctx, readTimeout)
	defer cancel()
	for {
		value, answered, err := bus.BoundedOnConnection(ctx, b.client, read)
		if answered {
			return value, err
		}
		if bus.Reconnected(ctx, err) {
			continue
		}
		return value, fmt.Errorf("%s: %w", what, err)
	}
}

func (b *Buckets) timeouts() clock.Clock {
	if b.clock == nil {
		return clock.Real()
	}
	return b.clock
}

func (b *Buckets) WatchControllerClaims(ctx context.Context, wake func(project string)) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	kv, err := b.bucket(ctx, bus.RoleClaimBucket)
	if err != nil {
		return err
	}
	watcher, err := kv.WatchKeys(ctx, ">")
	if err != nil {
		return err
	}
	defer func() { eventline.APIError("Buckets.WatchControllerClaims", "CONSUMER.DELETE", watcher.Stop()) }()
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
	kv, err := b.bucket(ctx, bus.RoleClaimBucket)
	if errors.Is(err, nats.ErrBucketNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	watcher, err := kv.WatchKeys(ctx, ">", jetstream.IgnoreDeletes())
	if err != nil {
		return nil, err
	}
	defer func() { _ = watcher.Stop() }()
	var holders map[string]struct{}
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case entry, open := <-watcher.Updates():
			if !open {
				return nil, errors.New("role claims closed before the initial snapshot")
			}
			if entry == nil {
				return holders, nil
			}
			if _, controller := bus.ControllerNoticeLane(entry.Key()); !controller {
				continue
			}
			claim, err := store.DecodeRoleClaim(entry.Value())
			if err != nil {
				return nil, fmt.Errorf("read claim of %s: %w", entry.Key(), err)
			}
			if claim.HolderSessionID != "" {
				if holders == nil {
					holders = make(map[string]struct{})
				}
				holders[claim.HolderSessionID] = struct{}{}
			}
		}
	}
}

func (b *Buckets) RoleClaim(ctx context.Context, role string) (store.RoleClaim, error) {
	return b.readRoleClaim(ctx, role, false)
}

type leaderBucketClaims struct{ *Buckets }

func (b leaderBucketClaims) RoleClaim(ctx context.Context, role string) (store.RoleClaim, error) {
	ctx, cancel := b.timeouts().WithTimeout(ctx, readTimeout)
	defer cancel()
	return b.readRoleClaim(ctx, role, true)
}

// ResolveHolderFromLeader reads the current claim from its leader and checks the holder's session.
func (b *Buckets) ResolveHolderFromLeader(ctx context.Context, role string) (Resolution, error) {
	return ResolveHolder(ctx, leaderBucketClaims{b}, b, role)
}

func (b *Buckets) readRoleClaim(ctx context.Context, role string, leader bool) (store.RoleClaim, error) {
	return within(ctx, b, "read role "+role+"'s claim", func() (store.RoleClaim, error) {
		kv, err := b.bucket(ctx, bus.RoleClaimBucket)
		if errors.Is(err, nats.ErrBucketNotFound) {
			return store.RoleClaim{}, nil
		}
		if err != nil {
			return store.RoleClaim{}, err
		}
		var entry nats.KeyValueEntry
		if leader {
			entry, err = kv.GetFromLeader(ctx, role)
		} else {
			entry, err = kv.Get(role)
			eventline.APIError("Buckets.RoleClaim", "DIRECT.GET", err)
		}
		if errors.Is(err, nats.ErrKeyNotFound) {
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
	})
}

func (b *Buckets) Holder(ctx context.Context, sessionID string) (session.SessionEntry, error) {
	entry, err := within(ctx, b, "read session "+sessionID, func() (nats.KeyValueEntry, error) {
		kv, err := b.bucket(ctx, bus.SessionBucket)
		if err != nil {
			return nil, err
		}
		read, err := kv.Get(sessionID)
		eventline.APIError("Buckets.Holder", "DIRECT.GET", err)
		return read, err
	})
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
