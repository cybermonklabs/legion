package session

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The count on a reaped session's log line is every message stored for it after its last
// registration on any of its own subjects, since its consumer filters on each: its agent subject in
// either form, the session alone and the session under a project (`_` for none), and its
// per-session forms, Dispatch's and the merge-state form among them. A message for another session,
// on either form of its agent subject or on its Dispatch form, is not counted.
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
	// A wait for an outside server: nats-server stamps each stored message on its own clock, in
	// milliseconds.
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
