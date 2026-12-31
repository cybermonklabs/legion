//go:build testhooks

package going_test

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	apiMoveGoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"net/http"
	"testing"
)

// TestTheApprovalModeIsThePersonsOwnAndStartsNewConversations: a person's approval mode is ask
// until they save another, an unknown mode is refused and saves nothing, and one person's mode is
// never another's. A run started with no mode takes the mode of the run it continues, else the
// person's saved mode; a mode the start names wins over both. A run in Auto-review is stored with a
// shape that a build which claims only runs in Ask does not claim.
func TestTheApprovalModeIsThePersonsOwnAndStartsNewConversations(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	readMode := func(who http.Handler, what string) string {
		t.Helper()
		answer := apitest.DispatchRequest(t, who, http.MethodGet, apitest.GoingApprovalModePath, nil, "")
		apitest.RequireCommandStatus(t, what, answer, http.StatusOK)
		return apitest.DecodeBody[apiMoveGoing.GoingApprovalModeForTest](t, answer).Mode
	}
	if mode := readMode(w.Alice, "read a mode never saved"); mode != goingrun.ModeAsk {
		t.Fatalf("a mode never saved reads %q, want ask", mode)
	}
	refused := apitest.DispatchRequest(t, w.Alice, http.MethodPut, apitest.GoingApprovalModePath, map[string]string{"mode": "sideways"}, "")
	apitest.RequireRefused(t, refused, http.StatusBadRequest, apicode.RunModeUnknown.Name())
	if mode := readMode(w.Alice, "read the mode after a refused write"); mode != goingrun.ModeAsk {
		t.Fatalf("a refused write left the mode %q, want ask", mode)
	}
	saved := apitest.DispatchRequest(t, w.Alice, http.MethodPut, apitest.GoingApprovalModePath, apiMoveGoing.GoingApprovalModeForTest{Mode: goingrun.ModeAutoReview}, "")
	apitest.RequireCommandStatus(t, "save auto_review", saved, http.StatusOK)
	if mode := apitest.DecodeBody[apiMoveGoing.GoingApprovalModeForTest](t, saved).Mode; mode != goingrun.ModeAutoReview {
		t.Fatalf("the saved mode answered %q, want auto_review", mode)
	}
	if mode := readMode(w.Alice, "read the saved mode"); mode != goingrun.ModeAutoReview {
		t.Fatalf("the saved mode reads %q, want auto_review", mode)
	}
	if mode := readMode(w.Bob, "read another person's mode"); mode != goingrun.ModeAsk {
		t.Fatalf("alice's mode reached bob: %q, want ask", mode)
	}

	start := func(who http.Handler, what string, input apiMoveGoing.GoingRunInputForTest) goingrun.Run {
		t.Helper()
		answer := apitest.DispatchRequest(t, who, http.MethodPost, apitest.CommandBarRuns, input, "")
		apitest.RequireCommandStatus(t, what, answer, http.StatusCreated)
		return apitest.DecodeBody[goingrun.Run](t, answer)
	}
	first := start(w.Alice, "start with no mode", apiMoveGoing.GoingRunInputForTest{Words: "rename FERRY-1"})
	if first.Mode != goingrun.ModeAutoReview {
		t.Fatalf("a run started with no mode took %q, want the saved auto_review", first.Mode)
	}
	bobs := start(w.Bob, "start bob's run with no mode", apiMoveGoing.GoingRunInputForTest{Words: "rename FERRY-1"})
	if bobs.Mode != goingrun.ModeAsk {
		t.Fatalf("bob's run took %q, want his own ask", bobs.Mode)
	}
	for _, run := range []goingrun.Run{first, bobs} {
		var shape int
		if err := w.Db.Pool.QueryRow(t.Context(), `select shape from going_runs where id = $1::uuid`, run.ID).Scan(&shape); err != nil {
			t.Fatal(err)
		}
		want := goingrun.AskShape
		if run.Mode == goingrun.ModeAutoReview {
			want = goingrun.AutoReviewShape
		}
		if shape != want || want == goingrun.AutoReviewShape && shape <= goingrun.AskShape || goingrun.Shape < shape {
			t.Fatalf("a run in %s is stored with shape %d, want %d, above %d, which this build claims (%d)", run.Mode, shape, want, goingrun.AskShape, goingrun.Shape)
		}
	}
	apitest.SeedExec(t, w.Db, "end the first run", `update going_runs set state = 'done', finished_at = now() where id = $1`, first.ID)
	again := apitest.DispatchRequest(t, w.Alice, http.MethodPut, apitest.GoingApprovalModePath, apiMoveGoing.GoingApprovalModeForTest{Mode: goingrun.ModeAsk}, "")
	apitest.RequireCommandStatus(t, "save ask", again, http.StatusOK)
	if follow := start(w.Alice, "continue with no mode", apiMoveGoing.GoingRunInputForTest{Words: "and FERRY-2", Continues: first.ID}); follow.Mode != goingrun.ModeAutoReview {
		t.Fatalf("a follow-up with no mode took %q, want its conversation's auto_review", follow.Mode)
	}
	if fresh := start(w.Alice, "start a new conversation with no mode", apiMoveGoing.GoingRunInputForTest{Words: "rename FERRY-3"}); fresh.Mode != goingrun.ModeAsk {
		t.Fatalf("a new conversation took %q, want the newly saved ask", fresh.Mode)
	}
	if named := start(w.Alice, "start with a named mode", apiMoveGoing.GoingRunInputForTest{Words: "rename FERRY-4", Mode: goingrun.ModeAutoReview}); named.Mode != goingrun.ModeAutoReview {
		t.Fatalf("a run that names auto_review took %q", named.Mode)
	}
}
