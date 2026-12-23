package session

// An end line (envoy.session_end) says a session's registration ended, so a delete writes one only
// where it proves two things: the value it deleted is the session's registration - a writer's put,
// never one the server wrote, that DecodeEntry binds to the session's key - and the delete took
// that very revision. These rows hold each delete that writes one to that proof.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/eventline/eventlinetest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

var (
	cleanStopOnce = map[eventline.SessionEndHow]int{eventline.SessionEndCleanStop: 1}
	reapedOnce    = map[eventline.SessionEndHow]int{eventline.SessionEndReaped: 1}
)

// requireEnds fails t unless lines holds exactly want of sessionID's end lines, counted by how
// each says the session ended; a nil want is none.
func requireEnds(t *testing.T, lines *eventlinetest.Lines, sessionID, what string, want map[eventline.SessionEndHow]int) {
	t.Helper()
	got := map[eventline.SessionEndHow]int{}
	for _, entry := range lines.Entries(t) {
		if entry["event"] == "envoy.session_end" && entry["session"] == sessionID {
			how, _ := entry["how"].(string)
			got[eventline.SessionEndHow(how)]++
		}
	}
	if !maps.Equal(got, want) {
		t.Errorf("%s: the end lines of %s are %v, want %v", what, sessionID, got, want)
	}
}

// requireGone fails t unless the bucket holds no record for key.
func requireGone(t *testing.T, kv natsgo.KeyValue, key, what string) {
	t.Helper()
	if entry, err := kv.Get(key); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Errorf("the bucket's %s after %s = %v, %v; want it deleted", key, what, entry, err)
	}
}

// registrationBody is a registration of the session stored under key, naming a machine, at and
// projects: naming key, as this build writes one, or, with key empty, naming no key, as an earlier
// build's does. DecodeEntry reads both as the session's registration.
func registrationBody(t *testing.T, key string, at time.Time) []byte {
	t.Helper()
	record := map[string]any{"machine_id": "edge-a", "updated_at": at.UnixMilli(), "projects": []string{"PRIV"}}
	if key != "" {
		record["session_id"] = key
	}
	body, err := json.Marshal(record)
	if err != nil {
		t.Fatalf("encode a registration: %v", err)
	}
	return body
}

// stopRecording is the stop route's delete (StopWithin) with a beforeDelete that records the
// Stopping.Record of each revision it is handed.
func stopRecording(ctx context.Context, r *SessionRegistry, sessionID string, conditions DeleteConditions) (DeleteOutcome, []bool, error) {
	var records []bool
	outcome, err := r.StopWithin(ctx, sessionID, conditions, func(_ context.Context, stopping Stopping) error {
		records = append(records, stopping.Record)
		return nil
	})
	return outcome, records, err
}

// endingDeletes are the deletes that end a session's registration with a clean_stop line: Delete,
// and StopWithin, the stop route's, with no condition and with one. Each answers its outcome
// (EntryDeleted for a Delete that answers no error) and, for a stop, the Stopping.Record of each
// revision it handed its beforeDelete.
var endingDeletes = []struct {
	name   string
	stops  bool
	delete func(ctx context.Context, r *SessionRegistry, sessionID string) (DeleteOutcome, []bool, error)
}{
	{"a delete", false, func(ctx context.Context, r *SessionRegistry, sessionID string) (DeleteOutcome, []bool, error) {
		if err := r.Delete(ctx, sessionID); err != nil {
			return EntryUnanswered, nil, err
		}
		return EntryDeleted, nil, nil
	}},
	{"a stop", true, func(ctx context.Context, r *SessionRegistry, sessionID string) (DeleteOutcome, []bool, error) {
		return stopRecording(ctx, r, sessionID, DeleteConditions{})
	}},
	{"a conditional stop", true, func(ctx context.Context, r *SessionRegistry, sessionID string) (DeleteOutcome, []bool, error) {
		return stopRecording(ctx, r, sessionID, DeleteConditions{ClientInstanceID: "instance-stopping"})
	}},
}

