package session

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/kvchunk/kvchunktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func storedRecord(t *testing.T, known *KnownSessions, sessionID string) KnownSession {
	t.Helper()
	entry, err := known.watch().KV().Get(sessionID)
	if err != nil {
		t.Fatalf("read %s's record from the bucket: %v", sessionID, err)
	}
	var record KnownSession
	if err := json.Unmarshal(entry.Value(), &record); err != nil {
		t.Fatalf("decode %s's record %s: %v", sessionID, entry.Value(), err)
	}
	return record
}

func storedPrincipal(t *testing.T, known *KnownSessions, sessionID string) string {
	t.Helper()
	return storedRecord(t, known, sessionID).Principal
}

func register(t *testing.T, known *KnownSessions, record KnownSession) error {
	t.Helper()
	admission, err := known.AdmitRegistration(testwait.Context(t), record.SessionID, record.Principal, nil, nil)
	if err != nil {
		t.Fatalf("admit %s's registration as %q: %v", record.SessionID, record.Principal, err)
	}
	return known.RecordRegistrationWithin(testwait.Context(t), admission, record, nil)
}

func seedRecord(ctx context.Context, known *KnownSessions, record KnownSession) error {
	watcher := known.watch()
	if watcher == nil {
		return nil
	}
	return known.writeOverLeader(ctx, watcher, record.SessionID, "seed", knownWrite{kind: knownRegistration, record: record}, nil)
}

func registrationNaming(projects ...string) SessionEntry {
	return SessionEntry{UpdatedAt: 1, CredentialAt: 1, Projects: projects}
}

func TestKnownSessionsKeepThePrincipalAWriteDoesNotCarry(t *testing.T) {
	t.Parallel()
	const (
		sessionID = "ses_principal"
		person    = "ada@example.com"
		service   = "example-fleet"
	)
	clock := &knownClock{at: time.Now()}
	known := openKnown(t, clock.Now)
	ctx := context.Background()
	requirePrincipal := func(t *testing.T, after, want string) {
		t.Helper()
		record, ok := known.Get(sessionID)
		if !ok {
			t.Fatalf("after %s the store holds no record of %s", after, sessionID)
		}
		if record.Principal != want {
			t.Errorf("after %s the record's principal is %q, want %q", after, record.Principal, want)
		}
		if stored := storedPrincipal(t, known, sessionID); stored != want {
			t.Errorf("after %s the bucket's record holds principal %q, want %q", after, stored, want)
		}
	}

	if err := register(t, known, KnownSession{SessionID: sessionID, Topics: []string{"notifications.team.first", "notifications.team.second"}, Principal: person}); err != nil {
		t.Fatalf("record the registration: %v", err)
	}
	requirePrincipal(t, "a registration on a person's credential", person)

	t.Run("an interest change, which carries no principal, keeps it", func(t *testing.T) {
		changed := []string{"notifications.team.second"}
		if err := known.RecordWithin(ctx, KnownSession{SessionID: sessionID, Topics: changed}, registrationNaming(), false, nil); err != nil {
			t.Fatalf("record the interest change: %v", err)
		}
		requirePrincipal(t, "an interest change", person)
		if record, _ := known.Get(sessionID); !slices.Equal(record.Topics, changed) {
			t.Errorf("the record's topics are %v, want the interest change's %v", record.Topics, changed)
		}
	})

	t.Run("a rewrite of unchanged content past the refresh age keeps it", func(t *testing.T) {
		before, _ := known.Get(sessionID)
		clock.set(clock.Now().Add(KnownSessionRefreshAge + time.Minute))
		if err := known.RecordWithin(ctx, KnownSession{SessionID: sessionID, Topics: before.Topics}, registrationNaming(), false, nil); err != nil {
			t.Fatalf("rewrite the record: %v", err)
		}
		if record, _ := known.Get(sessionID); record.LastSeen != clock.Now().UnixMilli() {
			t.Fatalf("the rewrite left last_seen at %d, want the clock's %d: it was not written", record.LastSeen, clock.Now().UnixMilli())
		}
		requirePrincipal(t, "a rewrite past the refresh age", person)
	})

	t.Run("a clean stop keeps it", func(t *testing.T) {
		clock.set(clock.Now().Add(time.Minute))
		if err := known.TouchWithin(ctx, sessionID, registrationNaming(), nil); err != nil {
			t.Fatalf("touch: %v", err)
		}
		requirePrincipal(t, "a clean stop", person)
	})

	t.Run("a write that is no registration's keeps it, whatever principal the record carries, inside the refresh age too", func(t *testing.T) {
		before, _ := known.Get(sessionID)
		if err := known.RecordWithin(ctx, KnownSession{SessionID: sessionID, Topics: before.Topics, Principal: service, PrincipalRecorded: true}, registrationNaming(), false, nil); err != nil {
			t.Fatalf("record a write carrying another principal: %v", err)
		}
		requirePrincipal(t, "a write that is no registration's carrying another principal", person)
		clock.set(clock.Now().Add(KnownSessionRefreshAge + time.Minute))
		if err := known.RecordWithin(ctx, KnownSession{SessionID: sessionID, Topics: before.Topics, Principal: service, PrincipalRecorded: true}, registrationNaming(), false, nil); err != nil {
			t.Fatalf("record a write carrying another principal past the refresh age: %v", err)
		}
		if record, _ := known.Get(sessionID); record.LastSeen != clock.Now().UnixMilli() {
			t.Fatalf("the write left last_seen at %d, want the clock's %d: it was not written", record.LastSeen, clock.Now().UnixMilli())
		}
		requirePrincipal(t, "a write that is no registration's carrying another principal, past the refresh age", person)
	})

	t.Run("a registration on a credential that proves no principal records none", func(t *testing.T) {
		before, _ := known.Get(sessionID)
		if err := register(t, known, KnownSession{SessionID: sessionID, Topics: before.Topics}); err != nil {
			t.Fatalf("record the registration: %v", err)
		}
		requirePrincipal(t, "a registration that proves no principal", "")
	})
}

