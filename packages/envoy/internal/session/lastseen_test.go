//go:build testhooks

package session

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const lastSeenOwner = "owner@example.com"

func lastSeenPod(t *testing.T, name string, client interface{ Conn() *natsgo.Conn }, ttl time.Duration) (*SessionRegistry, *KnownSessions) {
	t.Helper()
	reg, err := OpenSessionRegistry(t.Context(), client.Conn(), WithSessionReplicas(1), WithSessionTTL(ttl))
	if err != nil {
		t.Fatalf("open pod %s's session registry: %v", name, err)
	}
	t.Cleanup(reg.StopWatch)
	known := openKnownOn(t, client.Conn(), time.Now)
	if err := reg.WaitForCacheReady(testnats.Context(t)); err != nil {
		t.Fatalf("warm pod %s's session cache: %v", name, err)
	}
	return reg, known
}

type natsConn struct{ conn *natsgo.Conn }

func (c natsConn) Conn() *natsgo.Conn { return c.conn }

func lastSeenRecord(sessionID string, lastSeen int64, projects ...string) KnownSession {
	record := KnownSession{SessionID: sessionID, Title: "lapsing", LastSeen: lastSeen, Principal: lastSeenOwner, PrincipalRecorded: true}
	if projects != nil {
		record.Scope = NewKnownScope(lastSeenOwner, TokenProjects{Named: projects}).WithCredential(true)
	}
	return record
}

func putKnownRecord(t *testing.T, conn *natsgo.Conn, key string, value []byte) {
	t.Helper()
	if _, err := rawKnown(t, conn).Put(key, value); err != nil {
		t.Fatalf("write the known-session record under %s: %v", key, err)
	}
}

func putKnown(t *testing.T, conn *natsgo.Conn, record KnownSession) {
	t.Helper()
	value, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	putKnownRecord(t, conn, record.SessionID, value)
}

func awaitKnownLastSeen(t *testing.T, known *KnownSessions, sessionID string, lastSeen int64) {
	t.Helper()
	testwait.Eventually(t, "the known-session copy to hold "+sessionID+"'s record", func() bool {
		held, found := known.Get(sessionID)
		return found && held.LastSeen == lastSeen
	})
}

// A session that heartbeated only through pod A and then lapsed is reported with one last-seen time
// and one scope by every pod: pod B, started after the session lapsed on a connection of its own,
// answers what pod A answers, both out of the session's known-session record, though pod B's cache
// never held the session. Before, each pod answered a lapsed session out of its own memory, and pod
// B knew none.
func TestEveryPodAnswersALapsedSessionFromItsKnownRecordAlike(t *testing.T) {
	const (
		sessionID = "ses_lapsing_known"
		ttl       = 3 * time.Second
	)
	client := setupNATS(t)
	a, knownA := lastSeenPod(t, "a", natsConn{client.Conn}, ttl)
	if err := a.Put(sessionID, SessionEntry{Port: 4242, MachineID: "box-a"}); err != nil {
		t.Fatalf("register %s through pod a: %v", sessionID, err)
	}
	registered, err := a.Get(sessionID)
	if err != nil {
		t.Fatalf("read %s's registration: %v", sessionID, err)
	}
	putKnown(t, client.Conn, lastSeenRecord(sessionID, registered.UpdatedAt, "PRIV"))
	testwait.WithinPolling(t, ttl+10*time.Second, 50*time.Millisecond, sessionID+"'s registration to expire", func() bool {
		_, err := a.Get(sessionID)
		return errors.Is(err, natsgo.ErrKeyNotFound)
	})
	b, knownB := lastSeenPod(t, "b", natsConn{testnats.Connect(t, testnats.URL(t))}, ttl)
	awaitKnownLastSeen(t, knownB, sessionID, registered.UpdatedAt)
	for pod, read := range map[string]struct {
		reg   *SessionRegistry
		known *KnownSessions
	}{"a": {a, knownA}, "b": {b, knownB}} {
		got := read.reg.LastSeenEntry(t.Context(), read.known, sessionID)
		if got.UpdatedAt != registered.UpdatedAt || !got.ScopeRecorded() || !slices.Equal(got.Projects, []string{"PRIV"}) || got.MachineID != "" {
			t.Errorf("pod %s answers the lapsed %s as %+v, want last seen %d under the record's scope [PRIV]", pod, sessionID, got, registered.UpdatedAt)
		}
	}
}

