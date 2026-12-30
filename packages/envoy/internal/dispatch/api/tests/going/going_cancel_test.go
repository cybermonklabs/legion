//go:build testhooks

package going_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
)

type heldCardAnswerer struct {
	started chan struct{}
	release chan struct{}
	stopped chan error
}

func (h heldCardAnswerer) Run(ctx context.Context, _ going.Request, _ func(going.Event) error) error {
	close(h.started)
	select {
	case <-ctx.Done():
		h.stopped <- context.Cause(ctx)
	case <-h.release:
	}
	return nil
}

func assertGoingCancel(t *testing.T, reason, code string, tryOther bool) {
	t.Helper()
	held := heldCardAnswerer{started: make(chan struct{}), release: make(chan struct{}), stopped: make(chan error, 1)}
	rig := newGoingRoutesRig(t, held)
	t.Cleanup(func() { close(held.release) })
	asked := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v2/going-requests", map[string]string{"words": "When do pelicans arrive?"}, "alice")
	run := apitest.DecodeBody[apitest.AskedRun](t, apitest.WantStatus(t, "start card", asked, http.StatusCreated))
	select {
	case <-held.started:
	case <-time.After(5 * time.Second):
		t.Fatal("Dispatch did not start the answerer")
	}
	cancelPath := "/api/v2/going-requests/" + run.ID + "/cancellation"
	body := map[string]string{"reason": reason}
	if tryOther {
		refused := apitest.WantStatus(t, "another person's cancellation", apitest.DispatchRequest(t, rig.Handler, http.MethodPut, cancelPath, body, "bob"), http.StatusNotFound)
		missing := apitest.WantStatus(t, "missing card cancellation", apitest.DispatchRequest(t, rig.Handler, http.MethodPut,
			"/api/v2/going-requests/00000000-0000-4000-8000-000000000000/cancellation", body, "bob"), http.StatusNotFound)
		if refused.Body.String() != missing.Body.String() {
			t.Fatalf("foreign and missing cards returned different cancellation bodies: %s and %s", refused.Body, missing.Body)
		}
		select {
		case err := <-held.stopped:
			t.Fatalf("another person's cancel stopped the model: %v", err)
		default:
		}
	}
	apitest.WantStatus(t, "invalid cancellation reason", apitest.DispatchRequest(t, rig.Handler, http.MethodPut, cancelPath,
		map[string]string{"reason": "pause"}, "alice"), http.StatusBadRequest)
	response := apitest.WantStatus(t, "owner PUT cancellation", apitest.DispatchRequest(t, rig.Handler, http.MethodPut, cancelPath, body, "alice"), http.StatusOK)
	cancelled := apitest.DecodeBody[api.GoingCancellationForTest](t, response)
	if cancelled.ID != run.ID || cancelled.CancelledAt.IsZero() {
		t.Fatalf("cancellation = %+v, want run %s and a cancellation time", cancelled, run.ID)
	}
	select {
	case err := <-held.stopped:
		if err == nil || err.Error() != code {
			t.Fatalf("model context ended with %v, want %s", err, code)
		}
	case <-time.After(time.Second):
		t.Fatal("cancel did not reach the running model within one second")
	}
	otherReason := "superseded"
	if reason == otherReason {
		otherReason = "stopped"
	}
	repeated := apitest.WantStatus(t, "repeat owner cancellation", apitest.DispatchRequest(t, rig.Handler, http.MethodPut, cancelPath,
		map[string]string{"reason": otherReason}, "alice"), http.StatusOK)
	again := apitest.DecodeBody[api.GoingCancellationForTest](t, repeated)
	if again.ID != cancelled.ID || !again.CancelledAt.Equal(cancelled.CancelledAt) {
		t.Fatalf("repeat cancellation = %+v, want original receipt %+v", again, cancelled)
	}
	oldPath := "/api/v2/going-requests/" + run.ID + "/cancel"
	apitest.WantStatus(t, "retired POST cancel", apitest.DispatchRequest(t, rig.Handler, http.MethodPost, oldPath, body, "alice"), http.StatusNotFound)
	stream := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/going-requests/"+run.ID+"/stream", nil, "alice")
	apitest.WantStatus(t, "owner stream", stream, http.StatusOK)
	if !strings.Contains(stream.Body.String(), `"code":"`+code+`"`) {
		t.Fatalf("stream did not end with %s: %s", code, stream.Body.String())
	}
}

func TestANewQuestionCancelsTheCardBefore(t *testing.T) {
	assertGoingCancel(t, "superseded", "ANSWER_SUPERSEDED", false)
}

func TestACancelledCardStopsItsModelCallWithinOneSecond(t *testing.T) {
	assertGoingCancel(t, "stopped", "ANSWER_STOPPED", false)
}

func TestOnlyTheAskerCancelsACard(t *testing.T) {
	assertGoingCancel(t, "stopped", "ANSWER_STOPPED", true)
}

func TestACancellationOfARunWithNoNodeWritesTheNodeFirst(t *testing.T) {
	t.Parallel()
	held := heldCardAnswerer{started: make(chan struct{}), release: make(chan struct{}), stopped: make(chan error, 1)}
	rig := newGoingRoutesRig(t, held)
	t.Cleanup(func() { close(held.release) })
	asked := apitest.DecodeBody[apitest.AskedRun](t, apitest.WantStatus(t, "start a card", apitest.DispatchRequest(t, rig.Handler, http.MethodPost,
		"/api/v2/going-requests", map[string]string{"words": "When do pelicans arrive?"}, "alice"), http.StatusCreated))
	pool := rig.Database.Pool
	var id string
	if err := pool.QueryRow(t.Context(), `
		insert into going_requests (author, project, words, ends_at)
		select author, project, 'what did the older pod record?', now() + interval '1 hour' from going_requests where id = $1::uuid
		returning id::text
	`, asked.ID).Scan(&id); err != nil {
		t.Fatalf("record alice's run as a pod of the release before: %v", err)
	}
	if _, stands, err := graphstore.ReadNode[graphstore.InteractionAttributes](t.Context(), pool, graphstore.KindInteraction, id); err != nil || stands {
		t.Fatalf("the older pod's run holds a node %t (%v) before its cancellation", stands, err)
	}
	apitest.WantStatus(t, "cancel the older pod's run", apitest.DispatchRequest(t, rig.Handler, http.MethodPut,
		"/api/v2/going-requests/"+id+"/cancellation", map[string]string{"reason": "stopped"}, "alice"), http.StatusOK)
	node, stands, err := graphstore.ReadNode[graphstore.InteractionAttributes](t.Context(), pool, graphstore.KindInteraction, id)
	if err != nil || !stands || node.MadeBy.ID != "alice" {
		t.Fatalf("the cancelled run's node: held %t by %+v, %v, want one that alice made", stands, node.MadeBy, err)
	}
	apitest.RequireFramesHeldAsValues(t, rig.Database, id, 1)
}
