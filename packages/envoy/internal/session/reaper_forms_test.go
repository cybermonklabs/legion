package session

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	envoyclock "github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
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
	form := func(subject string, err error) string {
		t.Helper()
		if err != nil {
			t.Fatalf("a per-session form: %v", err)
		}
		return subject
	}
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

func TestAReapersProjectWildcardReadNamesItsKnownSession(t *testing.T) {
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
			const legacy = "notifications.agent.ses_reaper_project"
			subject, query := "notifications.agent.PRIV.ses_reaper_project", "notifications.agent.*.ses_reaper_project"
			if row.form {
				subject, query = "notifications.dispatch.agent.PRIV.ses_reaper_project", "notifications.dispatch.agent.*.ses_reaper_project"
			}
			lastSeen := now.Now().UnixMilli()
			if err := registry.Put(sessionID, SessionEntry{Port: 1, MachineID: "m1", SelfSubscribed: true}); err != nil {
				t.Fatalf("register %s: %v", sessionID, err)
			}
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
			reads.Fail(bustest.NextRead, query, row.misses)
			if row.unreadEnd {
				reads.Fail(bustest.LastRead, query, -1)
			}
			reaper := SessionReaper{
				Client: client, Reaped: met.NewCounter("reaped", "test"),
				StoredAfterLastSeen: met.NewCounter("stored", "test"),
				clock:               envoyclock.Real(),
			}
			before := len(reads.Reads())
			if reaped := registry.ReapSessions(ctx, reaper); reaped != 1 {
				t.Fatalf("the pass reaped %d records; want the one past its gone horizon", reaped)
			}
			queried := reads.Reads()[before:]
			var legacyReads, projectReads, projectMisses, endReads int
			for _, read := range queried {
				switch {
				case read.Kind == bustest.NextRead && read.Subject == legacy:
					legacyReads++
					if read.Unread {
						t.Errorf("the legacy lane was faulted rather than empty: %+v", read)
					}
				case read.Kind == bustest.NextRead && read.Subject == query:
					projectReads++
					if read.Unread {
						projectMisses++
					}
				case read.Kind == bustest.LastRead && read.Subject == query:
					endReads++
					if !read.NoHeader {
						t.Errorf("the project end read asked for a full message: %+v", read)
					}
				case read.Kind == bustest.NextRead && slices.Contains(bus.SessionOwnSubjects(sessionID), read.Subject):
					if read.Unread {
						t.Errorf("a per-session form's subject was faulted rather than empty: %+v", read)
					}
				default:
					t.Errorf("the reaper queried an unexpected stored filter: %+v", read)
				}
			}
			wantReads, wantMisses, wantEnds := 2, 0, 0
			persistent := row.misses < 0
			switch {
			case row.unreadEnd:
				wantReads, wantMisses, wantEnds = 1, 1, 2
			case persistent:
				wantReads, wantMisses, wantEnds = 2, 2, 2
			case row.misses == 1:
				wantReads, wantMisses, wantEnds = 3, 1, 1
			}
			if legacyReads != 2 || projectReads != wantReads || projectMisses != wantMisses || endReads != wantEnds {
				t.Errorf("the reaper's reads were %+v; want two empty legacy nexts, %d project nexts (%d unread), and %d project end reads",
					queried, wantReads, wantMisses, wantEnds)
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
				if line["level"] != "ERROR" || line["stream"] != bus.Stream || line["subject"] != query ||
					line["kind"] != "agent" || line["session_id"] != sessionID || line["role"] != nil ||
					line["read"] != "next" || line["from_sequence"] != float64(1) || line["writer"] != writer {
					t.Errorf("the reaper's project read logged %+v; want one agent ERROR naming its known literal session and queried wildcard", line)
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
			count, bounded := reaper.storedAfterLastSeen(ctx, sessionID, lastSeen, reaper.streamState(ctx), reaper.clock.Now().Add(reapStoredReadBudget))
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
