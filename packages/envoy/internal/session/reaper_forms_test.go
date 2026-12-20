package session

import (
	"log/slog"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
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
	// separate stationary budget clock.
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
	publish("old-form", contracts.LegacyAgentSubject(sessionID))
	// The count takes a message whose stamp, in the stream's nanoseconds, is later than the start
	// of the registration's millisecond (storedWalk.firstAfter), so the registration is the
	// millisecond before the one the stream stamped the first message counted in: a count that
	// left that message out is one too few. The registration is the record's UpdatedAt on the held
	// state clock, not the moment its write reaches the server. Under -timeout 0 the stamp read's
	// context has no deadline, so it waits the client's request wait too.
	first, err := client.LastStoredMessage(testwait.Context(t), contracts.LegacyAgentSubject(sessionID))
	if err != nil {
		t.Fatalf("read the stamp of the first message stored for %s: %v", sessionID, err)
	}
	publish("no-project", contracts.AgentSubject(contracts.NoProject, sessionID))
	publish("a-project", contracts.AgentSubject("INFRA", sessionID))
	publish("another-session", contracts.AgentSubject("INFRA", "ses_other"))
	clock.moveTo(time.UnixMilli(first.Time.UnixMilli() - 1))
	if err := r.Put(sessionID, SessionEntry{Port: 1, MachineID: "m1", SelfSubscribed: true}); err != nil {
		t.Fatalf("register %s: %v", sessionID, err)
	}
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