// A lapsed session is answered out of its known-session record until LastSeenWindow after the
// record's last_seen, and not from that moment on; a record without a recorded scope gives an entry
// without one, which the private-project rule shows only to a caller from whom it hides nothing.
func TestALapsedSessionsAnswerEndsAtTheLastSeenWindow(t *testing.T) {
	t.Parallel()
	const ttl = time.Hour
	client := setupNATS(t)
	known := openKnownOn(t, client.Conn, time.Now)
	at := time.Now().Add(-time.Minute).Truncate(time.Millisecond)
	for _, record := range []KnownSession{lastSeenRecord("ses_window_scoped", at.UnixMilli(), "PUB"), lastSeenRecord("ses_window_unscoped", at.UnixMilli())} {
		putKnown(t, client.Conn, record)
		awaitKnownLastSeen(t, known, record.SessionID, record.LastSeen)
	}
	reg := newTestRegistry(ttl)
	reg.lastSeenRetention = LastSeenMemory
	window := reg.LastSeenWindow()
	for _, row := range []struct {
		name     string
		now      time.Time
		answered bool
	}{
		{"just inside the window", at.Add(window - time.Millisecond), true},
		{"at the window's end", at.Add(window), false},
	} {
		reg.now = func() time.Time { return row.now }
		scoped := reg.LastSeenEntry(context.Background(), known, "ses_window_scoped")
		unscoped := reg.LastSeenEntry(context.Background(), known, "ses_window_unscoped")
		if got := scoped.UpdatedAt != 0; got != row.answered || got && (!scoped.ScopeRecorded() || !slices.Equal(scoped.Projects, []string{"PUB"})) {
			t.Errorf("%s the scoped record answers %+v, want an answer %t under [PUB]", row.name, scoped, row.answered)
		}
		if got := unscoped.UpdatedAt != 0; got != row.answered || unscoped.ScopeRecorded() {
			t.Errorf("%s the record without a scope answers %+v, want an answer %t with no recorded scope", row.name, unscoped, row.answered)
		}
	}
}

// What the known-session store cannot serve is no time, never another session's time and never an
// error: no store (a listener whose store was not built), a record under the session's key that
// names another session, and a record that does not decode.
func TestALastSeenTheKnownStoreCannotServeIsNoTime(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	known := openKnownOn(t, client.Conn, time.Now)
	at := time.Now().Add(-time.Minute).UnixMilli()
	forged := lastSeenRecord("ses_someone_else", at, "PUB")
	value, err := json.Marshal(forged)
	if err != nil {
		t.Fatal(err)
	}
	putKnownRecord(t, client.Conn, "ses_forged_key", value)
	putKnownRecord(t, client.Conn, "ses_damaged", []byte(`{"session_id":`))
	control := lastSeenRecord("ses_readable", at, "PUB")
	putKnown(t, client.Conn, control)
	awaitKnownLastSeen(t, known, control.SessionID, at)
	testwait.Eventually(t, "the known-session copy to hold the record under ses_forged_key", func() bool {
		_, found := known.Get("ses_forged_key")
		return found
	})

	reg := newTestRegistry(time.Hour)
	reg.lastSeenRetention = LastSeenMemory
	if got := reg.LastSeenEntry(context.Background(), nil, control.SessionID); got.UpdatedAt != 0 {
		t.Errorf("a registry read with no known-session store answers %+v, want no time", got)
	}
	if got := reg.LastSeenEntry(context.Background(), known, control.SessionID); got.UpdatedAt != at {
		t.Fatalf("UNKNOWN: the readable control record answers %+v, want last seen %d, so no answer below can be told from a blind read", got, at)
	}
	for _, sessionID := range []string{"ses_forged_key", "ses_damaged"} {
		if got := reg.LastSeenEntry(context.Background(), known, sessionID); got.UpdatedAt != 0 {
			t.Errorf("%s answers %+v, want no time", sessionID, got)
		}
	}
}

