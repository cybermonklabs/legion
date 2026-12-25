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

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/kvchunk/kvchunktest"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAnInterestChangeWritesTheEntrysRegistrationWhereNoRecordIsAndOnlyTakesTopicsOffARecordWithNoScope(t *testing.T) {
	t.Parallel()
	const kept, left, added = "notifications.team.kept", "notifications.team.left", "notifications.team.added"
	const principal = "person:ada@example.com"
	for _, row := range []struct {
		name      string
		stored    *KnownSession
		movesTime bool
	}{
		{"no record", nil, false},
		{"a record with no scope", &KnownSession{Title: "the record's own", Capabilities: []string{"aside"}, Topics: []string{kept, left}, Principal: principal, PrincipalRecorded: true}, false},
		{"control: a record scoped to PUB", &KnownSession{Title: "the record's own", Capabilities: []string{"aside"}, Topics: []string{kept, left}, Principal: principal, PrincipalRecorded: true, Scope: NewKnownScope(principal, []string{"PUB"})}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			clock := time.Now()
			known := openKnown(t, func() time.Time { return clock })
			const sessionID = "ses_interest_change_removes"
			before := clock.Add(-time.Hour).UnixMilli()
			if row.stored != nil {
				stored := *row.stored
				stored.SessionID, stored.LastSeen = sessionID, before
				value, err := json.Marshal(stored)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := known.watch().KV().Put(sessionID, value); err != nil {
					t.Fatalf("write the record: %v", err)
				}
				testwait.Eventually(t, "the copy of the record", func() bool {
					held, found := known.Get(sessionID)
					return found && held.LastSeen == stored.LastSeen
				})
			}
			change := KnownSession{SessionID: sessionID, Title: "the interest change's", Capabilities: []string{"steer"}, Topics: []string{kept, added}}
			entry := SessionEntry{Title: "the entry's", Capabilities: []string{"entry-cap"}, Projects: []string{"PUB"}, AdmissionToken: "admission-a", BrokerToken: true, UpdatedAt: 1, CredentialAt: 1}
			if err := known.RecordWithin(testwait.Context(t), change, entry, false, nil); err != nil {
				t.Fatalf("record the interest change: %v", err)
			}
			got, found, err := known.Read(testwait.Context(t), sessionID)
			if err != nil {
				t.Fatalf("read the record after the interest change: %v", err)
			}
			if row.stored == nil {
				if !found || got.Title != entry.Title || !slices.Equal(got.Capabilities, entry.Capabilities) || !slices.Equal(got.Topics, change.Topics) ||
					got.LastSeen != clock.UnixMilli() || got.PrincipalRecorded || got.ScopeRecorded() || !slices.Equal(got.ScopeProjects(), entry.Projects) {
					t.Errorf("an interest change of a session with no record wrote %+v (found %t); want the entry's own registration: its title %q, capabilities %v and projects %v, the row's topics %v, the clock's time and no principal recorded",
						got, found, entry.Title, entry.Capabilities, entry.Projects, change.Topics)
				}
				return
			}
			if !found || got.Title != row.stored.Title || !slices.Equal(got.Capabilities, row.stored.Capabilities) || !slices.Equal(got.Topics, []string{kept}) {
				t.Errorf("after the interest change the record reads %+v (found %t); want its own title %q and capabilities %v, with only %s of its topics left",
					got, found, row.stored.Title, row.stored.Capabilities, kept)
			}
			switch {
			case row.movesTime && got.LastSeen != clock.UnixMilli():
				t.Errorf("control: an interest change on a record whose scope covers its registration left last_seen at %d; want the clock's %d", got.LastSeen, clock.UnixMilli())
			case !row.movesTime && got.LastSeen != before:
				t.Errorf("an interest change on a record with no scope moved its last_seen from %d to %d; want it kept, since such a write only takes topics off", before, got.LastSeen)
			}
		})
	}
}

