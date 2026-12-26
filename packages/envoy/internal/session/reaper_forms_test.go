package session

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// If this test fails because it is brittle, delete it.
func TestAReapedSessionsStoredCountTakesEachOfItsOwnSubjects(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	now := &clock{}
	r := reapingRegistry(t, client, now)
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
	if err := r.Put(sessionID, SessionEntry{Port: 1, MachineID: "m1", SelfSubscribed: true}); err != nil {
		t.Fatalf("register %s: %v", sessionID, err)
	}
	time.Sleep(10 * time.Millisecond)
	publish("old-form", contracts.LegacyAgentSubject(sessionID))
	publish("no-project", contracts.AgentSubject(contracts.NoProject, sessionID))
	publish("a-project", contracts.AgentSubject("INFRA", sessionID))
	publish("dispatch-form", form(native.DispatchAgentSubject("INFRA", sessionID)))
	publish("merge-state-form", form(native.MergeStateSubject("acme", "widgets", "7", sessionID)))
	publish("another-session", contracts.AgentSubject("INFRA", "ses_other"))
	publish("another-session-dispatch-form", form(native.DispatchAgentSubject("INFRA", "ses_other")))
	now.advance(3 * time.Minute)

	met := metrics.New()
	stored := met.NewCounter("stored", "test")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if reaped := r.ReapSessions(ctx, SessionReaper{Client: client, StoredAfterLastSeen: stored}); reaped != 1 {
		t.Fatalf("the pass reaped %d records, want the one past the horizon", reaped)
	}
	if got := counterValue(t, met, "stored"); got != 5 {
		t.Fatalf("messages stored after the last registration = %d, want the 5 published for it on its own subjects", got)
	}
}
