//go:build testhooks

package issuestate_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/issuestatetest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	controllerOfAnotherProject = "the controller of another project"
)

func managementWriters(t *testing.T, rig *testserver.LegionStatusRig) []apitest.ManagementWriter {
	t.Helper()
	return baseWriters(t, rig, false)
}

func baseWriters(t *testing.T, rig *testserver.LegionStatusRig, managingArchitect bool) []apitest.ManagementWriter {
	t.Helper()
	return []apitest.ManagementWriter{
		testserver.UnprovenArchitect(rig),
		{Name: "the proven managing architect", As: rig.ProvenSession(t, apitest.ChildStatusArchitect), Allowed: managingArchitect},
		{Name: "a person", As: rig.Credential(t, "a personal token holding person"), Allowed: true},
		{Name: "the project's controller", As: rig.ProvenSession(t, apitest.ChildStatusController), Allowed: true},
	}
}

func treeWriters(t *testing.T, rig *testserver.LegionStatusRig, managingArchitect bool) []apitest.ManagementWriter {
	t.Helper()
	return append(baseWriters(t, rig, managingArchitect),
		apitest.ManagementWriter{Name: "the proven architect of another tree", As: rig.ProvenSession(t, apitest.ArchitectOfAnotherTree)},
		apitest.ManagementWriter{Name: "a proven implementer published on the root, no architect", As: rig.ProvenSession(t, apitest.ImplementerOfTheRoot)},
		apitest.ManagementWriter{Name: "the proven holder of the child's task, by claim and works_step alone", As: rig.ProvenSession(t, apitest.TaskHolderOfTheChild)},
		apitest.ManagementWriter{Name: controllerOfAnotherProject, As: rig.BrokerCredential(t, controllerOfAnotherProject, func(answer *ciphertoken.Introspection) {
			answer.Session = apitest.ChildStatusController
			answer.Projects = []string{apitest.LegionOtherProject}
		})},
	)
}

var (
	twoTreesOfOneArchitect = apitest.TreeShape{Child: "in_progress", Whole: true, SharedArchitect: true}
)

type loadHold struct {
	holding atomic.Pointer[string]
	reached chan struct{}
	let     func()
}

func holdIssueLoad(t *testing.T, serving *testserver.TestServerOptions) *loadHold {
	t.Helper()
	release, let := apitest.HeldUntilReleased(t)
	hold := &loadHold{reached: make(chan struct{}), let: let}
	reach := sync.OnceFunc(func() { close(hold.reached) })
	serving.TestHooks = true
	serving.AfterIssueLoad = func(ctx context.Context, key string) {
		held := hold.holding.Load()
		if held == nil || *held != key || !hold.holding.CompareAndSwap(held, nil) {
			return
		}
		reach()
		select {
		case <-release:
		case <-ctx.Done():
		}
	}
	return hold
}

func (hold *loadHold) On(key string) { hold.holding.Store(&key) }

func awaitAnswerOrQueueBehindIssuePatch(t *testing.T, rig *testserver.LegionStatusRig, pid storetest.CurrentPID, what string, answered <-chan *httptest.ResponseRecorder) *httptest.ResponseRecorder {
	t.Helper()
	return testwait.UntilPolling(t, 5*time.Millisecond, what+" (what was last read)", func() (*httptest.ResponseRecorder, bool) {
		select {
		case answer := <-answered:
			return answer, true
		default:
		}
		var queued bool
		if err := rig.Database.Pool.QueryRow(t.Context(), `
			select exists (
				select 1 from pg_stat_activity a
				where a.datname = current_database() and a.application_name = $2 and a.pid = any(pg_blocking_pids($1::int))
			)`, int64(pid()), issuekit.IssuePatchApplicationName).Scan(&queued); err != nil {
			t.Fatalf("read what blocks backend %d: %v", pid(), err)
		}
		return nil, queued
	})
}

type managementSend func(t *testing.T, rig *testserver.LegionStatusRig, as apitest.LegionCredential, tree apitest.ManagedTree) *httptest.ResponseRecorder

type managementWrite struct {
	name  string
	shape apitest.TreeShape
	send  managementSend
	after func(t *testing.T, read testserver.RuleRig, tree apitest.ManagedTree)
}

type rigCase struct {
	name string
	run  func(t *testing.T, rig *testserver.LegionStatusRig)
}

func requireManagementWrites(t *testing.T, project testserver.ManagementProject, writers func(*testing.T, *testserver.LegionStatusRig) []apitest.ManagementWriter, writes []managementWrite, also ...rigCase) {
	t.Helper()
	t.Run(project.Name, func(t *testing.T) {
		t.Parallel()
		rig := testserver.ProvenSessionsRigOn(t, project.Serving)
		for _, extra := range also {
			t.Run(extra.name, func(t *testing.T) { extra.run(t, rig) })
		}
		each := writers(t, rig)
		for _, write := range writes {
			var unchanged *apitest.ManagedTree
			for _, writer := range each {
				t.Run(write.name+"/"+writer.Name, func(t *testing.T) {
					if unchanged == nil {
						made := rig.ManagedTree(t, write.shape)
						unchanged = &made
					}
					tree := *unchanged
					unchanged = nil
					before := issuestatetest.ChildStatusSnapshotOf(t, rig, tree.Keys()...)
					response := write.send(t, rig, writer.As, tree)
					if !writer.Allowed {
						issuestatetest.RequireChildStatusRefusal(t, response, "STATUS_WRITE_NOT_PERMITTED", "only a person or the project's controller")
						issuestatetest.RequireChildStatusUnchanged(t, rig, before, tree.Keys()...)
						unchanged = &tree
						return
					}
					apitest.RequireTaken(t, write.name+" by "+writer.Name, response, http.StatusOK)
					write.after(t, testserver.RuleRig{Database: rig.Database}, tree)
				})
			}
		}
	})
}

// managementWritesPart deals writes to parts of one case: part p of parts takes each write whose
// index leaves p-1 over parts. Each part calls requireManagementWrites with its writes alone, on rigs
// of its own, so the parts run beside each other. It refuses a part past the count and a count that
// leaves a part no write.
func managementWritesPart(t *testing.T, writes []managementWrite, part, parts int) []managementWrite {
	t.Helper()
	if part < 1 || part > parts || len(writes) < parts {
		t.Fatalf("part %d of %d parts of %d writes: want a part from 1 to the count, and a write for each part", part, parts, len(writes))
	}
	var dealt []managementWrite
	for index, write := range writes {
		if index%parts == part-1 {
			dealt = append(dealt, write)
		}
	}
	return dealt
}

