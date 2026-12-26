package session

import (
	"log/slog"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

// If this test fails because it is brittle, delete it.
func TestAReapedSessionsStoredCountTakesEitherFormOfItsSubject(t *testing.T) {
	t.Parallel()
	client := givenUpClient(t)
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
	publish("old-form", contracts.LegacyAgentSubject(sessionID))
	first, err := client.LastStoredMessage(testwait.Context(t), contracts.LegacyAgentSubject(sessionID))
	if err != nil {
		t.Fatalf("read the stamp of the first message stored for %s: %v", sessionID, err)
	}
	publish("no-project", contracts.AgentSubject(contracts.NoProject, sessionID))
	publish("a-project", contracts.AgentSubject("INFRA", sessionID))
	publish("another-session", contracts.AgentSubject("INFRA", "ses_other"))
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
	if got := counterValue(t, met, "stored"); got != 3 {
		t.Fatalf("messages stored after the last registration = %d, want the 3 published for it in either form", got)
	}
	requireNoReaperWarning(t, &logs, reaperAgeWarning)
}
