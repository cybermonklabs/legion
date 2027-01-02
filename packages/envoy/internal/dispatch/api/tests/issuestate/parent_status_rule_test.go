//go:build testhooks

package issuestate_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestEveryStatusFallsInOneGroup: statusGroup gives each status the group of its row in the table
// below, and no group to a string that is not a status.
func TestEveryStatusFallsInOneGroup(t *testing.T) {
	t.Parallel()
	groups := map[string]core.GroupForTest{
		"triage":       core.GroupNotStartedForTest,
		"icebox":       core.GroupNotStartedForTest,
		"backlog":      core.GroupNotStartedForTest,
		"todo":         core.GroupInWorkForTest,
		"in_progress":  core.GroupInWorkForTest,
		"testing":      core.GroupInWorkForTest,
		"needs_review": core.GroupInWorkForTest,
		"retro":        core.GroupInWorkForTest,
		"done":         core.GroupDoneForTest,
	}
	for _, status := range slices.Sorted(maps.Keys(groups)) {
		if got, want := core.StatusGroupForTest(status), groups[status]; got != want {
			t.Errorf("statusGroup(%q) = %q, want %q", status, got, want)
		}
	}
	if got := core.StatusGroupForTest("closed"); got != "" {
		t.Errorf(`statusGroup("closed") = %q, want no group for a string that is not a status`, got)
	}
}

type ruleHolder struct {
	key, title, status, relation, sentence string
}

type ruleBreach struct {
	name string
	seed func(t *testing.T, rig testserver.RuleRig) (apitest.RuleWrite, []ruleHolder)
}

var parentDoneBreaches = []ruleBreach{
	{"a root closed over its child in todo", func(t *testing.T, rig testserver.RuleRig) (apitest.RuleWrite, []ruleHolder) {
		root := rig.File(t, "Root over a todo child", "in_progress", "")
		child := rig.File(t, "Todo child", "todo", root)
		return apitest.PatchOf(root, map[string]any{"status": "done"}), []ruleHolder{
			{child, "Todo child", "todo", "child", child + " (todo) is a child of " + root + " and is not done"},
		}
	}},
	{"a root closed over its child in work, which has an open child", func(t *testing.T, rig testserver.RuleRig) (apitest.RuleWrite, []ruleHolder) {
		root := rig.File(t, "Root of three levels", "in_progress", "")
		middle := rig.File(t, "Middle in work", "in_progress", root)
		rig.File(t, "Leaf in todo", "todo", middle)
		return apitest.PatchOf(root, map[string]any{"status": "done"}), []ruleHolder{
			{middle, "Middle in work", "in_progress", "child", middle + " (in_progress) is a child of " + root + " and is not done"},
		}
	}},
	{"a middle issue closed over its open child", func(t *testing.T, rig testserver.RuleRig) (apitest.RuleWrite, []ruleHolder) {
		root := rig.File(t, "Root of an open middle", "in_progress", "")
		middle := rig.File(t, "Middle over a backlog leaf", "in_progress", root)
		leaf := rig.File(t, "Backlog leaf", "backlog", middle)
		return apitest.PatchOf(middle, map[string]any{"status": "done"}), []ruleHolder{
			{leaf, "Backlog leaf", "backlog", "child", leaf + " (backlog) is a child of " + middle + " and is not done"},
		}
	}},
	{"a parent closed over a child in work and a child on the backlog", func(t *testing.T, rig testserver.RuleRig) (apitest.RuleWrite, []ruleHolder) {
		parent := rig.File(t, "Parent of two open children", "in_progress", "")
		working := rig.File(t, "Child in work", "in_progress", parent)
		waiting := rig.File(t, "Child on the backlog", "backlog", parent)
		return apitest.PatchOf(parent, map[string]any{"status": "done"}), []ruleHolder{
			{working, "Child in work", "in_progress", "child", working + " (in_progress) is a child of " + parent + " and is not done"},
			{waiting, "Child on the backlog", "backlog", "child", waiting + " (backlog) is a child of " + parent + " and is not done"},
		}
	}},
	{"a listed parent closed over its open child of an unlisted project", func(t *testing.T, rig testserver.RuleRig) (apitest.RuleWrite, []ruleHolder) {
		parent := rig.File(t, "Listed parent over an unlisted child", "in_progress", "")
		child := rig.FileIn(t, ruleUnlistedProject, "Unlisted child in work", "in_progress", parent)
		return apitest.PatchOf(parent, map[string]any{"status": "done"}), []ruleHolder{
			{child, "Unlisted child in work", "in_progress", "child", child + " (in_progress) is a child of " + parent + " and is not done"},
		}
	}},
}

var reparentAndCreateBreaches = []ruleBreach{
	{"an open issue moved under a done parent", func(t *testing.T, rig testserver.RuleRig) (apitest.RuleWrite, []ruleHolder) {
		parent := rig.File(t, "Finished parent", "done", "")
		child := rig.File(t, "Open issue to move", "todo", "")
		return apitest.PatchOf(child, map[string]any{"parent": parent}), []ruleHolder{
			{parent, "Finished parent", "done", "parent", parent + " (done) is the parent of " + child + " and is done"},
		}
	}},
	{"an issue filed under a done parent", func(t *testing.T, rig testserver.RuleRig) (apitest.RuleWrite, []ruleHolder) {
		parent := rig.File(t, "Shipped parent", "done", "")
		return apitest.CreateUnder(parent, "Late child"), []ruleHolder{
			{parent, "Shipped parent", "done", "parent", parent + " (done) is the parent of the new issue and is done"},
		}
	}},
}