// TestWithProvenSessionsOnlyAPersonOrTheControllerTakesALegionChildOffItsParent (R38, v-boundaries):
// in a project whose proven sessions are on, listed under the parent-status rule or not, and whatever
// the issue-create setting, an unproven session naming the managing architect on the shared token,
// the proven managing architect, the proven architect of another tree, a proven implementer
// published on the root (no architect role), the proven holder of the child's task (claim and
// works_step alone) and the controller of another project are each refused 403
// STATUS_WRITE_NOT_PERMITTED, changing no issue or event, when they clear a Legion child's parent
// on either PATCH route, or unlink the open children of a Legion root through either status-change
// route or the state PUT; a person and the project's proven controller make each write. The moves to
// another tree are a test of their own, since one test of both exceeds the 60-second case cap on a
// busy machine.
func TestWithProvenSessionsOnlyAPersonOrTheControllerTakesALegionChildOffItsParent(t *testing.T) {
	t.Parallel()
	clearParent := func(version string) managementSend {
		return func(t *testing.T, _ *testserver.LegionStatusRig, as apitest.LegionCredential, tree apitest.ManagedTree) *httptest.ResponseRecorder {
			return as.Send(t, http.MethodPatch, "/api/"+version+"/issues/"+tree.Child, map[string]any{"parent": nil})
		}
	}
	cleared := func(t *testing.T, read testserver.RuleRig, tree apitest.ManagedTree) {
		t.Helper()
		read.RequireIssue(t, tree.Child, "in_progress", "")
		read.RequireIssue(t, tree.Sibling, "todo", tree.Root)
	}
	unlinked := func(t *testing.T, read testserver.RuleRig, tree apitest.ManagedTree) {
		t.Helper()
		read.RequireIssue(t, tree.Child, "in_progress", "")
		read.RequireIssue(t, tree.Sibling, "todo", "")
		read.RequireIssue(t, tree.Root, "in_progress", "")
	}
	requireTreeExits(t, []managementWrite{
		{name: "clear on PATCH /api/v1", shape: apitest.WholeTree, send: clearParent("v1"), after: cleared},
		{name: "clear on PATCH /api/v2", shape: apitest.WholeTree, send: clearParent("v2"), after: cleared},
		{name: "unlink_children on POST /api/v1 status-change", shape: apitest.WholeTree, after: unlinked,
			send: func(t *testing.T, _ *testserver.LegionStatusRig, as apitest.LegionCredential, tree apitest.ManagedTree) *httptest.ResponseRecorder {
				return as.Send(t, http.MethodPost, apitest.LegionStatusChangePath(tree.Root), map[string]any{"status": "in_progress", "unlink_children": true})
			}},
		{name: "unlink_children on PATCH /api/v2", shape: apitest.WholeTree, after: unlinked,
			send: func(t *testing.T, _ *testserver.LegionStatusRig, as apitest.LegionCredential, tree apitest.ManagedTree) *httptest.ResponseRecorder {
				return as.Send(t, http.MethodPatch, "/api/v2/issues/"+tree.Root, map[string]any{"status": "in_progress", "unlink_children": true})
			}},
		{name: "unlink_children on PUT /api/v2 state", shape: apitest.WholeTree, after: unlinked,
			send: func(t *testing.T, _ *testserver.LegionStatusRig, as apitest.LegionCredential, tree apitest.ManagedTree) *httptest.ResponseRecorder {
				return as.Send(t, http.MethodPut, apitest.IssueStatePath(tree.Root), map[string]any{"state": "in_progress", "unlink_children": true})
			}},
	})
}

// TestWithProvenSessionsOnlyAPersonOrTheControllerMovesALegionChildToAnotherTree (R38,
// v-boundaries): the same writers are refused, and the same two allowed, when they move the child
// under the root of another Legion tree, or under the root of another tree the same architect
// manages.
func TestWithProvenSessionsOnlyAPersonOrTheControllerMovesALegionChildToAnotherTree(t *testing.T) {
	t.Parallel()
	away := func(version string) managementSend {
		return func(t *testing.T, _ *testserver.LegionStatusRig, as apitest.LegionCredential, tree apitest.ManagedTree) *httptest.ResponseRecorder {
			return as.Send(t, http.MethodPatch, "/api/"+version+"/issues/"+tree.Child, map[string]any{"parent": tree.Other})
		}
	}
	movedAway := func(t *testing.T, read testserver.RuleRig, tree apitest.ManagedTree) {
		t.Helper()
		read.RequireIssue(t, tree.Child, "in_progress", tree.Other)
	}
	requireTreeExits(t, []managementWrite{
		{name: "transfer away on PATCH /api/v1", shape: apitest.WholeTree, send: away("v1"), after: movedAway},
		{name: "transfer away on PATCH /api/v2", shape: apitest.WholeTree, send: away("v2"), after: movedAway},
		{name: "transfer to another tree of the same architect on PATCH /api/v2", shape: twoTreesOfOneArchitect, send: away("v2"), after: movedAway},
	})
}

func requireTreeExits(t *testing.T, writes []managementWrite) {
	t.Helper()
	projects := append(slices.Clone(testserver.ManagementProjects), testserver.ManagementProject{
		Name: "a project the parent-status rule does not list, with issue-create enforcement on", Serving: testserver.TestServerOptions{IssueCreateScope: true},
	})
	for _, project := range projects {
		requireManagementWrites(t, project, func(t *testing.T, rig *testserver.LegionStatusRig) []apitest.ManagementWriter {
			return treeWriters(t, rig, false)
		}, writes)
	}
}

func statusManagementWrites(shape apitest.TreeShape, what string, target func(apitest.ManagedTree) string, status string, after func(t *testing.T, read testserver.RuleRig, tree apitest.ManagedTree, route issuestatetest.ChildStatusRoute)) []managementWrite {
	writes := make([]managementWrite, 0, len(issuestatetest.ChildStatusRoutes))
	for _, route := range issuestatetest.ChildStatusRoutes {
		writes = append(writes, managementWrite{
			name:  status + " of " + what + " on the " + route.Name,
			shape: shape,
			send: func(t *testing.T, rig *testserver.LegionStatusRig, as apitest.LegionCredential, tree apitest.ManagedTree) *httptest.ResponseRecorder {
				return route.Write(t, rig, as, target(tree), status, false)
			},
			after: func(t *testing.T, read testserver.RuleRig, tree apitest.ManagedTree) { after(t, read, tree, route) },
		})
	}
	return writes
}

func childStatusRouteNamed(t *testing.T, name string) issuestatetest.ChildStatusRoute {
	t.Helper()
	for _, route := range issuestatetest.ChildStatusRoutes {
		if route.Name == name {
			return route
		}
	}
	t.Fatalf("no status route is named %q", name)
	return issuestatetest.ChildStatusRoute{}
}

// TestWithProvenSessionsOnlyAPersonOrTheControllerDefersALegionChild (R38, v-boundaries): in a
// project whose proven sessions are on, listed under the parent-status rule or not, an unproven
// session naming the managing architect on the shared token and the proven architect of the Legion
// root are each refused 403 STATUS_WRITE_NOT_PERMITTED, changing no issue or event, on every status
// route when they move a working Legion child to icebox or triage; a person and the project's proven
// controller make each move. The moves of a root are a test of their own, since one test of both
// exceeds the 60-second case cap on a busy machine.
func TestWithProvenSessionsOnlyAPersonOrTheControllerDefersALegionChild(t *testing.T) {
	t.Parallel()
	moved := func(status string) func(*testing.T, testserver.RuleRig, apitest.ManagedTree, issuestatetest.ChildStatusRoute) {
		return func(t *testing.T, read testserver.RuleRig, tree apitest.ManagedTree, _ issuestatetest.ChildStatusRoute) {
			t.Helper()
			read.RequireIssue(t, tree.Child, status, tree.Root)
			read.RequireIssue(t, tree.Root, "in_progress", "")
			read.RequireStatusRights(t, tree.Child)
		}
	}
	for _, project := range testserver.ManagementProjects {
		writes := statusManagementWrites(apitest.WorkingChild, "the working child", apitest.ManagedChild, "icebox", moved("icebox"))
		writes = append(writes, statusManagementWrites(apitest.WorkingChild, "the working child", apitest.ManagedChild, model.IssueStatusTriage, moved(model.IssueStatusTriage))...)
		requireManagementWrites(t, project, managementWriters, writes)
	}
}

