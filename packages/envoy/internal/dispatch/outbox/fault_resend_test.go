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

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/retry"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/roleresolution"
	"github.com/cybermonklabs/legion/packages/envoy/testnatsstream"
)

type streamCopy struct {
	eventID   string
	dedupeKey string
	seq       int
}

func requireCopies(t *testing.T, conn *natsgo.Conn, want map[string][]model.Event, forwarded ...string) {
	t.Helper()
	stored := map[string][]streamCopy{}
	for _, message := range streamMessages(t, conn) {
		var item contracts.Envelope
		if err := json.Unmarshal(message.Data, &item); err != nil {
			t.Fatalf("decode the envelope on %s: %v", message.Subject, err)
		}
		var event model.Event
		if err := json.Unmarshal([]byte(item.Payload), &event); err != nil {
			t.Fatalf("decode the event on %s: %v", message.Subject, err)
		}
		stored[message.Subject] = append(stored[message.Subject], streamCopy{item.EventID, item.DedupeKey, event.Seq})
	}
	for subject, written := range want {
		copies := make([]streamCopy, len(written))
		for index, event := range written {
			id := fmt.Sprintf("dispatch-%d", event.ID)
			key := id
			if slices.Contains(forwarded, subject) {
				key = contracts.RoleForwardDedupePrefix + key
			}
			copies[index] = streamCopy{id, key, event.Seq}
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
			Payload: model.MessageEventPayload{Message: model.Message{ID: fmt.Sprintf("8f14e45f-ceea-467a-9c1e-%012d", index+1), IssueKey: new("T-1"), Body: "for the route"}},
		}
	}
	return appendEvents(t, s.database, s.broker, written...)
}

// TestASessionsCopyWhoseSendWasLostIsStoredOnceInOrder covers three events of one issue whose
// first session copy or role forward never reaches NATS, or is stored with its answer lost.
func TestASessionsCopyWhoseSendWasLostIsStoredOnceInOrder(t *testing.T) {
	t.Parallel()
	for _, mode := range []struct {
		name      string
		stateOnly bool
	}{{"legacy_compatibility", false}, {"state_only", true}} {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			faultSessionCopies(t, mode.stateOnly)
		})
	}
}

func faultSessionCopies(t *testing.T, stateOnly bool) {
	t.Helper()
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
				scene := newLaneScene(t, envoybustest.WithPublishAcknowledgementClock(acknowledgements))
				rig := newRoleRigOn(t, scene.url, scene.client, scene.conn)
				rig.claim(t, role, session, roleresolution.SessionEntry{SelfSubscribed: true})
				roles := rig.deps()
				scene.outbox.deps.RoleClaims, scene.outbox.deps.Sessions = roles.RoleClaims, roles.Sessions
				scene.route(t, route.value)
				written := scene.appendHuman(t, 3)
				schedule := newFaultSchedule(t, scene, written, stateOnly)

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
					answer = scene.proxy.WithholdPublishAck(testnatsstream.NotificationsStream, uint64(len(laneSubjects())*len(written))+1)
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
				if row := schedule.read(t, written[0].ID); row.attempts != 1 {
					t.Fatalf("the event whose copy was lost counts %d attempts, want 1", row.attempts)
				}
				schedule.check(t)
				schedule.makeDue(t)
				scene.scan(t).await(t)
				requireCopies(t, scene.conn, onSubjects(written, append(laneSubjects(), agent)...), forwarded...)
				schedule.waitForMarks(t)
			})
		}
	}
}

// TestAResendAfterTheDuplicateWindowCarriesTheSameEventIDAndSequence checks identities on the
// second stored copy. The stream's duplicate window does not prevent that copy, and this test
// makes no assertion about a consumer's effects after its deduplication history is lost.
func TestAResendAfterTheDuplicateWindowCarriesTheSameEventIDAndSequence(t *testing.T) {
	t.Parallel()
	for _, mode := range []struct {
		name      string
		stateOnly bool
	}{{"legacy_compatibility", false}, {"state_only", true}} {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			faultDuplicateWindow(t, mode.stateOnly)
		})
	}
}

