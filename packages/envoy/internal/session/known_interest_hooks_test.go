//go:build testhooks

package session

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	envoyclock "github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvchunk"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type leaderReads struct {
	nats.KeyValue
	inner  bus.KeyValue
	before atomic.Pointer[func()]
}

func (r *leaderReads) wrap(kv bus.KeyValue) bus.KeyValue {
	r.KeyValue, r.inner = kv.Legacy(), kv
	return bus.NewKeyValue(r, watchHandleFor(r, kv.WatchHandle()), kv.Streams())
}

func (r *leaderReads) NewestFromLeader(ctx context.Context, key string) (nats.KeyValueEntry, error) {
	if before := r.before.Swap(nil); before != nil {
		(*before)()
	}
	return r.inner.NewestFromLeader(ctx, key)
}

type copyState int

const (
	copyCurrent copyState = iota
	copyLagging
	copyCatchesUp
	copyOther
)

func TestAnUnsubscribeFencesARegistrationHeldBehindItWhateverTheRecordAndItsCopyHold(t *testing.T) {
	t.Parallel()
	const kept, other, unsubscribed = "notifications.team.kept", "notifications.team.other", "notifications.team.unsubscribed"
	const principal, title = "person:ada@example.com", "the record's own"
	aside := []string{"aside"}
	for _, row := range []struct {
		name         string
		title        string
		capabilities []string
		stored       []string
		topics       []string
		copy         copyState
		fenced       bool
	}{
		{"a registration of the same scope whose title changed", "the later registration's", aside, []string{kept}, []string{kept}, copyCurrent, true},
		{"the same registration, whose row holds a topic the record lacks", title, aside, []string{kept}, []string{kept, other}, copyCurrent, true},
		{"the same registration, whose record holds the capabilities its registration omitted", title, nil, []string{kept}, []string{kept}, copyCurrent, true},
		{"the same registration, whose record a removal left with no topics and whose row is gone", title, aside, []string{}, nil, copyCurrent, true},
		{"the same registration, which this store's copy holds at an earlier revision", title, aside, []string{kept}, []string{kept}, copyLagging, true},
		{"the same registration, which this store's copy catches up to during the leader read", title, aside, []string{kept}, []string{kept}, copyCatchesUp, true},
		{"the same registration, where this store's copy at the leader's revision holds another registration's record, as after a recreated bucket", title, aside, []string{kept}, []string{kept}, copyOther, true},
		{"control: a reconcile that names no removal, over the record's own topics, writes nothing", title, aside, []string{kept}, []string{kept}, copyCurrent, false},
		{"control: a reconcile that names no removal, over a record and a row with no topics, writes nothing", title, aside, []string{}, []string{}, copyCurrent, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			clock := time.Now()
			reads := &leaderReads{}
			known, cache := observedKnown(t, func() time.Time { return clock }, WithKnownSessionBucketWrap(reads.wrap))
			ctx := testwait.Context(t)
			const sessionID = "ses_refresh_skip"
			record := KnownSession{SessionID: sessionID, Title: title, Capabilities: row.capabilities, Topics: row.stored,
				LastSeen: clock.Add(-time.Minute).UnixMilli(), Principal: principal, PrincipalRecorded: true, Scope: NewKnownScope(principal, TokenProjects{Named: []string{"PUB"}})}
			put := func(record KnownSession) uint64 {
				t.Helper()
				value, err := json.Marshal(record)
				if err != nil {
					t.Fatal(err)
				}
				revision, err := known.watch().KV().Put(sessionID, value)
				if err != nil {
					t.Fatalf("write the record: %v", err)
				}
				return revision
			}
			copied := func(record KnownSession) {
				t.Helper()
				testwait.Eventually(t, "the copy of the record", func() bool {
					held, found := known.Get(sessionID)
					return found && slices.Equal(held.Topics, record.Topics)
				})
			}
			var hold *gate
			if row.copy == copyLagging || row.copy == copyCatchesUp {
				earlier := record
				earlier.Topics = append(slices.Clone(row.stored), other)
				put(earlier)
				copied(earlier)
				hold = cache.holdApply(t, sessionID)
			}
			before := put(record)
			if hold != nil {
				testwait.Receive(t, "the watcher to reach the record's write", hold.reached)
			} else {
				copied(record)
			}
			if row.copy == copyOther {
				another := record
				another.Title = "another registration's"
				watcher := known.watch()
				_, epoch := watcher.Handle()
				known.mu.Lock()
				outcome := known.records.Put(watcher, epoch, sessionID, newKnownRow(another, kvchunk.Layout{}), before)
				known.mu.Unlock()
				if outcome != kvwatch.Applied {
					t.Fatalf("control: the copy took another registration's record as %v; the row needs it applied at the leader's revision", outcome)
				}
			}
			admission, err := known.AdmitRegistration(ctx, sessionID, principal, nil, nil)
			if err != nil {
				t.Fatalf("admit the registration: %v", err)
			}
			if row.copy == copyCatchesUp {
				catchUp := func() {
					hold.open()
					testwait.Receive(t, "the copy to take the record", hold.done)
				}
				reads.before.Store(&catchUp)
			}
			entry := SessionEntry{Title: row.title, Capabilities: append([]string{}, row.capabilities...), Projects: []string{"PUB"}, BrokerToken: true, UpdatedAt: clock.UnixMilli(), CredentialAt: clock.UnixMilli()}
			if !row.fenced {
				if err := known.ReconcileTopicsWithin(ctx, sessionID, SessionEntry{}, false, func(context.Context) ([]string, bool, error) { return row.topics, true, nil }, nil); err != nil {
					t.Fatalf("reconcile the record: %v", err)
				}
				if head, err := known.watch().KV().Get(sessionID); err != nil || head.Revision() != before {
					t.Errorf("control: a reconcile that names no removal and changes nothing left %v, %v; want revision %d, no write", head, err, before)
				}
				return
			}
			if err := known.ReconcileTopicsWithin(ctx, sessionID, entry, true, func(context.Context) ([]string, bool, error) { return row.topics, true, nil }, nil); err != nil {
				t.Fatalf("record the unsubscribe of %s: %v", unsubscribed, err)
			}
			registered := KnownSession{SessionID: sessionID, Title: row.title, Capabilities: row.capabilities, Topics: append(slices.Clone(row.topics), unsubscribed), Principal: principal, Scope: NewKnownScope(principal, TokenProjects{Named: []string{"PUB"}})}
			if err := known.RecordRegistrationWithin(ctx, admission, registered, nil); !errors.Is(err, ErrRecordWrittenSince) {
				t.Errorf("the registration's write, held until after the unsubscribe, answered %v; want %v, so that registration sends again", err, ErrRecordWrittenSince)
			}
			if stored := storedRecord(t, known, sessionID); slices.Contains(stored.Topics, unsubscribed) {
				t.Errorf("the stored record follows %s, which the session unsubscribed while its registration's write was held: %+v", unsubscribed, stored)
			}
		})
	}
}

