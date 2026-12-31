//go:build testhooks

package going_test

import (
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
)

func TestAStopDuringACallsWriteKeepsWhatTheWriteMadeAndItsUndo(t *testing.T) {
	t.Parallel()
	for _, when := range []string{"before_the_write", "after_the_write"} {
		t.Run(when, func(t *testing.T) {
			t.Parallel()
			const words = "The ferry waits for the storm to pass."
			c := startCommandCall(t, words)
			canonical, stops := testserver.GoingWritesOf(c.W.Server).Handler(), new(atomic.Int32)
			stopping := http.NewServeMux()
			stopping.HandleFunc("/", func(rw http.ResponseWriter, r *http.Request) {
				first := stops.Add(1) == 1
				if first && when == "before_the_write" {
					c.W.Stop(t, c.Path)
				}
				canonical.ServeHTTP(rw, r)
				if first && when == "after_the_write" {
					c.W.Stop(t, c.Path)
				}
			})
			testserver.GoingWritesOf(c.W.Server).Put(stopping)
			row := c.Run.Rows[0]
			answer, err := c.Client.Call(t.Context(), agentwire.CallRequest{Run: c.Run.ID, LeaseToken: c.Run.LeaseToken,
				Step: c.Step, Call: 1, Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
			t.Logf("the call stopped %s answered %d %s, error %v", when, answer.Status, answer.Body, err)
			if stops.Load() == 0 {
				t.Fatal("control: the call reached no write route, so the run was never stopped during its write")
			}
			if made := c.Comments(t, words); made != 1 {
				t.Fatalf("the call stopped %s made %d comments, want the one it wrote", when, made)
			}
			landings, err := goingplan.Landings(t.Context(), c.W.Db.Pool, c.Id)
			if err != nil || len(landings) != 1 || landings[0].Effect == nil || landings[0].Effect.Undo == nil {
				t.Fatalf("the run stopped %s kept %+v (%v), want the landing of the comment it made with its Undo", when, landings, err)
			}
			plan := c.W.ReadPlan(t, c.Path)
			if row := plan.Rows[0]; row.State != "done" {
				t.Fatalf("the run stopped %s reads its row %s (%q), want it done: the comment stands", when, row.State, row.Reason)
			}
			c.W.RequireRunOffersUndo(t, c.Path)
			res := apitest.ReverseCommand(c.W.Alice, c.Path)
			apitest.RequireCommandStatus(t, "Undo the stopped run", res, http.StatusOK)
			outcome := apitest.DecodeBody[goingplan.Undo](t, res)
			if len(outcome.Lines) != 1 || len(outcome.Lines[0].Fields) == 0 || !outcome.Lines[0].Fields[0].OK ||
				!goingplan.BesideReceipt(outcome.Lines[0].Fields, 1) {
				t.Fatalf("the Undo of the stopped run answered %s, want the comment's line reversed and only named leftovers after it", res.Body)
			}
			var deleted bool
			if err := c.W.Db.Pool.QueryRow(t.Context(), `select deleted_at is not null from comments where id = $1::uuid`,
				landings[0].Effect.Item).Scan(&deleted); err != nil || !deleted {
				t.Fatalf("the Undo of the stopped run left the comment in place (deleted %t, %v)", deleted, err)
			}
		})
	}
}
