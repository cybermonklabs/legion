//go:build testhooks

// Package reopentrees holds the issue trees of TestAnAgentsReopenOfAClosedChildIsRefused (package
// issues_test) and the fixture of them that a Bazel action builds once.
//
// The case has 80 rows, and each row reopens the closed child of a tree of its own: 180 creates
// and 260 status writes in all, which took 28 of the case's 34 seconds. The action
// (//bazel/postgres:dispatch_reopen_snapshot) files every tree through the API, with the requests
// the case made and in its order (Build, BuildFixture), then copies that database into a template
// of the server's snapshot (TemplateName) and writes every row of it to a file (RowsEnv). Each run
// clones the template (Restore), holds the clone to that file, every table and every column
// (RequireRowsAsWritten), files one tree of each kind through the live API and holds it to its
// restored counterpart (RequireLiveTreesAsRestored), and then sends each row's reopen and reads the
// child back through the live API, as before.
package reopentrees

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// UnlistedProject is the project the parent-status rule does not list. It is the issues tests'
// ruleUnlistedProject.
const UnlistedProject = "OTHR"

// Projects are the projects the case's trees are filed in, in the order the case made them.
var Projects = []string{apitest.RuleProject, UnlistedProject}

// Tree is one kind of tree: the project of its parent and of its child, the status its parent
// ends at, and whether an agent's reopen of its closed child is refused.
type Tree struct {
	Name, ParentProject, ChildProject, ParentStatus string
	Refused                                         bool
}

// Trees are the case's four kinds of tree, in its order.
var Trees = []Tree{
	{"listed child of an open parent", apitest.RuleProject, apitest.RuleProject, "in_progress", true},
	{"listed child of a closed parent", apitest.RuleProject, apitest.RuleProject, "done", true},
	{"unlisted child below a closed listed ancestor", apitest.RuleProject, UnlistedProject, "done", true},
	{"entirely unlisted tree", UnlistedProject, UnlistedProject, "done", false},
}

// Door is one route of a reopen.
type Door struct {
	Name, Method, Version, Suffix string
	IncludeChildren               bool
}

// PlainPatch is whether the door is a PATCH of the issue alone, with no cascade.
func (door Door) PlainPatch() bool {
	return door.Method == http.MethodPatch && door.Suffix == "" && !door.IncludeChildren
}

// Doors are the case's six routes of a reopen, in its order.
var Doors = []Door{
	{Name: "v1 patch", Method: http.MethodPatch, Version: "v1"},
	{Name: "v2 patch", Method: http.MethodPatch, Version: "v2"},
	{Name: "v1 marked write", Method: http.MethodPost, Version: "v1", Suffix: "/status-writes"},
	{Name: "v2 marked write", Method: http.MethodPost, Version: "v2", Suffix: "/status-writes"},
	{Name: "v1 status change", Method: http.MethodPost, Version: "v1", Suffix: "/status-change"},
	{Name: "v2 cascade", Method: http.MethodPatch, Version: "v2", IncludeChildren: true},
}

// Writer is one writer of a reopen, by the name the case gives it: whether it is a person, and
// whether the case sends it through the plain PATCH doors alone.
type Writer struct {
	Name           string
	Person         bool
	PlainPatchOnly bool
}

// Writers are the case's four writers, in its order.
var Writers = []Writer{
	{Name: "agent"},
	{Name: "person's pod"},
	{Name: "person-scoped token", Person: true},
	{Name: "personal token", Person: true, PlainPatchOnly: true},
}

// Row is one row of the case: one writer's reopen of one kind of tree through one door.
type Row struct {
	Tree   Tree
	Door   Door
	Writer Writer
}

// Label is the case's label of the row, which begins the title of each issue of its tree.
func (row Row) Label() string {
	return row.Door.Name + " " + row.Writer.Name + " " + row.Tree.Name
}

// Rows are the case's 80 rows, in the order it runs them: by tree, then door, then writer, with
// each plain-PATCH-only writer at the plain PATCH doors alone.
func Rows() []Row {
	var rows []Row
	for _, tree := range Trees {
		for _, door := range Doors {
			for _, writer := range Writers {
				if writer.PlainPatchOnly && !door.PlainPatch() {
					continue
				}
				rows = append(rows, Row{Tree: tree, Door: door, Writer: writer})
			}
		}
	}
	return rows
}

// Keys are the keys of one tree. Middle is empty for a tree of one project, whose child is the
// parent's own.
type Keys struct {
	Parent, Middle, Child string
}

// Under is the issue the child is filed under: the middle where the tree has one, else the parent.
func (keys Keys) Under() string {
	if keys.Middle != "" {
		return keys.Middle
	}
	return keys.Parent
}

// Serving is the case's server, on database: the parent-status rule on for apitest.RuleProject and
// a held document clock, as the case serves it. The store is the test's, so the server's document
// service leaves the settlements it owes at its end, as a server on a database of its own setup
// does (testserver's buildTestServer).
func Serving(database *store.Store) testserver.TestServerOptions {
	serving := testserver.TestServerOptions{DocumentClock: clocktest.Held(), Store: database}
	serving.ParentStatusRuleProjects = []string{apitest.RuleProject}
	serving.LeavesOwedSettlements = true
	return serving
}

// CreateProjects creates the case's projects through the API, in its order.
func CreateProjects(t *testing.T, handler http.Handler) {
	t.Helper()
	for _, project := range Projects {
		apitest.CreateTestProject(t, handler, project)
	}
}

// Build files one tree of kind tree through the API, its issues' titles beginning with label, with
// the requests the case made for each row: the parent in progress, a middle in progress in the
// child's project where the parent's project is another, the child done, then the middle done
// and the parent done where the tree closes it. Each is filed with force and its status set by a
// person (testserver.RuleRig's FileIn, apitest.SetIssueStatus).
func Build(t *testing.T, issues testserver.RuleRig, label string, tree Tree) Keys {
	t.Helper()
	keys := Keys{Parent: issues.FileIn(t, tree.ParentProject, label+" parent", "in_progress", "")}
	if tree.ParentProject != tree.ChildProject {
		keys.Middle = issues.FileIn(t, tree.ChildProject, label+" middle", "in_progress", keys.Parent)
	}
	keys.Child = issues.FileIn(t, tree.ChildProject, label+" child", "done", keys.Under())
	if keys.Middle != "" {
		apitest.SetIssueStatus(t, issues.Handler, keys.Middle, "done")
	}
	if tree.ParentStatus == "done" {
		apitest.SetIssueStatus(t, issues.Handler, keys.Parent, "done")
	}
	return keys
}
