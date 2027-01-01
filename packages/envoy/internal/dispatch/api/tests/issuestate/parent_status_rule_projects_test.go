//go:build testhooks

package issuestate_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

func TestTheRuleHoldsOnlyInTheProjectsItLists(t *testing.T) {
	t.Parallel()
	rig := newListedRuleRig(t)
	for _, writer := range ruleStatusWriters {
		t.Run(writer.name, func(t *testing.T) {
			t.Parallel()
			listedParent := rig.FileIn(t, apitest.RuleProject, writer.name+": a listed project's parent", "in_progress", "")
			listedChild := rig.FileIn(t, apitest.RuleProject, writer.name+": its open child", "todo", listedParent)
			closing := writer.write(listedParent, "done")
			requireRefusedByTheRule(t, closing, rig.Send(t, closing))
			rig.RequireIssue(t, listedParent, "in_progress", "")
			rig.RequireIssue(t, listedChild, "todo", listedParent)

			unlistedParent := rig.FileIn(t, ruleUnlistedProject, writer.name+": an unlisted project's parent", "in_progress", "")
			unlistedChild := rig.FileIn(t, ruleUnlistedProject, writer.name+": its open child", "todo", unlistedParent)
			closing = writer.write(unlistedParent, "done")
			requireTakenByTheRule(t, closing, rig.Send(t, closing))
			rig.RequireIssue(t, unlistedParent, "done", "")
			rig.RequireIssue(t, unlistedChild, "todo", unlistedParent)
		})
	}
}

func TestAListedParentCannotCloseOverAnOpenUnlistedChild(t *testing.T) {
	t.Parallel()
	rig := newListedRuleRig(t)
	parent := rig.FileIn(t, apitest.RuleProject, "Listed parent over an unlisted open child", "in_progress", "")
	child := rig.FileIn(t, ruleUnlistedProject, "Unlisted open child", "todo", parent)
	closing := apitest.PatchOf(parent, map[string]any{"status": "done"})
	requireRefusedByTheRule(t, closing, rig.Send(t, closing))
	rig.RequireIssue(t, parent, "in_progress", "")
	rig.RequireIssue(t, child, "todo", parent)
}

func TestAnUnlistedChildsReopenMovesItsClosedListedParent(t *testing.T) {
	t.Parallel()
	rig := newListedRuleRig(t)
	parent := rig.FileIn(t, apitest.RuleProject, "Closed listed parent", "in_progress", "")
	child := rig.FileIn(t, ruleUnlistedProject, "Closed unlisted child", "done", parent)
	apitest.SetIssueStatus(t, rig.Handler, parent, "done")
	reopen := apitest.PatchOf(child, map[string]any{"status": "todo"})
	requireTakenByTheRule(t, reopen, rig.Send(t, reopen))
	rig.RequireIssue(t, child, "todo", parent)
	rig.RequireIssue(t, parent, "in_progress", "")
}

func TestACreateUnderAClosedListedParentRefusesAnUnlistedChild(t *testing.T) {
	t.Parallel()
	rig := newListedRuleRig(t)
	parent := rig.FileIn(t, apitest.RuleProject, "Closed listed parent of no new child", "done", "")
	write := apitest.RuleWrite{Method: http.MethodPost, Path: "/api/v1/issues", Body: map[string]any{"project": ruleUnlistedProject, "title": "Unlisted child filed under it", "parent": parent, "force": true}}
	requireRefusedByTheRule(t, write, rig.Send(t, write))
	rig.RequireIssue(t, parent, "done", "")
}

func TestAMoveUnderAClosedListedParentRefusesAnOpenUnlistedChild(t *testing.T) {
	t.Parallel()
	rig := newListedRuleRig(t)
	parent := rig.FileIn(t, apitest.RuleProject, "Closed listed parent of no moved child", "done", "")
	moved := rig.FileIn(t, ruleUnlistedProject, "Unlisted open issue kept off it", "todo", "")
	write := apitest.PatchOf(moved, map[string]any{"parent": parent})
	requireRefusedByTheRule(t, write, rig.Send(t, write))
	rig.RequireIssue(t, moved, "todo", "")
	rig.RequireIssue(t, parent, "done", "")
}

func TestAnUnlistedParentCanCloseOverAnOpenListedChild(t *testing.T) {
	t.Parallel()
	rig := newListedRuleRig(t)
	parent := rig.FileIn(t, ruleUnlistedProject, "Unlisted parent over a listed open child", "in_progress", "")
	child := rig.FileIn(t, apitest.RuleProject, "Listed open child", "todo", parent)
	closing := apitest.PatchOf(parent, map[string]any{"status": "done"})
	requireTakenByTheRule(t, closing, rig.Send(t, closing))
	rig.RequireIssue(t, parent, "done", "")
	rig.RequireIssue(t, child, "todo", parent)
}

func TestAListedChildsReopenLeavesItsUnlistedParentClosed(t *testing.T) {
	t.Parallel()
	rig := newListedRuleRig(t)
	parent := rig.FileIn(t, ruleUnlistedProject, "Closed unlisted parent", "in_progress", "")
	child := rig.FileIn(t, apitest.RuleProject, "Closed listed child", "done", parent)
	apitest.SetIssueStatus(t, rig.Handler, parent, "done")
	reopen := apitest.PatchOf(child, map[string]any{"status": "todo"})
	requireTakenByTheRule(t, reopen, rig.Send(t, reopen))
	rig.RequireIssue(t, child, "todo", parent)
	rig.RequireIssue(t, parent, "done", "")
}

