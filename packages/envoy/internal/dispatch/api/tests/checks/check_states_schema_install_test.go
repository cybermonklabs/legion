//go:build testhooks

package checks_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/poolguard"
)

//nolint:paralleltest // it installs a process-wide block schema.
func TestACheckStateRoundAnInstallOvertakesRecomputesBeforePublishing(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesTwoChecks)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
	before := apitest.LastEventID(t, rig.Database)
	computed := 0
	(*core.CheckStatesHooksAfterComputeForTest(delivery.CheckStatesSettlerHooksForTest(rig.Settler))) = func(string) {
		computed++
		if computed == 1 {
			if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
				t.Errorf("install during check-state computation: %v", err)
			}
		}
	}
	ran, failed, owed := delivery.CheckStatesSettlerSettleForTest(rig.Settler, poolguard.WithTransactionTracking(context.Background()), rig.Issue)
	if !ran || failed || owed {
		t.Fatalf("settle ran=%t failed=%t owed=%t", ran, failed, owed)
	}
	if computed != 2 {
		t.Fatalf("computed %d rounds, want the whole round repeated under the install", computed)
	}
	apitest.WantEvents(t, "the recomputed round", apitest.CheckStateEventsAfter(t, rig.Database, before),
		apitest.StateWant{Check: "k1", Head: apitest.EachHeadH1, State: "no", Reason: "no_result"}, apitest.StateWant{Check: "k2", Head: apitest.EachHeadH1, State: "no", Reason: "no_result"})
	wantPublishedIsComputed(t, "after install", rig, "k1", apitest.EachHeadH1)
}

//nolint:paralleltest // it installs a process-wide block schema.
func TestTwoInstallsLeaveCheckStateDebtAndPublishNothing(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesTwoChecks)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
	before := apitest.LastEventID(t, rig.Database)
	computed := 0
	(*core.CheckStatesHooksAfterComputeForTest(delivery.CheckStatesSettlerHooksForTest(rig.Settler))) = func(string) {
		computed++
		if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, computed)); err != nil {
			t.Errorf("install during check-state computation: %v", err)
		}
	}
	ran, failed, owed := delivery.CheckStatesSettlerSettleForTest(rig.Settler, poolguard.WithTransactionTracking(context.Background()), rig.Issue)
	if !ran || failed || !owed {
		t.Fatalf("settle ran=%t failed=%t owed=%t, want pending work without a failure", ran, failed, owed)
	}
	if events := apitest.CheckStateEventsAfter(t, rig.Database, before); len(events) != 0 {
		t.Fatalf("the overtaken round published %v, want none", apitest.EventLines(events))
	}
	if marks := apitest.MarksOf(t, rig.Database, rig.Issue); marks == 0 {
		t.Fatal("the overtaken round cleared its debt")
	}
	if _, held := apitest.PublishedRow(t, rig.Database, rig.Issue, apitest.CiJobRepository, apitest.EachHeadH1, "k1"); held {
		t.Fatal("the overtaken round stored a check-state row")
	}
}

type supersessionSchemaTraceKey struct{}

//nolint:paralleltest // it installs a process-wide block schema.
func TestAnInstallAfterACISupersessionCommitRepeatsTheRoundAndKeepsItsMarks(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	rig, fallback := checkStatesSupersessionSchemaRig(t)
	installed := pmdoctest.CalloutKindCreatableSince(t, 1)
	before := apitest.LastEventID(t, rig.Database)
	marking, moved := false, false
	trace := &apitest.SweepQueryTrace{
		Match: func(ctx context.Context, sql string) bool {
			return ctx.Value(supersessionSchemaTraceKey{}) == true &&
				(strings.Contains(sql, "update check_results set ci_superseded") || sql == "commit" || sql == "rollback")
		},
		End: func(sql string, data pgx.TraceQueryEndData) {
			switch {
			case strings.Contains(sql, "update check_results set ci_superseded"):
				marking = data.Err == nil
			case sql == "commit":
				if marking && data.Err == nil && !moved {
					moved = true
					if err := pmdoc.Install(installed); err != nil {
						t.Errorf("install after the first supersession committed: %v", err)
					}
				}
				marking = false
			case sql == "rollback":
				marking = false
			}
		},
	}
	served, _ := testserver.NewSettlerServer(t, storetest.TracedStore(t, rig.Database, trace))
	computed, attempts := 0, 0
	settler := rig.SettlerOf(t, (*api.ServerDepsForTest(served)), "the settler overtaken after a supersession commit", *core.NewCheckStatesHooksForTest(core.CheckStatesHooksFieldsForTest{
		AfterMarks: func(string) {
			attempts++
			if attempts == 2 {
				wantCheckStatesSchemaMarks(t, rig, fallback, 1)
				if events := apitest.CheckStateEventsAfter(t, rig.Database, before); len(events) != 0 {
					t.Fatalf("before repeating the overtaken round, published %v, want none", apitest.EventLines(events))
				}
			}
		},
		AfterCompute: func(string) {
			computed++
			if computed == 1 {
				if !moved {
					t.Fatal("the first round committed no supersession before the install")
				}
				wantCheckStatesSchemaMarks(t, rig, fallback, 1)
			} else {
				wantCheckStatesSchemaMarks(t, rig, fallback, 2)
			}
		},
	}))
	ctx := context.WithValue(poolguard.WithTransactionTracking(t.Context()), supersessionSchemaTraceKey{}, true)
	ran, failed, owed := delivery.CheckStatesSettlerSettleForTest(settler, ctx, rig.Issue)
	if computed < 2 {
		t.Fatalf("computed %d rounds after a committed mark and an install, want the overtaken round repeated before publication", computed)
	}
	if !ran || failed || owed {
		t.Fatalf("settle ran=%t failed=%t owed=%t", ran, failed, owed)
	}
	wantCheckStatesSchemaMarks(t, rig, fallback, 2)
	apitest.WantEvents(t, "the repeated round after the first mark committed", apitest.CheckStateEventsAfter(t, rig.Database, before),
		apitest.StateWant{Check: "k3", Head: apitest.EachHeadH1, State: "no", Reason: "fail"}, apitest.StateWant{Check: "k4", Head: apitest.EachHeadH1, State: "no", Reason: "fail"})
	for _, check := range []string{"k3", "k4"} {
		wantPublishedIsComputed(t, "after the supersession install", rig, check, apitest.EachHeadH1)
	}
	rig.Owe(t, rig.Issue)
	if events := settleBy(t, rig, settler); len(events) != 0 {
		t.Fatalf("a later round repeated the publication: %v", apitest.EventLines(events))
	}
}