func requireRuleRefusals(t *testing.T, rig testserver.RuleRig, breaches []ruleBreach) {
	t.Helper()
	requireRuleRefusalsBy(t, rig, rig.Send, breaches)
}

func requireRuleRefusalsBy(t *testing.T, rig testserver.RuleRig, send func(*testing.T, apitest.RuleWrite) *httptest.ResponseRecorder, breaches []ruleBreach) {
	t.Helper()
	for _, breach := range breaches {
		t.Run(breach.name, func(t *testing.T) {
			t.Parallel()
			write, holders := breach.seed(t, rig)
			requireRuleRefusal(t, write.String(), send(t, write), holders)
		})
	}
}

func requireRuleRefusal(t *testing.T, request string, response *httptest.ResponseRecorder, holders []ruleHolder) {
	t.Helper()
	want := ruleRefusalBody(holders)
	if strings.Contains(request, " /api/v2/") {
		want["type"], want["title"] = dispatchwire.ProblemType("PARENT_STATUS_CONFLICT"), http.StatusText(http.StatusConflict)
		want["status"], want["detail"] = float64(http.StatusConflict), want["error"]
	}
	var got any
	if err := json.Unmarshal(response.Body.Bytes(), &got); err != nil || response.Code != http.StatusConflict || !reflect.DeepEqual(got, want) {
		wanted, _ := json.Marshal(want)
		t.Errorf("%s: status=%d body=%s\nwant 409 %s", request, response.Code, strings.TrimSpace(response.Body.String()), wanted)
	}
}

func ruleRefusalBody(holders []ruleHolder) map[string]any {
	sentences := make([]string, 0, len(holders))
	issues := make([]any, 0, len(holders))
	var waysOn strings.Builder
	for _, holder := range holders {
		sentences = append(sentences, holder.sentence+".")
		issues = append(issues, map[string]any{"key": holder.key, "title": holder.title, "status": holder.status, "relation": holder.relation})
		if holder.relation == "parent" {
			waysOn.WriteString(" Reopen " + holder.key + " first, or put the issue under an open parent or none.")
		}
	}
	return map[string]any{
		"code": "PARENT_STATUS_CONFLICT",
		"error": "this change would leave a parent's status out of line with its children's. " + strings.Join(sentences, " ") +
			" A closed issue has no open issue below it." + waysOn.String(),
		"issues": issues,
	}
}

// TestAParentIsDoneOnlyWhenEachChildIsDone: with the rule on, a parent's move to done is refused
// while a child of it is not done, over three levels. Each refusal names the issue that holds the
// rule, with its status. Closed from the bottom up, each issue of a chain is closed once each
// child of it is done.
func TestAParentIsDoneOnlyWhenEachChildIsDone(t *testing.T) {
	t.Parallel()
	rig := newListedRuleRig(t)
	requireRuleRefusals(t, rig, parentDoneBreaches)
	root := rig.File(t, "Root closed last", "in_progress", "")
	middle := rig.File(t, "Middle closed second", "in_progress", root)
	leaf := rig.File(t, "Leaf closed first", "todo", middle)
	closeMiddle := apitest.PatchOf(middle, map[string]any{"status": "done"})
	requireRuleRefusal(t, closeMiddle.String(), rig.Send(t, closeMiddle), []ruleHolder{
		{leaf, "Leaf closed first", "todo", "child", leaf + " (todo) is a child of " + middle + " and is not done"},
	})
	if status, _ := rig.Issue(t, middle); status != "in_progress" {
		t.Errorf("the refused close left %s %s, want in_progress", middle, status)
	}
	for _, key := range []string{leaf, middle, root} {
		apitest.SetIssueStatus(t, rig.Handler, key, "done")
	}
}

// TestAReparentAndACreateAreCheckedToo: with the rule on, a change of parent that puts an open
// issue under a done parent is refused, and so is a create under a done parent. A create under a
// parent that has not started is taken, since a new issue is in triage.
func TestAReparentAndACreateAreCheckedToo(t *testing.T) {
	t.Parallel()
	rig := testserver.NewRuleRig(t, true)
	requireRuleRefusals(t, rig, reparentAndCreateBreaches)
	parent := rig.File(t, "Parent still on the backlog", "backlog", "")
	created := rig.Send(t, apitest.CreateUnder(parent, "Child of an unstarted parent"))
	if created.Code != http.StatusCreated {
		t.Fatalf("create under a parent on the backlog: status=%d body=%s, want 201", created.Code, created.Body.String())
	}
	child := apitest.DecodeBody[model.Issue](t, created)
	if child.Status != model.IssueStatusTriage || child.Parent == nil || *child.Parent != parent {
		t.Errorf("the create answered status %q under %v, want triage under %s", child.Status, child.Parent, parent)
	}
}

