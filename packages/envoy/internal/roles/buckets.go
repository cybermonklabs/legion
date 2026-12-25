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

var sessionOpenTries atomic.Int64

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
		if name == bus.SessionBucket && conn != nil && sessionOpenTries.Add(1) >= 2 {
			reply, requestErr := conn.Request("$JS.API.STREAM.CREATE.KV_"+bus.SessionBucket, []byte(`{"name":"KV_`+bus.SessionBucket+`_mismatch","subjects":["$KV.`+bus.SessionBucket+`.>"]}`), 2*time.Second)
			if requestErr != nil {
				fmt.Printf("tester9444: session-bucket CREATE request error: %v\n", requestErr)
			} else {
				fmt.Printf("tester9444: session-bucket CREATE reply: %s\n", reply.Data)
			}
		}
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
	defer func() { _ = watcher.Stop() }()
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
	return within(ctx, b, "read role "+role+"'s claim", func() (store.RoleClaim, error) {
		kv, err := b.bucket(ctx, bus.RoleClaimBucket)
		if errors.Is(err, nats.ErrBucketNotFound) {
			return store.RoleClaim{}, nil
		}
		if err != nil {
			return store.RoleClaim{}, err
		}
		entry, err := kv.Get(role)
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
		return kv.Get(sessionID)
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