//nolint:paralleltest // it installs a process-wide block schema.
func TestAnInstallBeforeACISupersessionCommitStoresNoMarkInThatAttempt(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	rig, fallback := checkStatesSupersessionSchemaRig(t)
	installed := pmdoctest.CalloutKindCreatableSince(t, 1)
	before := apitest.LastEventID(t, rig.Database)
	moved := false
	trace := &apitest.SweepQueryTrace{
		Match: func(ctx context.Context, sql string) bool {
			return ctx.Value(supersessionSchemaTraceKey{}) == true && strings.Contains(sql, "update check_results set ci_superseded")
		},
		End: func(_ string, data pgx.TraceQueryEndData) {
			if data.Err == nil && !moved {
				moved = true
				if err := pmdoc.Install(installed); err != nil {
					t.Errorf("install before the supersession commit: %v", err)
				}
			}
		},
	}
	served, _ := testserver.NewSettlerServer(t, storetest.TracedStore(t, rig.Database, trace))
	computed, attempts := 0, 0
	settler := rig.SettlerOf(t, (*api.ServerDepsForTest(served)), "the settler overtaken before a supersession commit", *core.NewCheckStatesHooksForTest(core.CheckStatesHooksFieldsForTest{
		AfterMarks: func(string) {
			attempts++
			if attempts == 2 {
				wantCheckStatesSchemaMarks(t, rig, fallback, 0)
				if events := apitest.CheckStateEventsAfter(t, rig.Database, before); len(events) != 0 {
					t.Fatalf("the overtaken attempt published %v, want none", apitest.EventLines(events))
				}
			}
		},
		AfterCompute: func(string) {
			computed++
			if computed == 1 {
				if !moved {
					t.Fatal("the first round reached no supersession update before its commit")
				}
				wantCheckStatesSchemaMarks(t, rig, fallback, 0)
			}
		},
	}))
	ctx := context.WithValue(poolguard.WithTransactionTracking(t.Context()), supersessionSchemaTraceKey{}, true)
	ran, failed, owed := delivery.CheckStatesSettlerSettleForTest(settler, ctx, rig.Issue)
	if !ran || failed || owed || computed < 2 {
		t.Fatalf("settle ran=%t failed=%t owed=%t computed=%d, want the overtaken attempt repeated", ran, failed, owed, computed)
	}
	wantCheckStatesSchemaMarks(t, rig, fallback, 2)
	apitest.WantEvents(t, "the round after the mark's commit was overtaken", apitest.CheckStateEventsAfter(t, rig.Database, before),
		apitest.StateWant{Check: "k3", Head: apitest.EachHeadH1, State: "no", Reason: "fail"}, apitest.StateWant{Check: "k4", Head: apitest.EachHeadH1, State: "no", Reason: "fail"})
	for _, check := range []string{"k3", "k4"} {
		wantPublishedIsComputed(t, "after the supersession commit retry", rig, check, apitest.EachHeadH1)
	}
}

type settlePartTraceKey struct{}