// TestWithProvenSessionsOnlyAPersonOrTheControllerDefersALegionRoot (R38, v-boundaries): the same
// writers are refused, and the same two allowed, when they move the architect's own Legion root to
// triage or backlog on every status route.
func TestWithProvenSessionsOnlyAPersonOrTheControllerDefersALegionRoot(t *testing.T) {
	t.Parallel()
	moved := func(t *testing.T, read testserver.RuleRig, tree apitest.ManagedTree, _ issuestatetest.ChildStatusRoute) {
		t.Helper()
		read.RequireIssue(t, tree.Root, model.IssueStatusTriage, "")
		read.RequireStatusRights(t, tree.Root)
	}
	parked := func(t *testing.T, read testserver.RuleRig, tree apitest.ManagedTree, route issuestatetest.ChildStatusRoute) {
		t.Helper()
		read.RequireIssue(t, tree.Root, "backlog", "")
		child := "in_progress"
		if route.Cascade {
			child = "backlog"
		}
		read.RequireIssue(t, tree.Child, child, tree.Root)
	}
	for _, project := range testserver.ManagementProjects {
		writes := statusManagementWrites(apitest.RootOnly, "the root", apitest.ManagedRoot, model.IssueStatusTriage, moved)
		writes = append(writes, statusManagementWrites(apitest.WorkingChild, "the root", apitest.ManagedRoot, "backlog", parked)...)
		requireManagementWrites(t, project, managementWriters, writes)
	}
}

// TestWithProvenSessionsOnlyAPersonOrTheControllerMarksUnfinishedLegionWorkDone (R38, v-boundaries):
// in a project whose proven sessions are on, listed under the parent-status rule or not, an unproven
// session naming the managing architect on the shared token and the proven architect of the Legion
// root are each refused 403 STATUS_WRITE_NOT_PERMITTED, changing no issue or event, on every status
// route when they close a working Legion child or the architect's own working Legion root; a person
// and the project's proven controller close each. The daemon's own close of the working child on its
// marked write still writes.
func TestWithProvenSessionsOnlyAPersonOrTheControllerMarksUnfinishedLegionWorkDone(t *testing.T) {
	t.Parallel()
	closed := func(t *testing.T, read testserver.RuleRig, tree apitest.ManagedTree, _ issuestatetest.ChildStatusRoute) {
		t.Helper()
		read.RequireIssue(t, tree.Child, "done", tree.Root)
	}
	rootClosed := func(t *testing.T, read testserver.RuleRig, tree apitest.ManagedTree, _ issuestatetest.ChildStatusRoute) {
		t.Helper()
		read.RequireIssue(t, tree.Root, "done", "")
	}
	for _, project := range testserver.ManagementProjects {
		writes := statusManagementWrites(apitest.WorkingChild, "the working child", apitest.ManagedChild, "done", closed)
		writes = append(writes, statusManagementWrites(apitest.RootOnly, "the root", apitest.ManagedRoot, "done", rootClosed)...)
		requireManagementWrites(t, project, managementWriters, writes, rigCase{name: "the daemon's completion", run: func(t *testing.T, rig *testserver.LegionStatusRig) {
			tree := rig.ManagedTree(t, apitest.WorkingChild)
			marked := childStatusRouteNamed(t, "v2 marked write")
			apitest.RequireTaken(t, "the daemon closes the working child", marked.Write(t, rig, rig.Credential(t, apitest.LegionDaemonToken), tree.Child, "done", false), http.StatusOK)
			(testserver.RuleRig{Database: rig.Database}).RequireIssue(t, tree.Child, "done", tree.Root)
		}})
	}
}

// TestWithProvenSessionsOnlyAPersonOrTheControllerReopensAClosedLegionChildIntoAPark (R38): in a
// project whose proven sessions are on, listed under the parent-status rule or not, an unproven
// session naming the managing architect on the shared token and the proven managing architect are
// each refused 403 STATUS_WRITE_NOT_PERMITTED, changing no issue or event, when they move a closed
// Legion child to icebox or backlog; a person and the project's proven controller move it.
func TestWithProvenSessionsOnlyAPersonOrTheControllerReopensAClosedLegionChildIntoAPark(t *testing.T) {
	t.Parallel()
	reopened := func(status string) func(*testing.T, testserver.RuleRig, apitest.ManagedTree) {
		return func(t *testing.T, read testserver.RuleRig, tree apitest.ManagedTree) {
			t.Helper()
			read.RequireIssue(t, tree.Child, status, tree.Root)
		}
	}
	reopen := func(version, status string) managementWrite {
		return managementWrite{name: status + " of a closed child on PATCH /api/" + version, shape: apitest.ClosedChild, after: reopened(status),
			send: func(t *testing.T, _ *testserver.LegionStatusRig, as apitest.LegionCredential, tree apitest.ManagedTree) *httptest.ResponseRecorder {
				return as.Send(t, http.MethodPatch, "/api/"+version+"/issues/"+tree.Child, map[string]any{"status": status})
			}}
	}
	for _, project := range testserver.ManagementProjects {
		requireManagementWrites(t, project, managementWriters, []managementWrite{reopen("v1", "backlog"), reopen("v2", "icebox")})
	}
}

// TestWithProvenSessionsTheManagingArchitectParksItsWorkingChild (R35, and R38 names no backlog): in
// a project whose proven sessions are on and that the parent-status rule does not list, the proven
// managing architect moves its working child to backlog; the same move is refused 403
// STATUS_WRITE_NOT_PERMITTED, changing no issue or event, to an unproven session naming that
// architect on the shared token, to the proven architect of another Legion tree, to a proven
// implementer published on the root (no architect role), to the proven holder of the child's task
// (task custody alone) and to the controller of another project; a person and the project's proven
// controller make it.
func TestWithProvenSessionsTheManagingArchitectParksItsWorkingChild(t *testing.T) {
	t.Parallel()
	park := managementWrite{name: "backlog of the working child on PATCH /api/v2", shape: apitest.WholeTree,
		send: func(t *testing.T, _ *testserver.LegionStatusRig, as apitest.LegionCredential, tree apitest.ManagedTree) *httptest.ResponseRecorder {
			return as.Send(t, http.MethodPatch, "/api/v2/issues/"+tree.Child, map[string]any{"status": "backlog"})
		},
		after: func(t *testing.T, read testserver.RuleRig, tree apitest.ManagedTree) {
			t.Helper()
			read.RequireIssue(t, tree.Child, "backlog", tree.Root)
		}}
	requireManagementWrites(t, testserver.UnlistedProject, func(t *testing.T, rig *testserver.LegionStatusRig) []apitest.ManagementWriter {
		return treeWriters(t, rig, true)
	}, []managementWrite{park})
}

// TestWithProvenSessionsTheDaemonStillMakesTheControllersPark (R38: controllers keep their rights):
// the controller's and the operator's set_status reaches Dispatch as the project's daemon on PATCH
// /api/v1/issues/{key}. In a project whose proven sessions are on, the daemon's move of a working
// Legion root to icebox writes, listed under the parent-status rule or not, and so does its move to
// backlog in a project the rule does not list.
func TestWithProvenSessionsTheDaemonStillMakesTheControllersPark(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		project  testserver.ManagementProject
		statuses []string
	}{{testserver.ListedProject, []string{"icebox"}}, {testserver.UnlistedProject, []string{"icebox", "backlog"}}} {
		t.Run(row.project.Name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.ProvenSessionsRigOn(t, row.project.Serving)
			for _, status := range row.statuses {
				t.Run(status, func(t *testing.T) {
					tree := rig.ManagedTree(t, apitest.RootOnly)
					apitest.RequireTaken(t, "the daemon's "+status+" of the root", rig.Credential(t, apitest.LegionDaemonToken).Send(t, http.MethodPatch,
						"/api/v1/issues/"+tree.Root, map[string]any{"status": status}), http.StatusOK)
					(testserver.RuleRig{Database: rig.Database}).RequireIssue(t, tree.Root, status, "")
				})
			}
		})
	}
}