// A writer of the bucket can store, under a session's key, a value that is no registration of
// that session: one that is not JSON, one naming another session, one naming the key and no
// projects (DecodeEntry refuses each). Each delete removes it as before, a stop handing its
// beforeDelete the revision as no record, and none writes an end line: no registration ended.
// Control: the line written on every delete that took a writer's put fails every row.
//
//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestADeleteOfAWritersValueThatIsNoRegistrationWritesNoEnd(t *testing.T) {
	lines := eventlinetest.Install(t, eventline.Listener, "unbound-ends", time.Hour)
	client := setupNATS(t)
	r := openBindingRegistry(t, client)
	kv, err := client.JS().KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatalf("open %s: %v", bus.SessionBucket, err)
	}
	now := time.Now().UnixMilli()
	values := []struct {
		name  string
		value func(key string) string
	}{
		{"a value that is not JSON", func(string) string { return "not a record" }},
		{"a record naming another session", func(string) string {
			return fmt.Sprintf(`{"session_id":"ses_other","machine_id":"edge-a","updated_at":%d,"projects":["PUB"]}`, now)
		}},
		{"a record naming the key and no projects", func(key string) string {
			return fmt.Sprintf(`{"session_id":%q,"machine_id":"edge-a","updated_at":%d}`, key, now)
		}},
	}
	for i, deletes := range endingDeletes {
		for j, value := range values {
			key := fmt.Sprintf("ses_unbound_end_%d_%d", i, j)
			t.Run(deletes.name+" of "+value.name, func(t *testing.T) {
				if _, err := kv.Put(key, []byte(value.value(key))); err != nil {
					t.Fatalf("store %s under %s: %v", value.name, key, err)
				}
				outcome, records, err := deletes.delete(testwait.Context(t), r, key)
				if err != nil || outcome != EntryDeleted {
					t.Fatalf("%s of %s = %s, %v; want deleted", deletes.name, key, outcome, err)
				}
				if want := []bool{false}; deletes.stops && !slices.Equal(records, want) {
					t.Errorf("%s handed its beforeDelete records %v, want %v", deletes.name, records, want)
				}
				requireGone(t, kv, key, deletes.name)
				requireEnds(t, lines, key, deletes.name+" of "+value.name, nil)
			})
		}
	}
}

// The server can store, under a session's key, a value that reads as that session's
// registration (DecodeEntry): a RePublish of another stream whose body names the key, or names no
// key as an earlier build's registration does. It is no writer's registration (the leader reads it
// as bus.LeaderServerWritten), so each delete removes it at the revision it is stored at, as
// before, a stop handing its beforeDelete that revision as a record, as before, and none writes an
// end line. Control: the line written on every delete StopWithin's fenced DeleteAt landed fails
// the stop rows.
//
//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestADeleteOfARecordTheServerWroteWritesNoEnd(t *testing.T) {
	lines := eventlinetest.Install(t, eventline.Listener, "server-written-ends", time.Hour)
	client := setupNATS(t)
	r := openBindingRegistry(t, client)
	kv, err := client.JS().KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatalf("open %s: %v", bus.SessionBucket, err)
	}
	for i, deletes := range endingDeletes {
		for j, body := range []struct {
			name string
			key  func(key string) string
		}{
			{"naming the key", func(key string) string { return key }},
			{"naming no key", func(string) string { return "" }},
		} {
			key := fmt.Sprintf("ses_republished_end_%d_%d", i, j)
			t.Run(deletes.name+" of a RePublished record "+body.name, func(t *testing.T) {
				if err := r.Put(key, SessionEntry{MachineID: "edge-a", Projects: []string{"PRIV"}}); err != nil {
					t.Fatalf("register %s: %v", key, err)
				}
				testnats.RepublishesKey(t, client.Conn, bus.SessionBucket, key, registrationBody(t, body.key(key), time.Now()))
				outcome, records, err := deletes.delete(testwait.Context(t), r, key)
				if err != nil || outcome != EntryDeleted {
					t.Fatalf("%s of %s = %s, %v; want deleted", deletes.name, key, outcome, err)
				}
				if want := []bool{true}; deletes.stops && !slices.Equal(records, want) {
					t.Errorf("%s handed its beforeDelete records %v, want %v", deletes.name, records, want)
				}
				requireGone(t, kv, key, deletes.name)
				requireEnds(t, lines, key, deletes.name+" of a RePublished record "+body.name, nil)
			})
		}
	}
}

