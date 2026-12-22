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

// A role forward that failed writes its route's role-send line where its pass backs the event
// off, and none where the pass releases the event for another of its sends, lost with the
// connection: the pass that sends the event again writes it. NATS stopping to answer mid-pass
// settles a pass so: the read of the role's claim times out, which fails the forward, while the
// issue's topic send is lost.
//
//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestARoleForwardThatFailedWritesItsLineOnlyWhereThePassDoesNotReleaseItsEvent(t *testing.T) {
	lines := eventlinetest.Install(t, eventline.Dispatch, "replica-a", time.Hour)
	withFailedForward := func(id int64, topicLost bool) *batchEvent {
		event := &batchEvent{pendingEvent: pendingEvent{
			event: model.Event{ID: id, Type: "comment.created", Actor: model.Actor{Kind: "user", ID: "alice"}},
			due:   true,
		}}
		event.sends = []*chainSend{{
			event: event,
			dest: destination{
				subject: contracts.RoleTopicPrefix + "reviewer", label: "role route", id: "role:reviewer", role: "reviewer",
			},
			state: failed,
			err:   errors.New("resolve the role's holder: read role reviewer's claim: context deadline exceeded"),
		}}
		if topicLost {
			event.sends = append(event.sends, &chainSend{
				event: event,
				dest:  destination{subject: "notifications.dispatch.issue.T-1.comment.created", label: "topic", id: "T-1"},
				state: lost,
			})
		}
		return event
	}
	if got := (Deps{}).settleEvent(withFailedForward(1, true), false); got.state != released {
		t.Fatalf("event 1, whose topic send was lost, settled %v, want released", got.state)
	}
	if got := (Deps{}).settleEvent(withFailedForward(2, false), false); got.state != backedOff {
		t.Fatalf("event 2, whose role forward alone failed, settled %v, want backed off", got.state)
	}
	var written []string
	for _, entry := range lines.Entries(t) {
		if entry["event"] == "envoy.role_send" {
			written = append(written, fmt.Sprintf("%v %v %v", entry["event_id"], entry["role_route"], entry["actor"]))
		}
	}
	if want := []string{"2 role:reviewer alice"}; !slices.Equal(written, want) {
		t.Fatalf("the role-send lines are %q, want %q: none for the released event", written, want)
	}
}