// TestWithProvenSessionsAManagingArchitectMovesWorkOnlyInsideItsOwnTree (R38, v-boundaries, the
// architect's exception granted only on proof): in a project whose proven sessions are on, listed
// under the parent-status rule or not, the proven managing architect moves its working child under
// another child of its own Legion root; the same move is refused 403 STATUS_WRITE_NOT_PERMITTED,
// changing no issue or event, to an unproven session naming that architect on the shared token, to
// the proven architect of another Legion tree, to a proven implementer published on the root, to the
// proven holder of the child's task and to the controller of another project; a person and the
// project's proven controller make it. The managing architect also takes an issue that is no Legion
// work under its tree.
func TestWithProvenSessionsAManagingArchitectMovesWorkOnlyInsideItsOwnTree(t *testing.T) {
	t.Parallel()
	inside := managementWrite{name: "a move under another child of the root on PATCH /api/v2", shape: apitest.WholeTree,
		send: func(t *testing.T, _ *testserver.LegionStatusRig, as apitest.LegionCredential, tree apitest.ManagedTree) *httptest.ResponseRecorder {
			return as.Send(t, http.MethodPatch, "/api/v2/issues/"+tree.Child, map[string]any{"parent": tree.Sibling})
		},
		after: func(t *testing.T, read testserver.RuleRig, tree apitest.ManagedTree) {
			t.Helper()
			read.RequireIssue(t, tree.Child, "in_progress", tree.Sibling)
		}}
	for _, project := range testserver.ManagementProjects {
		requireManagementWrites(t, project, func(t *testing.T, rig *testserver.LegionStatusRig) []apitest.ManagementWriter {
			return treeWriters(t, rig, true)
		}, []managementWrite{inside}, rigCase{name: "the managing architect takes work that is no Legion work", run: func(t *testing.T, rig *testserver.LegionStatusRig) {
			tree := rig.ManagedTree(t, apitest.WholeTree)
			outside := rig.Issue(t, nil, "", "todo")
			apitest.RequireTaken(t, "the architect's take of an issue that is no Legion work", rig.ProvenSession(t, apitest.ChildStatusArchitect).Send(t, http.MethodPatch,
				"/api/v2/issues/"+outside, map[string]any{"parent": tree.Sibling}), http.StatusOK)
			(testserver.RuleRig{Database: rig.Database}).RequireIssue(t, outside, "todo", tree.Sibling)
		}})
	}
}

// TestWithProvenSessionsAnArchitectsMoveHoldsItsTreeUntilItCommits (R38: custody at commit): in a
// project whose proven sessions are on and that the parent-status rule does not list, the managing
// architect's move of a grandchild under another child of its root is held once it has read the
// grandchild under its locks, and the daemon's publication of a new architect for the root is sent
// beside it on a backend of its own (oneConnectionHandler): that backend must queue behind the
// move's own transaction, and the publication must not answer, until the move is released. The
// move then commits on the architect's custody and the publication follows. The wait ends on the
// publication's answer, which fails the row, or on its backend queueing behind the move; no clock
// bounds it.
func TestWithProvenSessionsAnArchitectsMoveHoldsItsTreeUntilItCommits(t *testing.T) {
	t.Parallel()
	serving := testserver.UnlistedProject.Serving
	hold := holdIssueLoad(t, &serving)
	rig := testserver.ProvenSessionsRigOn(t, serving)
	root := rig.Issue(t, []string{"legion"}, "", "in_progress")
	rig.PublishRoles(t, root, testserver.ArchitectOf(apitest.ChildStatusArchitect))
	middle := rig.Issue(t, nil, root, "todo")
	grandchild := rig.Issue(t, nil, middle, "in_progress")
	sibling := rig.Issue(t, nil, root, "todo")
	architect := rig.ProvenSession(t, apitest.ChildStatusArchitect)
	publisher, pid := testserver.OneConnectionHandler(t, rig.Deps)
	caller := testserver.NewBrokerCaller(t)
	const daemonToken = "the-daemon-token-on-its-own-backend"
	rig.Broker.Says(daemonToken, testserver.LiveDaemonToken(caller.Jkt))
	var running sync.WaitGroup
	testcleanup.Add(t, func() {
		hold.let()
		running.Wait()
	})
	hold.On(grandchild)
	moved := make(chan *httptest.ResponseRecorder, 1)
	running.Go(func() {
		moved <- architect.Send(t, http.MethodPatch, "/api/v2/issues/"+grandchild, map[string]any{"parent": sibling})
	})
	testwait.Receive(t, "the architect's move to reach its hold, once it has read the grandchild under its locks", hold.reached)
	published := make(chan *httptest.ResponseRecorder, 1)
	running.Go(func() {
		response := httptest.NewRecorder()
		publisher.ServeHTTP(response, caller.Presenting(t, http.MethodPut, "/api/v2/issues/"+root+"/role-holder-set",
			daemonToken, map[string]any{"holders": []issues.IssueRoleHolderForTest{testserver.ArchitectOf("ses-new-managing-architect")}}))
		published <- response
	})
	early := awaitAnswerOrQueueBehindIssuePatch(t, rig, pid, "the publication's backend to queue behind the architect's move, or the publication to answer", published)
	if early != nil {
		t.Errorf("the publication of a new architect for %s answered %d before its backend queued behind the move, while the architect's move of %s was held after its locks: the move does not hold the root it takes its authority from",
			root, early.Code, grandchild)
	}
	hold.let()
	apitest.RequireTaken(t, "the architect's move inside its tree", testwait.Receive(t, "the architect's move to answer once released", moved), http.StatusOK)
	(testserver.RuleRig{Database: rig.Database}).RequireIssue(t, grandchild, "in_progress", sibling)
	second := early
	if second == nil {
		second = testwait.Receive(t, "the publication to answer once the move committed", published)
	}
	apitest.RequireTaken(t, "the publication of the new architect", second, http.StatusOK)
}