func TestACreateUnderAClosedUnlistedParentTakesAListedChild(t *testing.T) {
	t.Parallel()
	rig := newListedRuleRig(t)
	parent := rig.FileIn(t, ruleUnlistedProject, "Closed unlisted parent of a new child", "done", "")
	write := apitest.RuleWrite{Method: http.MethodPost, Path: "/api/v1/issues", Body: map[string]any{"project": apitest.RuleProject, "title": "Listed child filed under it", "parent": parent, "force": true}}
	requireTakenByTheRule(t, write, rig.Send(t, write))
	rig.RequireIssue(t, parent, "done", "")
}

func TestAMoveUnderAClosedUnlistedParentTakesAnOpenListedChild(t *testing.T) {
	t.Parallel()
	rig := newListedRuleRig(t)
	parent := rig.FileIn(t, ruleUnlistedProject, "Closed unlisted parent of a moved child", "done", "")
	moved := rig.FileIn(t, apitest.RuleProject, "Listed open issue moved under it", "todo", "")
	write := apitest.PatchOf(moved, map[string]any{"parent": parent})
	requireTakenByTheRule(t, write, rig.Send(t, write))
	rig.RequireIssue(t, moved, "todo", parent)
	rig.RequireIssue(t, parent, "done", "")
}

func TestACreateOrMoveUnderAClosedParentIsRefusedWhileAListedClosedIssueAboveWouldGainAnOpenOne(t *testing.T) {
	t.Parallel()
	rig := newListedRuleRig(t)
	for _, row := range []struct {
		name, project string
		move          bool
	}{
		{"create listed child", apitest.RuleProject, false},
		{"create unlisted child", ruleUnlistedProject, false},
		{"move listed child", apitest.RuleProject, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			grandparent := rig.FileIn(t, apitest.RuleProject, row.name+": listed grandparent", "in_progress", "")
			parent := rig.FileIn(t, ruleUnlistedProject, row.name+": closed unlisted parent", "done", grandparent)
			apitest.SetIssueStatus(t, rig.Handler, grandparent, "done")
			if row.move {
				moved := rig.FileIn(t, row.project, "Listed open issue kept off the closed parent", "todo", "")
				write := apitest.PatchOf(moved, map[string]any{"parent": parent})
				requireRefusedByTheRule(t, write, rig.Send(t, write))
				rig.RequireIssue(t, moved, "todo", "")
			} else {
				write := apitest.RuleWrite{Method: http.MethodPost, Path: "/api/v1/issues", Body: map[string]any{"project": row.project, "title": row.name, "parent": parent, "force": true}}
				requireRefusedByTheRule(t, write, rig.Send(t, write))
			}
			rig.RequireIssue(t, grandparent, "done", "")
			rig.RequireIssue(t, parent, "done", grandparent)
			var children int
			if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from issues where parent_key = $1`, parent).Scan(&children); err != nil || children != 0 {
				t.Errorf("the refused write left %d issues under %s (%v), want none", children, parent, err)
			}
		})
	}
}

func TestAStatusChangeThatReopensNamesTheClosedIssuesItMoves(t *testing.T) {
	t.Parallel()
	rig := testserver.NewRuleRig(t, true)
	top := rig.File(t, "Closed top", "in_progress", "")
	upper := rig.File(t, "Closed upper issue", "in_progress", top)
	leaf := rig.File(t, "Closed leaf", "done", upper)
	apitest.SetIssueStatus(t, rig.Handler, upper, "done")
	apitest.SetIssueStatus(t, rig.Handler, top, "done")
	want := []string{leaf + " todo", upper + " in_progress", top + " in_progress"}
	changed := func(t *testing.T, label string, response *httptest.ResponseRecorder) []string {
		t.Helper()
		if response.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%.400s, want 200", label, response.Code, response.Body.String())
		}
		var answer struct {
			Changed []struct{ Key, Status string } `json:"changed"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
			t.Fatalf("%s: decode %s: %v", label, response.Body.String(), err)
		}
		got := make([]string, 0, len(answer.Changed))
		for _, entry := range answer.Changed {
			got = append(got, entry.Key+" "+entry.Status)
		}
		return got
	}
	path := "/api/v1/issues/" + leaf + "/status-change"
	if got := changed(t, "the dry run", apitest.DispatchRequest(t, rig.Handler, http.MethodPost, path, map[string]any{"status": "todo", "dry_run": true}, "alice")); !slices.Equal(got, want) {
		t.Errorf("the dry run lists %q, want %q", got, want)
	}
	rig.RequireIssue(t, top, "done", "")
	const key = "reopen-under-closed-issues"
	first := changed(t, "the call", apitest.KeyedRequest(t, rig.Handler, http.MethodPost, path, map[string]any{"status": "todo"}, "alice", key))
	if !slices.Equal(first, want) {
		t.Errorf("the call's answer lists %q, want %q", first, want)
	}
	rig.RequireIssue(t, upper, "in_progress", top)
	rig.RequireIssue(t, top, "in_progress", "")
	if again := changed(t, "the repeat", apitest.KeyedRequest(t, rig.Handler, http.MethodPost, path, map[string]any{"status": "todo"}, "alice", key)); !slices.Equal(again, first) {
		t.Errorf("the repeat under the same key lists %q, want the first answer's %q", again, first)
	}
}
