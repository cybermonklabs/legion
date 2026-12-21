package roles

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
)

// readTimeout bounds one read of Buckets, the bucket's open included, within the caller's own
// context: nats.go's KV calls take no context and wait out the JetStream MaxWait (10 s), so a read
// that has not answered by then is left to finish on its own.
const readTimeout = 2 * time.Second

// Buckets is a ClaimStore and a SessionLookup that read the role bucket and the session bucket
// themselves, one direct read per call, with no watcher and no cache: what Dispatch's outbox
// resolves a role-routed event's holder through. Each bucket is opened on the client's connection
// at its first read, and again once the client has replaced that connection. A missing role
// bucket holds no claim; a missing session bucket is a read that fails, since it says nothing of
// whether a holder is there.
//
// It writes nothing: a role's claim is the listener's to release, and only once its holder is
// gone (the package comment states the rule). The Windows it carries are what a holder's record
// is judged by, and they are the only measure of a holder here: how long the session bucket keeps
// a record is a storage window and no verdict on the session, so a record the bucket still holds
// past its maximum age is judged by its own last registration, as every other reader judges one.
type Buckets struct {
	Windows

	client *bus.Client
	// clock is the clock each read's bound (readTimeout, within) is armed on: nil, which every
	// caller leaves it, is clock.Real(), and a test of this package sets a clocktest.Fake that it
	// moves to the bound of a read it holds.
	clock clock.Clock

	mu       sync.Mutex
	js       nats.JetStreamContext
	roles    *bus.KeyValue
	sessions *bus.KeyValue
}

// NewBuckets returns Buckets reading through client, its JetStream context on the current
// connection (bus.Client.JS) and that connection itself (bus.Client.Connection), which a bucket
// handle's watch side is opened on (bus.OpenKeyValue), and judging a holder's record by windows. It
// takes the windows rather than defaulting them, so no caller reaches the package's compiled
// windows by forgetting to say which it means: a process judging a holder on windows its
// deployment did not set calls a holder the listener still calls unresponsive gone, and marks
// its event published with nothing sent. A caller that does mean the compiled windows passes a
// zero Windows, whose own zero fields are session.LiveWindow and session.GoneHorizon.
func NewBuckets(client *bus.Client, windows Windows) *Buckets {
	return &Buckets{Windows: windows, client: client}
}

// openBucketHook, when set, runs before each bucket open (bucket). It is nil outside tests.
var openBucketHook atomic.Pointer[func()]

// bucket returns the handle of bucket on the client's current connection, opening it within ctx
// when it is not open on that connection yet.
//
// b.mu guards the handles alone, and the open is made with it released: the open sends a
// STREAM.INFO, which waits for nats.go's connection lock, and nats.go holds that lock through a
// reconnect's dial and handshake. Held across the open, b.mu kept every other read of Buckets
// waiting behind that handshake. The read that makes the open answers its caller at its own bound
// (within); an open still waiting then goes on to ctx's end or the JetStream MaxWait, holding
// nothing. Two reads that both find a handle missing each open one, and the first to finish keeps
// its handle; an open reads the bucket's stream (two STREAM.INFO requests, the legacy handle's and
// the jetstream handle's) and leaves nothing behind.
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

// within runs read, waiting for it no longer than ctx and at most readTimeout on b's clock
// (timeouts), and no longer than the client's connection it reads through stays the one it was
// (bus.BoundedOnConnection: read opens its bucket's handle on that connection itself, bucket). A
// read that did not answer in time is named by what. It is a function and not a method only because
// a method cannot take a type parameter.
//
// read starts only once the client's connection can take it: bus.BoundedOnConnection waits for that
// connection within ctx first, so a read made while nats.go reconnects sends nothing and begins no
// bucket's open, and answers at its bound as bus.ErrReconnecting with ctx's error when the
// connection is not back by then. Its wait reads the connection's state within ctx and holds no
// lock of Buckets. A read that has started begins its bucket's open with b.mu released (bucket), so
// an open whose request waits for nats.go's connection lock keeps no other read of Buckets waiting,
// and the read answers at its bound
// (TestABucketsReadMadeDuringAHeldHandshakeSendsNothingAndItsOpenHoldsNoLock).
//
// A read whose connection was lost while it was in flight (bus.ErrRequestLostWithConnection) - the
// bucket's open or the key's read - is read again once the client is connected again, inside the
// same bound (bus.Reconnected): the loss says nothing of the record, so answering it would cost
// the caller a read the outbox holds as unresolved until its next batch (roles.ResolveHolder). No
// read holds b.mu across a request, so none waits for the reconnect with it held; the read made
// again opens its bucket's handle on the new connection where the client dialled a replacement
// (bucket). A read the bound ends first, in flight or in that wait, is named by what as one that
// did not answer, the loss among its causes.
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

