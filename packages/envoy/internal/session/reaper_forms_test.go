//go:build testhooks

package session

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func TestAReapedSessionsStoredCountTakesEachOfItsOwnSubjects(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	clock := clocktest.New(time.Now())
	var logs logtest.Buffer
	r := reapingRegistry(t, client, clock.Now, WithSessionLogger(slog.New(slog.NewTextHandler(&logs, nil))))
	const sessionID = "ses_counted_forms"
	publish := func(eventID, topic string) {
		t.Helper()
		item := contracts.Envelope{
			EventID:        eventID,
			Source:         "agent",
			SourceSession:  "ses_sender",
			Topic:          topic,
			DedupeKey:      eventID,
			IssuedAt:       time.Now().UnixMilli(),
			PayloadSummary: "stored for a session that stopped answering",
		}
		if err := client.Publish(item); err != nil {
			t.Fatalf("publish %s: %v", eventID, err)
		}
	}
	form := ownForm(t)
	publish("old-form", contracts.LegacyAgentSubject(sessionID))
	first, err := client.LastStoredMessage(testwait.Context(t), contracts.LegacyAgentSubject(sessionID))
	if err != nil {
		t.Fatalf("read the stamp of the first message stored for %s: %v", sessionID, err)
	}
	publish("no-project", contracts.AgentSubject(contracts.NoProject, sessionID))
	publish("a-project", contracts.AgentSubject("INFRA", sessionID))
	publish("dispatch-form", form(native.DispatchAgentSubject("INFRA", sessionID)))
	publish("merge-state-form", form(native.MergeStateSubject("acme", "widgets", "7", sessionID)))
	publish("another-session", contracts.AgentSubject("INFRA", "ses_other"))
	publish("another-session-dispatch-form", form(native.DispatchAgentSubject("INFRA", "ses_other")))
	clock.Set(time.UnixMilli(first.Time.UnixMilli() - 1))
	if err := r.Put(sessionID, SessionEntry{Port: 1, MachineID: "m1", SelfSubscribed: true}); err != nil {
		t.Fatalf("register %s: %v", sessionID, err)
	}
	clock.Advance(3 * time.Minute)

	met := metrics.New()
	stored := met.NewCounter("stored", "test")
	if reaped := reapPass(t, r, SessionReaper{Client: client, StoredAfterLastSeen: stored}); reaped != 1 {
		t.Fatalf("the pass reaped %d records, want the one past the horizon", reaped)
	}
	if got := counterValue(t, met, "stored"); got != 5 {
		t.Fatalf("messages stored after the last registration = %d, want the 5 published for it on its own subjects", got)
	}
	requireNoReaperWarning(t, &logs, reaperAgeWarning)
}