// Only a registration creates a known-session record. A write that is no registration's - an
// interest change (RecordWithin), a clean stop (TouchWithin) - knows no principal, so a record it
// created would name none recorded, which the handover gate reads as a principal nobody recorded
// and refuses the handover over, where a handover from a session with no record waits for that
// session's registration to record one. So such a write over a session whose record the bucket's
// leader does not hold - a key the stream holds no message for, or a delete marker - writes nothing
// and answers nil, even where this listener's copy still holds the record. Each case fails where
// the write creates the record; the control is the same writes over a record the leader holds,
// which they update keeping its principal.
func TestOnlyARegistrationCreatesAKnownSessionRecord(t *testing.T) {
	t.Parallel()
	const person = "ada@example.com"
	known := openKnown(t, stillNow())
	ctx := context.Background()
	leader := func(t *testing.T, sessionID string) bus.LeaderEntry {
		t.Helper()
		stored, err := known.watch().KV().ReadFromLeader(ctx, sessionID)
		if err != nil {
			t.Fatalf("read %s's record from the bucket's leader: %v", sessionID, err)
		}
		return stored
	}
	read := func(t *testing.T, sessionID string) (KnownSession, bool) {
		t.Helper()
		record, found, err := known.Read(ctx, sessionID)
		if err != nil {
			t.Fatalf("read %s from the bucket's leader: %v", sessionID, err)
		}
		return record, found
	}
	deleted := func(t *testing.T, sessionID string) uint64 {
		t.Helper()
		if err := register(t, known, KnownSession{SessionID: sessionID, Topics: []string{"notifications.team.deleted"}, Principal: person}); err != nil {
			t.Fatalf("record the registration: %v", err)
		}
		if err := known.watch().KV().Legacy().Delete(sessionID); err != nil {
			t.Fatalf("delete %s's record: %v", sessionID, err)
		}
		marker := leader(t, sessionID)
		if marker.Kind != bus.LeaderMarker {
			t.Fatalf("control: the leader holds a message of kind %d for %s after the delete; the case needs its delete marker", marker.Kind, sessionID)
		}
		return marker.Revision
	}
	holdInCopy := func(t *testing.T, sessionID string, revision uint64) {
		t.Helper()
		watcher := known.watch()
		_, epoch := watcher.Handle()
		known.mu.Lock()
		known.records.Put(watcher, epoch, sessionID, newKnownRow(KnownSession{SessionID: sessionID, Topics: []string{"notifications.team.held"}, LastSeen: time.Now().UnixMilli(), Principal: person, PrincipalRecorded: true}, kvchunk.Layout{}), revision+1000)
		known.mu.Unlock()
		if _, ok := known.Get(sessionID); !ok {
			t.Fatalf("control: the copy holds no record of %s; the case needs it held", sessionID)
		}
	}
	for _, row := range []struct {
		name, sessionID string
		prepare         func(t *testing.T, sessionID string)
		write           func(sessionID string) error
	}{
		{"case: an interest change of a session that never registered writes nothing", "ses_create_never",
			func(*testing.T, string) {},
			func(sessionID string) error {
				return known.RecordWithin(ctx, KnownSession{SessionID: sessionID, Topics: []string{"notifications.team.never"}}, registrationNaming(), false, nil)
			}},
		{"case: an interest change of a session whose record was deleted writes nothing", "ses_create_deleted",
			func(t *testing.T, sessionID string) { deleted(t, sessionID) },
			func(sessionID string) error {
				return known.RecordWithin(ctx, KnownSession{SessionID: sessionID, Topics: []string{"notifications.team.deleted-changed"}}, registrationNaming(), false, nil)
			}},
		{"case: a clean stop of a session the copy holds and the stream holds no message for writes nothing", "ses_create_touch_absent",
			func(t *testing.T, sessionID string) { holdInCopy(t, sessionID, 0) },
			func(sessionID string) error { return known.TouchWithin(ctx, sessionID, registrationNaming(), nil) }},
		{"case: a clean stop of a session the copy holds and whose record was deleted writes nothing", "ses_create_touch_deleted",
			func(t *testing.T, sessionID string) { holdInCopy(t, sessionID, deleted(t, sessionID)) },
			func(sessionID string) error { return known.TouchWithin(ctx, sessionID, registrationNaming(), nil) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			row.prepare(t, row.sessionID)
			before := leader(t, row.sessionID)
			if err := row.write(row.sessionID); err != nil {
				t.Errorf("the write answered %v; want nil", err)
			}
			if record, found := read(t, row.sessionID); found {
				t.Errorf("the bucket's leader holds %+v after the write; want no record", record)
			}
			if after := leader(t, row.sessionID); after.Kind != before.Kind || after.Revision != before.Revision {
				t.Errorf("the leader holds a message of kind %d at revision %d after the write; want the one before it, of kind %d at %d", after.Kind, after.Revision, before.Kind, before.Revision)
			}
		})
	}

	t.Run("control: an interest change and a clean stop of a session whose record the leader holds update it, keeping its principal", func(t *testing.T) {
		const sessionID = "ses_create_held"
		if err := register(t, known, KnownSession{SessionID: sessionID, Topics: []string{"notifications.team.held", "notifications.team.held-changed"}, Principal: person}); err != nil {
			t.Fatalf("record the registration: %v", err)
		}
		registered := leader(t, sessionID).Revision
		changed := []string{"notifications.team.held-changed"}
		if err := known.RecordWithin(ctx, KnownSession{SessionID: sessionID, Topics: changed}, registrationNaming(), true, nil); err != nil {
			t.Fatalf("record the interest change: %v", err)
		}
		record, found := read(t, sessionID)
		if !found || !slices.Equal(record.Topics, changed) || record.Principal != person || !record.PrincipalRecorded {
			t.Errorf("after the interest change Read = %+v, %t; want the record naming %v and %q, recorded", record, found, changed, person)
		}
		changedAt := leader(t, sessionID).Revision
		if changedAt <= registered {
			t.Errorf("the interest change left the record at revision %d; want it written past the registration's %d", changedAt, registered)
		}
		if err := known.TouchWithin(ctx, sessionID, registrationNaming(), nil); err != nil {
			t.Fatalf("touch: %v", err)
		}
		if record, found := read(t, sessionID); !found || record.Principal != person || !record.PrincipalRecorded {
			t.Errorf("after the clean stop Read = %+v, %t; want the record naming %q, recorded", record, found, person)
		}
		if touchedAt := leader(t, sessionID).Revision; touchedAt <= changedAt {
			t.Errorf("the clean stop left the record at revision %d; want it written past the interest change's %d", touchedAt, changedAt)
		}
	})
}

