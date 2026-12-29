package outbox

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/roleresolution"
)

type storedCopy struct {
	eventID   string
	dedupeKey string
	seq       int
}

func requireCopies(t *testing.T, conn *natsgo.Conn, want map[string][]model.Event, forwarded ...string) {
	t.Helper()
	stored := map[string][]storedCopy{}
	for _, message := range streamMessages(t, conn) {
		var item contracts.Envelope
		if err := json.Unmarshal(message.Data, &item); err != nil {
			t.Fatalf("decode the envelope on %s: %v", message.Subject, err)
		}
		var event model.Event
		if err := json.Unmarshal([]byte(item.Payload), &event); err != nil {
			t.Fatalf("decode the event on %s: %v", message.Subject, err)
		}
		stored[message.Subject] = append(stored[message.Subject], storedCopy{item.EventID, item.DedupeKey, event.Seq})
	}
	for subject, written := range want {
		copies := make([]storedCopy, len(written))
		for index, event := range written {
			id := fmt.Sprintf("dispatch-%d", event.ID)
			key := id
			if slices.Contains(forwarded, subject) {
				key = contracts.RoleForwardDedupePrefix + key
			}
			copies[index] = storedCopy{id, key, event.Seq}
		}
		if !slices.Equal(stored[subject], copies) {
			t.Fatalf("%s holds %v, want %v", subject, stored[subject], copies)
		}
		delete(stored, subject)
	}
	if len(stored) != 0 {
		t.Fatalf("the stream holds other subjects too: %v", slices.Sorted(maps.Keys(stored)))
	}
}

func onSubjects(written []model.Event, subjects ...string) map[string][]model.Event {
	want := map[string][]model.Event{}
	for _, subject := range subjects {
		want[subject] = written
	}
	return want
}

func (s *laneScene) route(t *testing.T, route string) {
	t.Helper()
	if _, err := s.database.Pool.Exec(t.Context(), `update issues set route = $1 where key = 'T-1'`, route); err != nil {
		t.Fatalf("route the issue: %v", err)
	}
}

func (s *laneScene) appendHuman(t *testing.T, count int) []model.Event {
	t.Helper()
	written := make([]model.Event, count)
	for index := range written {
		written[index] = model.Event{
			IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
			Payload: model.Message{ID: fmt.Sprintf("8f14e45f-ceea-467a-9c1e-%012d", index+1), IssueKey: new("T-1"), Body: "for the route"},
		}
	}
	return appendEvents(t, s.database, s.broker, written...)
}

// TestASessionsCopyWhoseSendWasLostIsStoredOnceInOrder covers three events of one issue whose
// first session copy or role forward never reaches NATS, or is stored with its answer lost.
func TestASessionsCopyWhoseSendWasLostIsStoredOnceInOrder(t *testing.T) {
	t.Parallel()
	const session, role = "fault-session", "fault-role"
	agent := contracts.LegacyAgentSubject(session)
	for _, route := range []struct{ name, value string }{
		{"a session's own copy", "session:" + session},
		{"a role's forward", "role:" + role},
	} {
		for _, stored := range []bool{false, true} {
			name := route.name + " that never reached NATS"
			if stored {
				name = route.name + " whose answer was lost"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				acknowledgements := clocktest.New(time.Now())
				scene := newLaneScene(t, bus.WithPublishAcknowledgementClock(acknowledgements))
				rig := newRoleRigOn(t, scene.url, scene.client, scene.conn)
				rig.claim(t, role, session, roleresolution.SessionEntry{SelfSubscribed: true})
				roles := rig.deps()
				scene.outbox.deps.RoleClaims, scene.outbox.deps.Sessions = roles.RoleClaims, roles.Sessions
				scene.route(t, route.value)
				written := scene.appendHuman(t, 3)

				copies := scene.proxy.Withhold(agent, "")
				defer copies.Drop()
				run := scene.scan(t)
				testwait.Receive(t, "the first copy to the session withheld", copies.Held())
				waitFor(t, "the answers to the issue's own subjects read", func() bool {
					answered, _, _ := sendSeries(t, scene.registry, sendOwnerTopic, "1")
					return answered == float64(len(laneSubjects())*len(written))
				})
				var answer *testnats.Withheld
				if stored {
					answer = scene.proxy.WithholdPublishAck(bus.Stream, uint64(len(laneSubjects())*len(written))+1)
					defer answer.Drop()
					copies.Release()
					testwait.Receive(t, "the first copy stored with its answer withheld", answer.Held())
				}
				expireAcknowledgement(t, acknowledgements, "the first copy's acknowledgement wait")
				run.await(t)
				copies.Drop()
				if answer != nil {
					answer.Drop()
				}

				afterTheLoss := onSubjects(written, laneSubjects()...)
				if stored {
					afterTheLoss[agent] = written[:1]
				}
				var forwarded []string
				if strings.HasPrefix(route.value, "role:") {
					forwarded = []string{agent}
				}
				requireCopies(t, scene.conn, afterTheLoss, forwarded...)
				if attempts, _, _ := eventState(t, scene.database, written[0].ID); attempts != 1 {
					t.Fatalf("the event whose copy was lost counts %d attempts, want 1", attempts)
				}
				scene.makeDue(t)
				scene.scan(t).await(t)
				requireCopies(t, scene.conn, onSubjects(written, append(laneSubjects(), agent)...), forwarded...)
				scene.waitForMarks(t, written)
			})
		}
	}
}