// TestAReaperReadsASessionsMailFromWhenItWasLastSeen holds a round to the part of the log behind the
// moment each session was last seen: nats-server holds every write to the stream while it reads on
// to a match, so the round reads by one subject's full name and from that moment, and lists only a
// form whose newest message is new.
func TestAReaperReadsASessionsMailFromWhenItWasLastSeen(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	reads := bustest.StartUnreadableReads(t, url)
	client := setupSessionBus(t, reads.URL())
	const busy, quiet = "ses_new_mail", "ses_old_mail"
	store := func(subjects ...string) {
		t.Helper()
		for _, subject := range subjects {
			if _, err := client.JS().Publish(subject, []byte("{}"), natsgo.Context(testwait.Context(t))); err != nil {
				t.Fatalf("store a message on %s: %v", subject, err)
			}
		}
	}
	agent, project := contracts.LegacyAgentSubject(busy), contracts.AgentSubject("INFRA", busy)
	dispatch, otherDispatch := ownForm(t)(native.DispatchAgentSubject("INFRA", busy)), ownForm(t)(native.DispatchAgentSubject("OPS", busy))
	mergeState := ownForm(t)(native.MergeStateSubject("acme", "widgets", "7", busy))
	store(project, dispatch, dispatch, otherDispatch, mergeState)
	store(contracts.LegacyAgentSubject(quiet), contracts.AgentSubject("INFRA", quiet),
		ownForm(t)(native.DispatchAgentSubject("INFRA", quiet)), ownForm(t)(native.MergeStateSubject("acme", "widgets", "7", quiet)), agent)
	lastOld, _ := stampsAcrossTheCutoff(t, "new mail", client, agent, func() { store(agent) })
	store(project, project, dispatch, mergeState, ownForm(t)(native.MergeStateSubject("acme", "widgets", "8", busy)))

	lastSeen := time.UnixMilli(lastOld.UnixMilli() + 1)
	clock := clocktest.New(lastSeen)
	var logs logtest.Buffer
	registry := reapingRegistry(t, client, clock.Now, WithSessionLogger(slog.New(slog.NewTextHandler(&logs, nil))))
	for _, gone := range []string{busy, quiet} {
		if err := registry.Put(gone, SessionEntry{Port: 1, MachineID: "m1", SelfSubscribed: true}); err != nil {
			t.Fatalf("register %s: %v", gone, err)
		}
	}
	clock.Advance(3 * time.Minute)
	watch := testnats.Connect(t, url)
	lists, err := watch.SubscribeSync("$JS.API.STREAM.INFO." + bus.Stream)
	if err != nil {
		t.Fatalf("watch the round's lists: %v", err)
	}
	if err := watch.Flush(); err != nil {
		t.Fatalf("watch the round's lists: %v", err)
	}
	before := len(reads.Reads())
	if reaped := reapPass(t, registry, SessionReaper{Client: client}); reaped != 2 {
		t.Fatalf("the round reaped %d records, want both past the horizon", reaped)
	}
	for gone, want := range map[string]int{busy: 6, quiet: 0} {
		requireStoredCount(t, &logs, gone, want, false)
	}
	for _, asked := range reads.Reads()[before:] {
		if asked.Kind == bustest.LastRead {
			continue
		}
		if strings.ContainsAny(asked.Subject, "*>") {
			t.Errorf("the round read forward by a filter that names no one subject: %+v", asked)
		}
		if asked.Subject == otherDispatch {
			t.Errorf("the round read forward on a subject with nothing new: %+v", asked)
		}
		if asked.Kind == bustest.SinceRead {
			if !asked.Since.After(lastSeen) {
				t.Errorf("the round read from before the session was last seen at %s: %+v", lastSeen, asked)
			}
			continue
		}
		from, err := client.NextStoredMessage(testwait.Context(t), ">", asked.Seq)
		if err != nil {
			t.Fatalf("read the message that %+v started at: %v", asked, err)
		}
		if !from.Time.After(lastSeen) {
			t.Errorf("the round read from sequence %d, stored %s, before the session was last seen at %s: %+v", asked.Seq, from.Time, lastSeen, asked)
		}
	}
	if err := watch.Flush(); err != nil {
		t.Fatalf("take the round's lists: %v", err)
	}
	pending, _, err := lists.Pending()
	if err != nil {
		t.Fatalf("take the round's lists: %v", err)
	}
	var listed []string
	for range pending {
		var asked struct {
			Filter string `json:"subjects_filter"`
			Offset int    `json:"offset"`
		}
		msg, err := lists.NextMsgWithContext(testwait.Context(t))
		if err != nil {
			t.Fatalf("take one of the round's %d lists: %v", pending, err)
		}
		if len(msg.Data) != 0 {
			if err := json.Unmarshal(msg.Data, &asked); err != nil {
				t.Fatalf("decode a list %q: %v", msg.Data, err)
			}
		}
		if asked.Filter != "" && asked.Offset == 0 {
			listed = append(listed, asked.Filter)
		}
	}
	want := []string{contracts.AgentTopicPrefix + "*." + busy, native.DispatchAgentPrefix + "*." + busy, native.GithubMergeStatePrefix + busy + ".>"}
	if !slices.Equal(listed, want) {
		t.Errorf("the round listed the subjects under %q, want one list of each form with new mail: %q", listed, want)
	}
}