// TestTheRuleJudgesOnlyThePairsAWriteChanges: with the rule on, a write is judged by the pairs it
// changes. Beside a pair that broke the rule before the write (a done parent over a child in
// todo, written straight into the database), a write that leaves that pair as it is, is taken: a
// PATCH that names the status the child already has, a status change of the child's own child,
// which judges only its pair with the child, and the unlink of the child, while an issue in work
// is still under the child.
func TestTheRuleJudgesOnlyThePairsAWriteChanges(t *testing.T) {
	t.Parallel()
	rig := testserver.NewRuleRig(t, true)
	parent := rig.File(t, "Parent closed before the rule", "in_progress", "")
	child := rig.File(t, "Child left open", "todo", parent)
	grandchild := rig.File(t, "Grandchild in work", "in_progress", child)
	if _, err := rig.Database.Pool.Exec(context.Background(), `
		update issues set status = 'done', closed_at = now() where key = $1
	`, parent); err != nil {
		t.Fatalf("close %s past the rule: %v", parent, err)
	}
	for _, write := range []apitest.RuleWrite{
		apitest.PatchOf(child, map[string]any{"status": "todo"}),
		apitest.PatchOf(grandchild, map[string]any{"status": "testing"}),
		apitest.PatchOf(child, map[string]any{"parent": nil}),
	} {
		if response := rig.Send(t, write); response.Code != http.StatusOK {
			t.Errorf("%s %v beside the old breach: status=%d body=%s, want 200", write, write.Body, response.Code, response.Body.String())
		}
	}
	if status, parentOf := rig.Issue(t, child); status != "todo" || parentOf != nil {
		t.Errorf("%s is %s under %v, want todo with no parent", child, status, parentOf)
	}
	if status, parentOf := rig.Issue(t, grandchild); status != "testing" || parentOf == nil || *parentOf != child {
		t.Errorf("%s is %s under %v, want testing under %s", grandchild, status, parentOf, child)
	}
}

// A done write over an open foreign child is a parent-rule conflict; a retro write passes
// the parent rule and is refused by refuse_open_foreign_children instead. An icebox child
// holds the parent rule against done even though it passes the open-child check.
func TestTheParentStatusRuleDecidesBeforeTheOpenForeignChildCheck(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{DocumentClock: clocktest.Held(), ParentStatusRuleProjects: []string{"CORE", "SIDE"}})
	rig := testserver.RuleRig{Handler: handler, Database: database, Deps: deps}
	parent := apitest.CreateListedIssues(t, handler, "CORE", 1)[0]
	child := apitest.CreateListedIssues(t, handler, "SIDE", 1)[0]
	if _, err := database.Pool.Exec(context.Background(), `update issues set parent_key = $1 where key = $2`, parent, child); err != nil {
		t.Fatalf("put %s under %s: %v", child, parent, err)
	}
	for _, row := range []struct{ write, child, code string }{
		{"done", "triage", "PARENT_STATUS_CONFLICT"},
		{"retro", "triage", "FOREIGN_CHILD_OPEN"},
		{"done", "icebox", "PARENT_STATUS_CONFLICT"},
	} {
		t.Run(row.write+" over a child of another project in "+row.child+" is "+row.code, func(t *testing.T) {
			apitest.SetIssueStatus(t, handler, parent, "in_progress")
			apitest.SetIssueStatus(t, handler, child, row.child)
			write := apitest.PatchOf(parent, map[string]any{"status": row.write, "refuse_open_foreign_children": true})
			response := rig.Send(t, write)
			if row.code == "PARENT_STATUS_CONFLICT" {
				apitest.RequireParentStatusConflict(t, write.String(), response, child)
			} else {
				refusal := apitest.DecodeBody[apitest.ForeignChildOpenAnswer](t, response)
				named := make([]string, 0, len(refusal.Issues))
				for _, issue := range refusal.Issues {
					named = append(named, issue.Key)
				}
				if response.Code != http.StatusConflict || refusal.Code != row.code || !slices.Equal(named, []string{child}) {
					t.Errorf("%s: status=%d body=%.300s, want 409 %s naming %s", write, response.Code, response.Body.String(), row.code, child)
				}
			}
			if status, _ := rig.Issue(t, parent); status != "in_progress" {
				t.Errorf("the refused write left %s %s, want in_progress", parent, status)
			}
		})
	}
}