func faultDuplicateWindow(t *testing.T, stateOnly bool) {
	t.Helper()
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
	schedule := newFaultSchedule(t, scene, written, stateOnly)

	allow := schedule.refuseMarks(t)
	run := scene.scan(t)
	testwait.Receive(t, "the pass whose record fails to return", run.done)
	if !run.end.failed {
		t.Fatalf("the pass whose record was refused ended %+v, want it failed", run.end)
	}
	requireCopies(t, scene.conn, onSubjects(written, subjects...))
	schedule.check(t)
	testwait.Span(t, window+500*time.Millisecond, "the server ends a duplicate window on its own clock and tells nobody")

	allow()
	scene.scan(t).await(t)
	requireCopies(t, scene.conn, onSubjects(append(written, written...), subjects...))
	schedule.waitForMarks(t)
}

// TestAnEventPastTheDeadLetterThresholdIsStillPublished checks that an old event remains owed
// after the threshold is logged, backs off on another failure and publishes before its owner's
// next event when NATS answers.
func TestAnEventPastTheDeadLetterThresholdIsStillPublished(t *testing.T) {
	t.Parallel()
	for _, mode := range []struct {
		name      string
		stateOnly bool
	}{{"legacy_compatibility", false}, {"state_only", true}} {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			faultPastThreshold(t, mode.stateOnly)
		})
	}
}

func faultPastThreshold(t *testing.T, stateOnly bool) {
	t.Helper()
	acknowledgements := clocktest.New(time.Now())
	scene := newLaneScene(t, envoybustest.WithPublishAcknowledgementClock(acknowledgements))
	written := scene.append(t, 2, 0, 0, 0)
	if _, err := scene.database.Pool.Exec(t.Context(), `update events set created_at = now() - interval '90 days' where id = $1`, written[0].ID); err != nil {
		t.Fatalf("age the event before the fault: %v", err)
	}
	schedule := newFaultSchedule(t, scene, written, stateOnly)
	if end := scene.outbox.readPriorSends(t.Context()); end != "" {
		t.Fatalf("read the earlier sends: %s", end)
	}
	var logs logtest.Buffer
	scene.outbox.deps.Logger = slog.New(slog.NewTextHandler(&logs, nil))
	if _, err := scene.database.Pool.Exec(t.Context(), "update "+schedule.relation()+" set attempt_count = $2 where id = $1", written[0].ID, retry.DeadLetterAttempts-1); err != nil {
		t.Fatalf("set the failed attempts: %v", err)
	}
	for attempt := retry.DeadLetterAttempts; attempt <= retry.DeadLetterAttempts+1; attempt++ {
		lost := scene.proxy.Withhold(laneSubjects()[0], "lane-event-001-only")
		schedule.makeDue(t)
		run := scene.scan(t)
		testwait.Receive(t, "the old event's publish withheld", lost.Held())
		expireAcknowledgement(t, acknowledgements, "the old event's acknowledgement wait")
		run.await(t)
		lost.Drop()
		row := schedule.read(t, written[0].ID)
		if row.publishedAt != nil || row.attempts != attempt || row.nextAttempt == nil {
			t.Fatalf("after attempt %d: published_at %v, attempt_count %d, next_attempt_at %v, want it owed with its next attempt set",
				attempt, row.publishedAt, row.attempts, row.nextAttempt)
		}
		requireCopies(t, scene.conn, nil)
		schedule.check(t)
	}
	threshold := strings.TrimSpace(logs.Lines("event reached dead-letter threshold"))
	if strings.Contains(threshold, "\n") || !strings.Contains(threshold, "level=ERROR") ||
		!strings.Contains(threshold, fmt.Sprintf("event_id=%d attempts=%d", written[0].ID, retry.DeadLetterAttempts)) {
		t.Fatalf("the threshold log is %q, want one ERROR naming the event and attempt count", threshold)
	}
	schedule.makeDue(t)
	scene.scan(t).await(t)
	requireCopies(t, scene.conn, onSubjects(written, laneSubjects()...))
	schedule.waitForMarks(t)
}

const faultLegacyFields = "published_at, attempt_count, next_attempt_at, published_destinations, publish_error, refused_destinations, owed_keys, owed_seq"

type faultSchedule struct {
	scene     *laneScene
	stateOnly bool
	ids       []int64
	before    map[int64][3]string
}

