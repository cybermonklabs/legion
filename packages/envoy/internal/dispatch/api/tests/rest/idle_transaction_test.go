//go:build testhooks

package rest_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAPlanReviewPastItsLimitIsServiceUnavailable(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry timetable")
	path, _ := w.Propose(t, "Rename the ferry timetable", apitest.E4Rename(t, issue, "Approved ferry timetable"))
	plan := w.ReadPlan(t, path)
	hold := lockstep.HoldRow(t, w.Db, &lockstep.Hold{Name: "the run's row"}, `select 1 from going_runs where id = $1::uuid for update`, plan.Run)
	const limit = 300 * time.Millisecond
	err := api.ServerWithinReviewLimitForTest(w.Server, context.Background(), limit, func(ctx context.Context) error {
		_, err := api.ServerKeepGoingReviewForTest(w.Server, ctx, limit, plan.Run, model.Actor{Kind: "user", ID: apitest.CommandWitnessAlice}, *core.NewGoingGrantForTest(core.GoingGrantFieldsForTest{Kind: core.GoingGrantSignInForTest}),
			api.GoingReviewInputForTest{Decision: "approve", Plan: plan.Number, Version: plan.Version, Rows: nil})
		return err
	})
	hold.Release()
	answer := httptest.NewRecorder()
	api.ServerWriteHandlerErrorForTest(w.Server, answer, httptest.NewRequest(http.MethodPut, path+"/plan-review", nil), err)
	if code, _ := testserver.RefusalOf(t, answer); answer.Code != http.StatusServiceUnavailable || code != apicode.TransactionTimeout.Name() {
		t.Fatalf("a review that ran past its limit: status=%d body=%s, want 503 %s", answer.Code, answer.Body.String(), apicode.TransactionTimeout.Name())
	}
	if again := w.ReadPlan(t, path); again.State != "waiting" || again.Version != plan.Version {
		t.Fatalf("the review that ran past its limit left the plan %s at %s, want it waiting at %s", again.State, again.Version, plan.Version)
	}
}

func TestAPlanReviewWhoseCommitLostItsConnectionIsUnknownOnlyPastItsLimit(t *testing.T) {
	t.Parallel()
	plain := storetest.Open(t)
	gate := storetest.NewStatementGate()
	w := testserver.NewCookieCommandWitness(t, storetest.Reopened(t, plain, func(config *pgxpool.Config) { config.ConnConfig.Tracer = gate }), false)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry timetable")
	path, _ := w.Propose(t, "Rename the ferry timetable", apitest.E4Rename(t, issue, "Approved ferry timetable"))
	plan := w.ReadPlan(t, path)
	request := httptest.NewRequestWithContext(t.Context(), http.MethodPut, path+"/plan-review", nil)
	request.AddCookie(w.AliceCookie)
	person := model.Actor{Kind: "user", ID: apitest.CommandWitnessAlice}
	signIn, ok := api.ServerGoingGrantOfForTest(w.Server, request, person, true)
	if !ok {
		t.Fatal("the reviewer's cookie gives no sign-in")
	}
	reached := false
	isCommit := func(data pgx.TraceQueryStartData) bool { return data.SQL == "commit" }
	gate.Arm(func(data pgx.TraceQueryStartData) bool {
		return strings.Contains(data.SQL, "update going_plans set state")
	}, func(_ context.Context, review *pgx.Conn) {
		var atItsCommit func(context.Context, *pgx.Conn)
		atItsCommit = func(_ context.Context, conn *pgx.Conn) {
			if conn != review {
				gate.Arm(isCommit, atItsCommit)
				return
			}
			reached = true
			pid := conn.PgConn().PID()
			if _, err := plain.Pool.Exec(context.Background(), `select pg_terminate_backend($1)`, int64(pid)); err != nil {
				t.Errorf("terminate the review's session: %v", err)
			}
			testwait.Until(t, "the review's session to end", func() (storetest.Backend, bool) {
				backend := storetest.ReadBackend(plain, pid)
				return backend, backend.Err == nil && !backend.There
			})
		}
		gate.Arm(isCommit, atItsCommit)
	})
	_, lost := api.ServerKeepGoingReviewForTest(w.Server, context.Background(), time.Minute, plan.Run, person, signIn,
		api.GoingReviewInputForTest{Decision: "reject", Plan: plan.Number, Version: plan.Version})
	var unknown *core.CommitUnknownErrorForTest
	if !reached || !errors.As(lost, &unknown) {
		t.Fatalf("the review whose commit lost its connection = %v (reached its commit: %t), want its result marked unknown", lost, reached)
	}
	if err := api.ServerWithinReviewLimitForTest(w.Server, context.Background(), time.Minute, func(context.Context) error { return lost }); err != core.CommitUnknownErrorErrForTest(unknown) {
		t.Errorf("within its limit the review answered %v, want the commit's own error %v", err, core.CommitUnknownErrorErrForTest(unknown))
	}
	past := api.ServerWithinReviewLimitForTest(w.Server, context.Background(), time.Millisecond, func(ctx context.Context) error {
		<-ctx.Done()
		return lost
	})
	answer := httptest.NewRecorder()
	api.ServerWriteHandlerErrorForTest(w.Server, answer, request, past)
	if code, _ := testserver.RefusalOf(t, answer); answer.Code != http.StatusServiceUnavailable || code != apicode.TransactionOutcomeUnknown.Name() {
		t.Fatalf("a commit that failed before the limit, in a review that returned after it: status=%d body=%s, want 503 %s", answer.Code, answer.Body.String(), apicode.TransactionOutcomeUnknown.Name())
	}
}