// A record the server writes between a stop's read of the session's registration and its delete
// fenced on that read makes the delete lose; DeleteAt then reads the leader, finds the server's
// record, and deletes it at the revision it is stored at, and the stop answers the entry gone, as
// before. The revision deleted is the server's record, not the registration the stop read, so no
// end line. Control: the line written on every delete StopWithin's fenced DeleteAt landed fails
// the row.
//
//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestAStopWhoseDeleteTakesARecordTheServerWroteSinceWritesNoEnd(t *testing.T) {
	lines := eventlinetest.Install(t, eventline.Listener, "replaced-ends", time.Hour)
	client := setupNATS(t)
	r := openBindingRegistry(t, client)
	kv, err := client.JS().KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatalf("open %s: %v", bus.SessionBucket, err)
	}
	const key = "ses_replaced_end"
	if err := r.Put(key, SessionEntry{MachineID: "edge-a", Projects: []string{"PRIV"}}); err != nil {
		t.Fatalf("register %s: %v", key, err)
	}
	var calls int
	outcome, err := r.StopWithin(testwait.Context(t), key, DeleteConditions{}, func(_ context.Context, stopping Stopping) error {
		calls++
		if !stopping.Record {
			t.Errorf("the stop handed its beforeDelete %s's registration as no record", key)
		}
		if calls == 1 {
			testnats.RepublishesKey(t, client.Conn, bus.SessionBucket, key, registrationBody(t, key, time.Now()))
		}
		return nil
	})
	if err != nil || outcome != EntryDeleted {
		t.Fatalf("stop %s = %s, %v; want deleted", key, outcome, err)
	}
	if calls != 1 {
		t.Fatalf("the stop ran its beforeDelete %d times, want once: DeleteAt's leader read deletes the server's record", calls)
	}
	requireGone(t, kv, key, "the stop")
	requireEnds(t, lines, key, "a stop whose delete took the server's record", nil)
}

