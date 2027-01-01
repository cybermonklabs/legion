//go:build testhooks

package rest_test

import (
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

type managementWriter struct {
	name string
	as   apitest.LegionCredential
}

type takenIn int

const (
	takenNowhere takenIn = iota
	takenUnlisted
	takenEverywhere
)

type managementWrite struct {
	name              string
	shape             apitest.TreeShape
	issue             func(apitest.ManagedTree) string
	body              func(apitest.ManagedTree) map[string]any
	architect, daemon takenIn
}

// TestAWriteOfLegionWorkIsTakenFromSomeWritersAlone: with a project's proven sessions on, a move to
// triage, icebox, backlog or done of Legion work, or of its new parent, is taken from a person and
// the project's controller, and refused to a session with no role over that work. The managing
// architect and the project's daemon may make some of these writes, the daemon fewer of them in a
// project that the parent-status rule lists.
func TestAWriteOfLegionWorkIsTakenFromSomeWritersAlone(t *testing.T) {
	t.Parallel()
	moves := func(status string) func(apitest.ManagedTree) map[string]any {
		return func(apitest.ManagedTree) map[string]any { return map[string]any{"status": status} }
	}
	noParent := func(apitest.ManagedTree) map[string]any { return map[string]any{"parent": nil} }
	underSibling := func(tree apitest.ManagedTree) map[string]any { return map[string]any{"parent": tree.Sibling} }
	underOther := func(tree apitest.ManagedTree) map[string]any { return map[string]any{"parent": tree.Other} }
	closing := func(apitest.ManagedTree) map[string]any {
		return map[string]any{"status": "done", "include_children": true}
	}
	unlinking := func(apitest.ManagedTree) map[string]any {
		return map[string]any{"status": "in_progress", "unlink_children": true}
	}
	child, root := apitest.ManagedChild, apitest.ManagedRoot
	writes := []managementWrite{
		{"triage of the child", apitest.WorkingChild, child, moves("triage"), takenNowhere, takenUnlisted},
		{"icebox of the child", apitest.WorkingChild, child, moves("icebox"), takenNowhere, takenUnlisted},
		{"backlog of the child", apitest.WorkingChild, child, moves("backlog"), takenEverywhere, takenUnlisted},
		{"done of the child", apitest.WorkingChild, child, moves("done"), takenNowhere, takenEverywhere},
		{"icebox of the closed child", apitest.ClosedChild, child, moves("icebox"), takenNowhere, takenUnlisted},
		{"triage of the root", apitest.RootOnly, root, moves("triage"), takenNowhere, takenEverywhere},
		{"backlog of the root", apitest.RootOnly, root, moves("backlog"), takenNowhere, takenUnlisted},
		{"done of the root", apitest.RootOnly, root, moves("done"), takenNowhere, takenEverywhere},
		{"no parent", apitest.WorkingChild, child, noParent, takenNowhere, takenNowhere},
		{"a parent in its own tree", apitest.WholeTree, child, underSibling, takenEverywhere, takenNowhere},
		{"a parent in another tree", apitest.WholeTree, child, underOther, takenNowhere, takenNowhere},
		{"done of the root and its children", apitest.WorkingChild, root, closing, takenNowhere, takenEverywhere},
		{"no parent for the root's children", apitest.WorkingChild, root, unlinking, takenNowhere, takenNowhere},
	}
	for _, project := range testserver.ManagementProjects {
		t.Run(project.Name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.ProvenSessionsRigOn(t, project.Serving)
			architect := managementWriter{"the managing architect", rig.ProvenSession(t, apitest.ChildStatusArchitect)}
			daemon := managementWriter{"the project's daemon", rig.Credential(t, apitest.LegionDaemonToken)}
			controller := managementWriter{"the project's controller", rig.ProvenSession(t, apitest.ChildStatusController)}
			person := managementWriter{"a person", rig.Credential(t, "a personal token holding person")}
			plain := managementWriter{"a plain session", rig.Credential(t, apitest.LegionSharedToken)}
			unproven := managementWriter{"an unproven session naming the architect", testserver.UnprovenArchitect(rig).As}
			other := managementWriter{"the architect of another tree", rig.ProvenSession(t, apitest.ArchitectOfAnotherTree)}
			for _, write := range writes {
				t.Run(write.name, func(t *testing.T) {
					var tree apitest.ManagedTree
					for _, row := range []struct {
						writer managementWriter
						taken  takenIn
					}{
						{plain, takenNowhere}, {unproven, takenNowhere}, {other, takenNowhere},
						{architect, write.architect}, {daemon, write.daemon},
						{controller, takenEverywhere}, {person, takenEverywhere},
					} {
						if tree.Root == "" {
							tree = rig.ManagedTree(t, write.shape)
						}
						want := apitest.CallRefused("STATUS_WRITE_NOT_PERMITTED")
						if row.taken == takenEverywhere || row.taken == takenUnlisted && project.Name == testserver.UnlistedProject.Name {
							want = apitest.CallTaken()
						}
						call := updateIssueAs(t, row.writer, write.issue(tree), write.body(tree))
						apitest.RequireCall(t, row.writer.name, call, want)
						if call.Status == http.StatusOK {
							tree = apitest.ManagedTree{}
						}
					}
				})
			}
		})
	}
}

