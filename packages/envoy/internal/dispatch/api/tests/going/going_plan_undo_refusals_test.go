//go:build testhooks

package going_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/httpoutage"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestEveryRefusalOfARouteAnUndoCallsIsFinalOrPassesLater(t *testing.T) {
	t.Parallel()
	served := servedV2Routes()
	catalogue, err := api.BuildGoingAPIForTest(served)
	if err != nil {
		t.Fatalf("%s: %v", goingCatalogueFor, err)
	}
	byName := make(map[[2]string]core.ApiRouteForTest, len(served))
	for _, route := range served {
		byName[[2]string{route.Method, route.Pattern}] = route
	}
	class := func(status int, header http.Header) string {
		switch {
		case !going.GoingRefusalPasses(status, header):
			return "final"
		case header.Get("Retry-After") != "" || httpoutage.Is(status):
			return "passes with time"
		}
		return "passes once its target's state changes"
	}
	classes := map[string]map[string]string{}
	walked := 0
	for _, operation := range catalogue.Operations() {
		for _, undo := range operation.Undo.Calls() {
			name := [2]string{undo.Method, undo.Pattern}
			if !undo.Made() || classes[name[0]+" "+name[1]] != nil {
				continue
			}
			route, held := byName[name]
			if !held {
				t.Errorf("%s reverses through %s %s, which the table does not serve", operation.Name, name[0], name[1])
				continue
			}
			of := map[string]string{}
			classes[name[0]+" "+name[1]] = of
			codes := api.GoingUndoRefusalsForTest(route)
			slices.SortFunc(codes, func(a, b apicode.Code) int { return strings.Compare(a.String(), b.String()) })
			for _, code := range codes {
				if _, seen := of[code.Name()]; seen || code.Name() == "" {
					continue
				}
				walked++
				if code.StatusFromCall() {
					of[code.Name()] = "the status of the answer it stands for"
					t.Logf("%s %s: %s takes the status of the answer it stands for", name[0], name[1], code.Name())
					continue
				}
				of[code.Name()] = class(code.Status(), http.Header{})
				t.Logf("%s %s: %d %s %s", name[0], name[1], code.Status(), code.Name(), of[code.Name()])
			}
		}
	}
	if len(classes) == 0 || walked == 0 {
		t.Fatalf("no refusal of a route that an Undo calls was walked: %d routes, %d refusals", len(classes), walked)
	}
	for _, want := range []struct{ route, code, class string }{
		{"DELETE /api/v2/comments/{id}", apicode.DeleteContended.Name(), "passes once its target's state changes"},
		{"DELETE /api/v2/comments/{id}", apicode.NotAuthor.Name(), "final"},
		{"DELETE /api/v2/comments/{id}", apicode.CommentNotFound.Name(), "final"},
		{"DELETE /api/v2/comments/{id}", apicode.EditQueueFull.Name(), "passes with time"},
		{"POST /api/v2/artifacts/{id}/block-edits", apicode.IssueClosed.Name(), "passes once its target's state changes"},
		{"POST /api/v2/artifacts/{id}/block-edits", apicode.TargetNotFound.Name(), "final"},
		{"PUT /api/v2/comments/{id}/body", apicode.DatabaseUnavailable.Name(), "passes with time"},
		{"PUT /api/v2/comments/{id}/state", apicode.AlreadyActioned.Name(), "passes once its target's state changes"},
		{"PUT /api/v2/comments/{id}/state", apicode.IssueClosed.Name(), "passes once its target's state changes"},
		{"PUT /api/v2/comments/{id}/state", apicode.CommentNotFound.Name(), "final"},
	} {
		if got := classes[want.route][want.code]; got != want.class {
			t.Errorf("%s answers %s, read as %q, want %q", want.route, want.code, got, want.class)
		}
	}
	waits := http.Header{"Retry-After": []string{"1"}}
	if got := class(http.StatusForbidden, waits); got != "passes with time" {
		t.Errorf("the control: a refusal that answers Retry-After is read as %q, want that it passes with time", got)
	}
	if got := class(http.StatusForbidden, http.Header{}); got != "final" {
		t.Errorf("the control: a 403 with no Retry-After is read as %q, want final", got)
	}
}