// TestAReaperCountsAMessageBehindOneStoredSinceTheRoundBegan holds the count of a subject whose
// newest message is past the sequence the round began at: the new one before it still counts.
func TestAReaperCountsAMessageBehindOneStoredSinceTheRoundBegan(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		subject func(t *testing.T, session string) string
	}{
		{"the agent subject", func(_ *testing.T, session string) string { return contracts.LegacyAgentSubject(session) }},
		{"Dispatch's form", func(t *testing.T, session string) string {
			return ownForm(t)(native.DispatchAgentSubject("INFRA", session))
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			reads := bustest.StartUnreadableReads(t, testnats.URL(t))
			client := setupSessionBus(t, reads.URL())
			writer := setupNATS(t)
			const sessionID = "ses_mail_since_the_round"
			subject := row.subject(t, sessionID)
			store := func() error {
				_, err := writer.JS().Publish(subject, []byte("{}"), natsgo.Context(testwait.Context(t)))
				return err
			}
			if err := store(); err != nil {
				t.Fatalf("store the message before the round: %v", err)
			}
			stored, err := client.LastStoredMessage(testwait.Context(t), subject)
			if err != nil {
				t.Fatalf("read the stamp of the message before the round: %v", err)
			}
			clock := clocktest.New(time.UnixMilli(stored.Time.UnixMilli() - 1))
			var logs logtest.Buffer
			registry := reapingRegistry(t, client, clock.Now, WithSessionLogger(slog.New(slog.NewTextHandler(&logs, nil))))
			registerInSession(t, registry, sessionID)
			clock.Advance(3 * time.Minute)
			var once sync.Once
			var late error
			reads.Before(func(bustest.StoredRead) { once.Do(func() { late = store() }) })
			if reaped := reapPass(t, registry, SessionReaper{Client: client}); reaped != 1 {
				t.Fatalf("the round reaped %d records, want the one past the horizon", reaped)
			}
			if late != nil {
				t.Fatalf("store a message after the round began: %v", late)
			}
			if newest, err := client.LastStoredMessage(testwait.Context(t), subject); err != nil || newest.Sequence <= stored.Sequence {
				t.Fatalf("UNKNOWN: the newest message is %d, %v; want one stored after the round began", newest.Sequence, err)
			}
			requireStoredCount(t, &logs, sessionID, 1, false)
		})
	}
}

// TestAReaperMarksACountThatLeavesMailOutAsBounded holds the two lists that name no subject to read
// on: one the server refuses, and one with a subject that a client published on with a literal
// wildcard token, which a read takes as a filter over the session's other subjects.
func TestAReaperMarksACountThatLeavesMailOutAsBounded(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_mail_left_out"
	agents := contracts.AgentTopicPrefix + "*." + sessionID
	for _, row := range []struct {
		name    string
		refused bool
		stored  []string
		want    int
	}{
		{"a subject that holds a wildcard token", false, []string{agents}, 3},
		{"a list that the server refuses", true, nil, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			lists := testnats.StartPublishRewriteRelayOn(t, testnats.URL(t), "$JS.API.STREAM.INFO."+bus.Stream, func(data []byte) ([]byte, error) {
				if !row.refused || !strings.Contains(string(data), `"subjects_filter":"`+agents+`"`) {
					return data, nil
				}
				return []byte(strings.Replace(string(data), `"offset":0`, `"offset":"none"`, 1)), nil
			})
			reads := bustest.StartUnreadableReads(t, lists.URL())
			client := setupSessionBus(t, reads.URL())
			agent := contracts.LegacyAgentSubject(sessionID)
			store := func(subjects ...string) {
				t.Helper()
				for _, subject := range subjects {
					if _, err := client.JS().Publish(subject, []byte("{}"), natsgo.Context(testwait.Context(t))); err != nil {
						t.Fatalf("store a message on %s: %v", subject, err)
					}
				}
			}
			store(agent)
			lastOld, _ := stampsAcrossTheCutoff(t, row.name, client, agent, func() { store(agent) })
			store(append(row.stored, contracts.AgentSubject("INFRA", sessionID), ownForm(t)(native.DispatchAgentSubject("INFRA", sessionID)))...)
			clock := clocktest.New(time.UnixMilli(lastOld.UnixMilli() + 1))
			var logs logtest.Buffer
			registry := reapingRegistry(t, client, clock.Now, WithSessionLogger(slog.New(slog.NewTextHandler(&logs, nil))))
			registerInSession(t, registry, sessionID)
			clock.Advance(3 * time.Minute)
			before := len(reads.Reads())
			if reaped := reapPass(t, registry, SessionReaper{Client: client}); reaped != 1 {
				t.Fatalf("the round reaped %d records, want the one past the horizon", reaped)
			}
			requireStoredCount(t, &logs, sessionID, row.want, true)
			for _, asked := range reads.Reads()[before:] {
				if asked.Kind != bustest.LastRead && strings.ContainsAny(asked.Subject, "*>") {
					t.Errorf("the round read forward by a filter that names no one subject: %+v", asked)
				}
			}
		})
	}
}