// TestACreateRacingItsParentsCloseIsRefusedEitherWay: a create under a parent and the close of
// that parent end the same way in either order, with the rule on. Neither holds a row lock or an
// owner lock of the other's issues: both lock the parent's issue tree, so one waits for the other
// and the second reads what the first committed. Each order is made by a transaction of the test's
// own that does the first write's work and holds the deployment's dependency lock, which each of
// the two writes takes before the tree. Each wait is on the backend of the write under test
// (oneConnectionHandler), which pg_locks shows queued behind the test's transaction
// (storetest.QueuedBehind).
func TestACreateRacingItsParentsCloseIsRefusedEitherWay(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	hold := func(t *testing.T, rig testserver.RuleRig) pgx.Tx {
		t.Helper()
		tx, err := rig.Database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the first write: %v", err)
		}
		testcleanup.Add(t, func() { _ = tx.Rollback(ctx) })
		if err := issuekit.LockDeploymentIssueDependenciesForTest(ctx, tx); err != nil {
			t.Fatalf("take the deployment dependency lock: %v", err)
		}
		return tx
	}
	race := func(t *testing.T, rig testserver.RuleRig, hold pgx.Tx, write apitest.RuleWrite, firstWrite func()) *httptest.ResponseRecorder {
		t.Helper()
		handler, pid := testserver.OneConnectionHandler(t, rig.Deps)
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() { answered <- apitest.DispatchRequest(t, handler, write.Method, write.Path, write.Body, "alice") }()
		if response, early := storetest.WaitForQueuedBehind(t, hold, pid, answered); early {
			t.Fatalf("%s answered %d before it waited on the test's transaction: %s", write, response.Code, response.Body.String())
		}
		firstWrite()
		if err := hold.Commit(ctx); err != nil {
			t.Fatalf("commit the test's transaction: %v", err)
		}
		return testwait.Receive(t, write.String()+" to answer", answered)
	}

	t.Run("the close's update first", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewRuleRig(t, true)
		parent := rig.File(t, "Parent closed before the create", "in_progress", "")
		first := hold(t, rig)
		closeFirst := func() {
			if _, err := first.Exec(ctx, `update issues set status = 'done', closed_at = now() where key = $1`, parent); err != nil {
				t.Fatalf("run the close's update: %v", err)
			}
		}
		create := apitest.CreateUnder(parent, "Child filed during the close")
		requireRuleRefusal(t, create.String(), race(t, rig, first, create, closeFirst), []ruleHolder{
			{parent, "Parent closed before the create", "done", "parent", parent + " (done) is the parent of the new issue and is done"},
		})
		var children int
		if err := rig.Database.Pool.QueryRow(ctx, `select count(*) from issues where parent_key = $1`, parent).Scan(&children); err != nil || children != 0 {
			t.Errorf("the refused create left %d children under %s (%v), want none", children, parent, err)
		}
	})

	t.Run("the create's insert first", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewRuleRig(t, true)
		parent := rig.File(t, "Parent closed after the create", "in_progress", "")
		var number int
		if err := rig.Database.Pool.QueryRow(ctx, `
			update projects set next_number = next_number + 1 where key = $1 returning next_number - 1
		`, apitest.RuleProject).Scan(&number); err != nil {
			t.Fatalf("take the child's number: %v", err)
		}
		child := fmt.Sprintf("%s-%d", apitest.RuleProject, number)
		first := hold(t, rig)
		createFirst := func() {
			if _, err := first.Exec(ctx, `
				insert into issues (key, project_key, number, title, parent_key, created_by, rank)
				values ($1, $2, $3, 'Child filed before the close', $4, '{"kind":"user","id":"alice"}', 'zz')
			`, child, apitest.RuleProject, number, parent); err != nil {
				t.Fatalf("insert the create's child: %v", err)
			}
		}
		closeParent := apitest.PatchOf(parent, map[string]any{"status": "done"})
		requireRuleRefusal(t, closeParent.String(), race(t, rig, first, closeParent, createFirst), []ruleHolder{
			{child, "Child filed before the close", "triage", "child", child + " (triage) is a child of " + parent + " and is not done"},
		})
		if status, _ := rig.Issue(t, parent); status != "in_progress" {
			t.Errorf("the refused close left %s %s, want in_progress", parent, status)
		}
	})
}

// TestTheParentStatusRuleWaitsForItsSetting: with the rule in no project, each write
// that the rule's tests above see refused is taken, on the PATCH, on the create and on the
// status-change route, whose call with no option writes the status alone and moves no child.
// If this test fails because it is brittle, delete it.
func TestTheParentStatusRuleWaitsForItsSetting(t *testing.T) {
	t.Parallel()
	rig := testserver.NewRuleRig(t, false)
	apitest.CreateTestProject(t, rig.Handler, ruleUnlistedProject)
	for _, breaches := range [][]ruleBreach{parentDoneBreaches, reparentAndCreateBreaches} {
		for _, breach := range breaches {
			t.Run(breach.name, func(t *testing.T) {
				t.Parallel()
				write, _ := breach.seed(t, rig)
				want := http.StatusOK
				if write.Method == http.MethodPost {
					want = http.StatusCreated
				}
				if response := rig.Send(t, write); response.Code != want {
					t.Errorf("%s with the rule off: status=%d body=%s, want %d", write, response.Code, response.Body.String(), want)
				}
			})
		}
	}
	t.Run("the status-change route: a parent to done over a child in todo with no option", func(t *testing.T) {
		t.Parallel()
		parent := rig.File(t, "Parent closed through the route", "in_progress", "")
		child := rig.File(t, "Child left in todo", "todo", parent)
		write := apitest.StatusChangeOf(parent, map[string]any{"status": "done"})
		if response := rig.Send(t, write); response.Code != http.StatusOK {
			t.Fatalf("%s with the rule off: status=%d body=%s, want 200", write, response.Code, response.Body.String())
		}
		if status, _ := rig.Issue(t, parent); status != "done" {
			t.Errorf("the call left %s %s, want done", parent, status)
		}
		if status, parentOf := rig.Issue(t, child); status != "todo" || parentOf == nil || *parentOf != parent {
			t.Errorf("the call left %s %s under %v, want todo under %s", child, status, parentOf, parent)
		}
	})
}

