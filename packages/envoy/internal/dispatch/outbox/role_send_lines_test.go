package outbox

import (
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/eventline/eventlinetest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// A role forward writes its route's role-send line on the pass that settles the route itself. A
// forward that reached its holder, or that NATS refused for good, is settled for good, since the
// batch's record keeps it and no later pass sends it again: its line is written even where the
// pass releases the event for another of its sends, lost with the connection. A forward that
// failed writes its line where its pass backs the event off, and none where the pass releases the
// event: the pass that sends the event again writes it. So does a forward D4 skipped, the
// mention's intent having delivered the comment to the holder, while a forward that waits on a
// mention still being sent writes none. NATS stopping to answer mid-pass settles a pass so: the
// read of the role's claim times out, which fails the forward, while the issue's topic send is
// lost.
//
//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestARoleForwardWritesItsLineOnThePassThatSettlesItsRoute(t *testing.T) {
	lines := eventlinetest.Install(t, eventline.Dispatch, "replica-a", time.Hour)
	commentCreated := func(id int64) *batchEvent {
		return &batchEvent{pendingEvent: pendingEvent{
			event: model.Event{ID: id, Type: "comment.created", Actor: model.Actor{Kind: "user", ID: "alice"}},
			due:   true,
		}}
	}
	withForward := func(id int64, state sendState, topicLost bool) *batchEvent {
		event := commentCreated(id)
		forward := &chainSend{
			event: event,
			dest: destination{
				subject: contracts.RoleTopicPrefix + "reviewer", label: "role route", id: "role:reviewer", role: "reviewer",
			},
			state: state,
		}
		switch state {
		case failed:
			forward.err = errors.New("resolve the role's holder: read role reviewer's claim: context deadline exceeded")
		case refused:
			forward.err = errors.New("nats: maximum payload exceeded")
		}
		event.sends = []*chainSend{forward}
		if topicLost {
			event.sends = append(event.sends, &chainSend{
				event: event,
				dest:  destination{subject: "notifications.dispatch.issue.T-1.comment.created", label: "topic", id: "T-1"},
				state: lost,
			})
		}
		return event
	}
	skippedBehind := func(id int64, earlier outcome) *batchEvent {
		event := withForward(id, skipped, false)
		before := commentCreated(id - 1)
		before.outcome = earlier
		event.sends = append(event.sends, &chainSend{
			event:  event,
			dest:   destination{subject: "notifications.dispatch.issue.T-1.comment.created", label: "topic", id: "T-1"},
			state:  held,
			heldBy: before,
		})
		return event
	}
	for _, row := range []struct {
		event *batchEvent
		want  outcomeState
	}{
		{withForward(1, failed, true), released},
		{withForward(2, failed, false), backedOff},
		{withForward(3, reached, true), released},
		{withForward(4, refused, true), released},
		{withForward(5, skipped, true), released},
		{withForward(6, skipped, false), published},
		{withForward(7, waiting, false), blocked},
		{skippedBehind(9, outcome{state: released}), released},
		{skippedBehind(11, outcome{state: backedOff, delay: new(time.Second)}), blocked},
	} {
		if got := (Deps{}).settleEvent(row.event, false); got.state != row.want {
			t.Fatalf("event %d settled %v, want %v", row.event.event.ID, got.state, row.want)
		}
	}
	var written []string
	for _, entry := range lines.Entries(t) {
		if entry["event"] == "envoy.role_send" {
			written = append(written, fmt.Sprintf("%v %v %v", entry["event_id"], entry["role_route"], entry["actor"]))
		}
	}
	want := []string{"2 role:reviewer alice", "3 role:reviewer alice", "4 role:reviewer alice", "6 role:reviewer alice", "11 role:reviewer alice"}
	if !slices.Equal(written, want) {
		t.Fatalf("the role-send lines are %q, want %q: none for a released event's failed or skipped forward or for a forward that waits on a mention, one for each role route a pass settled", written, want)
	}
}
