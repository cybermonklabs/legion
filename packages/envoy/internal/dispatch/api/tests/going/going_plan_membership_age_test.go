//go:build testhooks

package going_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/going/agentwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type heldMembershipPlanAppend struct {
	armed   atomic.Bool
	backend chan uint32
}

func (h *heldMembershipPlanAppend) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "insert into going_run_events") && h.armed.CompareAndSwap(true, false) {
		h.backend <- conn.PgConn().PID()
	}
	return ctx
}

func (*heldMembershipPlanAppend) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestACommandPlanRefusesAConfirmationThatAgesWhileItsAppendWaits(t *testing.T) {
	t.Parallel()
	for _, approval := range []bool{false, true} {
		name := "plan call"
		if approval {
			name = "approval"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			base := storetest.Open(t)
			trace := &heldMembershipPlanAppend{backend: make(chan uint32, 1)}
			database := storetest.Reopened(t, base, func(config *pgxpool.Config) { config.ConnConfig.Tracer = trace })
			w := testserver.NewCookieCommandWitness(t, database, false)
			issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "A plan whose append waits")
			var run string
			var act func() membershipPlanResult
			if approval {
				path, _ := w.Propose(t, "Rename the issue", apitest.E4Rename(t, issue, "Approved title"))
				plan := w.ReadPlan(t, path)
				run = plan.Run
				act = func() membershipPlanResult {
					return membershipPlanResult{review: w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true})}
				}
			} else {
				run = e4StartRun(t, w.Alice, database, "")
				client, request := testserver.E4Lease(t, w.Server, run)
				request.Proposal = &agentwire.PlanProposal{Summary: "Rename the issue", Changes: []agentwire.PlanChange{apitest.E4Rename(t, issue, "Reviewed title")}}
				act = func() membershipPlanResult {
					answer, err := client.Call(ctx, request)
					return membershipPlanResult{answer: answer, err: err}
				}
			}
			apitest.SeedExec(t, database, "hold the plan append", `create function hold_membership_plan_append() returns trigger language plpgsql as $$
			begin
				perform pg_advisory_xact_lock(158805);
				return new;
			end $$;
			create trigger hold_membership_plan_append before insert on going_run_events
			for each row when (new.name = 'plan') execute function hold_membership_plan_append()`)
			holder, err := base.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Rollback(context.Background())
			if _, err := holder.Exec(ctx, `select pg_advisory_xact_lock(158805)`); err != nil {
				t.Fatal(err)
			}
			trace.armed.Store(true)
			result := make(chan membershipPlanResult, 1)
			go func() { result <- act() }()
			pid := testwait.Receive(t, "the plan's append backend", trace.backend)
			if early, returned := storetest.WaitForQueuedBehind(t, holder, pid, result); returned {
				t.Fatalf("the plan returned before its append queued: %+v", early)
			}
			tag, err := base.Pool.Exec(ctx, `update people p set confirmed_at =
				a.xact_start + (pg_catalog.clock_timestamp() - a.xact_start) / 2 - make_interval(secs => $3)
				from pg_stat_activity a where p.email = $1 and a.pid = $2`, apitest.CommandWitnessAlice, pid, identity.MembershipMaxAge.Seconds())
			if err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("age the confirmation during the append: %s, %v", tag, err)
			}
			if err := holder.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			got := testwait.Receive(t, "the plan after its append resumes", result)
			if approval {
				apitest.RequireRefused(t, got.review, http.StatusConflict, apicode.GoingPlanChanged.Name())
				var state string
				if err := base.Pool.QueryRow(ctx, `select state from going_plans where run_id = $1::uuid`, run).Scan(&state); err != nil || state != "waiting" {
					t.Fatalf("the refused approval's plan state = %q, %v; want waiting", state, err)
				}
			} else {
				e4RequirePlanRefusal(t, got.answer, got.err, apicode.AgentSignInUnavailable.FrameName(), "")
				e4RequirePlanCounts(t, database, run, e4PlanCounts{})
			}
		})
	}
}

type membershipPlanResult struct {
	answer agentwire.CallAnswer
	review *httptest.ResponseRecorder
	err    error
}