// TestAStepAndItsCommentCommitTogether: a write of an issue that carries a comment (writeIssue's
// issueWriteCall.comment) writes the comment in its own transaction, after its own events. Refused
// under its locks, here by R24 with the rule on, the write leaves no comment and no event. The same
// call, taken once the child that refused it is done, leaves exactly one comment: written by
// Dispatch's system actor with the body given, with the reference that the body makes, and with
// its comment.created event on the issue after the issue's own event. One transaction wrote each
// of those rows (their xmin), and the write answers the comment's event as its last on the issue.
// The event of a system author wakes nobody.
func TestAStepAndItsCommentCommitTogether(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := testserver.NewRuleRig(t, true)
	parent := rig.File(t, "Parent closed with a comment", "in_progress", "")
	child := rig.File(t, "Child that holds the close", "todo", parent)
	body := "Dispatch closed this issue once " + child + " was done."
	alice := model.Actor{Kind: "user", ID: "alice"}
	call := *core.NewIssueWriteCallForTest(core.IssueWriteCallFieldsForTest{
		Writer:      *core.NewIssueWriterForTest(core.IssueWriterFieldsForTest{Actor: alice}),
		Key:         parent,
		Fields:      core.UpdateIssueInputForTest{Status: new("done")},
		Outliving:   ctx,
		AdviceRoute: "PATCH /api/v1/issues/{key}",
		Comment:     core.NewIssueCommentForTest(core.IssueCommentFieldsForTest{Author: core.ParentStatusRuleActorForTest, Words: func(model.Issue) string { return body }}),
	})
	served := testserver.DirectServer(rig.Deps)

	type storedRow struct {
		id, kind string
		actor    model.Actor
		text     string
		seq      int
		notify   bool
		xmin     string
	}
	read := func(t *testing.T, what, query string, args ...any) []storedRow {
		t.Helper()
		rows, err := rig.Database.Pool.Query(ctx, query, args...)
		if err != nil {
			t.Fatalf("read %s: %v", what, err)
		}
		stored, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (storedRow, error) {
			var got storedRow
			err := row.Scan(&got.id, &got.kind, &got.actor.Kind, &got.actor.ID, &got.text, &got.seq, &got.notify, &got.xmin)
			return got, err
		})
		if err != nil {
			t.Fatalf("read %s: %v", what, err)
		}
		return stored
	}
	comments := func(t *testing.T) []storedRow {
		return read(t, "the comments", `
			select id, '', author ->> 'kind', author ->> 'id', body, 0, false, xmin::text
			from comments where issue_key = $1 order by created_at
		`, parent)
	}
	eventsAfter := func(t *testing.T, seq int) []storedRow {
		return read(t, "the events", `
			select id::text, type, actor ->> 'kind', actor ->> 'id', coalesce(payload ->> 'id', ''), seq, notify, xmin::text
			from events where issue_key = $1 and seq > $2 order by seq
		`, parent, seq)
	}

	refusedAt := apitest.IssueLastSeq(t, rig.Database, parent)
	if _, err := api.ServerWriteIssueForTest(served, ctx, call); !errors.As(err, new(*core.ParentStatusConflictForTest)) {
		t.Fatalf("the close of %s with a comment over its open child answered %v, want the rule's conflict", parent, err)
	}
	if stored := comments(t); len(stored) != 0 {
		t.Errorf("the refused close left the comments %+v on %s, want none", stored, parent)
	}
	if stored := eventsAfter(t, refusedAt); len(stored) != 0 {
		t.Errorf("the refused close left the events %+v on %s, want none", stored, parent)
	}
	if status, _ := rig.Issue(t, parent); status != "in_progress" {
		t.Errorf("the refused close left %s %s, want in_progress", parent, status)
	}

	apitest.SetIssueStatus(t, rig.Handler, child, "done")
	written, err := api.ServerWriteIssueForTest(served, ctx, call)
	if err != nil {
		t.Fatalf("the close of %s with a comment once its child is done: %v", parent, err)
	}
	stored := comments(t)
	if len(stored) != 1 {
		t.Fatalf("the close left the comments %+v on %s, want exactly one", stored, parent)
	}
	comment := stored[0]
	if comment.actor != core.ParentStatusRuleActorForTest || comment.text != body {
		t.Errorf("the comment is %q by %+v, want %q by %+v", comment.text, comment.actor, body, core.ParentStatusRuleActorForTest)
	}
	appended := eventsAfter(t, issuekit.IssueWriteResultPreviousLastSeqForTest(&written))
	if len(appended) != 2 ||
		appended[0].kind != "issue.closed" || appended[0].actor != alice ||
		appended[1].kind != "comment.created" || appended[1].actor != core.ParentStatusRuleActorForTest || appended[1].text != comment.id {
		t.Fatalf("the close appended %+v on %s, want issue.closed by %+v, then comment.created of %s by %+v",
			appended, parent, alice, comment.id, core.ParentStatusRuleActorForTest)
	}
	created := appended[1]
	if created.notify {
		t.Errorf("the comment.created of Dispatch's system actor notifies, want it to wake nobody")
	}
	references := read(t, "the comment's references", `
		select to_id, to_kind, '', '', '', 0, false, xmin::text from text_links where from_kind = 'comment' and from_id = $1
	`, comment.id)
	if len(references) != 1 || references[0].id != child || references[0].kind != "issue" {
		t.Errorf("the comment's references are %+v, want one to the issue %s", references, child)
	}
	for _, row := range append([]storedRow{appended[0], created}, references...) {
		if row.xmin != comment.xmin {
			t.Errorf("the %s %s was written by transaction %s, and the comment by %s: want one transaction", row.kind, row.id, row.xmin, comment.xmin)
		}
	}
	// The close also takes the parent out of its project's delivery-rank order, so the write appends
	// the project's quiet rank-order event after the comment (queueRankOrderChanges, R58). That event
	// is no event of the parent: the parent's last event is the comment.
	var last *model.Event
	for _, event := range issuekit.IssueWriteResultAppendedForTest(&written) {
		if event.IssueKey != nil && *event.IssueKey == parent {
			last = event
		}
	}
	if last == nil || last.Type != "comment.created" || strconv.FormatInt(last.ID, 10) != created.id || issuekit.IssueWriteResultIssueForTest(&written).LastSeq != created.seq {
		t.Errorf("the write answered the last event %+v of %s and last_seq %d, want the comment.created %s at %d",
			last, parent, issuekit.IssueWriteResultIssueForTest(&written).LastSeq, created.id, created.seq)
	}
}