// TestAResendAfterTheDuplicateWindowCarriesTheSameEventIDAndSequence checks identities on the
// second stored copy. The stream's duplicate window does not prevent that copy, and this test
// makes no assertion about a consumer's effects after its deduplication history is lost.
func TestAResendAfterTheDuplicateWindowCarriesTheSameEventIDAndSequence(t *testing.T) {
	t.Parallel()
	const window = 2 * time.Second
	const session = "fault-session"
	scene := newLaneScene(t)
	js, err := scene.conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	bustest.SetStreamDuplicateWindow(t, js, window)
	scene.route(t, "session:"+session)
	subjects := append(laneSubjects(), contracts.LegacyAgentSubject(session))
	written := scene.appendHuman(t, 3)

	allow := scene.refuseMarks(t)
	run := scene.scan(t)
	testwait.Receive(t, "the pass whose record fails to return", run.done)
	if !run.end.failed {
		t.Fatalf("the pass whose record was refused ended %+v, want it failed", run.end)
	}
	requireCopies(t, scene.conn, onSubjects(written, subjects...))
	testwait.Span(t, window+500*time.Millisecond, "the server ends a duplicate window on its own clock and tells nobody")

	allow()
	scene.scan(t).await(t)
	requireCopies(t, scene.conn, onSubjects(append(written, written...), subjects...))
	scene.waitForMarks(t, written)
}

// TestAnEventPastTheDeadLetterThresholdIsStillPublished checks that an old event remains owed
// after the threshold is logged, backs off on another failure and publishes before its owner's
// next event when NATS answers.
func TestAnEventPastTheDeadLetterThresholdIsStillPublished(t *testing.T) {
	t.Parallel()
	acknowledgements := clocktest.New(time.Now())
	scene := newLaneScene(t, bus.WithPublishAcknowledgementClock(acknowledgements))
	written := scene.append(t, 2, 0, 0, 0)
	if end := scene.outbox.readPriorSends(t.Context()); end != "" {
		t.Fatalf("read the earlier sends: %s", end)
	}
	var logs logtest.Buffer
	scene.outbox.deps.Logger = slog.New(slog.NewTextHandler(&logs, nil))
	if _, err := scene.database.Pool.Exec(t.Context(), `
		update events set created_at = now() - interval '90 days', attempt_count = $2 where id = $1
	`, written[0].ID, retry.DeadLetterAttempts-1); err != nil {
		t.Fatalf("age the event: %v", err)
	}
	for attempt := retry.DeadLetterAttempts; attempt <= retry.DeadLetterAttempts+1; attempt++ {
		lost := scene.proxy.Withhold(laneSubjects()[0], "lane-event-001-only")
		scene.makeDue(t)
		run := scene.scan(t)
		testwait.Receive(t, "the old event's publish withheld", lost.Held())
		expireAcknowledgement(t, acknowledgements, "the old event's acknowledgement wait")
		run.await(t)
		lost.Drop()
		row := readRefusedRow(t, scene.database, written[0].ID)
		if row.publishedAt != nil || row.attempts != attempt || row.nextAttempt == nil {
			t.Fatalf("after attempt %d: published_at %v, attempt_count %d, next_attempt_at %v, want it owed with its next attempt set",
				attempt, row.publishedAt, row.attempts, row.nextAttempt)
		}
		requireCopies(t, scene.conn, nil)
	}
	threshold := strings.TrimSpace(logs.Lines("event reached dead-letter threshold"))
	if strings.Contains(threshold, "\n") || !strings.Contains(threshold, "level=ERROR") ||
		!strings.Contains(threshold, fmt.Sprintf("event_id=%d attempts=%d", written[0].ID, retry.DeadLetterAttempts)) {
		t.Fatalf("the threshold log is %q, want one ERROR naming the event and attempt count", threshold)
	}
	scene.makeDue(t)
	scene.scan(t).await(t)
	requireCopies(t, scene.conn, onSubjects(written, laneSubjects()...))
	scene.waitForMarks(t, written)
}