// TestAReaperCountsNothingAsCompleteOnlyOnAStreamItRead holds the two rounds that find no message:
// one on an empty stream, and one that cannot read the stream's state.
func TestAReaperCountsNothingAsCompleteOnlyOnAStreamItRead(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_no_mail_found"
	for _, row := range []struct {
		name    string
		refused bool
	}{
		{"an empty stream", false},
		{"a stream whose state the server refuses", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var refuse atomic.Bool
			relay := testnats.StartPublishRewriteRelayOn(t, testnats.URL(t), "$JS.API.STREAM.INFO."+bus.Stream, func(data []byte) ([]byte, error) {
				if refuse.Load() {
					return []byte(`{"offset":"none"}`), nil
				}
				return data, nil
			})
			client := setupSessionBus(t, relay.URL())
			clock := clocktest.New(time.Now())
			var logs logtest.Buffer
			registry := reapingRegistry(t, client, clock.Now, WithSessionLogger(slog.New(slog.NewTextHandler(&logs, nil))))
			registerInSession(t, registry, sessionID)
			clock.Advance(3 * time.Minute)
			refuse.Store(row.refused)
			if reaped := reapPass(t, registry, SessionReaper{Client: client}); reaped != 1 {
				t.Fatalf("the round reaped %d records, want the one past the horizon", reaped)
			}
			requireStoredCount(t, &logs, sessionID, 0, row.refused)
		})
	}
}

// TestAReapersUnreadCountIsCompleteOnlyOnAStreamThatHoldsNoMessage holds the two counts that read no
// message: a stream that was emptied has none for the session, even once the round's time is spent,
// and a record with no last-seen time leaves open what the stream holds for it.
func TestAReapersUnreadCountIsCompleteOnlyOnAStreamThatHoldsNoMessage(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	const sessionID = "ses_count_unread"
	ctx := testwait.Context(t)
	if _, err := client.JS().Publish(contracts.LegacyAgentSubject(sessionID), []byte("{}"), natsgo.Context(ctx)); err != nil {
		t.Fatalf("store a message for %s: %v", sessionID, err)
	}
	now := time.Now()
	reaper := SessionReaper{Client: client, clock: clocktest.New(now)}
	requireCount := func(what string, lastSeen int64, readsEnd time.Time, messages uint64, bounded bool) {
		t.Helper()
		stream, err := reaper.streamState(ctx)
		if err != nil || stream.LastSeq != 1 || stream.Msgs != messages {
			t.Fatalf("UNKNOWN: the stream's state is %+v, %v; want %d messages up to sequence 1", stream, err, messages)
		}
		if count, got := reaper.storedAfterLastSeen(ctx, sessionID, lastSeen, *stream, readsEnd); count != 0 || got != bounded {
			t.Errorf("%s: the count is %d with bounded=%t, want 0 with bounded=%t", what, count, got, bounded)
		}
	}
	requireCount("a record with no last-seen time", 0, now.Add(time.Minute), 1, true)
	if err := client.JS().PurgeStream(bus.Stream, natsgo.Context(ctx)); err != nil {
		t.Fatalf("empty the stream: %v", err)
	}
	requireCount("an emptied stream, with the round's time spent", now.Add(-time.Hour).UnixMilli(), now.Add(-time.Second), 0, false)
}

// TestAReaperCountsFromTheRecordItJudged holds a round whose copy of a record is older than the one
// in the bucket: it deletes the newer one, so its count, last_seen and age are of that one.
func TestAReaperCountsFromTheRecordItJudged(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	const sessionID = "ses_judged_again"
	agent := contracts.LegacyAgentSubject(sessionID)
	store := func() {
		t.Helper()
		if _, err := client.JS().Publish(agent, []byte("{}"), natsgo.Context(testwait.Context(t))); err != nil {
			t.Fatalf("store a message on %s: %v", agent, err)
		}
	}
	store()
	between, _ := stampsAcrossTheCutoff(t, "a judged record", client, agent, store)
	clock := clocktest.New(time.UnixMilli(between.UnixMilli() - 1))
	var logs logtest.Buffer
	registry := reapingRegistry(t, client, clock.Now, WithSessionLogger(slog.New(slog.NewTextHandler(&logs, nil))))
	registerInSession(t, registry, sessionID)
	leaveNoRevisions(registry)
	entries, err := client.JS().KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatalf("open the session bucket: %v", err)
	}
	judged := between.UnixMilli() + 1
	value, err := json.Marshal(SessionEntry{SessionID: sessionID, Port: 1, MachineID: "m1", SelfSubscribed: true, UpdatedAt: judged})
	if err != nil {
		t.Fatalf("encode the newer record: %v", err)
	}
	if _, err := entries.Put(sessionID, value); err != nil {
		t.Fatalf("store the newer record: %v", err)
	}
	clock.Advance(3 * time.Minute)
	if candidates := registry.goneCandidates(clock.Now()); len(candidates) != 1 || candidates[0].revision != 0 || candidates[0].entry.UpdatedAt >= judged {
		t.Fatalf("UNKNOWN: the round's candidates are %+v; want one of an older record than %d, with no revision", candidates, judged)
	}
	if reaped := reapPass(t, registry, SessionReaper{Client: client}); reaped != 1 {
		t.Fatalf("the round reaped %d records, want the newer one", reaped)
	}
	requireStoredCount(t, &logs, sessionID, 1, false)
	age := clock.Now().Sub(time.UnixMilli(judged))
	if line, want := logs.Lines("session_id="+sessionID+" "), fmt.Sprintf(" last_seen=%d age=%s ", judged, age); !strings.Contains(line, want) {
		t.Errorf("the round logged %q, want%sof the record that it judged", line, want)
	}
}

