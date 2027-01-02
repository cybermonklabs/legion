//go:build testhooks

package workflow_test

import (
	"errors"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestHistoricalTodoKeepsTheStopOfAnOriginalRoot(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		child bool
	}{
		{name: "reparented_root"},
		{name: "original_child", child: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.ProvenSessionsRigOn(t, testserver.UnlistedProject.Serving)
			parent := rig.IssueIn(t, apitest.BrokerTestProject, "", "todo", "legion")
			stopParent := ""
			if tc.child {
				stopParent = parent
			}
			issue := rig.IssueIn(t, apitest.BrokerTestProject, stopParent, "todo", "legion")
			rig.MoveAsPerson(t, issue, "backlog")
			seq := rig.LastSeqOf(t, issue)
			if !tc.child {
				apitest.WantStatus(t, "reparent a stopped root", rig.AsPerson(t, http.MethodPatch, "/api/v2/issues/"+issue,
					map[string]any{"parent": parent}), http.StatusOK)
			}
			ctx := t.Context()
			gate := func() error {
				tx, err := rig.Database.Pool.Begin(ctx)
				if err != nil {
					return err
				}
				defer tx.Rollback(ctx)
				return legionkit.RequireUnstoppedTaskLaunch(ctx, tx, core.RunReportTarget{Issue: issue, Run: uuid.NewString()}, 1, issue)
			}
			check := func(held bool) {
				t.Helper()
				life, err := workflowstore.ReadTaskLifecycle(ctx, rig.Database.Pool, issue, true, func(string) bool { return true })
				if err != nil {
					t.Fatal(err)
				}
				if held {
					if life.Holding == nil || life.Holding.By != issue || life.Holding.BySeq != seq || life.HoldSeq != seq || life.Holding.Actor.Kind != "user" {
						t.Errorf("hold = %+v (sequence %d), want the person's original Stop of %s at %d", life.Holding, life.HoldSeq, issue, seq)
					}
				} else if life.Holding != nil || life.Resumed == nil || life.Resumed.By != issue || life.Resumed.BySeq != seq {
					t.Errorf("hold = %+v, resume = %+v, want a resume of %s at %d", life.Holding, life.Resumed, issue, seq)
				}
				gate := gate()
				if held && !errors.Is(gate, core.ErrReportStale) || !held && gate != nil {
					t.Errorf("task launch gate = %v, want held=%t", gate, held)
				}
			}
			check(true)
			controller := rig.ProvenSession(t, apitest.ChildStatusController)
			apitest.WantStatus(t, "the old writer records the controller's Todo", controller.Send(t, http.MethodPatch,
				"/api/v2/issues/"+issue, map[string]any{"status": "todo"}), http.StatusOK)
			var role string
			if err := rig.Database.Pool.QueryRow(ctx, `select payload->>'status_role' from events
				where issue_key = $1 and type = 'issue.updated' and payload->'changed' ? 'status'
				order by seq desc limit 1`, issue).Scan(&role); err != nil || role != "controller" {
				t.Fatalf("the Todo recorded role %q instead of controller: %v", role, err)
			}
			check(!tc.child)
			if !tc.child {
				rig.MoveAsPerson(t, issue, "todo")
				check(false)
			}
		})
	}
}

func TestTodoWhileUnlabelledKeepsTheOriginalStop(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLegionStatusRig(t)
	issue := rig.IssueIn(t, apitest.BrokerTestProject, "", "in_progress", "legion")
	patch := func(verb string, body map[string]any) {
		t.Helper()
		apitest.WantStatus(t, verb, rig.AsPerson(t, http.MethodPatch, "/api/v2/issues/"+issue, body), http.StatusOK)
	}
	patch("a person removes the Legion label", map[string]any{"labels": []string{}})
	stop := rig.LastSeqOf(t, issue)
	rig.MoveAsPerson(t, issue, "todo")
	ctx := t.Context()
	get := func() bool {
		t.Helper()
		life, err := workflowstore.ReadTaskLifecycle(ctx, rig.Database.Pool, issue, false, func(string) bool { return true })
		if err != nil {
			t.Fatal(err)
		}
		if life.Holding != nil {
			if life.Holding.By != issue || life.Holding.BySeq != stop || life.HoldSeq != stop {
				t.Fatalf("the effective hold = %+v at %d; want original label removal of %s at %d", life.Holding, life.HoldSeq, issue, stop)
			}
			return true
		}
		if life.Resumed == nil || life.Resumed.BySeq != stop || life.Resumed.StopProof != stop {
			t.Fatalf("the effective resume = %+v; want proof of the original hold at %d", life.Resumed, stop)
		}
		return false
	}
	if !get() {
		t.Fatal("unlabelled Todo lifted the Stop")
	}
	patch("a person puts back the Legion label", map[string]any{"labels": []string{"legion"}})
	if !get() {
		t.Fatal("putting the label back lifted the Stop without an authorized Todo")
	}
	rig.MoveAsPerson(t, issue, "todo")
	if get() {
		t.Fatal("the person's labelled Todo did not lift the Stop")
	}
}

func TestConvertedAncestorResumeLeavesItsForeignDescendantsOwnStop(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLegionStatusRig(t)
	testserver.SeedProject(t, rig.BrokerTokenRig, apitest.LegionOtherProject, "Other")
	root := rig.IssueIn(t, apitest.BrokerTestProject, "", "in_progress", "legion")
	child := rig.IssueIn(t, apitest.LegionOtherProject, root, "in_progress", "legion")
	outside := rig.IssueIn(t, apitest.LegionOtherProject, "", "todo", "legion")
	rig.MoveAsPerson(t, child, "backlog")
	childStop := rig.LastSeqOf(t, child)
	rig.MoveAsPerson(t, root, "backlog")
	rig.MoveAsPerson(t, root, "todo")
	ctx := t.Context()
	for _, tc := range []struct {
		issue string
		held  bool
	}{{root, false}, {child, true}, {outside, false}} {
		life, err := workflowstore.ReadTaskLifecycle(ctx, rig.Database.Pool, tc.issue, tc.issue == child, func(string) bool { return true })
		if err != nil {
			t.Fatal(err)
		}
		if (life.Holding != nil) != tc.held {
			t.Errorf("%s holds %+v; want held=%t", tc.issue, life.Holding, tc.held)
		}
		if tc.held && life.Holding != nil && (life.Holding.By != child || life.Holding.BySeq != childStop) {
			t.Errorf("%s holds %+v; want its independent Stop at %d", child, life.Holding, childStop)
		}
	}
}