// If this test fails because it is brittle, delete it.
func TestKnownSessionsReadThePrincipalTheBucketHolds(t *testing.T) {
	t.Parallel()
	const (
		person  = "ada@example.com"
		service = "example-fleet"
	)
	clock := time.Now()
	known := openKnown(t, func() time.Time { return clock })
	ctx := context.Background()
	read := func(t *testing.T, sessionID string) (KnownSession, bool) {
		t.Helper()
		record, found, err := known.Read(ctx, sessionID)
		if err != nil {
			t.Fatalf("read %s from the bucket's leader: %v", sessionID, err)
		}
		return record, found
	}
	putRaw := func(t *testing.T, sessionID string, record any) uint64 {
		t.Helper()
		value, err := json.Marshal(record)
		if err != nil {
			t.Fatalf("encode %s's record: %v", sessionID, err)
		}
		revision, err := known.watch().KV().Put(sessionID, value)
		if err != nil {
			t.Fatalf("put %s's record: %v", sessionID, err)
		}
		return revision
	}

	t.Run("a registration records its principal, none included", func(t *testing.T) {
		const sessionID = "ses_read_none"
		if err := register(t, known, KnownSession{SessionID: sessionID, Topics: []string{"notifications.team.read"}}); err != nil {
			t.Fatalf("record the registration: %v", err)
		}
		record, found := read(t, sessionID)
		if !found || record.Principal != "" || !record.PrincipalRecorded {
			t.Errorf("Read = %+v, %t; want a record naming no principal, recorded", record, found)
		}
		if held, _ := known.Get(sessionID); !held.PrincipalRecorded {
			t.Errorf("the copy holds %+v; want the principal recorded", held)
		}
	})

	t.Run("a record an earlier build wrote names no recorded principal, and a keep leaves it so", func(t *testing.T) {
		const sessionID = "ses_read_earlier_build"
		putRaw(t, sessionID, map[string]any{"session_id": sessionID, "topics": []string{"notifications.team.earlier"}, "last_seen": clock.UnixMilli()})
		record, found := read(t, sessionID)
		if !found || record.PrincipalRecorded {
			t.Errorf("Read = %+v, %t; want a record whose principal is not recorded", record, found)
		}
		if err := known.RecordWithin(ctx, KnownSession{SessionID: sessionID, Topics: []string{"notifications.team.earlier-changed"}}, registrationNaming(), false, nil); err != nil {
			t.Fatalf("record the interest change: %v", err)
		}
		if record, _ := read(t, sessionID); record.PrincipalRecorded || record.Principal != "" {
			t.Errorf("after an interest change Read = %+v; want the principal still unrecorded", record)
		}
	})

	t.Run("a keep writes the principal the leader holds over a copy that is behind", func(t *testing.T) {
		const sessionID = "ses_read_stale_copy"
		if err := register(t, known, KnownSession{SessionID: sessionID, Topics: []string{"notifications.team.stale"}, Principal: person}); err != nil {
			t.Fatalf("record the first registration: %v", err)
		}
		revision := putRaw(t, sessionID, KnownSession{SessionID: sessionID, Topics: []string{"notifications.team.stale"}, LastSeen: clock.UnixMilli(), Principal: service, PrincipalRecorded: true})
		watcher := known.watch()
		_, epoch := watcher.Handle()
		known.mu.Lock()
		known.records.Put(watcher, epoch, sessionID, newKnownRow(KnownSession{SessionID: sessionID, Topics: []string{"notifications.team.stale"}, LastSeen: clock.UnixMilli(), Principal: person, PrincipalRecorded: true}, kvchunk.Layout{}), revision+1000)
		known.mu.Unlock()
		if held, _ := known.Get(sessionID); held.Principal != person {
			t.Fatalf("the copy holds %q; the test needs it behind, at %q", held.Principal, person)
		}
		if err := known.RecordWithin(ctx, KnownSession{SessionID: sessionID, Topics: []string{"notifications.team.stale-changed"}}, registrationNaming(), false, nil); err != nil {
			t.Fatalf("record the interest change: %v", err)
		}
		if stored := storedPrincipal(t, known, sessionID); stored != service {
			t.Errorf("the bucket's record names %q after the interest change; want the later registration's %q", stored, service)
		}
	})

	t.Run("a record past the retention, and a key that holds none, are no record", func(t *testing.T) {
		const sessionID = "ses_read_aged"
		putRaw(t, sessionID, KnownSession{SessionID: sessionID, LastSeen: clock.Add(-KnownSessionRetention - time.Minute).UnixMilli(), Principal: person, PrincipalRecorded: true})
		if record, found := read(t, sessionID); found {
			t.Errorf("Read of a record past the retention = %+v; want none", record)
		}
		if record, found := read(t, "ses_read_never"); found {
			t.Errorf("Read of a session that never registered = %+v; want none", record)
		}
	})

	t.Run("a store whose bucket is not open does not answer", func(t *testing.T) {
		var none *KnownSessions
		if _, _, err := none.Read(ctx, "ses_read_nil"); !errors.Is(err, ErrKnownSessionsUnavailable) {
			t.Errorf("Read on a nil store = %v; want %v", err, ErrKnownSessionsUnavailable)
		}
	})
}

var errLeaderSilent = errors.New("the stream's leader did not answer")

var errWriteRefused = errors.New("the bucket took no write")

type leaderSilent struct{ nats.KeyValue }

func (leaderSilent) NewestFromLeader(context.Context, string) (nats.KeyValueEntry, error) {
	return nil, errLeaderSilent
}

type writesRefused struct{ nats.KeyValue }

func (writesRefused) Put(string, []byte) (uint64, error) {
	return 0, errWriteRefused
}

func (writesRefused) Create(string, []byte) (uint64, error) {
	return 0, errWriteRefused
}

func (writesRefused) Update(string, []byte, uint64) (uint64, error) {
	return 0, errWriteRefused
}

func behindCopy(t *testing.T, known *KnownSessions, sessionID string, topics []string, lastSeen int64, bucketPrincipal, copyPrincipal string) uint64 {
	t.Helper()
	value, err := json.Marshal(KnownSession{SessionID: sessionID, Topics: topics, LastSeen: lastSeen, Principal: bucketPrincipal, PrincipalRecorded: true,
		Scope: NewKnownScope(bucketPrincipal, nil)})
	if err != nil {
		t.Fatal(err)
	}
	watcher := known.watch()
	revision, err := watcher.KV().Put(sessionID, value)
	if err != nil {
		t.Fatalf("put %s's record: %v", sessionID, err)
	}
	_, epoch := watcher.Handle()
	known.mu.Lock()
	known.records.Put(watcher, epoch, sessionID, newKnownRow(KnownSession{SessionID: sessionID, Topics: topics, LastSeen: lastSeen, Principal: copyPrincipal, PrincipalRecorded: true,
		Scope: NewKnownScope(copyPrincipal, nil)}, kvchunk.Layout{}), revision+1000)
	known.mu.Unlock()
	if held, _ := known.Get(sessionID); held.Principal != copyPrincipal {
		t.Fatalf("the copy holds %q; the test needs it at %q", held.Principal, copyPrincipal)
	}
	return revision
}