// TestWithProvenSessionsAClearKeepsTheParentItsCallerCannotSee (R38): a Legion child in a project whose
// proven sessions are on has its parent in a private project. A broker token naming only the child's
// project reads the child without its parent and cannot read the parent. Its parent clear on either PATCH
// route answers what the clear of a Legion issue with no parent answers, does not hold the parent's key,
// and leaves the child its parent. The clear of a parent that the caller sees is refused 403
// STATUS_WRITE_NOT_PERMITTED.
func TestWithProvenSessionsAClearKeepsTheParentItsCallerCannotSee(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	parent := rig.Issue(t, apitest.PrivateTestProject, "Private parent", nil)
	seen := rig.Issue(t, apitest.BrokerTestProject, "Public parent", nil)
	rig.MakePrivate(t)
	apitest.RequireTaken(t, "require proven sessions", rig.AsPerson(t, http.MethodPatch,
		"/api/v2/projects/"+apitest.BrokerTestProject, map[string]any{"proven_sessions": true}), http.StatusOK)
	if hidden := rig.Send(t, apitest.ScopedToken, http.MethodGet, "/api/v1/issues/"+parent, nil); hidden.Code == http.StatusOK {
		t.Fatalf("the scoped caller reads the private parent %s: %s", parent, hidden.Body)
	}
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			child := rig.Issue(t, apitest.BrokerTestProject, "Legion child "+version, map[string]any{"parent": parent, "labels": []string{"legion"}})
			root := rig.Issue(t, apitest.BrokerTestProject, "Legion root "+version, map[string]any{"labels": []string{"legion"}})
			read := rig.Send(t, apitest.ScopedToken, http.MethodGet, "/api/v1/issues/"+child, nil)
			apitest.RequireTaken(t, "the scoped caller reads the child", read, http.StatusOK)
			if got := apitest.DecodeBody[model.Issue](t, read); got.Parent != nil {
				t.Fatalf("the scoped caller reads %s's parent %s", child, *got.Parent)
			}
			clear := func(key string) *httptest.ResponseRecorder {
				return rig.Send(t, apitest.ScopedToken, http.MethodPatch, "/api/"+version+"/issues/"+key, map[string]any{"parent": nil})
			}
			response, ofRoot := clear(child), clear(root)
			if response.Code != http.StatusOK || ofRoot.Code != http.StatusOK || strings.Contains(response.Body.String(), parent) {
				t.Errorf("the clear of the child's parent: %d %s, want 200 with no word of %s, as an issue with no parent answers: %d %s",
					response.Code, response.Body, parent, ofRoot.Code, ofRoot.Body)
			}
			(testserver.RuleRig{Database: rig.Database}).RequireIssue(t, child, model.IssueStatusTriage, parent)
			below := rig.Issue(t, apitest.BrokerTestProject, "Legion child of a public issue "+version, map[string]any{"parent": seen, "labels": []string{"legion"}})
			apitest.RequireRefused(t, clear(below), http.StatusForbidden, "STATUS_WRITE_NOT_PERMITTED")
			(testserver.RuleRig{Database: rig.Database}).RequireIssue(t, below, model.IssueStatusTriage, seen)
		})
	}
}

// TestTurningOnProvenSessionsWaitsForAWriteJudgedWithProofOff (R38: the caller is judged at
// commit): in a project that the parent-status rule does not list and whose proven sessions are
// off, an unproven session naming the managing architect on the shared token clears a Legion
// child's parent and is held once it has read the child under its locks. A person's turn-on of
// proven sessions through the v2 project PATCH, sent on a backend of its own, must queue behind
// that transaction and not answer until the clear is released. (The turn-off test drives the v1
// route.) The clear then commits, the turn-on follows, and the same clear of
// a second child is refused 403 STATUS_WRITE_NOT_PERMITTED. The wait ends on the turn-on's answer,
// which fails the row, or on its backend queueing behind the clear; no clock bounds it.
func TestTurningOnProvenSessionsWaitsForAWriteJudgedWithProofOff(t *testing.T) {
	t.Parallel()
	serving := testserver.UnlistedProject.Serving
	serving.Settle = time.Hour
	hold := holdIssueLoad(t, &serving)
	rig := testserver.NewLegionStatusRigOn(t, serving)
	tree := rig.ManagedTree(t, apitest.WorkingChild)
	second := rig.ManagedTree(t, apitest.WorkingChild)
	shared := testserver.UnprovenArchitect(rig).As
	enabler, pid := testserver.OneConnectionHandler(t, rig.Deps)
	var running sync.WaitGroup
	testcleanup.Add(t, func() {
		hold.let()
		running.Wait()
	})
	hold.On(tree.Child)
	cleared := make(chan *httptest.ResponseRecorder, 1)
	running.Go(func() {
		cleared <- shared.Send(t, http.MethodPatch, "/api/v2/issues/"+tree.Child, map[string]any{"parent": nil})
	})
	testwait.Receive(t, "the clear to reach its hold, once it has read the child under its locks", hold.reached)
	enabled := make(chan *httptest.ResponseRecorder, 1)
	running.Go(func() {
		enabled <- apitest.DispatchRequest(t, enabler, http.MethodPatch, "/api/v2/projects/"+apitest.BrokerTestProject, map[string]any{"proven_sessions": true}, apitest.BrokerTestPerson)
	})
	early := awaitAnswerOrQueueBehindIssuePatch(t, rig, pid, "the turn-on's backend to queue behind the clear, or the turn-on to answer", enabled)
	if early != nil {
		t.Errorf("the turn-on of proven sessions answered %d before its backend queued behind the held clear of %s: a write judged with proof off can commit after proof is on",
			early.Code, tree.Child)
	}
	hold.let()
	apitest.RequireTaken(t, "the clear judged with proof off", testwait.Receive(t, "the clear to answer once released", cleared), http.StatusOK)
	(testserver.RuleRig{Database: rig.Database}).RequireIssue(t, tree.Child, "in_progress", "")
	turnedOn := early
	if turnedOn == nil {
		turnedOn = testwait.Receive(t, "the turn-on to answer once the clear committed", enabled)
	}
	apitest.RequireTaken(t, "the turn-on of proven sessions", turnedOn, http.StatusOK)
	before := issuestatetest.ChildStatusSnapshotOf(t, rig, second.Keys()...)
	issuestatetest.RequireChildStatusRefusal(t, shared.Send(t, http.MethodPatch, "/api/v2/issues/"+second.Child, map[string]any{"parent": nil}),
		"STATUS_WRITE_NOT_PERMITTED", "only a person or the project's controller")
	issuestatetest.RequireChildStatusUnchanged(t, rig, before, second.Keys()...)
}

// TestTurningOffProvenSessionsWaitsForAWriteJudgedWithProofOn (R38: one setting for the whole
// judgement): in a project that the parent-status rule does not list, the shared token publishes
// the managing architect on a Legion root while proven sessions are off, and a person then turns
// them on, so that holder is no longer eligible. The architect's park of its working child is held
// once it has read the child under its locks. A person's turn-off, sent on a backend of its own,
// must queue behind the park and not answer until it is released; the released park is judged with
// proof on, by the guard and by both role reads, and is refused 403 STATUS_WRITE_NOT_PERMITTED,
// changing nothing; then the turn-off answers. The wait ends on the turn-off's answer, which fails
// the row, or on its backend queueing behind the park; no clock bounds it.
func TestTurningOffProvenSessionsWaitsForAWriteJudgedWithProofOn(t *testing.T) {
	t.Parallel()
	serving := testserver.UnlistedProject.Serving
	serving.Settle = time.Hour
	hold := holdIssueLoad(t, &serving)
	rig := testserver.NewLegionStatusRigOn(t, serving)
	root := rig.Issue(t, []string{"legion"}, "", "in_progress")
	child := rig.Issue(t, nil, root, "in_progress")
	apitest.RequireTaken(t, "the shared token publishes the architect while proven sessions are off", rig.Credential(t, apitest.LegionSharedToken).Send(t, http.MethodPut,
		"/api/v2/issues/"+root+"/role-holder-session-set", map[string]any{
			"actor": apitest.DaemonSessionOf(apitest.BrokerTestProject), "holders": []legionkit.IssueRoleHolderSetEntryForTest{{Role: "architect", Session: apitest.ChildStatusArchitect}},
		}), http.StatusOK)
	project := "/api/v2/projects/" + apitest.BrokerTestProject
	apitest.RequireTaken(t, "turn proven sessions on", rig.AsPerson(t, http.MethodPatch, project, map[string]any{"proven_sessions": true}), http.StatusOK)
	architect := rig.ProvenSession(t, apitest.ChildStatusArchitect)
	disabler, pid := testserver.OneConnectionHandler(t, rig.Deps)
	var running sync.WaitGroup
	testcleanup.Add(t, func() {
		hold.let()
		running.Wait()
	})
	before := issuestatetest.ChildStatusSnapshotOf(t, rig, root, child)
	hold.On(child)
	parked := make(chan *httptest.ResponseRecorder, 1)
	running.Go(func() {
		parked <- architect.Send(t, http.MethodPatch, "/api/v2/issues/"+child, map[string]any{"status": "backlog"})
	})
	testwait.Receive(t, "the park to reach its hold, once it has read the child under its locks", hold.reached)
	disabled := make(chan *httptest.ResponseRecorder, 1)
	running.Go(func() {
		disabled <- apitest.DispatchRequest(t, disabler, http.MethodPatch, project, map[string]any{"proven_sessions": false}, apitest.BrokerTestPerson)
	})
	early := awaitAnswerOrQueueBehindIssuePatch(t, rig, pid, "the turn-off's backend to queue behind the park, or the turn-off to answer", disabled)
	if early != nil {
		t.Errorf("the turn-off of proven sessions answered %d before its backend queued behind the held park of %s", early.Code, child)
	}
	hold.let()
	issuestatetest.RequireChildStatusRefusal(t, testwait.Receive(t, "the park to answer once released", parked), "STATUS_WRITE_NOT_PERMITTED", "only a person or the project's controller")
	issuestatetest.RequireChildStatusUnchanged(t, rig, before, root, child)
	turnedOff := early
	if turnedOff == nil {
		turnedOff = testwait.Receive(t, "the turn-off to answer once the park was refused", disabled)
	}
	apitest.RequireTaken(t, "the turn-off of proven sessions", turnedOff, http.StatusOK)
}