func ownForm(t *testing.T) func(subject string, err error) string {
	return func(subject string, err error) string {
		t.Helper()
		if err != nil {
			t.Fatalf("a per-session form: %v", err)
		}
		return subject
	}
}

// TestAReaperStopsAtItsCapOfReads holds a round over a session with more new messages than the reads
// it may spend on one subject. Two reads find the newest message and the first new one, which leaves
// the count one short of the cap, and it is bounded. The round's clock stands still, so its time limit
// does not end it.
func TestAReaperStopsAtItsCapOfReads(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_mail_past_the_cap"
	client := setupNATS(t)
	clock := clocktest.New(time.Now().Add(-time.Second))
	var logs logtest.Buffer
	registry := reapingRegistry(t, client, clock.Now, WithSessionLogger(slog.New(slog.NewTextHandler(&logs, nil))))
	registerInSession(t, registry, sessionID)
	stream := client.JS()
	for range reapStoredMessageCap + 10 {
		if _, err := stream.PublishAsync(contracts.LegacyAgentSubject(sessionID), []byte("{}")); err != nil {
			t.Fatalf("store a new message: %v", err)
		}
	}
	testwait.Receive(t, "the new messages to be stored", stream.PublishAsyncComplete())
	clock.Advance(3 * time.Minute)
	if reaped := reapPass(t, registry, SessionReaper{Client: client}); reaped != 1 {
		t.Fatalf("the round reaped %d records, want the one past the horizon", reaped)
	}
	requireStoredCount(t, &logs, sessionID, reapStoredMessageCap-1, true)
}

func registerInSession(t *testing.T, registry *SessionRegistry, sessionID string) {
	t.Helper()
	if err := registry.Put(sessionID, SessionEntry{Port: 1, MachineID: "m1", SelfSubscribed: true}); err != nil {
		t.Fatalf("register %s: %v", sessionID, err)
	}
}

func requireStoredCount(t *testing.T, logs *logtest.Buffer, sessionID string, want int, bounded bool) {
	t.Helper()
	line := logs.Lines("session_id=" + sessionID + " ")
	if !strings.Contains(line, fmt.Sprintf("messages_stored_after_last_seen=%d messages_stored_after_last_seen_bounded=%t", want, bounded)) {
		t.Errorf("the round logged %q for %s, want %d messages stored for it since it was last seen, with bounded=%t", line, sessionID, want, bounded)
	}
}