func TestAnUnsubscribeWhileARegistrationsWriteIsHeldBringsNoRecordPastTheRetentionBack(t *testing.T) {
	t.Parallel()
	const kept, left = "notifications.team.kept", "notifications.team.left"
	const earlier, later = "person:ada@example.com", "person:grace@example.com"
	for _, row := range []struct {
		name       string
		age        time.Duration
		expired    bool
		registrant string
	}{
		{"a record past the retention, the registration as another principal", KnownSessionRetention + time.Hour, true, later},
		{"a record past the retention, the registration as the same principal", KnownSessionRetention + time.Hour, true, earlier},
		{"control: a record inside the retention", time.Hour, false, later},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			clock := time.Now()
			known := openKnown(t, func() time.Time { return clock })
			ctx := testwait.Context(t)
			const sessionID = "ses_unsubscribe_over_an_aged_record"
			old := KnownSession{SessionID: sessionID, Title: "the earlier registration's", Capabilities: []string{"aside"}, Topics: []string{kept, left},
				LastSeen: clock.Add(-row.age).UnixMilli(), Principal: earlier, PrincipalRecorded: true, Scope: NewKnownScope(earlier, []string{"PUB"})}
			value, err := json.Marshal(old)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := known.watch().KV().Put(sessionID, value); err != nil {
				t.Fatalf("write the earlier registration's record: %v", err)
			}
			admission, err := known.AdmitRegistration(ctx, sessionID, row.registrant, nil, nil)
			if err != nil {
				t.Fatalf("admit the later registration: %v", err)
			}
			if err := known.RecordWithin(ctx, KnownSession{SessionID: sessionID, Topics: []string{kept}}, registrationNaming("PUB"), false, nil); err != nil {
				t.Fatalf("record the unsubscribe: %v", err)
			}
			got, found, err := known.Read(ctx, sessionID)
			if err != nil {
				t.Fatalf("read the record after the unsubscribe: %v", err)
			}
			switch {
			case row.expired && found:
				t.Errorf("an unsubscribe while the later registration's write was held brought the record past the retention back: %+v; want no record", got)
			case !row.expired && (!found || got.Title != old.Title || !slices.Equal(got.Topics, []string{kept})):
				t.Errorf("control: after the unsubscribe the record reads %+v (found %t); want its own title %q with only %s of its topics left", got, found, old.Title, kept)
			}
			registered := KnownSession{SessionID: sessionID, Title: "the later registration's", Capabilities: []string{"steer"}, Topics: []string{kept, left}, Principal: row.registrant, Scope: NewKnownScope(row.registrant, []string{"PUB"})}
			if err := known.RecordRegistrationWithin(ctx, admission, registered, nil); !errors.Is(err, ErrRecordWrittenSince) {
				t.Errorf("the later registration's write, held until after the unsubscribe, answered %v; want %v, so that registration sends again", err, ErrRecordWrittenSince)
			}
			if stored := storedRecord(t, known, sessionID); slices.Contains(stored.Topics, left) {
				t.Errorf("the stored record follows %s, which the session unsubscribed while its registration's write was held: %+v", left, stored)
			}
		})
	}
}

func TestAnUnsubscribeOfATopicTheRecordLacksStillFencesARegistrationWriteHeldBehindIt(t *testing.T) {
	t.Parallel()
	const kept, unsubscribed = "notifications.team.kept", "notifications.team.unsubscribed"
	const principal = "person:ada@example.com"
	for _, row := range []struct {
		name      string
		age       time.Duration
		scope     *KnownScope
		movesTime bool
	}{
		{"a record past the retention", KnownSessionRetention + time.Hour, NewKnownScope(principal, []string{"PUB"}), false},
		{"a record with no scope", time.Hour, nil, false},
		{"a record with no scope written inside the refresh age", time.Minute, nil, false},
		{"a record whose scope does not cover the registration", time.Hour, NewKnownScope(principal, []string{"PRIV"}), false},
		{"control: a record whose scope covers the registration", time.Hour, NewKnownScope(principal, []string{"PUB"}), true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			clock := time.Now()
			known := openKnown(t, func() time.Time { return clock })
			ctx := testwait.Context(t)
			const sessionID = "ses_unsubscribe_of_a_topic_the_record_lacks"
			old := KnownSession{SessionID: sessionID, Title: "the earlier registration's", Capabilities: []string{"aside"}, Topics: []string{kept},
				LastSeen: clock.Add(-row.age).UnixMilli(), Principal: principal, PrincipalRecorded: true, Scope: row.scope}
			value, err := json.Marshal(old)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := known.watch().KV().Put(sessionID, value); err != nil {
				t.Fatalf("write the earlier registration's record: %v", err)
			}
			admission, err := known.AdmitRegistration(ctx, sessionID, principal, nil, nil)
			if err != nil {
				t.Fatalf("admit the registration: %v", err)
			}
			if err := known.RecordWithin(ctx, KnownSession{SessionID: sessionID, Topics: []string{kept}}, registrationNaming("PUB"), false, nil); err != nil {
				t.Fatalf("record the unsubscribe of %s: %v", unsubscribed, err)
			}
			wantSeen := old.LastSeen
			if row.movesTime {
				wantSeen = clock.UnixMilli()
			}
			if after := storedRecord(t, known, sessionID); after.LastSeen != wantSeen || after.Title != old.Title || !slices.Equal(after.Topics, old.Topics) {
				t.Errorf("the unsubscribe changed the record to %+v; want its fields kept and last_seen %d", after, wantSeen)
			}
			registered := KnownSession{SessionID: sessionID, Title: "the later registration's", Capabilities: []string{"steer"}, Topics: []string{kept, unsubscribed}, Principal: principal, Scope: NewKnownScope(principal, []string{"PUB"})}
			if err := known.RecordRegistrationWithin(ctx, admission, registered, nil); !errors.Is(err, ErrRecordWrittenSince) {
				t.Errorf("the registration's write, held until after the unsubscribe, answered %v; want %v, so that registration sends again", err, ErrRecordWrittenSince)
			}
			if stored := storedRecord(t, known, sessionID); slices.Contains(stored.Topics, unsubscribed) {
				t.Errorf("the stored record follows %s, which the session unsubscribed while its registration's write was held: %+v", unsubscribed, stored)
			}
		})
	}
}