type ruleStatusWriter struct {
	name  string
	write func(key, status string) apitest.RuleWrite
}

var ruleStatusWriters = []ruleStatusWriter{
	{"the PATCH", func(key, status string) apitest.RuleWrite {
		return apitest.PatchOf(key, map[string]any{"status": status})
	}},
	{"the status-change route with no option", func(key, status string) apitest.RuleWrite {
		return apitest.StatusChangeOf(key, map[string]any{"status": status})
	}},
}

// TestAChildsReopenUnderAClosedParentMovesEachClosedAncestorToInProgress: rule 1, a closed issue
// has no open issue below it. With the rule on, a status write that reopens an issue under a
// closed parent is taken, and in the same write each closed issue above it moves to in_progress,
// as a reopen of it would: its closed_at is cleared, the ask its close withdrew is open again, and
// its issue.updated (status in_progress, changed status and closed_at) commits in the one
// transaction that wrote the reopened issue's own. The open issue above the closed ones keeps its
// status and gets no event, and no link moves. Each writer of a status alone reopens them.
func TestAChildsReopenUnderAClosedParentMovesEachClosedAncestorToInProgress(t *testing.T) {
	t.Parallel()
	rig := testserver.NewRuleRig(t, true)
	for _, writer := range ruleStatusWriters {
		t.Run(writer.name, func(t *testing.T) {
			t.Parallel()
			top := rig.File(t, writer.name+": the open top", "in_progress", "")
			upper := rig.File(t, writer.name+": the closed upper issue", "in_progress", top)
			lower := rig.File(t, writer.name+": the closed lower issue", "in_progress", upper)
			ask := apitest.CreateSessionAsk(t, rig.Handler, lower, "Is the lower issue still needed?")
			leaf := rig.File(t, writer.name+": the closed leaf", "done", lower)
			apitest.SetIssueStatus(t, rig.Handler, lower, "done")
			apitest.SetIssueStatus(t, rig.Handler, upper, "done")
			seq := map[string]int{}
			for _, key := range []string{leaf, lower, upper, top} {
				seq[key] = apitest.IssueLastSeq(t, rig.Database, key)
			}
			write := writer.write(leaf, "backlog")
			if response := rig.Send(t, write); response.Code != http.StatusOK {
				t.Fatalf("%s under a closed parent: status=%d body=%.400s, want it taken", write, response.Code, response.Body.String())
			}
			rig.RequireIssue(t, leaf, "backlog", lower)
			rig.RequireIssue(t, lower, "in_progress", upper)
			rig.RequireIssue(t, upper, "in_progress", top)
			rig.RequireIssue(t, top, "in_progress", "")
			var stillClosed []string
			if err := rig.Database.Pool.QueryRow(context.Background(), `
				select coalesce(array_agg(key order by key), '{}') from issues where key = any($1) and closed_at is not null
			`, []string{leaf, lower, upper}).Scan(&stillClosed); err != nil {
				t.Fatalf("read closed_at: %v", err)
			}
			if len(stillClosed) != 0 {
				t.Errorf("%v still hold a closed_at after the reopen, want none", stillClosed)
			}
			if got := testserver.ReadBlockAsk(t, rig.Handler, ask); got.State != "open" {
				t.Errorf("the ask %s that the close of %s withdrew is %s, want it open again", ask, lower, got.State)
			}
			written := map[string][]ruleStatusEvent{}
			for _, key := range []string{leaf, lower, upper, top} {
				written[key] = ruleStatusEvents(t, rig.Database, key, seq[key])
			}
			if len(written[top]) != 0 {
				t.Errorf("the reopen appended %+v on the open top %s, want nothing", written[top], top)
			}
			for _, key := range []string{leaf, lower, upper} {
				want := "in_progress"
				if key == leaf {
					want = "backlog"
				}
				events := written[key]
				if len(events) != 1 || events[0].status != want || !events[0].reopens {
					t.Errorf("the reopen appended %+v on %s, want one issue.updated to %s that changed its status and its closed_at", events, key, want)
					continue
				}
				if len(written[leaf]) == 1 && events[0].xmin != written[leaf][0].xmin {
					t.Errorf("the issue.updated of %s was written by transaction %s, and %s's by %s: want one transaction",
						key, events[0].xmin, leaf, written[leaf][0].xmin)
				}
			}
		})
	}
}

