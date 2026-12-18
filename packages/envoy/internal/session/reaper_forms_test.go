package session

import (
	"log/slog"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
)

// A session's agent subject has two forms while every reader takes both (dispatch://INFRA-3862):
// the session alone and the session under a project (`_` for none). The count on a reaped
// session's log line is every message stored for it after its last registration, in either form,
// since its consumer filters on both; a message for another session in either form is not counted.
func TestAReapedSessionsStoredCountTakesEitherFormOfItsSubject(t *testing.T) {
	t.Parallel()
	// The pass's stream state read and its delete take the client's request wait
	// (bus.WithRequestWait): a reapPass context has no deadline, and the delete goes through the
	// bucket's jetstream handle. Its status read takes the registry's legacy handle's
	// (WithSessionRequestWait). Both wait until the test's shared give-up, not their 10 s defaults.
	client := setupNATS(t, bus.WithRequestWait(untilGiveUp(t)))
	// The held registry clock defines ages and registration timestamps; reapPass supplies a
	// separate stationary budget clock. This registration precedes every server stamp below.
	clock := &heldClock{now: time.Now()}
	var logs logtest.Buffer
	r := reapingRegistry(t, client, clock.Now, WithSessionRequestWait(untilGiveUp(t)), WithSessionLogger(slog.New(slog.NewTextHandler(&logs, nil))))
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
	if err := r.Put(sessionID, SessionEntry{Port: 1, MachineID: "m1", SelfSubscribed: true}); err != nil {
		t.Fatalf("register %s: %v", sessionID, err)
	}
	// A wait for an outside server: nats-server stamps each stored message on its own clock, in
	// milliseconds.
	time.Sleep(10 * time.Millisecond)
	publish("old-form", contracts.LegacyAgentSubject(sessionID))
	publish("no-project", contracts.AgentSubject(contracts.NoProject, sessionID))
	publish("a-project", contracts.AgentSubject("INFRA", sessionID))
	publish("another-session", contracts.AgentSubject("INFRA", "ses_other"))
	clock.advance(3 * time.Minute)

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