// timeouts is the clock each read's bound runs on: clock, or clock.Real() where that is nil.
func (b *Buckets) timeouts() clock.Clock {
	if b.clock == nil {
		return clock.Real()
	}
	return b.clock
}

// RoleClaim reads role's claim from the role bucket within ctx, decoded as store.Registry decodes
// one and stamped with the entry's revision as store.Registry stamps the claims it reads: a zero
// claim without an error when there is no role bucket and when the bucket holds no claim for the
// role.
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

// Holder reads sessionID's record from the session bucket, whatever state that record is in:
// judging it is Windows.EntryState's, so a record the bucket still holds past its maximum age is
// answered here and judged by its own last registration. A key the bucket does not hold, one no
// read may name (bus.ErrRefused), a value that does not decode and one that is not sessionID's
// registration (session.DecodeEntry: another session's record copied under the key, a JetStream
// answer) are nats.ErrKeyNotFound: no record stands for the session. A record an earlier build
// wrote, naming no key, is read as sessionID's, as every listener but the edge reads it. Any
// other error is a read that did not answer.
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

// WakeRecipient confirms the session from its stream's leader. If the wake is for a role, its
// claim must still name that registered holder and must not have been handed back.
func (b *Buckets) WakeRecipient(ctx context.Context, sessionID, role string) (session.SessionEntry, bool, error) {
	entry, err := within(ctx, b, "confirm goal wake recipient", func() (session.SessionEntry, error) {
		sessions, err := b.bucket(ctx, bus.SessionBucket)
		if err != nil {
			return session.SessionEntry{}, err
		}
		stored, err := sessions.GetLatestFromLeader(ctx, sessionID)
		if err != nil {
			return session.SessionEntry{}, err
		}
		entry, err := session.DecodeEntry(sessionID, stored.Entry.Value())
		if err != nil {
			return session.SessionEntry{}, err
		}
		if entry.SessionID != sessionID || b.EntryState(entry) == session.Gone {
			return session.SessionEntry{}, nil
		}
		if role == "" {
			return entry, nil
		}
		if b.EntryState(entry) != session.Live {
			return session.SessionEntry{}, nil
		}
		claims, err := b.bucket(ctx, bus.RoleClaimBucket)
		if err != nil {
			return session.SessionEntry{}, err
		}
		stored, err = claims.GetLatestFromLeader(ctx, role)
		if err != nil {
			return session.SessionEntry{}, err
		}
		claim, err := store.DecodeRoleClaim(stored.Entry.Value())
		if err != nil {
			return session.SessionEntry{}, err
		}
		if claim.HolderSessionID != sessionID || claim.HandedBack ||
			(claim.ClientInstanceID != "" && claim.ClientInstanceID != entry.ClientInstanceID) {
			return session.SessionEntry{}, nil
		}
		return entry, nil
	})
	if errors.Is(err, nats.ErrKeyNotFound) {
		return session.SessionEntry{}, false, nil
	}
	return entry, err == nil && entry.SessionID != "", err
}

// LastSeen is 0 for every session: Dispatch reads the session bucket and keeps no memory of a
// record that has gone, so a holder whose record the bucket no longer holds is one nothing here
// can date (Resolution.LastSeen says what a caller makes of that).
func (b *Buckets) LastSeen(string) int64 { return 0 }