// TestAWriteOfTheStatusThatAnIssueHasReopensItsParentAndMovesTheOrder: an issue that still has the
// time of its close beside an open status counts as closed, so a write of that same status reopens it
// and the closed issue above it. The order then holds both, so an order follows although the status
// that the write gives changes nothing. Another person than the one who set the status writes it,
// because the PUT of a state that its own writer set last writes nothing.
func TestAWriteOfTheStatusThatAnIssueHasReopensItsParentAndMovesTheOrder(t *testing.T) {
	t.Parallel()
	const another = "bob"
	for _, writer := range append(slices.Clone(ruleStatusWriters), ruleStatusWriter{"the PUT of the state", func(key, status string) apitest.RuleWrite {
		return apitest.RuleWrite{Method: http.MethodPut, Path: "/api/v2/issues/" + key + "/state", Body: map[string]any{"state": status}}
	}}) {
		t.Run(writer.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewRuleRig(t, true)
			parent := rig.File(t, "The closed parent", "in_progress", "")
			child := rig.File(t, "The child with a closing time and an open status", "done", parent)
			apitest.SetIssueStatus(t, rig.Handler, parent, "done")
			apitest.SeedExec(t, rig.Database, "give the closed child an open status", `update issues set status = 'todo' where key = $1`, child)
			testserver.PublishRankOrders(t, rig.Database)
			published := len(apitest.RankOrderPublications(t, rig.Database, apitest.RuleProject))
			write := writer.write(child, "todo")
			if response := apitest.DispatchRequest(t, rig.Handler, write.Method, write.Path, write.Body, another); response.Code != http.StatusOK {
				t.Fatalf("%s by %s, where alice set the status: status=%d body=%.400s, want it taken", write, another, response.Code, response.Body.String())
			}
			rig.RequireIssue(t, child, "todo", parent)
			rig.RequireIssue(t, parent, "in_progress", "")
			testserver.RequirePublishedOrder(t, rig.Handler, rig.Database, "the reopen", apitest.RuleProject, published+1, parent, child)
		})
	}
}

type ruleStatusEvent struct {
	status  string
	reopens bool
	xmin    string
}