func newFaultSchedule(t *testing.T, scene *laneScene, written []model.Event, stateOnly bool) *faultSchedule {
	t.Helper()
	if stateOnly {
		activateStateOnly(t, scene.database)
	}
	f := &faultSchedule{scene: scene, stateOnly: stateOnly, before: map[int64][3]string{}}
	for _, event := range written {
		f.ids = append(f.ids, event.ID)
		f.before[event.ID] = committedEvent(t, scene.database, event.ID)
	}
	f.check(t)
	return f
}

func (f *faultSchedule) relation() string {
	if f.stateOnly {
		return "event_delivery_state"
	}
	return "events"
}

func (f *faultSchedule) check(t *testing.T) {
	t.Helper()
	if f.stateOnly {
		for id, before := range f.before {
			if after := committedEvent(t, f.scene.database, id); after != before {
				t.Fatalf("delivery fault changed committed event %d: before %v, after %v", id, before, after)
			}
		}
		return
	}
	var same bool
	if err := f.scene.database.Pool.QueryRow(t.Context(), `select count(*) = cardinality($1::bigint[]) and coalesce(bool_and(
		to_jsonb(e) = to_jsonb(s)), false) from
		(select id, `+faultLegacyFields+` from events where id = any($1::bigint[])) e
		join (select id, `+faultLegacyFields+` from event_delivery_state where id = any($1::bigint[])) s using (id)`, f.ids).Scan(&same); err != nil || !same {
		t.Fatalf("the eight compatibility scheduling fields disagree: equal=%t %v", same, err)
	}
}

func (f *faultSchedule) read(t *testing.T, id int64) refusedRow {
	t.Helper()
	return readFaultSchedule(t, f.scene.database, f.relation(), id)
}

func readFaultSchedule(t *testing.T, database *store.Store, relation string, id int64) refusedRow {
	t.Helper()
	var row refusedRow
	var refused []byte
	if err := database.Pool.QueryRow(t.Context(), `select published_destinations, refused_destinations, attempt_count,
		next_attempt_at, published_at, publish_error from `+relation+` where id = $1`, id).
		Scan(&row.destinations, &refused, &row.attempts, &row.nextAttempt, &row.publishedAt, &row.failure); err != nil {
		t.Fatalf("read scheduling row %d from %s: %v", id, relation, err)
	}
	if refused != nil {
		if err := json.Unmarshal(refused, &row.refused); err != nil {
			t.Fatalf("decode the refused destinations of event %d from %s: %v", id, relation, err)
		}
	}
	return row
}

func (f *faultSchedule) makeDue(t *testing.T) {
	t.Helper()
	if _, err := f.scene.database.Pool.Exec(t.Context(), "update "+f.relation()+" set next_attempt_at = now() - interval '1 second' where id = any($1::bigint[]) and published_at is null", f.ids); err != nil {
		t.Fatalf("make the failed events due: %v", err)
	}
	f.check(t)
}

func (f *faultSchedule) waitForMarks(t *testing.T) {
	t.Helper()
	waitFor(t, "every authoritative fault row marked published", func() bool {
		for _, id := range f.ids {
			if f.read(t, id).publishedAt == nil {
				return false
			}
		}
		return true
	})
	f.check(t)
	var queued int
	if err := f.scene.database.Pool.QueryRow(t.Context(), `select count(*) from event_delivery_queue where id = any($1::bigint[])`, f.ids).Scan(&queued); err != nil || queued != 0 {
		t.Fatalf("published fault rows still queued: %d %v", queued, err)
	}
}

func (f *faultSchedule) refuseMarks(t *testing.T) func() {
	t.Helper()
	if _, err := f.scene.database.Pool.Exec(t.Context(), `
		create function refuse_fault_mark() returns trigger language plpgsql as $$
		begin
			if new.published_at is not null then raise exception 'the record fails'; end if;
			return new;
		end $$;
		create trigger refuse_fault_mark before update on `+f.relation()+` for each row execute function refuse_fault_mark()`); err != nil {
		t.Fatalf("refuse the authoritative mark: %v", err)
	}
	return func() {
		t.Helper()
		if _, err := f.scene.database.Pool.Exec(t.Context(), "drop trigger refuse_fault_mark on "+f.relation()); err != nil {
			t.Fatalf("allow the authoritative mark: %v", err)
		}
	}
}
