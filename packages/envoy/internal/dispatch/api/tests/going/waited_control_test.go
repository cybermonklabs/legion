//go:build testhooks

package going_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestARowThatOutwaitedItsLimitIsCarriedOutOnTheIssueThatItFindsThen(t *testing.T) {
	t.Parallel()
	w := newHeaderCommandWitness(t)
	registry := metrics.New()
	w.Db.Pool.RegisterTurnMetrics(registry)
	*api.ServerGoingTurnLimitForTest(w.Server) = 200 * time.Millisecond
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry timetable")
	const revised = "Approved ferry timetable"
	path, client := w.Propose(t, "Rename the ferry timetable", apitest.E4Rename(t, issue, revised))
	plan := w.ReadPlan(t, path)
	apitest.RequireCommandStatus(t, "approve the rename", w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	run, step := apitest.ClaimCommandRows(t, client, plan.Run, []int{0})
	row := run.Rows[0]
	hold := apitest.HoldIssueElsewhere(t, storetest.SecondProcess(t, w.Db), issue)
	begun := time.Now()
	ended := make(chan rowEnding, 1)
	go func() {
		answer, err := client.Call(t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken, Step: step, Call: 1,
			Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
		ended <- rowEnding{answer, err}
	}()
	testwait.Until(t, "the busy issue to refuse a try of the row", func() (int, bool) {
		select {
		case early := <-ended:
			t.Fatalf("the row ended while its issue was busy: HTTP %d %s, %v", early.answer.Status, early.answer.Body, early.err)
		default:
		}
		refused := refusedTurns(t, registry, "expired")
		return refused, time.Since(begun) > 2*time.Second
	})
	apitest.SeedExec(t, w.Db, "change a field that the row does not show", `update issues set assignee = 'bob', last_seq = last_seq + 1 where key = $1`, issue)
	hold.Release()
	if got := testwait.Receive(t, "the row to end", ended); got.err != nil || got.answer.Status != http.StatusOK {
		t.Fatalf("the row on the changed issue answered HTTP %d %s, %v; want it carried out", got.answer.Status, got.answer.Body, got.err)
	}
	apitest.E4IssueTitle(t, w.Alice, issue, "", revised)
}