func TestAnInterestChangeOverADamagedRecordOfARegistrationWithNoCredentialRecordsNoScope(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_known_damaged_no_credential"
	topics := kvchunktest.Topics("uncredentialed", 400)
	entry := SessionEntry{Title: "the PUB registration's", Capabilities: []string{"steer"}, Projects: []string{"PUB"}, AdmissionToken: "admission-pub", BrokerToken: true, UpdatedAt: 1, CredentialAt: 1}
	for _, row := range []struct {
		name    string
		damaged bool
	}{
		{"a chunked record missing a chunk", true},
		{"control: the chunked record whole", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			conn := kvchunktest.SmallPayloadNATS(t)
			known := openKnownOn(t, conn, stillNow())
			ctx := testwait.Context(t)
			if err := register(t, known, KnownSession{SessionID: sessionID, Title: "the registration with no credential", Topics: topics}); err != nil {
				t.Fatalf("record the registration: %v", err)
			}
			if head, _, err := known.Read(ctx, sessionID); err != nil || !head.PrincipalRecorded || head.Principal != "" {
				t.Fatalf("the registration's record names %q, recorded %t (%v); the row needs no principal, recorded", head.Principal, head.PrincipalRecorded, err)
			}
			if row.damaged {
				kv := rawKnown(t, conn)
				chunks := kvchunktest.LiveChunkKeys(t, kv)
				if err := kv.Delete(chunks[len(chunks)/2]); err != nil {
					t.Fatalf("delete a chunk: %v", err)
				}
			}
			if err := known.RecordWithin(ctx, KnownSession{SessionID: sessionID, Topics: topics[:len(topics)-1]}, entry, false, nil); err != nil {
				t.Fatalf("record the interest change: %v", err)
			}
			record, found, err := known.Read(ctx, sessionID)
			if err != nil || !found {
				t.Fatalf("Read after the interest change = %t, %v; want the record", found, err)
			}
			if len(record.ScopeProjects()) != 0 || row.damaged && (record.Scope != nil || record.ScopeRecorded()) {
				t.Errorf("the record holds the scope %v, recorded %t; want no project, and over the damaged record no scope at all", record.ScopeProjects(), record.ScopeRecorded())
			}
			if !record.PrincipalRecorded || record.Principal != "" {
				t.Errorf("the record names %q, recorded %t; want the registration's none, recorded", record.Principal, record.PrincipalRecorded)
			}
		})
	}
}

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

func TestAnInterestChangeInsideTheRefreshAgeSkipsItsWriteOnlyForTheEntrysOwnRegistrationAndTopics(t *testing.T) {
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
		{"control: the same registration with the record's own topics", title, aside, []string{kept}, []string{kept}, copyCurrent, false},
		{"control: the same registration, whose record holds no topics and whose row holds none", title, aside, []string{}, []string{}, copyCurrent, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			clock := time.Now()
			reads := &leaderReads{}
			known, cache := observedKnown(t, func() time.Time { return clock }, WithKnownSessionBucketWrap(reads.wrap))
			ctx := testwait.Context(t)
			const sessionID = "ses_refresh_skip"
			record := KnownSession{SessionID: sessionID, Title: title, Capabilities: row.capabilities, Topics: row.stored,
				LastSeen: clock.Add(-time.Minute).UnixMilli(), Principal: principal, PrincipalRecorded: true, Scope: NewKnownScope(principal, []string{"PUB"})}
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
				waitClosed(t, hold.reached, "the watcher to reach the record's write")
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
					waitClosed(t, hold.done, "the copy to take the record")
				}
				reads.before.Store(&catchUp)
			}
			entry := SessionEntry{Title: row.title, Capabilities: append([]string{}, row.capabilities...), Projects: []string{"PUB"}, BrokerToken: true, UpdatedAt: clock.UnixMilli(), CredentialAt: clock.UnixMilli()}
			if err := known.RecordWithin(ctx, KnownSession{SessionID: sessionID, Topics: row.topics}, entry, false, nil); err != nil {
				t.Fatalf("record the unsubscribe of %s: %v", unsubscribed, err)
			}
			if !row.fenced {
				if head, err := known.watch().KV().Get(sessionID); err != nil || head.Revision() != before {
					t.Errorf("control: an interest change of the record's own registration and topics inside the refresh age left %v, %v; want revision %d, no write", head, err, before)
				}
				return
			}
			registered := KnownSession{SessionID: sessionID, Title: row.title, Capabilities: row.capabilities, Topics: append(slices.Clone(row.topics), unsubscribed), Principal: principal, Scope: NewKnownScope(principal, []string{"PUB"})}
			if err := known.RecordRegistrationWithin(ctx, admission, registered, nil); !errors.Is(err, ErrRecordWrittenSince) {
				t.Errorf("the registration's write, held until after the unsubscribe, answered %v; want %v, so that registration sends again", err, ErrRecordWrittenSince)
			}
			if stored := storedRecord(t, known, sessionID); slices.Contains(stored.Topics, unsubscribed) {
				t.Errorf("the stored record follows %s, which the session unsubscribed while its registration's write was held: %+v", unsubscribed, stored)
			}
		})
	}
}