func updateIssueAs(t *testing.T, writer managementWriter, key string, body map[string]any) apitest.CallResult {
	t.Helper()
	path := "/api/v2/issues/" + key
	answered := writer.as.Send(t, http.MethodPatch, path, body)
	return apitest.CallResult{Status: answered.Code, Code: apitest.GateRefusalOf(answered).Code, Body: answered.Body.String(), Method: http.MethodPatch, Path: path}
}

// TestAFoldOfAChild: a close that folds a child into another issue. The rows of one list share a
// tree, so those after a taken fold send it again.
func TestAFoldOfAChild(t *testing.T) {
	t.Parallel()
	rig := testserver.ProvenSessionsRigOn(t, testserver.ListedProject.Serving)
	const hiddenProject = "FOLDHID"
	apitest.RequireTaken(t, "create the project the architect may not read", rig.AsPerson(t, http.MethodPost, "/api/v1/projects",
		map[string]any{"key": hiddenProject, "name": "Hidden"}), http.StatusCreated)
	filed := rig.AsPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{"project": hiddenProject, "title": "Hidden carrier", "force": true})
	apitest.RequireTaken(t, "file the carrier the architect may not read", filed, http.StatusCreated)
	hidden := apitest.DecodeBody[model.Issue](t, filed).Key
	by := model.Actor{Kind: "user", ID: apitest.BrokerTestPerson}
	apitest.AccessWrite(t, rig.Deps.Store, "make "+hiddenProject+" private", func(tx pgx.Tx) error {
		if _, _, err := access.SetOwner(t.Context(), tx, rig.Deps.Events, hiddenProject, apitest.BrokerTestPerson, by); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(t.Context(), tx, rig.Deps.Events, hiddenProject, model.ProjectPrivate, by)
		return err
	})

	architect := managementWriter{"the parent's architect", rig.ProvenSession(t, apitest.ChildStatusArchitect)}
	person := managementWriter{"a person", rig.Credential(t, "a personal token holding person")}
	other := managementWriter{"the architect of another tree", rig.ProvenSession(t, apitest.ArchitectOfAnotherTree)}
	type fold struct {
		name    string
		writer  managementWriter
		change  map[string]any
		without string
		closed  bool
		want    apitest.CallWant
	}
	for _, folds := range [][]fold{
		{{name: "by a person", writer: person, want: apitest.CallRefused("STATUS_WRITE_NOT_PERMITTED")}},
		{{name: "by the architect of another tree", writer: other, want: apitest.CallRefused("STATUS_WRITE_NOT_PERMITTED")}},
		{{name: "into an issue the architect may not read", writer: architect, change: map[string]any{"folded_into": hidden}, want: apitest.CallRefused("INVALID_ISSUE")}},
		{{name: "into an issue nobody filed", writer: architect, change: map[string]any{"folded_into": apitest.BrokerTestProject + "-99999"}, want: apitest.CallRefused("INVALID_ISSUE")}},
		{{name: "with a blank reason", writer: architect, change: map[string]any{"fold_reason": "  "}, want: apitest.CallRefused("INVALID_ISSUE")}},
		{{name: "beside another edit", writer: architect, change: map[string]any{"title": "Renamed by the fold"}, want: apitest.CallRefused("INVALID_ISSUE")}},
		{{name: "with no sequence", writer: architect, without: "expected_sequence", want: apitest.CallAnswers(http.StatusBadRequest, "INVALID_ISSUE")}},
		{{name: "at an older sequence", writer: architect, change: map[string]any{"expected_sequence": 1}, want: apitest.CallRefused("ISSUE_CHANGED")}},
		{{name: "of a child that an ordinary close ended", writer: architect, closed: true, want: apitest.CallRefused("ISSUE_CLOSED")}},
		{
			{name: "by the parent's architect", writer: architect, want: apitest.CallTaken()},
			{name: "sent again", writer: architect, want: apitest.CallTaken()},
			{name: "sent again for another reason", writer: architect, change: map[string]any{"fold_reason": "A different reason."}, want: apitest.CallRefused("ISSUE_CLOSED")},
			{name: "sent again at another sequence", writer: architect, change: map[string]any{"expected_sequence": 1}, want: apitest.CallRefused("ISSUE_CHANGED")},
			{name: "sent again by a person", writer: person, want: apitest.CallRefused("ISSUE_CLOSED")},
		},
	} {
		tree := rig.ManagedTree(t, apitest.WholeTree)
		testserver.SettlePendingDocuments(t, rig.Database, rig.Served)
		if folds[0].closed {
			testserver.SetChildStatusAsPerson(t, rig, tree.Child, "done")
		}
		sequence := apitest.IssueLastSeq(t, rig.Database, tree.Child)
		for _, each := range folds {
			t.Run(each.name, func(t *testing.T) {
				body := mergeMap(map[string]any{
					"status": "done", "folded_into": tree.Sibling, "fold_reason": "The sibling carries the rest of the work.", "expected_sequence": sequence,
				}, each.change)
				delete(body, each.without)
				apitest.RequireCall(t, each.name, updateIssueAs(t, each.writer, tree.Child, body), each.want)
			})
		}
	}
}