// A writer's registration of the session - this build's, naming its key, or an earlier build's,
// naming none - ends with one clean_stop line from the delete that takes it, and a stop hands its
// beforeDelete that revision as a record. A repeated delete, a delete of a key never registered,
// a stop its condition keeps, a stop whose fenced deletes both lose, a delete under an ended
// context and DeleteIf's delete of a revision its direct get read - which proves no writer -
// write none.
//
//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestADeleteOfAWritersRegistrationWritesOneEnd(t *testing.T) {
	lines := eventlinetest.Install(t, eventline.Listener, "registration-ends", time.Hour)
	client := setupNATS(t)
	r := openBindingRegistry(t, client)
	kv, err := client.JS().KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatalf("open %s: %v", bus.SessionBucket, err)
	}
	register := func(t *testing.T, key string) {
		t.Helper()
		if err := r.Put(key, SessionEntry{MachineID: "edge-a", Projects: []string{"PRIV"}}); err != nil {
			t.Fatalf("register %s: %v", key, err)
		}
	}
	registrations := []struct {
		name     string
		register func(t *testing.T, key string)
	}{
		{"this build's registration", register},
		{"an earlier build's registration naming no key", func(t *testing.T, key string) {
			t.Helper()
			if _, err := kv.Put(key, registrationBody(t, "", time.Now())); err != nil {
				t.Fatalf("store %s's registration: %v", key, err)
			}
		}},
	}
	for i, deletes := range endingDeletes {
		for j, registration := range registrations {
			key := fmt.Sprintf("ses_registered_end_%d_%d", i, j)
			t.Run(deletes.name+" of "+registration.name, func(t *testing.T) {
				registration.register(t, key)
				for attempt := range 2 {
					outcome, records, err := deletes.delete(testwait.Context(t), r, key)
					if err != nil || outcome != EntryDeleted {
						t.Fatalf("%s %d of %s = %s, %v; want deleted", deletes.name, attempt+1, key, outcome, err)
					}
					want := []bool{true}
					if !deletes.stops || attempt == 1 {
						want = nil
					}
					if !slices.Equal(records, want) {
						t.Errorf("%s %d handed its beforeDelete records %v, want %v", deletes.name, attempt+1, records, want)
					}
				}
				requireGone(t, kv, key, deletes.name)
				requireEnds(t, lines, key, deletes.name+" and its repeat", cleanStopOnce)
			})
		}
		key := fmt.Sprintf("ses_never_registered_end_%d", i)
		t.Run(deletes.name+" of a key never registered", func(t *testing.T) {
			if outcome, _, err := deletes.delete(testwait.Context(t), r, key); err != nil || outcome != EntryDeleted {
				t.Fatalf("%s of %s = %s, %v; want deleted", deletes.name, key, outcome, err)
			}
			requireEnds(t, lines, key, deletes.name+" of a key never registered", nil)
		})
	}

	t.Run("a stop its condition keeps", func(t *testing.T) {
		const key = "ses_kept_end"
		if err := r.Put(key, SessionEntry{MachineID: "edge-a", ClientInstanceID: "instance-registered", Projects: []string{"PRIV"}}); err != nil {
			t.Fatalf("register %s: %v", key, err)
		}
		outcome, records, err := stopRecording(testwait.Context(t), r, key, DeleteConditions{ClientInstanceID: "instance-stopping"})
		if err != nil || outcome != EntryKeptForAnotherInstance || records != nil {
			t.Fatalf("stop %s for another instance = %s, %v, records %v; want kept for another instance, no beforeDelete", key, outcome, err, records)
		}
		if _, err := kv.Get(key); err != nil {
			t.Fatalf("%s after the kept stop: %v; want its registration standing", key, err)
		}
		requireEnds(t, lines, key, "a stop its condition keeps", nil)
	})

	t.Run("a stop whose fenced deletes both lose", func(t *testing.T) {
		const key = "ses_lost_end"
		register(t, key)
		outcome, err := r.StopWithin(testwait.Context(t), key, DeleteConditions{}, func(context.Context, Stopping) error {
			register(t, key)
			return nil
		})
		if err != nil || outcome != EntryKeptAfterLostRace {
			t.Fatalf("stop %s under a registration at each delete = %s, %v; want kept after a lost race", key, outcome, err)
		}
		if _, err := kv.Get(key); err != nil {
			t.Fatalf("%s after the lost stop: %v; want its registration standing", key, err)
		}
		requireEnds(t, lines, key, "a stop whose fenced deletes both lose", nil)
	})

	for i, deletes := range endingDeletes {
		key := fmt.Sprintf("ses_ended_context_end_%d", i)
		t.Run(deletes.name+" under an ended context", func(t *testing.T) {
			register(t, key)
			ended, cancel := context.WithCancel(context.Background())
			cancel()
			if outcome, _, err := deletes.delete(ended, r, key); err == nil || outcome != EntryUnanswered {
				t.Fatalf("%s of %s under an ended context = %s, %v; want unanswered with an error", deletes.name, key, outcome, err)
			}
			if _, err := kv.Get(key); err != nil {
				t.Fatalf("%s after %s under an ended context: %v; want its registration standing", key, deletes.name, err)
			}
			requireEnds(t, lines, key, deletes.name+" under an ended context", nil)
		})
	}

	t.Run("a conditional delete of the revision its direct get read", func(t *testing.T) {
		const key = "ses_direct_end"
		register(t, key)
		if outcome, err := r.DeleteIf(testwait.Context(t), key, DeleteConditions{ClientInstanceID: "instance-stopping"}); err != nil || outcome != EntryDeleted {
			t.Fatalf("DeleteIf(%s) = %s, %v; want deleted", key, outcome, err)
		}
		requireGone(t, kv, key, "DeleteIf")
		requireEnds(t, lines, key, "DeleteIf's delete of a revision its direct get read", nil)
	})
}

// unprovenReads is a session bucket handle whose reads from the stream's leader (bus.LeaderReads)
// fail for key once failing is set, as a leader that does not answer fails them; every other read
// is the leader's own.
type unprovenReads struct {
	natsgo.KeyValue
	inner   bus.KeyValue
	key     string
	failing atomic.Bool
}