// If this test fails because it is brittle, delete it.
func TestKnownSessionsWriteNoPrincipalTheLeaderDidNotConfirm(t *testing.T) {
	t.Parallel()
	const (
		person  = "ada@example.com"
		service = "example-fleet"
	)
	clock := time.Now()
	now := func() time.Time { return clock }
	revisionOf := func(t *testing.T, known *KnownSessions, sessionID string) uint64 {
		t.Helper()
		entry, err := known.watch().KV().Get(sessionID)
		if err != nil {
			t.Fatalf("read %s's record from the bucket: %v", sessionID, err)
		}
		return entry.Revision()
	}

	t.Run("case: a registration the copy holds unchanged is written where the admission cleared the leader's record of another principal", func(t *testing.T) {
		t.Parallel()
		known := openKnown(t, now)
		const sessionID = "ses_confirm_registration_behind"
		topics := []string{"notifications.team.confirm"}
		behindCopy(t, known, sessionID, topics, clock.UnixMilli(), service, person)
		if err := register(t, known, KnownSession{SessionID: sessionID, Topics: topics, Principal: person}); err != nil {
			t.Fatalf("record the registration: %v", err)
		}
		if stored := storedPrincipal(t, known, sessionID); stored != person {
			t.Errorf("the bucket's record names %q after the session registered as %q; want the registration's", stored, person)
		}
	})
	t.Run("control: a registration the copy and the leader hold unchanged is not written", func(t *testing.T) {
		t.Parallel()
		known := openKnown(t, now)
		const sessionID = "ses_confirm_registration_current"
		topics := []string{"notifications.team.confirm"}
		revision := behindCopy(t, known, sessionID, topics, clock.UnixMilli(), person, person)
		if err := register(t, known, KnownSession{SessionID: sessionID, Topics: topics, Principal: person}); err != nil {
			t.Fatalf("record the registration: %v", err)
		}
		if got := revisionOf(t, known, sessionID); got != revision {
			t.Errorf("the record is at revision %d after a registration of unchanged content; want it left at %d", got, revision)
		}
	})
	t.Run("case: a registration the copy holds unchanged is refused where another listener recorded another principal since its admission", func(t *testing.T) {
		t.Parallel()
		known := openKnown(t, now)
		const sessionID = "ses_confirm_registration_moved"
		topics := []string{"notifications.team.confirm"}
		behindCopy(t, known, sessionID, topics, clock.UnixMilli(), person, person)
		admission, err := known.AdmitRegistration(testwait.Context(t), sessionID, person, nil, nil)
		if err != nil || !admission.holds {
			t.Fatalf("the admission answered %+v, %v; the case needs it admitted on the record naming %q", admission, err, person)
		}
		revision := behindCopy(t, known, sessionID, topics, clock.UnixMilli(), service, person)
		err = known.RecordRegistrationWithin(testwait.Context(t), admission, KnownSession{SessionID: sessionID, Topics: topics, Principal: person}, nil)
		if !errors.Is(err, ErrPrincipalUnrecorded) {
			t.Errorf("the registration answered %v over a record written since its admission; want ErrPrincipalUnrecorded, for the route's 503", err)
		}
		if got, stored := revisionOf(t, known, sessionID), storedPrincipal(t, known, sessionID); got != revision || stored != service {
			t.Errorf("the record is at revision %d naming %q; want the other listener's at %d naming %q, untouched", got, stored, revision, service)
		}
	})
	t.Run("case: a registration the copy holds unchanged is refused where the leader does not answer", func(t *testing.T) {
		t.Parallel()
		known := openKnown(t, now)
		useKnownKV(t, known, leaderSilent{known.watch().KV().Legacy()})
		const sessionID = "ses_confirm_registration_silent"
		topics := []string{"notifications.team.confirm"}
		behindCopy(t, known, sessionID, topics, clock.UnixMilli(), service, person)
		_, err := known.AdmitRegistration(testwait.Context(t), sessionID, person, nil, nil)
		if !errors.Is(err, ErrPrincipalUnrecorded) {
			t.Errorf("the registration's admission answered %v while the leader was silent; want ErrPrincipalUnrecorded", err)
		}
		if stored := storedPrincipal(t, known, sessionID); stored != service {
			t.Errorf("the bucket's record names %q after a registration as %q the leader did not answer for; want the later registration's %q, untouched", stored, person, service)
		}
	})

	t.Run("case: a keep whose leader read does not answer writes nothing", func(t *testing.T) {
		t.Parallel()
		known := openKnown(t, now)
		useKnownKV(t, known, leaderSilent{known.watch().KV().Legacy()})
		const sessionID = "ses_confirm_keep_silent"
		behindCopy(t, known, sessionID, []string{"notifications.team.keep"}, clock.UnixMilli(), service, person)
		if err := known.RecordWithin(testwait.Context(t), KnownSession{SessionID: sessionID, Topics: []string{"notifications.team.keep-changed"}}, registrationNaming(), false, nil); err == nil {
			t.Errorf("an interest change whose leader read did not answer answered no error; want the read's")
		}
		if stored := storedPrincipal(t, known, sessionID); stored != service {
			t.Errorf("the bucket's record names %q after the interest change; want the later registration's %q, untouched", stored, service)
		}
	})
	t.Run("control: a keep whose leader read answers writes the leader's principal", func(t *testing.T) {
		t.Parallel()
		known := openKnown(t, now)
		const sessionID = "ses_confirm_keep_answered"
		behindCopy(t, known, sessionID, []string{"notifications.team.keep"}, clock.UnixMilli(), service, person)
		if err := known.RecordWithin(testwait.Context(t), KnownSession{SessionID: sessionID, Topics: []string{"notifications.team.keep-changed"}}, registrationNaming(), false, nil); err != nil {
			t.Fatalf("record the interest change: %v", err)
		}
		if stored := storedPrincipal(t, known, sessionID); stored != service {
			t.Errorf("the bucket's record names %q after the interest change; want the later registration's %q", stored, service)
		}
	})

	for _, row := range []struct {
		name, sessionID                string
		admits, between                string
		handle                         func(nats.KeyValue) nats.KeyValue
		unrecorded, stands, readFailed bool
	}{
		{"case: a registration's write fails while the leader names another principal, recorded since the admission", "ses_confirm_unrecorded_leader",
			person, service, func(kv nats.KeyValue) nats.KeyValue { return writesRefused{kv} }, true, false, false},
		{"case: a registration's write fails while the leader is silent, its admission having cleared another principal", "ses_confirm_unrecorded_copy",
			person, "", func(kv nats.KeyValue) nats.KeyValue { return leaderSilent{writesRefused{kv}} }, true, false, true},
		{"case: a registration's write fails while the leader is silent and the record names the registration's own principal", "ses_confirm_unrecorded_copy_same",
			service, "", func(kv nats.KeyValue) nats.KeyValue { return leaderSilent{writesRefused{kv}} }, true, false, true},
		{"control: a registration's write fails while the leader names the registration's own principal", "ses_confirm_unrecorded_same",
			service, "", func(kv nats.KeyValue) nats.KeyValue { return writesRefused{kv} }, false, true, false},
		{"control: a registration's write fails while the leader names none, its admission having cleared another principal", "ses_confirm_unrecorded_cleared",
			person, "", func(kv nats.KeyValue) nats.KeyValue { return writesRefused{kv} }, false, false, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			known := openKnown(t, now)
			sessionID := row.sessionID
			if err := register(t, known, KnownSession{SessionID: sessionID, Topics: []string{"notifications.team.first"}, Principal: service}); err != nil {
				t.Fatalf("record the first registration: %v", err)
			}
			admission, err := known.AdmitRegistration(testwait.Context(t), sessionID, row.admits, nil, nil)
			if err != nil {
				t.Fatalf("admit the registration as %q: %v", row.admits, err)
			}
			if row.between != "" {
				behindCopy(t, known, sessionID, []string{"notifications.team.between"}, clock.UnixMilli(), row.between, row.between)
			}
			useKnownKV(t, known, row.handle(known.watch().KV().Legacy()))
			err = known.RecordRegistrationWithin(testwait.Context(t), admission, KnownSession{SessionID: sessionID, Topics: []string{"notifications.team.second"}, Principal: row.admits}, nil)
			if err == nil {
				t.Fatalf("a registration through a bucket that takes no write answered no error")
			}
			if got := errors.Is(err, ErrPrincipalUnrecorded); got != row.unrecorded {
				t.Errorf("the failed registration's error %q is ErrPrincipalUnrecorded: %t; want %t", err, got, row.unrecorded)
			}
			if got := errors.Is(err, ErrRecordStands); got != row.stands {
				t.Errorf("the failed registration's error %q is ErrRecordStands: %t; want %t", err, got, row.stands)
			}
			if got := errors.Is(err, errLeaderSilent); got != row.readFailed {
				t.Errorf("the failed registration's error %q wraps the leader read's failure: %t; want %t", err, got, row.readFailed)
			}
			if got := errors.Is(err, errWriteRefused); got == row.readFailed {
				t.Errorf("the failed registration's error %q wraps the write's refusal: %t; want %t", err, got, !row.readFailed)
			}
			if !strings.Contains(err.Error(), errWriteRefused.Error()) {
				t.Errorf("the failed registration's error %q does not name the write's failure", err)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestKnownSessionsARegistrationThroughAStoreNotOpenRecordsNoPrincipal(t *testing.T) {
	t.Parallel()
	const (
		sessionID = "ses_registration_not_open"
		person    = "ada@example.com"
		service   = "example-fleet"
	)
	clock := time.Now()
	open := openKnown(t, func() time.Time { return clock })
	if err := register(t, open, KnownSession{SessionID: sessionID, Principal: service}); err != nil {
		t.Fatalf("record the registration as %s through the open store: %v", service, err)
	}
	seed, public := testnats.User(t)
	denied := testnats.StartNkeyGranted(t, public, "nothing.this.store.uses")
	conn, err := testnats.ConnectSeed(t, denied.URL, seed)
	if err != nil {
		t.Fatalf("connect as the user whose grant does not carry the bucket: %v", err)
	}
	t.Cleanup(conn.Close)
	notOpen, err := OpenKnownSessions(testwait.Context(t), conn, WithKnownSessionReplicas(1), withKnownSessionRetry(time.Hour, time.Hour))
	if err != nil {
		t.Fatalf("open the store over a bucket its user may not open: %v", err)
	}
	t.Cleanup(notOpen.StopWatch)
	if notOpen.watch() != nil {
		t.Fatal("the store the case registers through has its bucket open; the case needs it not open")
	}

	notOpenAdmission, err := notOpen.AdmitRegistration(testwait.Context(t), sessionID, person, nil, nil)
	t.Run("case: the admission of a registration through the store whose bucket is not open", func(t *testing.T) {
		if !errors.Is(err, ErrKnownSessionsUnavailable) || errors.Is(err, ErrPrincipalUnrecorded) {
			t.Errorf("the admission answered %v; want %v, not %v", err, ErrKnownSessionsUnavailable, ErrPrincipalUnrecorded)
		}
	})
	t.Run("case: a registration as another principal through the store whose bucket is not open", func(t *testing.T) {
		err := notOpen.RecordRegistrationWithin(testwait.Context(t), notOpenAdmission, KnownSession{SessionID: sessionID, Principal: person}, nil)
		if !errors.Is(err, ErrKnownSessionsUnavailable) || errors.Is(err, ErrPrincipalUnrecorded) {
			t.Errorf("the registration answered %v; want %v, not %v", err, ErrKnownSessionsUnavailable, ErrPrincipalUnrecorded)
		}
		if stored := storedPrincipal(t, open, sessionID); stored != service {
			t.Fatalf("the bucket's record names %q; the case needs it still naming %q", stored, service)
		}
	})
	t.Run("case: that registration's write once the bucket is open", func(t *testing.T) {
		err := open.RecordRegistrationWithin(testwait.Context(t), notOpenAdmission, KnownSession{SessionID: sessionID, Principal: person}, nil)
		if !errors.Is(err, ErrKnownSessionsUnavailable) || errors.Is(err, ErrPrincipalUnrecorded) {
			t.Errorf("the registration answered %v; want %v, not %v", err, ErrKnownSessionsUnavailable, ErrPrincipalUnrecorded)
		}
		if stored := storedPrincipal(t, open, sessionID); stored != service {
			t.Errorf("the bucket's record names %q; want it still naming %q, which the registration admitted while the bucket was not open may not write over", stored, service)
		}
	})
	t.Run("control: a write through the store whose bucket is not open that is no registration", func(t *testing.T) {
		if err := notOpen.RecordWithin(testwait.Context(t), KnownSession{SessionID: sessionID}, registrationNaming(), false, nil); err != nil {
			t.Errorf("RecordWithin answered %v; want nil", err)
		}
		if err := notOpen.TouchWithin(testwait.Context(t), sessionID, registrationNaming(), nil); err != nil {
			t.Errorf("TouchWithin answered %v; want nil", err)
		}
	})
	t.Run("control: a registration through a nil store", func(t *testing.T) {
		var none *KnownSessions
		admission, err := none.AdmitRegistration(testwait.Context(t), sessionID, person, nil, nil)
		if err != nil {
			t.Errorf("the admission answered %v; want nil", err)
		}
		if err := none.RecordRegistrationWithin(testwait.Context(t), admission, KnownSession{SessionID: sessionID, Principal: person}, nil); err != nil {
			t.Errorf("the registration answered %v; want nil", err)
		}
	})
	t.Run("control: the same registration through the open store", func(t *testing.T) {
		admission, err := open.AdmitRegistration(testwait.Context(t), sessionID, person, nil, nil)
		if err != nil {
			t.Errorf("the admission answered %v; want nil", err)
		}
		if err := open.RecordRegistrationWithin(testwait.Context(t), admission, KnownSession{SessionID: sessionID, Principal: person}, nil); err != nil {
			t.Errorf("the registration answered %v; want nil", err)
		}
		if stored := storedPrincipal(t, open, sessionID); stored != person {
			t.Errorf("the bucket's record names %q; want %q", stored, person)
		}
	})
}

func TestKnownSessionsAdmitARegistrationOnlyOnceNoRecordNamesAnotherPrincipal(t *testing.T) {
	t.Parallel()
	const (
		person  = "ada@example.com"
		service = "example-fleet"
	)
	clock := time.Now()
	now := func() time.Time { return clock }
	put := func(t *testing.T, known *KnownSessions, sessionID string, record any) uint64 {
		t.Helper()
		value, err := json.Marshal(record)
		if err != nil {
			t.Fatal(err)
		}
		revision, err := known.watch().KV().Put(sessionID, value)
		if err != nil {
			t.Fatalf("put %s's record: %v", sessionID, err)
		}
		return revision
	}
	for _, row := range []struct {
		name    string
		stored  any
		silent  bool
		refused bool
		cleared bool
	}{
		{name: "case: a record naming another principal has that principal cleared before the admission", cleared: true,
			stored: KnownSession{LastSeen: clock.UnixMilli(), Principal: service, PrincipalRecorded: true}},
		{name: "case: a leader that does not answer refuses the admission", silent: true, refused: true,
			stored: KnownSession{LastSeen: clock.UnixMilli(), Principal: service, PrincipalRecorded: true}},
		{name: "control: a record naming the registration's own principal is kept",
			stored: KnownSession{LastSeen: clock.UnixMilli(), Principal: person, PrincipalRecorded: true}},
		{name: "control: a record an earlier build wrote, naming no principal recorded, is kept",
			stored: map[string]any{"session_id": "ses_admit", "topics": []string{}, "last_seen": clock.UnixMilli()}},
		{name: "control: no record at all"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			known := openKnown(t, now)
			const sessionID = "ses_admit"
			var before uint64
			if row.stored != nil {
				before = put(t, known, sessionID, row.stored)
			}
			if row.silent {
				useKnownKV(t, known, leaderSilent{known.watch().KV().Legacy()})
			}
			admission, err := known.AdmitRegistration(testwait.Context(t), sessionID, person, nil, nil)
			if got := errors.Is(err, ErrPrincipalUnrecorded); got != row.refused || (!row.refused && err != nil) {
				t.Fatalf("the admission answered %v; want ErrPrincipalUnrecorded %t", err, row.refused)
			}
			entry, getErr := known.watch().KV().Get(sessionID)
			switch {
			case row.stored == nil:
				if getErr == nil {
					t.Errorf("the admission wrote the record %s where none was", entry.Value())
				}
				if admission.revision != 0 {
					t.Errorf("the admission of a session with no record answers revision %d; want 0", admission.revision)
				}
			case getErr != nil:
				t.Errorf("the record is gone (%v); want it kept", getErr)
			case row.cleared:
				var record KnownSession
				if err := json.Unmarshal(entry.Value(), &record); err != nil {
					t.Fatalf("decode the record %s: %v", entry.Value(), err)
				}
				if entry.Revision() == before || record.Principal != "" || record.PrincipalRecorded {
					t.Errorf("the record at revision %d (written at %d) is %s; want it written again naming no principal recorded", entry.Revision(), before, entry.Value())
				}
				if admission.revision != entry.Revision() {
					t.Errorf("the admission answers revision %d; want the clear's %d", admission.revision, entry.Revision())
				}
			default:
				if entry.Revision() != before {
					t.Errorf("the record is at revision %d (%s); want it left at %d", entry.Revision(), entry.Value(), before)
				}
				if !row.refused && admission.revision != before {
					t.Errorf("the admission answers revision %d; want the record's %d", admission.revision, before)
				}
			}
		})
	}
}

func TestKnownSessionsAnAdmissionKeepsAStoppedSessionsRecord(t *testing.T) {
	t.Parallel()
	const (
		person  = "ada@example.com"
		service = "example-fleet"
	)
	for _, row := range []struct {
		name      string
		sessionID string
		topics    int
		damaged   bool
	}{
		{name: "a record stored whole", sessionID: "ses_stopped_whole", topics: 10},
		{name: "a record stored in chunks", sessionID: "ses_stopped_chunked", topics: 600},
		{name: "a record whose chunks are gone", sessionID: "ses_stopped_damaged", topics: 400, damaged: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			conn := kvchunktest.SmallPayloadNATS(t)
			stoppedAt := time.Now()
			clock := &knownClock{at: stoppedAt}
			known := openKnownOn(t, conn, clock.Now)
			kv := rawKnown(t, conn)
			topics := kvchunktest.Topics("stopped", row.topics)
			if err := register(t, known, KnownSession{SessionID: row.sessionID, Title: "stopped session", Capabilities: []string{"steer"}, Topics: topics, Principal: service}); err != nil {
				t.Fatalf("record the registration as %s: %v", service, err)
			}
			if row.topics > 10 {
				head, err := kv.Get(row.sessionID)
				if err != nil || !kvchunk.IsManifest(head.Value()) {
					t.Fatalf("the session's key holds %.60q (%v); the row needs a manifest", head.Value(), err)
				}
			}
			if row.damaged {
				head, err := kv.Get(row.sessionID)
				if err != nil {
					t.Fatalf("read the manifest: %v", err)
				}
				var view KnownSession
				if err := json.Unmarshal(head.Value(), &view); err != nil {
					t.Fatalf("decode the manifest's view: %v", err)
				}
				topics = view.Topics
				chunks := kvchunktest.LiveChunkKeys(t, kv)
				if err := kv.Delete(chunks[len(chunks)/2]); err != nil {
					t.Fatalf("delete a chunk: %v", err)
				}
			}
			clock.set(clock.Now().Add(time.Hour))
			admission, err := known.AdmitRegistration(testwait.Context(t), row.sessionID, person, nil, nil)
			if err != nil {
				t.Fatalf("admit the registration as %s: %v", person, err)
			}
			head, err := kv.Get(row.sessionID)
			if err != nil {
				t.Fatalf("the bucket holds no record of the stopped session after the admission (%v); want it kept with no principal", err)
			}
			if admission.revision != head.Revision() {
				t.Errorf("the admission answers revision %d; want the record's %d", admission.revision, head.Revision())
			}
			record, found, err := known.Read(testwait.Context(t), row.sessionID)
			if err != nil || !found {
				t.Fatalf("Read after the admission = %t, %v; want the record", found, err)
			}
			if record.Principal != "" || record.PrincipalRecorded {
				t.Errorf("the leader's record names %q, recorded %t; want no principal recorded", record.Principal, record.PrincipalRecorded)
			}
			for what, store := range map[string]*KnownSessions{"the writer's store": known, "a store that read the bucket afresh": openKnownOn(t, conn, clock.Now)} {
				held, ok := store.Get(row.sessionID)
				if !ok {
					t.Fatalf("%s answers no record of the stopped session; a send to it would answer 404", what)
				}
				if held.Title != "stopped session" || !slices.Equal(held.Capabilities, []string{"steer"}) || held.LastSeen != stoppedAt.UnixMilli() || held.PrincipalRecorded {
					t.Errorf("%s answers %q, %v, last_seen %d, principal recorded %t; want the stopped session's title, capability and last_seen %d, no principal", what, held.Title, held.Capabilities, held.LastSeen, held.PrincipalRecorded, stoppedAt.UnixMilli())
				}
				requireKnownTopics(t, what, store, row.sessionID, topics)
				if got := matchedIDs(store, topics[len(topics)-1]); !slices.Contains(got, row.sessionID) {
					t.Errorf("%s matches %v for the record's last topic; want %s counted", what, got, row.sessionID)
				}
			}
		})
	}
}

func TestAClearOfAnExpiredRecordsPrincipalKeepsItsRegistrationKeyForTheNextAdmission(t *testing.T) {
	t.Parallel()
	const (
		earlier, later = "ada@example.com", "grace@example.com"
		key, hash      = "the-earlier-registrations-key", "the-earlier-registrations-proof-hash"
	)
	for _, row := range []struct {
		name string
		age  time.Duration
	}{
		{"a record past the retention", KnownSessionRetention + time.Hour},
		{"control: a record inside the retention", time.Hour},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			clock := time.Now()
			known := openKnown(t, func() time.Time { return clock })
			ctx := testwait.Context(t)
			const sessionID = "ses_cleared_key"
			value, err := json.Marshal(KnownSession{SessionID: sessionID, Title: "the earlier registration's", Topics: []string{"notifications.team.earlier"},
				LastSeen: clock.Add(-row.age).UnixMilli(), Principal: earlier, PrincipalRecorded: true, Scope: NewKnownScope(earlier, []string{"PUB"}),
				KeyThumbprint: key, ProofHash: hash})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := known.watch().KV().Put(sessionID, value); err != nil {
				t.Fatalf("write the earlier registration's record: %v", err)
			}
			admission, err := known.AdmitRegistration(ctx, sessionID, later, nil, nil)
			if err != nil || !admission.ClearTried() {
				t.Fatalf("admit the registration as %s: %v (clear tried %t); the row needs the earlier principal cleared", later, err, admission.ClearTried())
			}
			known.SetRegistrationWriteFault(func(context.Context, string) error { return errWriteRefused })
			registered := KnownSession{SessionID: sessionID, Title: "the later registration's", Principal: later, KeyThumbprint: key, Scope: NewKnownScope(later, []string{"PUB"})}
			if err := known.RecordRegistrationWithin(ctx, admission, registered, nil); err == nil {
				t.Fatal("the later registration's record write landed; the row needs it to fail")
			}
			known.SetRegistrationWriteFault(nil)
			next, err := known.AdmitRegistration(ctx, sessionID, later, nil, nil)
			if err != nil {
				t.Fatalf("admit the next registration: %v", err)
			}
			if gotKey, gotHash, issued := next.RegistrationKey("another-key", "", false); issued || gotKey != key || gotHash != hash {
				t.Errorf("a registration presenting another key and no proof gets key %q, hash %q and a fresh proof %t; want the stored %q and %q and no proof", gotKey, gotHash, issued, key, hash)
			}
			if stored := storedRecord(t, known, sessionID); stored.KeyThumbprint != key || stored.ProofHash != hash || stored.LastSeen != clock.Add(-row.age).UnixMilli() {
				t.Errorf("the cleared record stores key %q, hash %q and last_seen %d; want the earlier registration's %q, %q and %d",
					stored.KeyThumbprint, stored.ProofHash, stored.LastSeen, key, hash, clock.Add(-row.age).UnixMilli())
			}
		})
	}
}

