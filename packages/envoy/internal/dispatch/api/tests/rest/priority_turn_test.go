//go:build testhooks

package rest_test

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestAChangeOfAPriorityGoesBeforeTheNewIssuesThatComeAfterIt(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		body map[string]any
	}{
		{"a new title", map[string]any{"title": "Renamed"}},
		{"a new rank", map[string]any{"rank": map[string]any{"before": "two"}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			process := newTurnProcess(t, storetest.Open(t), "turn-one", turnPoolSize)
			turnProject(t, process.handler, "TEST")
			apitest.PublishControllers(t, process.seen, "TEST")
			for _, id := range []string{"two", "one"} {
				requireTurnsSucceed(t, process.send(t, turnRequest{
					name: "the priority " + id, method: http.MethodPost, target: "/api/v2/priorities", body: map[string]any{"id": id, "title": id},
				}))
			}
			create := func(name string) turnRequest {
				return turnRequest{
					name: name, method: http.MethodPost, target: "/api/v1/issues",
					body: map[string]any{"project": "TEST", "title": name, "force": true, "advances": []string{"one"}},
				}
			}
			requireTurnsSucceed(t, process.send(t, create("an issue of the priority")))
			before := process.sendHeld(t, create("a new issue"))
			change := process.send(t, turnRequest{name: test.name, method: http.MethodPatch, target: "/api/v2/priorities/one", body: test.body})
			process.awaitPlaces(t, "the change to wait for the new issue", change)
			hold := &commitHold{reached: make(chan struct{}), let: make(chan struct{})}
			process.holds = append(process.holds, hold)
			after := process.start(t, &turnCall{turnRequest: create("a later issue"), holds: hold})
			process.awaitPlaces(t, "both to wait for the new issue", change, after)
			before.holds.release()
			process.requireAnswered(t, change, "before the later issue is stored")
			hold.release()
			requireTurnsSucceed(t, before, after)
		})
	}
}