func TestAWriteThatWaitedIsJudgedByTheProvenSessionsSettingThatItFindsThen(t *testing.T) {
	t.Parallel()
	setting := "/api/v1/projects/" + apitest.BrokerTestProject + "/proven-sessions"
	for _, test := range []struct {
		name   string
		before bool
		method string
	}{{"turned on during the wait", false, http.MethodPut}, {"turned off during the wait", true, http.MethodDelete}} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			serving := testserver.UnlistedProject.Serving
			serving.Settle = time.Hour
			rig := testserver.NewLegionStatusRigOn(t, serving)
			tree := rig.ManagedTree(t, apitest.WorkingChild)
			shared := testserver.UnprovenArchitect(rig).As
			handler, _ := testserver.OneConnectionHandler(t, *api.ServerDepsForTest(rig.Served))
			elsewhere := &testserver.BrokerTokenRig{Handler: handler}
			if test.before {
				apitest.RequireTaken(t, "turn proven sessions on", rig.AsPerson(t, http.MethodPut, setting, map[string]any{}), http.StatusOK)
			}
			held, err := rig.Database.Pool.BeginInTurn(testwait.Context(t), func(ctx context.Context, tx pgx.Tx) error {
				return store.LockOwner(ctx, tx, store.IssueOwner(tree.Child))
			})
			if err != nil {
				t.Fatalf("hold the issue: %v", err)
			}
			release := sync.OnceFunc(func() { _ = held.Rollback(context.Background()) })
			testcleanup.Add(t, release)
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				answered <- shared.Send(t, http.MethodPatch, "/api/v2/issues/"+tree.Child, map[string]any{"parent": nil})
			}()
			if response, early := storetest.AwaitWriterInMemory(t, rig.Database, "the clear of the child's parent", answered); early {
				t.Fatalf("the clear answered while its issue was busy: %d %s", response.Code, response.Body)
			}
			var body any
			if !test.before {
				body = map[string]any{}
			}
			apitest.RequireTaken(t, "the change of proven sessions in another process", elsewhere.AsPerson(t, test.method, setting, body), http.StatusOK)
			release()
			response := testwait.Receive(t, "the clear to answer once its issue is free", answered)
			if test.before {
				apitest.RequireTaken(t, "the clear without proof", response, http.StatusOK)
			} else {
				issuestatetest.RequireChildStatusRefusal(t, response, "STATUS_WRITE_NOT_PERMITTED", "only a person or the project's controller")
			}
		})
	}
}

// TestAHeldStatusWriteLeavesIssueCreatesInItsProjectFree (R38's setting lock is its own key): in a
// project that the parent-status rule does not list and whose proven sessions are off, a person's
// write of the status that a Legion child already has is held once it has read the child under its
// locks; a change of the status takes the project's owner lock for the delivery order. A person's
// issue create in the same project, sent on a backend of its own, must answer while the write is
// held: the write's lock on the proven-sessions setting is not the project's owner lock, which the
// create takes for its number. The wait ends on the create's answer or on its backend queueing
// behind the write, which fails the row; no clock bounds it.
func TestAHeldStatusWriteLeavesIssueCreatesInItsProjectFree(t *testing.T) {
	t.Parallel()
	serving := testserver.UnlistedProject.Serving
	serving.Settle = time.Hour
	hold := holdIssueLoad(t, &serving)
	rig := testserver.NewLegionStatusRigOn(t, serving)
	tree := rig.ManagedTree(t, apitest.WorkingChild)
	creator, pid := testserver.OneConnectionHandler(t, rig.Deps)
	var running sync.WaitGroup
	testcleanup.Add(t, func() {
		hold.let()
		running.Wait()
	})
	hold.On(tree.Child)
	written := make(chan *httptest.ResponseRecorder, 1)
	running.Go(func() {
		written <- rig.Credential(t, "a personal token holding person").Send(t, http.MethodPatch, "/api/v2/issues/"+tree.Child, map[string]any{"status": "in_progress"})
	})
	testwait.Receive(t, "the status write to reach its hold, once it has read the child under its locks", hold.reached)
	created := make(chan *httptest.ResponseRecorder, 1)
	running.Go(func() {
		created <- apitest.DispatchRequest(t, creator, http.MethodPost, "/api/v1/issues", map[string]any{"project": apitest.BrokerTestProject, "title": "Created beside a held status write", "force": true}, apitest.BrokerTestPerson)
	})
	answer := awaitAnswerOrQueueBehindIssuePatch(t, rig, pid, "the create to answer, or its backend to queue behind the held status write", created)
	if answer == nil {
		t.Errorf("the issue create queued behind the held status write of %s: a status write holds the project's owner lock", tree.Child)
	} else {
		apitest.RequireTaken(t, "the create beside a held status write", answer, http.StatusCreated)
	}
	hold.let()
	apitest.RequireTaken(t, "the held status write", testwait.Receive(t, "the status write to answer once released", written), http.StatusOK)
	if answer == nil {
		apitest.RequireTaken(t, "the create once the status write committed", testwait.Receive(t, "the create to answer", created), http.StatusCreated)
	}
}