type nonLeaderStateStreams struct {
	jetstream.JetStream
	armed atomic.Bool
}

func (s *nonLeaderStateStreams) wrap(kv bus.KeyValue) bus.KeyValue {
	s.JetStream = kv.Streams()
	return bus.NewKeyValue(kv.Legacy(), kv.WatchHandle(), s)
}

func (s *nonLeaderStateStreams) Stream(ctx context.Context, name string) (jetstream.Stream, error) {
	stream, err := s.JetStream.Stream(ctx, name)
	if err != nil || name != "KV_"+bus.KnownSessionBucket || !s.armed.Load() {
		return stream, err
	}
	return nonLeaderStateStream{Stream: stream}, nil
}

type nonLeaderStateStream struct{ jetstream.Stream }

func (s nonLeaderStateStream) CachedInfo() *jetstream.StreamInfo {
	info := *s.Stream.CachedInfo()
	info.Cluster = &jetstream.ClusterInfo{
		Name:     "envoy-nats",
		Leader:   "n1",
		Replicas: []*jetstream.PeerInfo{{Name: "n1", Current: true}, {Name: "n2", Current: true}},
	}
	return &info
}

func TestAReconcileRequiresLeaderAuthorityForItsBucketCreationCheck(t *testing.T) {
	t.Parallel()
	const sessionID, kept, removed = "ses_reconcile_nonleader_state", "notifications.team.kept", "notifications.team.removed"
	streams := &nonLeaderStateStreams{}
	known := openKnownOn(t, setupNATS(t, bus.WithClock(envoyclock.Real())).Conn, stillNow(), WithKnownSessionBucketWrap(streams.wrap))
	ctx := testwait.Context(t)
	if err := register(t, known, KnownSession{SessionID: sessionID, Topics: []string{kept, removed}, Principal: "person:ada@example.com"}); err != nil {
		t.Fatalf("seed the registration: %v", err)
	}
	before := storedRevision(t, known, sessionID)
	streams.armed.Store(true)
	err := known.ReconcileTopicsWithin(ctx, sessionID, SessionEntry{}, false, func(context.Context) ([]string, bool, error) { return []string{kept}, true, nil }, nil)
	if err == nil {
		t.Error("ReconcileTopicsWithin accepted a non-leader stream state for its creation-time check; want an error and no write")
	}
	if got := storedRevision(t, known, sessionID); got != before {
		t.Errorf("the non-leader creation-time check wrote revision %d over %d", got, before)
	}
	streams.armed.Store(false)
	if err := known.ReconcileTopicsWithin(ctx, sessionID, SessionEntry{}, false, func(context.Context) ([]string, bool, error) { return []string{kept}, true, nil }, nil); err != nil {
		t.Fatalf("control: leader-confirmed creation check answered %v", err)
	}
	if got := storedRecord(t, known, sessionID); !slices.Equal(got.Topics, []string{kept}) {
		t.Errorf("control: leader-confirmed reconcile left %v; want [%s]", got.Topics, kept)
	}
}
