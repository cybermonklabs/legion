//go:build testhooks

package rest_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type commentCommitHold struct {
	held    chan heldCommentWrite
	release chan error
	done    chan struct{}
}

type heldCommentWrite struct {
	events []model.Event
	err    error
}

func newCommentCommitHold(t *testing.T) *commentCommitHold {
	hold := &commentCommitHold{held: make(chan heldCommentWrite), release: make(chan error), done: make(chan struct{})}
	testcleanup.Add(t, func() { close(hold.done) })
	return hold
}

func (h *commentCommitHold) beforeCommit(ctx context.Context, tx pgx.Tx, write core.DeliveryWriteForTest) error {
	held := heldCommentWrite{}
	held.events, held.err = eventsNaming(ctx, tx, write.PostID)
	select {
	case h.held <- held:
	case <-h.done:
		return core.ErrorfForTest(apicode.DatabaseUnavailable, "the test ended while this write was held")
	case <-ctx.Done():
		return ctx.Err()
	}
	if held.err != nil {
		return held.err
	}
	select {
	case err := <-h.release:
		return err
	case <-h.done:
		return core.ErrorfForTest(apicode.DatabaseUnavailable, "the test ended while this write was held")
	case <-ctx.Done():
		return ctx.Err()
	}
}

func eventsNaming(ctx context.Context, tx pgx.Tx, post string) ([]model.Event, error) {
	rows, err := tx.Query(ctx, `select id, type, payload from events where payload ->> 'id' = $1 order by id`, post)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.Event, error) {
		var event model.Event
		var payload json.RawMessage
		err := row.Scan(&event.ID, &event.Type, &payload)
		event.Payload = payload
		return event, err
	})
}

func heldCommentCreated(t *testing.T, held []model.Event) (model.Event, string) {
	t.Helper()
	for _, event := range held {
		if event.Type != "comment.created" {
			continue
		}
		encoded, err := json.Marshal(event.Payload)
		if err != nil {
			t.Fatalf("encode the payload of event %d: %v", event.ID, err)
		}
		var payload struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(encoded, &payload); err != nil || payload.ID == "" {
			t.Fatalf("read the comment out of event %d: %v: %s", event.ID, err, encoded)
		}
		return event, payload.ID
	}
	t.Fatalf("the held write appended %+v, and no comment.created among them", held)
	return model.Event{}, ""
}

func heldEventOnTheStream(t *testing.T, published <-chan model.Event, held []model.Event) (model.Event, bool) {
	t.Helper()
	giveUp := testwait.Context(t).Done()
	for {
		select {
		case event, open := <-published:
			if !open {
				return model.Event{}, false
			}
			if isHeldEvent(held, event) {
				return event, true
			}
		case <-giveUp:
			return model.Event{}, false
		}
	}
}

func heldEventPublished(t *testing.T, published <-chan model.Event, held []model.Event) (model.Event, bool) {
	t.Helper()
	for {
		select {
		case event, open := <-published:
			if !open {
				t.Fatalf("the event stream closed this test's subscription (its buffer was full), so its buffer cannot show that no event of %v was published", held)
			}
			if isHeldEvent(held, event) {
				return event, true
			}
		default:
			return model.Event{}, false
		}
	}
}

func isHeldEvent(held []model.Event, event model.Event) bool {
	return slices.ContainsFunc(held, func(appended model.Event) bool { return appended.ID == event.ID })
}

func commentNodeReadable(t *testing.T, handler http.Handler, ref string) bool {
	t.Helper()
	response := apitest.GraphRequest(t, handler, url.Values{"from": {ref}})
	switch response.Code {
	case http.StatusOK:
		return true
	case http.StatusNotFound:
		return false
	}
	t.Fatalf("read the node %s through GET /api/v1/references: status=%d body=%s", ref, response.Code, response.Body.String())
	return false
}

