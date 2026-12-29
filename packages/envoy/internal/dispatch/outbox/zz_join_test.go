package outbox

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
)

// watchingRoles notes, at each copy it is given, the copy's event and the topic sends of earlier
// events that the stream does not hold yet.
type watchingRoles struct {
	t     *testing.T
	scene *laneScene
	at    func(ctx context.Context, event int64) rolesend.Answer

	mu     sync.Mutex
	asked  []int64
	ids    []string
	early  []string
	active int
	peak   int
}

func (w *watchingRoles) Send(ctx context.Context, request rolesend.Request) rolesend.Answer {
	id := sourceEventID(w.t, request.Envelope)
	bySubject, _ := streamOrder(w.t, w.scene.conn)
	w.mu.Lock()
	for _, subject := range laneSubjects() {
		for earlier := id - 1; earlier >= 1 && earlier > id-25; earlier-- {
			if w.owned(earlier) && !slices.Contains(bySubject[subject], earlier) {
				w.early = append(w.early, fmt.Sprintf("copy of %d before %s of %d", id, subject, earlier))
			}
		}
	}
	w.asked, w.ids = append(w.asked, id), append(w.ids, request.PublicationID)
	w.active++
	w.peak = max(w.peak, w.active)
	w.mu.Unlock()
	defer func() { w.mu.Lock(); w.active--; w.mu.Unlock() }()
	if w.at != nil {
		if answer := w.at(ctx, id); answer.Outcome != "" {
			return answer
		}
	}
	return rolesend.Answer{Outcome: rolesend.Delivered, Holder: "lane-holder", EventID: request.Envelope.EventID}
}

var ownedEvents sync.Map

func (w *watchingRoles) owned(id int64) bool {
	_, ok := ownedEvents.Load(fmt.Sprint(w.scene.url, id))
	return ok
}