func TestKnownSessionsARegistrationWritesNothingOverARecordWrittenSinceItsAdmission(t *testing.T) {
	t.Parallel()
	const (
		sessionID = "ses_fenced_registration"
		person    = "ada@example.com"
		service   = "example-fleet"
	)
	for _, row := range []struct {
		name    string
		between string
		refused bool
	}{
		{name: "case: a person's registration is admitted between the service's admission and its write", between: "admitted", refused: true},
		{name: "case: a person registers the session between the service's admission and its write", between: "registered", refused: true},
		{name: "case: the service registers the session again between its admission and its write", between: "again", refused: true},
		{name: "control: nothing registers the session between the admission and the write"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			known := openKnown(t, time.Now)
			if err := register(t, known, KnownSession{SessionID: sessionID, Title: "the service's first registration", Principal: service}); err != nil {
				t.Fatalf("the service's first registration answered %v; want nil", err)
			}
			delayed, err := known.AdmitRegistration(testwait.Context(t), sessionID, service, nil, nil)
			if err != nil {
				t.Fatalf("the service's admission answered %v; want nil", err)
			}
			var personal Admission
			switch row.between {
			case "admitted", "registered":
				if personal, err = known.AdmitRegistration(testwait.Context(t), sessionID, person, nil, nil); err != nil {
					t.Fatalf("the person's admission answered %v; want nil", err)
				}
				if row.between == "registered" {
					if err := known.RecordRegistrationWithin(testwait.Context(t), personal, KnownSession{SessionID: sessionID, Title: "the person's registration", Principal: person}, nil); err != nil {
						t.Fatalf("the person's registration answered %v; want nil", err)
					}
				}
			case "again":
				if err := register(t, known, KnownSession{SessionID: sessionID, Title: "the service's registration between", Principal: service}); err != nil {
					t.Fatalf("the service's registration between answered %v; want nil", err)
				}
			}
			before, err := known.watch().KV().Get(sessionID)
			if err != nil {
				t.Fatalf("read the record before the delayed write: %v", err)
			}
			err = known.RecordRegistrationWithin(testwait.Context(t), delayed, KnownSession{SessionID: sessionID, Title: "the service's delayed registration", Principal: service}, nil)
			if !row.refused {
				if err != nil {
					t.Fatalf("the service's registration answered %v; want nil", err)
				}
				if stored := storedPrincipal(t, known, sessionID); stored != service {
					t.Errorf("the bucket's record names %q; want %q", stored, service)
				}
				return
			}
			if !errors.Is(err, ErrPrincipalUnrecorded) {
				t.Errorf("the service's delayed registration answered %v; want ErrPrincipalUnrecorded", err)
			}
			after, err := known.watch().KV().Get(sessionID)
			if err != nil {
				t.Fatalf("read the record after the delayed write: %v", err)
			}
			if after.Revision() != before.Revision() {
				t.Errorf("the delayed write moved the record from revision %d to %d (%s); want nothing written", before.Revision(), after.Revision(), after.Value())
			}
			if row.between == "admitted" {
				if err := known.RecordRegistrationWithin(testwait.Context(t), personal, KnownSession{SessionID: sessionID, Title: "the person's registration", Principal: person}, nil); err != nil {
					t.Fatalf("the person's registration after the refused one answered %v; want nil", err)
				}
				if stored := storedPrincipal(t, known, sessionID); stored != person {
					t.Errorf("the bucket's record names %q after the person's registration; want %q", stored, person)
				}
			}
		})
	}
}