func TestAReapersProjectReadNamesItsKnownSession(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, writer string
		misses       int
		unreadEnd    bool
		form         bool
	}{
		{name: "persistent message miss", writer: "listener", misses: -1},
		{name: "persistent end miss", writer: "listener", misses: -1, unreadEnd: true},
		{name: "persistent message miss on Dispatch's form", writer: "listener", misses: -1, form: true},
		{name: "recovered message miss", writer: "listener", misses: 1},
		{name: "readable message", writer: "listener"},
		{name: "other writer", writer: "session_reaper_test", misses: -1},
	} {
		t.Run(row.name, func(t *testing.T) {
			reads := bustest.StartUnreadableReads(t, testnats.URL(t))
			met := metrics.New()
			logs := &logtest.Buffer{}
			logger := slog.New(slog.NewJSONHandler(logs, nil))
			client := setupSessionBus(t, reads.URL(), append(givenUpOptions(t), bus.WithLogger(logger),
				bus.WithUnreadableSubjects(bus.RegisterUnreadableSubjects(met), row.writer))...)
			now := &knownClock{at: time.Now().Add(-time.Minute)}
			registry := reapingRegistry(t, client, time.Now, WithSessionClock(now.Now), WithSessionLogger(logger))
			const sessionID = "ses_reaper_project"
			subject, query := "notifications.agent.PRIV.ses_reaper_project", "notifications.agent.*.ses_reaper_project"
			if row.form {
				subject, query = "notifications.dispatch.agent.PRIV.ses_reaper_project", "notifications.dispatch.agent.*.ses_reaper_project"
			}
			lastSeen := now.Now().UnixMilli()
			registerInSession(t, registry, sessionID)
			ctx := testwait.Context(t)
			ack, err := client.JS().Publish(subject, []byte(`{"stored":true}`), natsgo.Context(ctx))
			if err != nil {
				t.Fatalf("store the project-form message: %v", err)
			}
			stored, err := client.NextStoredMessage(ctx, subject, ack.Sequence)
			if err != nil {
				t.Fatalf("read the stored message's timestamp: %v", err)
			}
			now.set(stored.Time.Add(3 * time.Minute))
			reads.Fail(bustest.SinceRead, subject, row.misses)
			if row.unreadEnd {
				reads.Fail(bustest.LastRead, query, -1)
			}
			reaper := SessionReaper{
				Client: client, Reaped: met.NewCounter("reaped", "test"),
				StoredAfterLastSeen: met.NewCounter("stored", "test"),
				clock:               clocktest.New(time.Now()),
			}
			before := len(reads.Reads())
			if reaped := registry.ReapSessions(ctx, reaper); reaped != 1 {
				t.Fatalf("the pass reaped %d records; want the one past its gone horizon", reaped)
			}
			queried := reads.Reads()[before:]
			var newestReads, projectReads, projectMisses, endReads int
			for _, read := range queried {
				switch {
				case read.Kind == bustest.SinceRead && read.Subject == subject:
					projectReads++
					if read.Unread {
						projectMisses++
					}
				case read.Kind == bustest.LastRead && (read.Subject == query || read.Subject == subject):
					if read.NoHeader {
						endReads++
					} else {
						newestReads++
					}
				case read.Kind == bustest.LastRead && slices.Contains(bus.SessionOwnSubjects(sessionID), read.Subject):
					if read.Unread {
						t.Errorf("another of the session's own subjects was faulted rather than empty: %+v", read)
					}
				default:
					t.Errorf("the reaper queried an unexpected stored filter: %+v", read)
				}
			}
			wantNewest, wantReads, wantMisses, wantEnds := 2, 1, 0, 0
			persistent := row.misses < 0
			switch {
			case row.unreadEnd:
				wantNewest, wantReads, wantMisses, wantEnds = 1, 0, 0, 2
			case persistent:
				wantReads, wantMisses, wantEnds = 2, 2, 2
			case row.misses == 1:
				wantReads, wantMisses, wantEnds = 2, 1, 1
			}
			if newestReads != wantNewest || projectReads != wantReads || projectMisses != wantMisses || endReads != wantEnds {
				t.Errorf("the reaper's reads were %+v; want %d of the project's newest message, %d from when the session was last seen (%d unread), and %d project end reads",
					queried, wantNewest, wantReads, wantMisses, wantEnds)
			}
			wantCount := int64(1)
			if persistent {
				wantCount = 0
			}
			if got := counterValue(t, met, "stored"); got != wantCount {
				t.Errorf("messages stored after the last registration = %d; want %d", got, wantCount)
			}
			if got := counterValue(t, met, "reaped"); got != 1 {
				t.Errorf("records reaped = %d; want 1 even when the stored count is incomplete", got)
			}
			logged := func(message string) []map[string]any {
				t.Helper()
				var found []map[string]any
				for line := range strings.Lines(logs.Lines(message)) {
					var record map[string]any
					if err := json.Unmarshal([]byte(line), &record); err != nil {
						t.Fatalf("decode the reaper log %q: %v", line, err)
					}
					if record["msg"] == message {
						found = append(found, record)
					}
				}
				return found
			}
			summaries := logged(reaperDeletedWarning)
			if len(summaries) != 1 || summaries[0]["level"] != "WARN" || summaries[0]["session_id"] != sessionID ||
				summaries[0]["messages_stored_after_last_seen"] != float64(wantCount) ||
				summaries[0]["messages_stored_after_last_seen_bounded"] != persistent {
				t.Errorf("the reaper logged %+v; want one summary with stored=%d, bounded=%t", summaries, wantCount, persistent)
			}
			const unreadable = "envoy nats the stream's leader lists a message on the subject but cannot read it"
			lines := logged(unreadable)
			wantErrors := 0
			if persistent {
				wantErrors = 1
			}
			if len(lines) != wantErrors {
				t.Errorf("the reaper produced %d persistent ERROR lines; want %d:\n%s", len(lines), wantErrors, logs.String())
			}
			writer := row.writer
			if writer == "listener" {
				writer = "listener_session"
			}
			if len(lines) == 1 {
				line := lines[0]
				unread, read := subject, "since"
				if row.unreadEnd {
					unread, read = query, "end"
				}
				if line["level"] != "ERROR" || line["stream"] != bus.Stream || line["subject"] != unread ||
					line["kind"] != "agent" || line["session_id"] != sessionID || line["role"] != nil ||
					line["read"] != read || line["writer"] != writer {
					t.Errorf("the reaper's project read logged %+v; want one agent ERROR naming its known session, the %s read and %s", line, read, unread)
				}
				if row.unreadEnd {
					if line["newest_sequence"] != nil {
						t.Errorf("an unreadable end invented a newest sequence: %+v", line)
					}
				} else if line["newest_sequence"] != float64(ack.Sequence) {
					t.Errorf("the persistent message miss lost newest sequence %d: %+v", ack.Sequence, line)
				}
			}
			requireReaperUnreadableMetrics(t, met, row.writer, int64(wantErrors))

			reads.Heal()
			stream, err := reaper.streamState(ctx)
			if err != nil {
				t.Fatalf("read the stream's state: %v", err)
			}
			count, bounded := reaper.storedAfterLastSeen(ctx, sessionID, lastSeen, *stream, reaper.clock.Now().Add(reapStoredReadBudget))
			if count != 1 || bounded {
				t.Errorf("the healed stored-message walk = %d, bounded=%t; want the one project message and a complete count", count, bounded)
			}
			if lines := logged(unreadable); len(lines) != wantErrors {
				t.Errorf("the healed walk left %d persistent ERROR lines; want %d", len(lines), wantErrors)
			}
			requireReaperUnreadableMetrics(t, met, row.writer, int64(wantErrors))
		})
	}
}