func (u *unprovenReads) wrap(kv bus.KeyValue) bus.KeyValue {
	u.KeyValue, u.inner = kv.Legacy(), kv
	return bus.NewKeyValue(u, kv.WatchHandle(), kv.Streams())
}

func (u *unprovenReads) NewestFromLeader(ctx context.Context, key string) (natsgo.KeyValueEntry, error) {
	if key == u.key && u.failing.Load() {
		return nil, errLeaderSilent
	}
	return u.inner.NewestFromLeader(ctx, key)
}

// The reaper ends a session gone past the horizon with one reaped line where the leader's read of
// the key before the delete proves the revision the pass judged and deleted is a writer's
// registration of the session: this build's, naming its key, and an earlier build's, naming none,
// whether the pass judged it on its copy or read it again (judgeGone). A record the server wrote
// that reads as the session's registration (a RePublish), and a record whose proving read fails,
// are reaped as before - deleted, counted and logged - and write no line. Control: the line written
// on every reaper delete that landed fails the RePublish and failed-read rows.
//
//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestAReapWritesAnEndOnlyForAWritersRegistration(t *testing.T) {
	lines := eventlinetest.Install(t, eventline.Listener, "reap-ends", time.Hour)
	const bound, legacy, judged, republished, unproven = "ses_reap_end_bound", "ses_reap_end_legacy", "ses_reap_end_judged", "ses_reap_end_republished", "ses_reap_end_unproven"
	client := setupNATS(t)
	now := &clock{}
	logs := &lockedWriter{}
	reads := &unprovenReads{key: unproven}
	r := reapingRegistry(t, client, now, WithSessionLogger(slog.New(slog.NewTextHandler(logs, nil))), WithSessionBucketWrap(reads.wrap))
	kv, err := client.JS().KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatalf("open %s: %v", bus.SessionBucket, err)
	}
	for _, key := range []string{bound, judged, republished, unproven} {
		if err := r.Put(key, SessionEntry{MachineID: "edge-a", Projects: []string{"PRIV"}}); err != nil {
			t.Fatalf("register %s: %v", key, err)
		}
	}
	revision, err := kv.Put(legacy, registrationBody(t, "", now.Now()))
	if err != nil {
		t.Fatalf("store %s's registration: %v", legacy, err)
	}
	awaitApplied(t, r, legacy, revision)
	awaitApplied(t, r, republished, testnats.RepublishesKey(t, client.Conn, bus.SessionBucket, republished, registrationBody(t, republished, now.Now())))
	now.advance(3 * time.Minute)
	reads.failing.Store(true)

	if deleted, err := r.deleteGone(testwait.Context(t), goneCandidate{sessionID: judged, lastSeen: 1}, nil); err != nil || !deleted {
		t.Fatalf("delete %s with no judged revision = %t, %v; want it judged again and deleted", judged, deleted, err)
	}
	met := metrics.New()
	if got := r.ReapSessions(testwait.Context(t), SessionReaper{Reaped: met.NewCounter("envoy_sessions_reaped_total", "Reaped sessions")}); got != 4 {
		t.Fatalf("the pass reaped %d records, want %s, %s, %s and %s", got, bound, legacy, republished, unproven)
	}
	if got := counterValue(t, met, "envoy_sessions_reaped_total"); got != 4 {
		t.Errorf("envoy_sessions_reaped_total = %d, want 4", got)
	}
	for _, key := range []string{bound, legacy, judged, republished, unproven} {
		requireGone(t, kv, key, "the pass")
	}
	if logged := logs.Lines("session_id=" + unproven); !strings.Contains(logged, "session reaper deleted the record of a session that reached the gone horizon") {
		t.Errorf("the pass logged %q for %s, want its reap", logged, unproven)
	}
	requireEnds(t, lines, bound, "the reap of this build's registration", reapedOnce)
	requireEnds(t, lines, legacy, "the reap of an earlier build's registration", reapedOnce)
	requireEnds(t, lines, judged, "the reap of a registration judged again", reapedOnce)
	requireEnds(t, lines, republished, "the reap of a RePublished record", nil)
	requireEnds(t, lines, unproven, "the reap of a record whose leader read failed", nil)
}