func TestAnAdminDeleteOverADamagedRecordFencesAFirstRegistrationsHeldWrite(t *testing.T) {
	t.Parallel()
	const principal, sessionID, deleted = "person:ada@example.com", "ses_admin_delete_fence", "notifications.team.deleted"
	for _, row := range []struct {
		name  string
		store func(t *testing.T, conn *nats.Conn, known *KnownSessions)
	}{
		{"a chunked record missing a chunk", func(t *testing.T, conn *nats.Conn, known *KnownSessions) {
			if err := register(t, known, KnownSession{SessionID: sessionID, Principal: principal, Topics: kvchunktest.Topics("damaged", 400), Scope: NewKnownScope(principal, []string{"PUB"})}); err != nil {
				t.Fatalf("record the earlier registration: %v", err)
			}
			kv := rawKnown(t, conn)
			chunks := kvchunktest.LiveChunkKeys(t, kv)
			if err := kv.Delete(chunks[len(chunks)/2]); err != nil {
				t.Fatalf("delete a chunk: %v", err)
			}
		}},
		{"control: a record whose scope covers the registration", func(t *testing.T, _ *nats.Conn, known *KnownSessions) {
			if err := register(t, known, KnownSession{SessionID: sessionID, Principal: principal, Topics: []string{deleted}, Scope: NewKnownScope(principal, []string{"PUB"})}); err != nil {
				t.Fatalf("record the earlier registration: %v", err)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			conn := kvchunktest.SmallPayloadNATS(t)
			known := openKnownOn(t, conn, stillNow())
			ctx := testwait.Context(t)
			row.store(t, conn, known)
			admission, err := known.AdmitRegistration(ctx, sessionID, principal, nil, nil)
			if err != nil {
				t.Fatalf("admit the registration: %v", err)
			}
			entry := SessionEntry{Title: "the first registration's", Projects: []string{"PUB"}, BrokerToken: true, UpdatedAt: 1, CredentialAt: 1}
			if err := known.RecordWithin(ctx, KnownSession{SessionID: sessionID}, entry, false, nil); err != nil {
				t.Fatalf("record the admin delete of the session's interests: %v", err)
			}
			registered := KnownSession{SessionID: sessionID, Title: entry.Title, Topics: []string{deleted}, Principal: principal, Scope: NewKnownScope(principal, []string{"PUB"})}
			if err := known.RecordRegistrationWithin(ctx, admission, registered, nil); !errors.Is(err, ErrRecordWrittenSince) {
				t.Errorf("the registration's write, held until after the admin delete, answered %v; want %v, so that registration sends again", err, ErrRecordWrittenSince)
			}
			if stored := storedRecord(t, known, sessionID); slices.Contains(stored.Topics, deleted) {
				t.Errorf("the stored record follows %s, which an admin delete removed while the registration's write was held: %+v", deleted, stored)
			}
		})
	}
}

var errWriteUnanswered = errors.New("the write landed and its answer was lost")

type writesLandUnanswered struct{ nats.KeyValue }

func (h writesLandUnanswered) Update(key string, value []byte, last uint64) (uint64, error) {
	if _, err := h.KeyValue.Update(key, value, last); err != nil {
		return 0, err
	}
	return 0, errWriteUnanswered
}

func (h writesLandUnanswered) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return landsUnansweredJS{KeyValue: inner}
}