func ruleStatusEvents(t *testing.T, database *store.Store, key string, seq int) []ruleStatusEvent {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select coalesce(payload ->> 'status', ''), coalesce(payload -> 'changed' = '["status", "closed_at"]'::jsonb, false), xmin::text
		from events where issue_key = $1 and seq > $2 and type = 'issue.updated' order by seq
	`, key, seq)
	if err != nil {
		t.Fatalf("read the events of %s: %v", key, err)
	}
	events, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (ruleStatusEvent, error) {
		var event ruleStatusEvent
		err := row.Scan(&event.status, &event.reopens, &event.xmin)
		return event, err
	})
	if err != nil {
		t.Fatalf("read the events of %s: %v", key, err)
	}
	return events
}

// TestAReopenThatFailsAfterItsAncestorsWriteLeavesTheChildAndEachAncestorDone: with the rule on, the
// reopen of C under the done B and the done A fails after it wrote B's status, at the append of
// B's issue.updated. C, B and A stay done, closed and linked, and the database holds nothing of
// the write, because the reopen writes the three in one transaction. With the fault gone, the same
// write takes C to todo and B and A to in_progress.
func TestAReopenThatFailsAfterItsAncestorsWriteLeavesTheChildAndEachAncestorDone(t *testing.T) {
	t.Parallel()
	rig := testserver.NewRuleRig(t, true)
	root := rig.File(t, "A: the closed root", "in_progress", "")
	middle := rig.File(t, "B: the closed middle", "in_progress", root)
	leaf := rig.File(t, "C: the closed leaf", "done", middle)
	apitest.SetIssueStatus(t, rig.Handler, middle, "done")
	apitest.SetIssueStatus(t, rig.Handler, root, "done")
	if _, err := rig.Database.Pool.Exec(context.Background(), fmt.Sprintf(`
		create function fail_after_the_status_of_b() returns trigger language plpgsql as $$
		begin
			raise exception 'the test fails the reopen after the write of the status of %[1]s';
		end $$;
		create trigger fail_after_the_status_of_b before insert on events for each row
		when (new.issue_key = '%[1]s' and new.type = 'issue.updated') execute function fail_after_the_status_of_b();
	`, middle)); err != nil {
		t.Fatalf("make the append of %s's issue.updated fail: %v", middle, err)
	}
	before := apitest.DatabaseFingerprint(t, rig.Database)
	reopen := apitest.PatchOf(leaf, map[string]any{"status": "todo"})
	if response := rig.Send(t, reopen); response.Code/100 == 2 {
		t.Fatalf("%s with the fault after the write of %s answered %d %.400s, want it to fail", reopen, middle, response.Code, response.Body.String())
	}
	apitest.AssertUnchanged(t, "the failed reopen of "+leaf, before, apitest.DatabaseFingerprint(t, rig.Database))
	rig.RequireIssue(t, leaf, "done", middle)
	rig.RequireIssue(t, middle, "done", root)
	rig.RequireIssue(t, root, "done", "")
	var open []string
	if err := rig.Database.Pool.QueryRow(context.Background(), `
		select coalesce(array_agg(key order by key), '{}') from issues where key = any($1) and closed_at is null
	`, []string{leaf, middle, root}).Scan(&open); err != nil {
		t.Fatalf("read closed_at: %v", err)
	}
	if len(open) != 0 {
		t.Errorf("%v hold no closed_at after the failed reopen, want each still closed", open)
	}

	if _, err := rig.Database.Pool.Exec(context.Background(), `drop trigger fail_after_the_status_of_b on events`); err != nil {
		t.Fatalf("remove the fault: %v", err)
	}
	if response := rig.Send(t, reopen); response.Code != http.StatusOK {
		t.Fatalf("%s with the fault gone: status=%d body=%.400s, want it taken", reopen, response.Code, response.Body.String())
	}
	rig.RequireIssue(t, leaf, "todo", middle)
	rig.RequireIssue(t, middle, "in_progress", root)
	rig.RequireIssue(t, root, "in_progress", "")
}

// TestAHoldOfAParentIsTakenAndChangesNoChild: with the rule on, a parent's move to a hold - backlog,
// icebox or triage - over children in work is taken, and changes no child: each child keeps its
// status and its parent. Each writer of a status alone takes it.
func TestAHoldOfAParentIsTakenAndChangesNoChild(t *testing.T) {
	t.Parallel()
	rig := testserver.NewRuleRig(t, true)
	for _, hold := range []string{"backlog", "icebox", model.IssueStatusTriage} {
		for _, writer := range ruleStatusWriters {
			label := hold + " through " + writer.name
			t.Run(label, func(t *testing.T) {
				t.Parallel()
				parent := rig.File(t, label+": the parent", "in_progress", "")
				children := map[string]string{}
				for _, status := range []string{"todo", "in_progress", "testing", "backlog"} {
					children[rig.File(t, label+": a child in "+status, status, parent)] = status
				}
				write := writer.write(parent, hold)
				if response := rig.Send(t, write); response.Code != http.StatusOK {
					t.Fatalf("%s to %s over children in work: status=%d body=%.400s, want it taken", write, hold, response.Code, response.Body.String())
				}
				rig.RequireIssue(t, parent, hold, "")
				for child, status := range children {
					rig.RequireIssue(t, child, status, parent)
				}
			})
		}
	}
}

// TestAWriteUnderAHeldParentIsTaken: with the rule on, a parent held on the backlog over a child
// still in work, as a person's hold of a running tree leaves it, takes every status write of its
// children: the child in work moves on to testing, and its siblings on the backlog move into work,
// through each writer of a status alone. The parent stays held. The hold is written straight into
// the database, so the test reads only what the children's writes do.
func TestAWriteUnderAHeldParentIsTaken(t *testing.T) {
	t.Parallel()
	rig := testserver.NewRuleRig(t, true)
	parent := rig.File(t, "Parent held over a running child", "in_progress", "")
	running := rig.File(t, "Child running under the hold", "in_progress", parent)
	waiting := rig.File(t, "Child waiting under the hold", "backlog", parent)
	second := rig.File(t, "Second child waiting under the hold", "backlog", parent)
	if _, err := rig.Database.Pool.Exec(context.Background(), `update issues set status = 'backlog' where key = $1`, parent); err != nil {
		t.Fatalf("hold %s: %v", parent, err)
	}
	for _, write := range []apitest.RuleWrite{
		apitest.PatchOf(running, map[string]any{"status": "testing"}),
		apitest.PatchOf(waiting, map[string]any{"status": "todo"}),
		apitest.StatusChangeOf(second, map[string]any{"status": "in_progress"}),
	} {
		if response := rig.Send(t, write); response.Code != http.StatusOK {
			t.Errorf("%s %v under the held %s: status=%d body=%.400s, want it taken", write, write.Body, parent, response.Code, response.Body.String())
		}
	}
	rig.RequireIssue(t, parent, "backlog", "")
	rig.RequireIssue(t, running, "testing", parent)
	rig.RequireIssue(t, waiting, "todo", parent)
	rig.RequireIssue(t, second, "in_progress", parent)
}

const ruleUnlistedProject = "OTHR"

func newListedRuleRig(t *testing.T) testserver.RuleRig {
	t.Helper()
	rig := testserver.NewRuleRig(t, true)
	apitest.CreateTestProject(t, rig.Handler, ruleUnlistedProject)
	return rig
}

func requireRefusedByTheRule(t *testing.T, write apitest.RuleWrite, response *httptest.ResponseRecorder) {
	t.Helper()
	if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), `"code":"PARENT_STATUS_CONFLICT"`) {
		t.Errorf("%s %v: status=%d body=%.400s, want 409 PARENT_STATUS_CONFLICT", write, write.Body, response.Code, response.Body.String())
	}
}

func requireTakenByTheRule(t *testing.T, write apitest.RuleWrite, response *httptest.ResponseRecorder) {
	t.Helper()
	want := http.StatusOK
	if write.Method == http.MethodPost && write.Path == "/api/v1/issues" {
		want = http.StatusCreated
	}
	if response.Code != want {
		t.Errorf("%s %v: status=%d body=%.400s, want %d", write, write.Body, response.Code, response.Body.String(), want)
	}
}