func requireReaperUnreadableMetrics(t *testing.T, registry *metrics.Registry, writer string, count int64) {
	t.Helper()
	reply := httptest.NewRecorder()
	registry.Handler().ServeHTTP(reply, httptest.NewRequest("GET", "/metrics", nil))
	scrape := reply.Body.String()
	for name, kind := range map[string]string{
		"envoy_unreadable_subject_total": "counter",
		"envoy_unreadable_subjects":      "gauge",
	} {
		if !strings.Contains(scrape, "# TYPE "+name+" "+kind+"\n") {
			t.Errorf("the production metric handler serves no %s family %s:\n%s", kind, name, scrape)
		}
		var samples []string
		for line := range strings.Lines(scrape) {
			if strings.HasPrefix(line, name+"{") {
				samples = append(samples, strings.TrimSuffix(line, "\n"))
			}
		}
		want := []string{fmt.Sprintf("%s{stream=%q,writer=%q} %d", name, bus.Stream, writer, count)}
		if writer == "listener" {
			want = []string{
				fmt.Sprintf("%s{stream=%q,writer=%q} 0", name, bus.Stream, "listener_role"),
				fmt.Sprintf("%s{stream=%q,writer=%q} %d", name, bus.Stream, "listener_session", count),
			}
		}
		for _, series := range bus.ClientUnreadableSeries(writer) {
			if series.Writer != writer && series.Writer != "listener_role" && series.Writer != "listener_session" {
				want = append(want, fmt.Sprintf("%s{stream=%q,writer=%q} 0", name, series.Stream, series.Writer))
			}
		}
		slices.Sort(samples)
		slices.Sort(want)
		if !slices.Equal(samples, want) {
			t.Errorf("the production metric handler serves %q; want only the configured stream/writer series %q", samples, want)
		}
	}
}