type landsUnansweredJS struct{ jetstream.KeyValue }

func (j landsUnansweredJS) Update(ctx context.Context, key string, value []byte, last uint64) (uint64, error) {
	if _, err := j.KeyValue.Update(ctx, key, value, last); err != nil {
		return 0, err
	}
	return 0, errWriteUnanswered
}

func TestARegistrationWriteSentAgainAfterItsAnswerWasLost(t *testing.T) {
	t.Parallel()
	const (
		person  = "ada@example.com"
		service = "example-fleet"
	)
	clock := time.Now()
	now := func() time.Time { return clock }
	revisionOf := func(t *testing.T, known *KnownSessions, sessionID string) uint64 {
		t.Helper()
		entry, err := known.watch().KV().Get(sessionID)
		if err != nil {
			t.Fatalf("read %s's record from the bucket: %v", sessionID, err)
		}
		return entry.Revision()
	}
	admit := func(t *testing.T, known *KnownSessions, sessionID, principal string) Admission {
		t.Helper()
		if err := register(t, known, KnownSession{SessionID: sessionID, Topics: []string{"notifications.team.first"}, Principal: service}); err != nil {
			t.Fatalf("record the first registration: %v", err)
		}
		admission, err := known.AdmitRegistration(testwait.Context(t), sessionID, principal, nil, nil)
		if err != nil {
			t.Fatalf("admit the registration as %q: %v", principal, err)
		}
		return admission
	}

	t.Run("case: the first attempt landed with its answer lost", func(t *testing.T) {
		t.Parallel()
		known := openKnown(t, now)
		const sessionID = "ses_retry_landed"
		admission := admit(t, known, sessionID, service)
		useKnownKV(t, known, writesLandUnanswered{known.watch().KV().Legacy()})
		record := KnownSession{SessionID: sessionID, Topics: []string{"notifications.team.second"}, Principal: service}
		if err := known.RecordRegistrationWithin(testwait.Context(t), admission, record, nil); !errors.Is(err, errWriteUnanswered) {
			t.Fatalf("the first attempt answered %v; want its lost answer, %v", err, errWriteUnanswered)
		}
		landed := revisionOf(t, known, sessionID)
		err := known.RecordRegistrationAgainWithin(testwait.Context(t), testwait.Context(t), admission, record, nil)
		if !errors.Is(err, ErrRecordStands) || !errors.Is(err, ErrRecordWrittenSince) || errors.Is(err, ErrPrincipalUnrecorded) {
			t.Fatalf("the retry answered %v; want ErrRecordStands beside ErrRecordWrittenSince, for the route's 200", err)
		}
		if got := revisionOf(t, known, sessionID); got != landed {
			t.Errorf("the retry moved the record from revision %d to %d; want it left as the first attempt wrote it", landed, got)
		}
		if stored := storedPrincipal(t, known, sessionID); stored != service {
			t.Errorf("the bucket's record names %q; want the registration's %q", stored, service)
		}
	})

	t.Run("control: a record another principal's registration wrote since is left as it is", func(t *testing.T) {
		t.Parallel()
		known := openKnown(t, now)
		const sessionID = "ses_retry_written_since"
		admission := admit(t, known, sessionID, person)
		since := behindCopy(t, known, sessionID, []string{"notifications.team.between"}, clock.UnixMilli(), service, service)
		err := known.RecordRegistrationAgainWithin(testwait.Context(t), testwait.Context(t), admission, KnownSession{SessionID: sessionID, Topics: []string{"notifications.team.second"}, Principal: person}, nil)
		if !errors.Is(err, ErrPrincipalUnrecorded) || !errors.Is(err, ErrRecordWrittenSince) || errors.Is(err, ErrRecordStands) {
			t.Fatalf("the retry answered %v; want ErrPrincipalUnrecorded beside ErrRecordWrittenSince, for the route's 503", err)
		}
		if got := revisionOf(t, known, sessionID); got != since {
			t.Errorf("the retry moved the record from revision %d to %d; want the record written since left as it is", since, got)
		}
		if stored := storedPrincipal(t, known, sessionID); stored != service {
			t.Errorf("the bucket's record names %q; want the later registration's %q", stored, service)
		}
	})

	t.Run("control: a retry of a write that never landed writes the record", func(t *testing.T) {
		t.Parallel()
		known := openKnown(t, now)
		const sessionID = "ses_retry_unlanded"
		admission := admit(t, known, sessionID, person)
		if err := known.RecordRegistrationAgainWithin(testwait.Context(t), testwait.Context(t), admission, KnownSession{SessionID: sessionID, Topics: []string{"notifications.team.second"}, Principal: person}, nil); err != nil {
			t.Fatalf("the retry answered %v; want nil", err)
		}
		if stored := storedPrincipal(t, known, sessionID); stored != person {
			t.Errorf("the bucket's record names %q; want the registration's %q", stored, person)
		}
	})
}