// No event outruns its node: an event the server's write path appends reaches no subscriber of
// its broker before the transaction that appended it commits, it arrives with its node readable
// through the API the moment that transaction has committed, and a write that rolls back
// publishes nothing at all.
//
// The write is the server's own comment write, driven over its route, and the stream is the
// broker that write publishes into (Deps.Events), the fan-out every in-process consumer of a
// committed event reads. The write is held through the route's own seam
// (server.beforeDeliveryCommit), once its comment, its node and its comment.created event are
// written and before its commit, and the events it appended are read through its own
// transaction there. While it is held the run reads the stream and finds nothing of
// this write's events there, and reads the comment's node through the API on a request of its
// own and finds it absent. Released, the write commits, and the comment.created event arrives
// on the stream with its node readable at the moment it arrives. The run does the whole sequence
// again with the hold ending the write in a rollback, and once that write has answered, no event
// of it is on the stream. So a publish before the commit, and a publish for a write that rolled
// back, each fail here, and the failure prints the event and the node address it could not read.
//
// Each absence is read from the stream's buffer, with no span (heldEventPublished): the write
// publishes on its own goroutine, straight into the subscription's buffer, and that goroutine
// reaches the hold, and later writes its answer, after any publish of its own before either.
// The run waits for the write to reach its hold, and for the committed event, through the shared
// wait (testwait), whose one bound is its give-up, its margin before the test binary's deadline.
func TestNoEventOutrunsItsNode(t *testing.T) {
	t.Parallel()
	handler, _, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateReferenceAPIIssue(t, handler, "CORE")
	hold := newCommentCommitHold(t)
	(*api.ServerBeforeDeliveryCommitForTest(served)) = hold.beforeCommit
	published, unsubscribe := deps.Events.Subscribe()
	defer unsubscribe()

	for _, ending := range []string{"commit", "rollback"} {
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			answered <- apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
				map[string]string{"body": "The write c-read-cost holds open, ending in a " + ending + "."}, "alice")
		}()
		var held heldCommentWrite
		var early *httptest.ResponseRecorder
		testwait.Until(t, ending+": the comment write to reach its hold before the commit, or to answer", func() (string, bool) {
			select {
			case held = <-hold.held:
				return "held", true
			case early = <-answered:
				return "answered", true
			default:
				return "neither held nor answered", false
			}
		})
		if early != nil {
			t.Fatalf("%s: the comment write answered %d %s without reaching its hold before the commit",
				ending, early.Code, early.Body.String())
		}
		if held.err != nil {
			t.Fatalf("%s: read the held write's events through its own transaction: %v", ending, held.err)
		}
		created, comment := heldCommentCreated(t, held.events)
		node := "dispatch://" + issue.Key + "/comment/" + comment
		t.Logf("%s: the write is held open with comment.created %d appended for the comment %s", ending, created.ID, node)

		if event, arrived := heldEventPublished(t, published, held.events); arrived {
			readable := commentNodeReadable(t, handler, node)
			t.Fatalf("%s: event %d (%s) arrived on the event stream while the write that appended it was still open, and its node %s read as readable=%t: an event outran its commit",
				ending, event.ID, event.Type, node, readable)
		}
		if commentNodeReadable(t, handler, node) {
			t.Fatalf("%s: the node %s of a write not yet committed is readable through the API", ending, node)
		}
		t.Logf("%s: while the write is held no event of it is on the stream and its node %s is not readable", ending, node)

		if ending == "commit" {
			hold.release <- nil
			event, arrived := heldEventOnTheStream(t, published, []model.Event{created})
			if !arrived {
				t.Fatalf("commit: the committed comment.created %d had not arrived on the event stream by the shared wait's give-up", created.ID)
			}
			if !commentNodeReadable(t, handler, node) {
				t.Fatalf("commit: event %d (%s) arrived on the event stream with its node %s unreadable through the API: an event outran its node",
					event.ID, event.Type, node)
			}
			if response := apitest.AwaitResponse(t, answered); response.Code != http.StatusCreated {
				t.Fatalf("commit: the released comment write answered %d %s, want 201", response.Code, response.Body.String())
			}
			t.Logf("commit: event %d (%s) arrived the moment the write committed, and its node %s was readable at once", event.ID, event.Type, node)
			continue
		}

		hold.release <- core.ErrorfForTest(apicode.DatabaseUnavailable, "the test ends this write in a rollback")
		if response := apitest.AwaitResponse(t, answered); response.Code != http.StatusServiceUnavailable {
			t.Fatalf("rollback: the comment write the hold rolled back answered %d %s, want the hold's 503", response.Code, response.Body.String())
		}
		if event, arrived := heldEventPublished(t, published, held.events); arrived {
			t.Fatalf("rollback: event %d (%s) of a write that rolled back arrived on the event stream, announcing the node %s, which readable=%t",
				event.ID, event.Type, node, commentNodeReadable(t, handler, node))
		}
		if commentNodeReadable(t, handler, node) {
			t.Fatalf("rollback: the node %s of a write that rolled back is readable through the API", node)
		}
		t.Logf("rollback: the same write ending in a rollback published none of its events (comment.created would have been %d) and left no node at %s",
			created.ID, node)
	}
}