const (
	seedPendingMadeCommentSend = `insert into comment_deliveries (comment_id, target, attempt, delivery, state)
		values ($1, 'role:reviewer', 1, 'steer', 'pending')`
	movePendingMadeCommentSend = `update comment_deliveries set session_id = coalesce(session_id, 's1') where comment_id = $1`
)

func TestAnUndoThatItsRouteRefusesForNowGoesAgainUnderANewKey(t *testing.T) {
	t.Parallel()
	c := startCommandCall(t, "The ferry leaves from the north pier.")
	if answer := c.CarryOut(t, c.Step); answer.Status != http.StatusCreated {
		t.Fatalf("the approved call answered %d %s", answer.Status, answer.Body)
	}
	landings, err := goingplan.Landings(t.Context(), c.W.Db.Pool, c.Id)
	if err != nil || len(landings) != 1 || landings[0].Effect == nil {
		t.Fatalf("the call kept %+v (%v), want one landing with its effect", landings, err)
	}
	comment := landings[0].Effect.Item
	if err := c.Client.End(t.Context(), agentwire.EndRequest{Run: c.Run.ID, LeaseToken: c.Run.LeaseToken, State: agentwire.StateDone}); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	if _, err := c.W.Db.Pool.Exec(ctx, seedPendingMadeCommentSend, comment); err != nil {
		t.Fatalf("seed a pending send of comment %s: %v", comment, err)
	}
	holder, err := c.W.Db.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the sender's transaction: %v", err)
	}
	defer holder.Rollback(ctx)
	if _, err := holder.Exec(ctx, movePendingMadeCommentSend, comment); err != nil {
		t.Fatalf("move the pending send as its sender does: %v", err)
	}
	undone := make(chan *httptest.ResponseRecorder, 1)
	go func() { undone <- apitest.ReverseCommand(c.W.Alice, c.Path) }()
	apitest.AwaitWaitersBehind(t, holder, 1, "the Undo's delete to queue behind the sender's write", "the sender's write", func() {
		select {
		case early := <-undone:
			t.Fatalf("the Undo answered %d %s before its delete queued behind the sender's write", early.Code, early.Body)
		default:
		}
	})
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("commit the sender's write: %v", err)
	}
	res := testwait.Receive(t, "the Undo's answer once the sender's write committed", undone)
	apitest.RequireCommandStatus(t, "the Undo whose delete met a moving send", res, http.StatusOK)
	first := apitest.DecodeBody[goingplan.Undo](t, res)
	if len(first.Lines) != 1 || len(first.Lines[0].Fields) == 0 || !first.Lines[0].Fields[0].OK || !goingplan.BesideReceipt(first.Lines[0].Fields, 1) {
		t.Fatalf("the Undo whose delete met %s answered %s, want the comment reversed: the route said the same delete passes after Retry-After",
			apicode.DeleteContended.Name(), res.Body)
	}
	var deleted bool
	if err := c.W.Db.Pool.QueryRow(ctx, `select deleted_at is not null from comments where id = $1::uuid`, comment).Scan(&deleted); err != nil || !deleted {
		t.Fatalf("the Undo left the comment the run made in place (deleted %t, %v)", deleted, err)
	}
	again := apitest.ReverseCommand(c.W.Alice, c.Path)
	apitest.RequireCommandStatus(t, "a second Undo", again, http.StatusOK)
	if second := apitest.DecodeBody[goingplan.Undo](t, again); fmt.Sprint(second.Lines) != fmt.Sprint(first.Lines) {
		t.Errorf("a second Undo answered %s, want the reversal the first kept, %s", again.Body, res.Body)
	}
}