func TestZZJoinRoleCopiesBesideALaneBatch(t *testing.T) {
	const role = "lane-reviewer"
	start := func(t *testing.T) (*laneScene, *watchingRoles, []model.Event) {
		scene := newLaneScene(t)
		rig := newRoleRigOn(t, scene.url, scene.client, scene.conn)
		rig.claim(t, role, "lane-holder", session.SessionEntry{SelfSubscribed: true})
		roleDeps := rig.deps()
		roles := &watchingRoles{t: t, scene: scene}
		scene.outbox.deps.RoleClaims, scene.outbox.deps.Sessions, scene.outbox.deps.RoleSender = roleDeps.RoleClaims, roleDeps.Sessions, roles
		if _, err := scene.database.Pool.Exec(t.Context(), `update issues set route = $1 where key = 'T-1'`, "role:"+role); err != nil {
			t.Fatal(err)
		}
		written := make([]model.Event, 20)
		for i := range written {
			written[i] = model.Event{IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
				Payload: model.Message{ID: fmt.Sprintf("lane-message-%03d", i+1), IssueKey: new("T-1"), Body: fmt.Sprintf("lane-event-%03d-only", i+1)}}
		}
		written = appendEvents(t, scene.database, scene.broker, written...)
		for _, event := range written {
			ownedEvents.Store(fmt.Sprint(scene.url, event.ID), true)
		}
		return scene, roles, written
	}
	idsOf := func(events []model.Event) (ids []int64) {
		for _, event := range events {
			ids = append(ids, event.ID)
		}
		return ids
	}
	check := func(t *testing.T, scene *laneScene, roles *watchingRoles, written []model.Event, want []int64) {
		t.Helper()
		roles.mu.Lock()
		defer roles.mu.Unlock()
		if !slices.Equal(roles.asked, want) {
			t.Errorf("the role service was given the copies of %v, want %v", roles.asked, want)
		}
		if roles.peak != 1 {
			t.Errorf("%d copies for the role were out at once, want 1", roles.peak)
		}
		if len(roles.early) != 0 {
			t.Errorf("copies overtook the topic: %v", roles.early)
		}
		scene.assertStored(t, written, "")
		for _, event := range written {
			if row := readRefusedRow(t, scene.database, event.ID); row.publishedAt == nil {
				t.Errorf("event %d is not published: %+v", event.ID, row)
			}
		}
	}

	t.Run("a whole batch", func(t *testing.T) {
		scene, roles, written := start(t)
		scene.scan(t).await(t)
		scene.requireCovered(t, 40)
		check(t, scene, roles, written, idsOf(written))
	})
	t.Run("a stopped batch", func(t *testing.T) {
		scene, roles, written := start(t)
		scene.publisher.firstGate = make(chan struct{})
		held := scene.proxy.Withhold(laneSubjects()[0], "lane-event-005-only")
		defer held.Drop()
		run := scene.scanHandingOff(t, 40, held)
		testwait.Receive(t, "the 5th event's legacy send withheld", held.Held())
		if call := scene.firstBatch(t, run); !errors.Is(call.outcome.Err, bus.ErrBatchStopped) {
			t.Fatalf("the batch ended %+v, want stopped", call.outcome)
		}
		roles.mu.Lock()
		before := slices.Clone(roles.asked)
		roles.mu.Unlock()
		held.Drop()
		scene.publisher.releaseFirst()
		run.await(t)
		t.Logf("copies given before the stopped batch's rest: %v", before)
		scene.requireWindowCount(t, "stopped", 1)
		check(t, scene, roles, written, idsOf(written))
	})
	t.Run("another take of the hold during the batch", func(t *testing.T) {
		scene, roles, written := start(t)
		roles.at = func(ctx context.Context, event int64) rolesend.Answer {
			if event == written[9].ID {
				if _, err := scene.database.Pool.Exec(ctx, `update duty_holds set token_write = $1 where name = $2`, uuid.New(), publisherHold); err != nil {
					t.Error(err)
				}
			}
			return rolesend.Answer{}
		}
		run := scene.scan(t)
		testwait.Receive(t, "the pass to return", run.done)
		t.Logf("the pass ended %+v", run.end)
		for _, event := range written {
			if row := readRefusedRow(t, scene.database, event.ID); row.publishedAt != nil || !slices.Equal(row.destinations, []string{"notifications.role." + role}) {
				t.Errorf("event %d under the lost take: %+v, want the role's copy recorded alone", event.ID, row)
			}
		}
		holdRow(t, scene.outbox.deps.Store, scene.outbox.instance)
		scene.scan(t).await(t)
		check(t, scene, roles, written, idsOf(written))
	})
	t.Run("a copy that ended while another take took the hold", func(t *testing.T) {
		scene, roles, written := start(t)
		told := 0
		scene.outbox.deps.QueueUndelivered = func(_ context.Context, _ pgx.Tx, end rolesend.End) (model.CommitComment, error) {
			told++
			return nil, nil
		}
		roles.at = func(ctx context.Context, event int64) rolesend.Answer {
			if event != written[9].ID {
				return rolesend.Answer{}
			}
			if _, err := scene.database.Pool.Exec(ctx, `update duty_holds set token_write = $1 where name = $2`, uuid.New(), publisherHold); err != nil {
				t.Error(err)
			}
			return rolesend.Answer{Outcome: rolesend.Refused, Reason: "forbidden_mode"}
		}
		testwait.Receive(t, "the pass to return", scene.scan(t).done)
		holdRow(t, scene.outbox.deps.Store, scene.outbox.instance)
		scene.scan(t).await(t)
		check(t, scene, roles, written, idsOf(written))
		if row := readRefusedRow(t, scene.database, written[9].ID); told != 1 || len(row.refused) != 1 {
			t.Errorf("the ended copy was told %d times and is recorded %+v, want once and refused", told, row)
		}
	})
	t.Run("the process stops during a copy", func(t *testing.T) {
		scene, roles, written := start(t)
		ctx, stop := context.WithCancel(t.Context())
		stopped := false
		roles.at = func(asking context.Context, event int64) rolesend.Answer {
			if event != written[9].ID || stopped {
				return rolesend.Answer{}
			}
			stopped = true
			testwait.Until(t, "the batch covered", func() (int, bool) {
				calls, _ := scene.publisher.snapshot()
				return len(calls), len(calls) == 1 && calls[0].answered
			})
			stop()
			<-asking.Done()
			return rolesend.Answer{Outcome: rolesend.Unavailable, Reason: rolesend.MaybeStored}
		}
		testwait.Receive(t, "the stopped pass to return", scene.scanUntil(ctx).done)
		owed := 0
		for _, event := range written {
			if row := readRefusedRow(t, scene.database, event.ID); row.publishedAt == nil {
				owed++
				if row.attempts != 0 {
					t.Errorf("event %d counts %d tries after the stop, want none", event.ID, row.attempts)
				}
			}
		}
		if owed != 11 {
			t.Errorf("%d events are owed after the stop, want the 11 from the copy that had no answer", owed)
		}
		scene.scan(t).await(t)
		want := append(idsOf(written[:10]), idsOf(written[9:])...)
		check(t, scene, roles, written, want)
		if roles.ids[9] != roles.ids[10] {
			t.Errorf("the copy went again under %q after %q, want one id", roles.ids[10], roles.ids[9])
		}
	})
}