// TestAResumeOfAParkedChild: the architect who parked a child may not resume it while an issue that
// the child waits for is open, and may once that issue is done.
func TestAResumeOfAParkedChild(t *testing.T) {
	t.Parallel()
	for _, project := range testserver.ManagementProjects {
		t.Run(project.Name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.ProvenSessionsRigOn(t, project.Serving)
			architect := managementWriter{"the managing architect", rig.ProvenSession(t, apitest.ChildStatusArchitect)}
			child := rig.ManagedTree(t, apitest.WorkingChild).Child
			blocker := rig.Issue(t, nil, "", "in_progress")
			apitest.RequireTaken(t, "the architect parks its child", architect.as.Send(t, http.MethodPatch, "/api/v2/issues/"+child,
				map[string]any{"status": "backlog"}), http.StatusOK)
			apitest.RequireTaken(t, "a person makes the parked child wait", rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+child,
				map[string]any{"blocked_by": []string{blocker}}), http.StatusOK)
			for _, want := range []apitest.CallWant{apitest.CallRefused("STATUS_WRITE_NOT_PERMITTED"), apitest.CallTaken()} {
				if want.Taken {
					testserver.SetChildStatusAsPerson(t, rig, blocker, "done")
				}
				apitest.RequireCall(t, architect.name, updateIssueAs(t, architect, child, map[string]any{"status": "todo"}), want)
			}
		})
	}
}

// TestAReopenOfACancelledChild: only a person or the project's controller reopens a
// child that a fold cancelled, also where the parent-status rule does not list the project.
func TestAReopenOfACancelledChild(t *testing.T) {
	t.Parallel()
	rig := testserver.ProvenSessionsRigOn(t, testserver.UnlistedProject.Serving)
	architect := managementWriter{"the parent's architect", rig.ProvenSession(t, apitest.ChildStatusArchitect)}
	person := managementWriter{"a person", rig.Credential(t, "a personal token holding person")}
	tree := rig.ManagedTree(t, apitest.WholeTree)
	apitest.RequireTaken(t, "the architect folds the child", architect.as.Send(t, http.MethodPatch, "/api/v2/issues/"+tree.Child, map[string]any{
		"status": "done", "folded_into": tree.Sibling, "fold_reason": "The sibling carries the rest of the work.",
		"expected_sequence": apitest.IssueLastSeq(t, rig.Database, tree.Child),
	}), http.StatusOK)
	for _, row := range []struct {
		writer managementWriter
		want   apitest.CallWant
	}{{architect, apitest.CallRefused("STATUS_WRITE_NOT_PERMITTED")}, {person, apitest.CallTaken()}} {
		apitest.RequireCall(t, row.writer.name, updateIssueAs(t, row.writer, tree.Child, map[string]any{"status": "in_progress"}), row.want)
	}
}
