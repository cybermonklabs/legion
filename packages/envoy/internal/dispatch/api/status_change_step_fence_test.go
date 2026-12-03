package api

import (
	"context"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
)

// TestRecoveredUnlinkOnlyChangesTheParent checks the recovered step's write shape.
func TestRecoveredUnlinkOnlyChangesTheParent(t *testing.T) {
	point := statusChangeRecovery{Plan: []statusChangePlanRead{{Key: "TEST-2", Option: optionUnlinkChildren, LastSeq: 3}}}
	steps, err := point.remainingSteps(t.Context(), nil, statusChangeRead{}, statusChange{status: "backlog"}, access.Credential{}, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(steps) != 1 || !steps[0].reparent || steps[0].statusAfter != nil {
		t.Fatalf("recovered unlink must carry only a parent write: %+v", steps)
	}
}

// TestStatusChangeStepFence refuses foreign writes on a later step of a cascade.
func TestStatusChangeStepFence(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		second func(string, map[string]any) ruleWrite
		v2     bool
	}{
		{name: "status_change", second: statusChangeOf},
		{name: "person_patch", second: patchOf, v2: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newStatusChangeRig(t, true)
			named := rig.file(t, "Parent to park", "in_progress", "")
			parent := rig.file(t, "Parent of the two steps", "in_progress", named)
			first := rig.file(t, "Grandchild parked before the refusal", "todo", parent)
			target := rig.file(t, "Grandchild another writer moves", "todo", parent)
			seq := issueLastSeq(t, rig.database, first)
			states := rig.statesOf(t, named, parent, first, target)
			started := lastEventID(t, rig.database)
			interleaved := false
			rig.afterStep(t, func(_ context.Context, step int) {
				if step != 0 || interleaved {
					return
				}
				interleaved = true // The second status-change call uses the same hook.
				moved := rig.send(t, tc.second(target, map[string]any{"status": "testing"}))
				if moved.Code != http.StatusOK {
					t.Fatalf("second write: %d %s", moved.Code, moved.Body.String())
				}
			})

			body := map[string]any{"status": "backlog", "include_children": true}
			write := statusChangeOf(named, body)
			if tc.v2 {
				body["expected_sequence"] = issueLastSeq(t, rig.database, named)
				write = ruleWrite{method: http.MethodPatch, path: "/api/v2/issues/" + named, body: body}
			}
			response := rig.send(t, write)
			rig.requireIssue(t, target, "testing", parent)
			requireStatusChange(t, write.String(), response, http.StatusConflict,
				wantIssueChanged(target, wantChange{first, "backlog", parent, seq, seq + 2}))
			rig.requireIssue(t, first, "backlog", parent)
			rig.requireIssue(t, parent, "in_progress", named)
			rig.requireIssue(t, named, "in_progress", "")
			requireEachWriteKeepsTheRule(t, rig.database, started, states)
		})
	}
}

// TestStatusChangeStepFenceOnTakeover keeps the original plan's fences after takeover.
func TestStatusChangeStepFenceOnTakeover(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		patch map[string]any
	}{
		{name: "own_child_status"},
		{name: "foreign_status", patch: map[string]any{"status": "testing"}},
		{name: "foreign_detach", patch: map[string]any{"parent": nil}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newRepeatRig(t)
			named := rig.file(t, "Parent to park", "in_progress", "")
			child := rig.file(t, "Child to park", "in_progress", named)
			grandchild := rig.file(t, "Grandchild parked before takeover", "todo", child)
			seq := rig.seqs(t, named, child, grandchild)
			write := statusChangeOf(named, map[string]any{"status": "backlog", "include_children": true})
			const key = "step-fence-takeover"
			resume := rig.stopAfterStep(t, write, key, 0)
			rig.lapse(t, key)
			first := wantChange{grandchild, "backlog", child, seq[grandchild], seq[grandchild] + 2}

			if tc.patch == nil {
				// The grandchild's write appended child.status on the child. Its id is in the
				// recovery point, so it must not stop the next step.
				last := wantChange{named, "backlog", "", seq[named] + 1, seq[named] + 2}
				requireStatusChange(t, write.String(), rig.keyedStatusChange(t, write, key), http.StatusOK,
					wantAnswer(last, first, wantChange{child, "backlog", named, seq[child] + 1, seq[child] + 3}, last))
			} else {
				moved := rig.send(t, patchOf(child, tc.patch))
				if moved.Code != http.StatusOK {
					t.Fatalf("second write: %d %s", moved.Code, moved.Body.String())
				}
				before := lastEventID(t, rig.database)
				requireStatusChange(t, write.String(), rig.keyedStatusChange(t, write, key), http.StatusConflict,
					wantIssueChanged(child, first))
				if after := lastEventID(t, rig.database); before != after {
					t.Errorf("refused takeover appended events: last id %d, was %d", after, before)
				}
			}
			if stopped := resume(); stopped.Code != http.StatusConflict {
				t.Errorf("original holder: %d %s, want 409", stopped.Code, stopped.Body.String())
			}
		})
	}
}