// TestAWriteReadsTheProvenSessionsSettingBeforeItReservesAGitHubLink (R38: no write takes the
// proven-sessions setting after another lock): while a turn-on or turn-off of a project's proven
// sessions holds the setting, a PATCH that changes an issue's status and links a GitHub issue waits
// on the setting before it takes that link's reservation, so an import or a link write of the same
// GitHub number does not queue behind the setting's writer. The test holds the setting as a turn-on
// does (lockProvenSessions), sends the PATCH, and once the PATCH waits on the setting asks a third
// transaction to take the link's reservation without waiting. It first shows that the reservation
// it asks for is the one lockGitHubIssueLinks takes, so a changed reservation key cannot pass it.
// The wait ends on the PATCH waiting on the setting, or on its answer, which fails the test; no
// clock bounds it.
func TestAWriteReadsTheProvenSessionsSettingBeforeItReservesAGitHubLink(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	const project, link = "FIRST", "https://github.com/acme/widgets/issues/700"
	issue := apitest.CreateListedIssues(t, handler, project, 1)[0]
	github, ok := issuekit.GithubLinkFormsForTest(link)
	if !ok {
		t.Fatalf("githubLinkForms(%q) names no GitHub issue", link)
	}
	reservable := func() bool {
		t.Helper()
		tx, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		var reserved bool
		if err := tx.QueryRow(t.Context(), `select pg_try_advisory_xact_lock(hashtextextended('external-link:' || $1, 0))`, issuekit.GithubExternalLinkLockKeyForTest(&github)).Scan(&reserved); err != nil {
			t.Fatal(err)
		}
		return reserved
	}
	holder, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
	if err := issuekit.LockGitHubIssueLinksForTest(t.Context(), holder, []string{issuekit.GithubExternalLinkLockKeyForTest(&github)}); err != nil {
		t.Fatal(err)
	}
	if reservable() {
		t.Fatalf("a transaction reserved %s while lockGitHubIssueLinks held it: the reservation this test asks for is not the server's", issuekit.GithubExternalLinkLockKeyForTest(&github))
	}
	if err := holder.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !reservable() {
		t.Fatalf("no transaction could reserve %s while nothing held it", issuekit.GithubExternalLinkLockKeyForTest(&github))
	}

	setting, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { _ = setting.Rollback(context.Background()) })
	if err := access.LockProvenSessionsForTest(t.Context(), setting, project); err != nil {
		t.Fatal(err)
	}
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{
			"status": "in_progress", "external_links": []map[string]string{{"url": link}},
		}, "alice")
	}()
	apitest.WaitForLockWait(t, database, "%dispatch-proven-sessions%", answered)
	if !reservable() {
		t.Errorf("the PATCH of %s held the reservation of %s while it waited on the proven-sessions setting of %s: it reserved the GitHub link before it read the setting",
			issue, issuekit.GithubExternalLinkLockKeyForTest(&github), project)
	}
	if err := setting.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	answer := apitest.AwaitResponse(t, answered)
	if answer.Code != http.StatusOK {
		t.Fatalf("the PATCH of %s once the setting was released: %d %s, want 200", issue, answer.Code, answer.Body.String())
	}
	written := apitest.DecodeBody[model.Issue](t, answer)
	if written.Status != "in_progress" || !slices.ContainsFunc(written.ExternalLinks, func(held model.ExternalLink) bool { return held.URL == link }) {
		t.Errorf("the PATCH of %s wrote status %q and links %v, want in_progress and %s", issue, written.Status, written.ExternalLinks, link)
	}
}

func TestParentlessRootDisplayStagesOnOrdinaryPatch(t *testing.T) {
	t.Parallel()
	const (
		rootArchitect = "ses-display-root-architect"
		rootWorker    = "ses-display-root-worker"
		manager       = "ses-display-other-tree-manager"
		unrelated     = "ses-display-unrelated-architect"
	)
	for _, project := range []struct {
		name    string
		project testserver.ManagementProject
	}{{"listed", testserver.ListedProject}, {"unlisted", testserver.UnlistedProject}} {
		t.Run(project.name, func(t *testing.T) {
			t.Parallel()
			serving := project.project.Serving
			serving.Settle = time.Hour
			rig := testserver.NewLegionStatusRigOn(t, serving)
			architect := rig.ProvenSession(t, rootArchitect)
			worker := rig.ProvenSession(t, rootWorker)
			managerActor := rig.ProvenSession(t, manager)
			unrelatedActor := rig.ProvenSession(t, unrelated)
			daemon := rig.Credential(t, apitest.LegionDaemonToken)
			person := rig.Credential(t, apitest.LegionBrowserSignIn)
			spoof := apitest.LegionCredential{Send: rig.Bearer("agent-token",
				map[string]any{"kind": "session", "id": rootArchitect, "proven": true})}
			architectEvent := model.Actor{Kind: "session", ID: rootArchitect, Proven: true}
			workerEvent := model.Actor{Kind: "session", ID: rootWorker, Proven: true}
			daemonEvent := model.Actor{Kind: "session", ID: "legion-daemon:" + apitest.BrokerTestProject, Proven: true}

			t.Run("legacy-publication", func(t *testing.T) {
				legacyDaemon := rig.Credential(t, "the shared token naming the daemon's session")
				for _, route := range issuestatetest.ChildStatusRoutes[:2] {
					for _, stage := range []string{"testing", "needs_review"} {
						t.Run(route.Version+"/"+stage, func(t *testing.T) {
							root := rig.Issue(t, []string{"legion"}, "", "in_progress")
							holders := []issues.IssueRoleHolderForTest{testserver.ArchitectOf(rootArchitect)}
							apitest.RequireTaken(t, "publish the architect while proven sessions are off", legacyDaemon.Send(t, http.MethodPut,
								"/api/v2/issues/"+root+"/role-holder-set", map[string]any{"holders": holders}), http.StatusOK)
							requireDisplayHolder(t, rig, root, rootArchitect, "architect", false)
							requireRootDisplayRefused(t, rig, root, route, architect, stage)

							rig.PublishRoles(t, root, holders...)
							requireDisplayHolder(t, rig, root, rootArchitect, "architect", true)
							seq := apitest.IssueLastSeq(t, rig.Database, root)
							apitest.RequireTaken(t, "the daemon republishes the architect's authority", route.Write(t, rig, architect, root, stage, false), http.StatusOK)
							requireRootDisplayPatchRecord(t, rig, root, seq, stage, "status", stage, architectEvent)
						})
					}
				}
			})

			apitest.RequireTaken(t, "require proven sessions", person.Send(t, http.MethodPatch,
				"/api/v2/projects/"+apitest.BrokerTestProject, map[string]any{"proven_sessions": true}), http.StatusOK)
			otherTree := rig.Issue(t, []string{"legion"}, "", "in_progress")
			rig.PublishRoles(t, otherTree, testserver.ArchitectOf(manager))
			requireDisplayHolder(t, rig, otherTree, manager, "architect", true)
			rig.Issue(t, nil, otherTree, "triage")
			unrelatedTree := rig.Issue(t, []string{"legion"}, "", "in_progress")
			rig.PublishRoles(t, unrelatedTree, testserver.ArchitectOf(unrelated))
			requireDisplayHolder(t, rig, unrelatedTree, unrelated, "architect", true)

			for _, route := range issuestatetest.ChildStatusRoutes[:2] {
				t.Run(route.Version, func(t *testing.T) {
					for _, stage := range []string{"testing", "needs_review"} {
						t.Run(stage, func(t *testing.T) {
							newRoot := func(t *testing.T) string {
								t.Helper()
								root := rig.Issue(t, []string{"Legion"}, "", "in_progress")
								rig.PublishRoles(t, root, testserver.ArchitectOf(rootArchitect), issues.IssueRoleHolderForTest{Role: "implementer", Session: rootWorker})
								requireDisplayHolder(t, rig, root, rootArchitect, "architect", true)
								requireDisplayHolder(t, rig, root, rootWorker, "implementer", true)
								return root
							}
							for _, caller := range []struct {
								name string
								as   apitest.LegionCredential
							}{
								{"worker-on-root", worker},
								{"manager-of-another-tree", managerActor},
								{"unrelated-architect", unrelatedActor},
								{"person", person},
								{"shared-token-spoof", spoof},
							} {
								t.Run(caller.name, func(t *testing.T) {
									requireRootDisplayRefused(t, rig, newRoot(t), route, caller.as, stage)
								})
							}
							for _, plan := range []struct {
								name  string
								tasks []map[string]any
								held  bool
								taken bool
							}{
								{"no-plan", nil, false, true},
								{"plan-of-steps", []map[string]any{{"id": "default", "steps": []string{"implement"}}}, false, true},
								{"plan-of-steps-whose-plan-task-is-held", []map[string]any{{"id": "default", "steps": []string{"implement"}}}, true, false},
								{"plan-of-tasks", []map[string]any{{"id": "work", "role": "implementer"}}, false, false},
							} {
								t.Run("project-daemon/"+plan.name, func(t *testing.T) {
									root := newRoot(t)
									if plan.tasks != nil {
										apitest.RequireTaken(t, "the daemon selects the "+plan.name, daemon.Send(t, http.MethodPut,
											"/api/"+route.Version+"/issues/"+root+"/plans/"+uuid.NewString(),
											map[string]any{"source": "default", "generation": 1, "tasks": plan.tasks}), http.StatusOK)
									}
									if plan.held {
										workflow := "/api/v2/issues/" + root
										read := apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the plan's custody",
											daemon.Send(t, http.MethodGet, workflow+"/workflow", nil), http.StatusOK))
										apitest.RequireTaken(t, "the daemon takes the plan task", daemon.Send(t, http.MethodPost, workflow+"/tasks/@plan/take",
											apitest.TakeTaskBody(uuid.NewString(), uuid.NewString(), read.PlanCustody.ReadinessRevision)), http.StatusOK)
									}
									if !plan.taken {
										requireRootDisplayRefused(t, rig, root, route, daemon, stage)
										return
									}
									seq := apitest.IssueLastSeq(t, rig.Database, root)
									apitest.RequireTaken(t, "the project's daemon sets "+stage, route.Write(t, rig, daemon, root, stage, false), http.StatusOK)
									requireRootDisplayPatchRecord(t, rig, root, seq, stage, "status", stage, daemonEvent)
								})
							}
							t.Run("root-architect", func(t *testing.T) {
								root := newRoot(t)
								seq := apitest.IssueLastSeq(t, rig.Database, root)
								apitest.RequireTaken(t, "the root architect sets "+stage, route.Write(t, rig, architect, root, stage, false), http.StatusOK)
								requireRootDisplayPatchRecord(t, rig, root, seq, stage, "status", stage, architectEvent)

								const title = "A worker edits a displayed root"
								seq = apitest.IssueLastSeq(t, rig.Database, root)
								apitest.RequireTaken(t, "a worker can edit the title during "+stage, worker.Send(t, http.MethodPatch,
									"/api/"+route.Version+"/issues/"+root, map[string]any{"title": title}), http.StatusOK)
								requireRootDisplayPatchRecord(t, rig, root, seq, stage, "title", title, workerEvent)
							})
							t.Run("non-legion", func(t *testing.T) {
								issue := rig.Issue(t, nil, "", "in_progress")
								seq := apitest.IssueLastSeq(t, rig.Database, issue)
								apitest.RequireTaken(t, "a worker sets "+stage+" on a non-Legion issue", route.Write(t, rig, worker, issue, stage, false), http.StatusOK)
								requireRootDisplayPatchRecord(t, rig, issue, seq, stage, "status", stage, workerEvent)
							})
						})
					}
					t.Run("in_progress", func(t *testing.T) {
						for _, transition := range []struct {
							name, from string
							as         apitest.LegionCredential
							actor      model.Actor
						}{
							{"worker", "triage", worker, workerEvent},
							{"project-daemon", "todo", daemon, daemonEvent},
						} {
							t.Run(transition.name, func(t *testing.T) {
								root := rig.Issue(t, []string{"legion"}, "", transition.from)
								seq := apitest.IssueLastSeq(t, rig.Database, root)
								apitest.RequireTaken(t, "a permitted writer moves the root into progress",
									route.Write(t, rig, transition.as, root, "in_progress", false), http.StatusOK)
								requireRootDisplayPatchRecord(t, rig, root, seq, "in_progress", "status", "in_progress", transition.actor)
							})
						}
					})
				})
			}
		})
	}
}