// A topic change moves a known-session record's last_seen to now only for a registration written
// within the live window. A check of rights that takes GitHub topics from a session gone
// unresponsive (removeGithubTopics, whose reconcile passes the registration the cache still holds)
// leaves last_seen where it was, so the session does not look fresh once it lapses, and a lapsed
// session, which has no registration, is never moved either. Before, the unresponsive row was
// stamped with the time of the check.
func TestATopicChangeMovesLastSeenToNowOnlyForALiveRegistration(t *testing.T) {
	t.Parallel()
	now := time.Now().Truncate(time.Millisecond)
	before := now.Add(-time.Hour).UnixMilli()
	registration := func(age time.Duration) SessionEntry {
		written := now.Add(-age).UnixMilli()
		return SessionEntry{MachineID: "test-machine", UpdatedAt: written, Projects: []string{"PUB"}, BrokerToken: true, CredentialAt: written}
	}
	for _, row := range []struct {
		name         string
		registration SessionEntry
		want         int64
	}{
		{"a live registration (control)", registration(time.Second), now.UnixMilli()},
		{"an unresponsive registration", registration(LiveWindow + time.Minute), before},
		{"a lapsed session, with no registration", SessionEntry{}, before},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			client := setupNATS(t)
			known := openKnownOn(t, client.Conn, func() time.Time { return now })
			record := lastSeenRecord("ses_topic_change", before, "PUB")
			record.Topics = []string{"notifications.github.acme.kept.pr.1", "notifications.github.acme.left.pr.2"}
			putKnown(t, client.Conn, record)
			awaitKnownLastSeen(t, known, record.SessionID, before)
			err := known.ReconcileTopicsWithin(testwait.Context(t), record.SessionID, row.registration, true, func(context.Context) ([]string, bool, error) {
				return record.Topics[:1], true, nil
			}, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			got, found, err := known.Read(testwait.Context(t), record.SessionID)
			if err != nil || !found || len(got.Topics) != 1 {
				t.Fatalf("UNKNOWN: the record after the topic change is %+v (found %t, %v), want one topic left, so the change was written", got, found, err)
			}
			if got.LastSeen != row.want {
				t.Errorf("after the topic change the record names last_seen %d, want %d (now %d, before %d)", got.LastSeen, row.want, now.UnixMilli(), before)
			}
		})
	}
}

// A topic that the caller stored again after the session bucket's leader stopped holding the
// registration returns to a full record whose recorded scope allows it, a recorded empty project list
// included, and the record's last_seen stays where it was: the registration, live a second ago by its
// own time, is no longer held, so nothing of it is seen now.
func TestATopicRestoredForARegistrationTheLeaderNoLongerHoldsReturnsWithoutMovingLastSeen(t *testing.T) {
	t.Parallel()
	const kept, restored = "notifications.github.acme.kept.pr.1", "notifications.github.acme.back.pr.2"
	now := time.Now().Truncate(time.Millisecond)
	before := now.Add(-time.Hour).UnixMilli()
	written := now.Add(-time.Second).UnixMilli()
	registration := SessionEntry{MachineID: "test-machine", UpdatedAt: written, Projects: []string{}, BrokerToken: true, CredentialAt: written}
	if !registration.ScopeRecorded() {
		t.Fatalf("UNKNOWN: the registration %+v records no scope, so the empty recorded scope is not under test", registration)
	}
	client := setupNATS(t)
	known := openKnownOn(t, client.Conn, func() time.Time { return now })
	record := lastSeenRecord("ses_topic_restored_gone", before)
	record.Scope = NewKnownScope(lastSeenOwner, TokenProjects{Named: []string{}}).WithCredential(true)
	record.Topics = []string{kept}
	putKnown(t, client.Conn, record)
	awaitKnownLastSeen(t, known, record.SessionID, before)
	allowed := &RestoredTopics{Allowed: func(held KnownSession) []string {
		if !held.ScopeRecorded() {
			return nil
		}
		return []string{restored}
	}}
	err := known.ReconcileTopicsGoneWithin(testwait.Context(t), record.SessionID, registration, true, func(context.Context) ([]string, bool, error) {
		return []string{kept, restored}, true, nil
	}, nil, allowed)
	if err != nil {
		t.Fatal(err)
	}
	got, found, err := known.Read(testwait.Context(t), record.SessionID)
	if err != nil || !found {
		t.Fatalf("read the record after the reconcile: found %t, %v", found, err)
	}
	if !slices.Contains(got.Topics, restored) || got.LastSeen != before {
		t.Errorf("after the reconcile the record names topics %v and last_seen %d, want %s taken back and last_seen %d (now %d)", got.Topics, got.LastSeen, restored, before, now.UnixMilli())
	}
}