//nolint:paralleltest // it installs a process-wide block schema.
func TestAnInstallRightAfterAPartOfASettlePublishesEachStateOnce(t *testing.T) {
	const states = 6
	for _, row := range []struct {
		name            string
		part, published int
		owed            bool
	}{
		{"the first of three", 1, 2, true},
		{"the last", 3, states, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
			rig := newManyHeadsRig(t, 2, 3)
			installed := pmdoctest.CalloutKindCreatableSince(t, 1)
			endsPart, parts := false, 0
			trace := &apitest.SweepQueryTrace{
				Match: func(ctx context.Context, sql string) bool {
					return ctx.Value(settlePartTraceKey{}) == true && (strings.Contains(sql, "insert into check_state_serials") || sql == "commit")
				},
				End: func(sql string, data pgx.TraceQueryEndData) {
					if sql != "commit" {
						endsPart = true
						return
					}
					if !endsPart || data.Err != nil {
						return
					}
					endsPart = false
					if parts++; parts == row.part {
						if err := pmdoc.Install(installed); err != nil {
							t.Errorf("install right after part %d committed: %v", parts, err)
						}
					}
				},
			}
			served, _ := testserver.NewSettlerServer(t, storetest.TracedStore(t, rig.Database, trace))
			settler := rig.SettlerOf(t, (*api.ServerDepsForTest(served)), "the settler overtaken between its parts", *core.NewCheckStatesHooksForTest(core.CheckStatesHooksFieldsForTest{}))
			(*core.CheckStatesSchedulePartForTest(delivery.CheckStatesSettlerScheduleForTest(settler))) = 2
			after := apitest.LastEventID(t, rig.Database)
			ctx := context.WithValue(poolguard.WithTransactionTracking(t.Context()), settlePartTraceKey{}, true)
			ran, failed, owed := delivery.CheckStatesSettlerSettleForTest(settler, ctx, rig.Issue)
			if !ran || failed || owed != row.owed {
				t.Errorf("the overtaken settle ran=%t failed=%t owed=%t, want owed=%t without a failure", ran, failed, owed, row.owed)
			}
			if events := apitest.CheckStateEventsAfter(t, rig.Database, after); len(events) != row.published {
				t.Errorf("the overtaken settle published %v, want %d states", apitest.EventLines(events), row.published)
			}
			delivery.CheckStatesSettlerPassForTest(settler, ctx)
			wantEachStateOnce(t, rig, after, states)
		})
	}
}

func checkStatesSupersessionSchemaRig(t *testing.T) (*testserver.CheckStatesRig, []string) {
	t.Helper()
	rig := testserver.NewCheckStatesRig(t, checkStatesWithTwoJobs)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
	rig.Ci.Webhook(apitest.CiJobRepository, apitest.EachHeadH1, "lint", 901, "completed", "success", apitest.CiRunCompletedAt)
	var fallback []string
	for _, check := range []string{"k3", "k4"} {
		response := testserver.RecordResult(t, rig.Handler, rig.Issue, apitest.ResultBody(check, "pass", apitest.EachHeadH1, map[string]any{"role": "tester"}))
		if response.Code != http.StatusCreated {
			t.Fatalf("record %s's result while its job is absent: %d %s", check, response.Code, response.Body.String())
		}
		fallback = append(fallback, apitest.DecodeBody[apitest.RecordedResult](t, response).Result.ID)
	}
	testserver.SettleOwed(t, rig)
	wantCheckStatesSchemaMarks(t, rig, fallback, 0)
	for _, check := range []string{"k3", "k4"} {
		if row, held := apitest.PublishedRow(t, rig.Database, rig.Issue, apitest.CiJobRepository, apitest.EachHeadH1, check); !held || row.State != "yes" {
			t.Fatalf("before CI ran, %s was published as %+v (held=%t), want the agent's pass", check, row, held)
		}
	}
	rig.Ci.Webhook(apitest.CiJobRepository, apitest.EachHeadH1, apitest.CheckStatesJob, 902, "completed", "failure", apitest.CiRunCompletedAt)
	rig.Ci.Webhook(apitest.CiJobRepository, apitest.EachHeadH1, checkStatesJobB, 903, "completed", "failure", apitest.CiRunCompletedAt)
	return rig, fallback
}

func wantCheckStatesSchemaMarks(t *testing.T, rig *testserver.CheckStatesRig, fallback []string, want int) {
	t.Helper()
	var total, marked, unmarked int
	if err := rig.Database.Pool.QueryRow(t.Context(), `
		select count(*),
		       count(*) filter (where ci_superseded = $2 and ci_superseding_run_id =
		           case check_block_id when 'k3' then 902 when 'k4' then 903 end),
		       count(*) filter (where ci_superseded = 0 and ci_superseding_run_id = 0)
		from check_results where id::text = any($1)`,
		fallback, int16(checkkit.CiSupersededFailureForTest)).Scan(&total, &marked, &unmarked); err != nil {
		t.Fatalf("read the committed CI supersessions: %v", err)
	}
	if total != 2 || marked != want || unmarked != 2-want {
		t.Fatalf("stored %d supersession marks, want %d (unmarked=%d total=%d, want %d and 2)", marked, want, unmarked, total, 2-want)
	}
}