func requireDisplayHolder(t *testing.T, rig *testserver.LegionStatusRig, issue, session, role string, proven bool) {
	t.Helper()
	var got string
	var proof bool
	err := rig.Database.Pool.QueryRow(t.Context(), `select role, daemon_proven from issue_role_session_holders
		where issue_key = $1 and session = $2`, issue, session).Scan(&got, &proof)
	if err != nil || got != role || proof != proven {
		t.Fatalf("%s holds %q on %s with daemon proof %t, err=%v; want %q with proof %t", session, got, issue, proof, err, role, proven)
	}
}

func requireRootDisplayRefused(t *testing.T, rig *testserver.LegionStatusRig, root string, route issuestatetest.ChildStatusRoute, as apitest.LegionCredential, stage string) {
	t.Helper()
	before := issuestatetest.ChildStatusSnapshotOf(t, rig, root)
	issuestatetest.RequireChildStatusRefusal(t, route.Write(t, rig, as, root, stage, false), "STATUS_WRITE_NOT_PERMITTED", "only the issue architect")
	issuestatetest.RequireChildStatusUnchanged(t, rig, before, root)
}

func requireRootDisplayPatchRecord(t *testing.T, rig *testserver.LegionStatusRig, root string, seq int, status, field, value string, actor model.Actor) {
	t.Helper()
	var gotStatus, gotValue, eventType, eventStatus, eventValue, statusRole string
	var gotSeq int
	var gotActor model.Actor
	var changed bool
	err := rig.Database.Pool.QueryRow(t.Context(), `
		select i.status, i.last_seq, to_jsonb(i)->>$2::text, e.type, e.payload->>'status', e.payload->>$2::text,
			e.payload->'changed' ? $2::text, e.actor->>'kind', e.actor->>'id',
			coalesce((e.actor->>'proven')::boolean, false), coalesce(e.payload->>'status_role', '')
		from issues i join events e on e.issue_key = i.key and e.seq = i.last_seq
		where i.key = $1 and i.parent_key is null
	`, root, field).Scan(&gotStatus, &gotSeq, &gotValue, &eventType, &eventStatus, &eventValue,
		&changed, &gotActor.Kind, &gotActor.ID, &gotActor.Proven, &statusRole)
	if err != nil {
		t.Fatalf("read committed root %s and its last event: %v", root, err)
	}
	if gotStatus != status || gotSeq != seq+1 || gotValue != value || eventType != "issue.updated" ||
		eventStatus != status || eventValue != value || !changed || statusRole != "" ||
		gotActor.Kind != actor.Kind || gotActor.ID != actor.ID || gotActor.Proven != actor.Proven {
		t.Fatalf("%s after %d: row %s at %d, %s=%q; event %s %s %s=%q changed=%t actor=%+v status_role=%q; want %s at %d, %s=%q by %+v",
			root, seq, gotStatus, gotSeq, field, gotValue, eventType, eventStatus, field, eventValue, changed, gotActor, statusRole,
			status, seq+1, field, value, actor)
	}
}
