//go:build testhooks

package issuestate_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	envoystore "github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func newFeedRig(t *testing.T) *testserver.ControllerAPIRig {
	t.Helper()
	return testserver.NewControllerAPIRig(t, testserver.TestServerOptions{Settle: time.Hour, ControllerFeedWrites: true})
}

func feedIssuePatch(t *testing.T, rig *testserver.ControllerAPIRig, issue string, body map[string]any) {
	t.Helper()
	apitest.RequireTaken(t, "patch "+issue, rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+issue, body), http.StatusOK)
}

func feedPriority(t *testing.T, rig *testserver.ControllerAPIRig, id, title string) {
	t.Helper()
	apitest.RequireTaken(t, "create priority "+id, rig.AsPerson(t, http.MethodPost, "/api/v1/priorities", map[string]any{"id": id, "title": title}), http.StatusCreated)
}

func feedPriorityPatch(t *testing.T, rig *testserver.ControllerAPIRig, id string, body map[string]any) {
	t.Helper()
	r := rig.AsPerson(t, http.MethodPatch, "/api/v1/priorities/"+id, body)
	apitest.RequireTaken(t, "patch priority "+id, r, http.StatusOK)
}

func feedEvents(t *testing.T, database *store.Store, after int64) []model.ControllerFeedEventPayload {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select f.project_key, f.actor, f.notify, f.issue_key, f.artifact_id::text, f.payload,
		       source.type, source.actor, source.id
		from events f left join events source on source.id = (f.payload->'write'->>'event_id')::bigint and source.id < f.id
		where f.id > $1 and f.type = 'controller.feed' order by f.id`, after)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var feeds []model.ControllerFeedEventPayload
	for rows.Next() {
		var project string
		var actor model.Actor
		var notify bool
		var issue, artifact *string
		var payload model.ControllerFeedEventPayload
		var source model.ControllerFeedWrite
		if err := rows.Scan(&project, &actor, &notify, &issue, &artifact, &payload, &source.EventType, &source.Actor, &source.EventID); err != nil {
			t.Fatal(err)
		}
		if project != payload.Project || !reflect.DeepEqual(actor, model.Actor{Kind: "system", ID: "controller-feed"}) || !notify || issue != nil || artifact != nil {
			t.Fatalf("feed owner=%s actor=%+v notify=%t issue=%v artifact=%v, payload=%+v", project, actor, notify, issue, artifact, payload)
		}
		if payload.Write.EventID <= after || payload.Write.EventID != source.EventID || payload.Write.EventType != source.EventType ||
			payload.Write.Actor.ID != source.Actor.ID || payload.Write.Actor.Kind != source.Actor.Kind || payload.Write.Actor.Proven != source.Actor.Proven {
			t.Fatalf("feed write %+v does not identify its source %+v after event %d", payload.Write, source, after)
		}
		if len(payload.Changes) == 0 || payload.Text == "" || strings.Count(payload.Text, "\n")+1 != len(payload.Changes) {
			t.Fatalf("expected one line per change, got %+v", payload)
		}
		feeds = append(feeds, payload)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return feeds
}

func requireFeedChanges(t *testing.T, database *store.Store, after int64, eventType string, want map[string][]model.ControllerFeedChange) []model.ControllerFeedEventPayload {
	t.Helper()
	feeds := feedEvents(t, database, after)
	if len(feeds) != len(want) {
		t.Fatalf("got %d feeds after event %d, want %d: %+v", len(feeds), after, len(want), feeds)
	}
	seen := make(map[string]bool, len(feeds))
	for _, feed := range feeds {
		if seen[feed.Project] || feed.Write.EventType != eventType || feed.Write.EventID != feeds[0].Write.EventID || !reflect.DeepEqual(feed.Changes, want[feed.Project]) {
			t.Fatalf("unexpected copy for %s: %+v; want %s changes %+v", feed.Project, feed, eventType, want[feed.Project])
		}
		lines := strings.Split(feed.Text, "\n")
		if len(lines) != len(feed.Changes) {
			t.Fatalf("%s feed has %d text lines for %d changes", feed.Project, len(lines), len(feed.Changes))
		}
		for i, change := range want[feed.Project] {
			line := lines[i]
			if change.Issue != "" && !strings.Contains(line, fmt.Sprintf("%s %q", change.Issue, change.Title)) {
				t.Errorf("%s feed line %d omits the issue key or title: %q", feed.Project, i+1, line)
			}
			if change.Priority != "" && !strings.Contains(line, fmt.Sprintf("%q", change.Priority)) {
				t.Errorf("%s feed line %d omits the priority id: %q", feed.Project, i+1, line)
			}
			if change.Kind == "priority" && !strings.Contains(line, fmt.Sprintf("%q", change.Title)) {
				t.Errorf("%s feed line %d omits the priority title: %q", feed.Project, i+1, line)
			}
		}
		seen[feed.Project] = true
	}
	return feeds
}

func feedMembership(issue model.Issue, priority string, joined bool) model.ControllerFeedChange {
	change := model.ControllerFeedChange{Kind: "membership", Issue: issue.Key, Title: issue.Title, Priority: priority, Before: new("not served"), After: new("served")}
	if !joined {
		change.Before, change.After = change.After, change.Before
	}
	return change
}

func feedLevel(issue model.Issue, field string, before, after *string) model.ControllerFeedChange {
	return model.ControllerFeedChange{Kind: "level", Issue: issue.Key, Title: issue.Title, Field: field, Before: before, After: after}
}

func TestAnIssueCreateSendsOneCreatedCopy(t *testing.T) {
	t.Parallel()
	rig := newFeedRig(t)
	feedPriority(t, rig, "parent-work", "Parent work")
	feedPriority(t, rig, "child-work", "Child work")
	parent := rig.Issue(t, apitest.OtherControllerProject, "Parent in the other project", map[string]any{"priority": 2, "advances": []string{"parent-work"}})
	from := apitest.LastEventID(t, rig.Database)
	issue := rig.Issue(t, apitest.BrokerTestProject, "New child in this project", map[string]any{"parent": parent.Key, "advances": []string{"parent-work", "child-work"}})
	feeds := requireFeedChanges(t, rig.Database, from, "issue.created", map[string][]model.ControllerFeedChange{
		apitest.BrokerTestProject: {
			{Kind: "created", Issue: issue.Key, Title: issue.Title, After: new("triage")},
			feedMembership(issue, "child-work", true), feedMembership(issue, "parent-work", true),
		},
	})
	if !strings.Contains(feeds[0].Text, "P2") || strings.Contains(feeds[0].Text, parent.Key) || strings.Contains(feeds[0].Text, parent.Title) {
		t.Fatalf("creation text must give the inherited level without identifying the other project's parent: %q", feeds[0].Text)
	}
}

func TestACloseSendsOneClosedCopy(t *testing.T) {
	t.Parallel()
	rig := newFeedRig(t)
	parent := rig.Issue(t, apitest.OtherControllerProject, "Parent of the closed issue", nil)
	issue := rig.Issue(t, apitest.BrokerTestProject, "Close this child", map[string]any{"parent": parent.Key})
	from := apitest.LastEventID(t, rig.Database)
	feedIssuePatch(t, rig, issue.Key, map[string]any{"status": "done"})
	requireFeedChanges(t, rig.Database, from, "issue.closed", map[string][]model.ControllerFeedChange{
		apitest.BrokerTestProject: {{Kind: "closed", Issue: issue.Key, Title: issue.Title, Before: new("triage"), After: new("done")}},
	})
	from = apitest.LastEventID(t, rig.Database)
	feedIssuePatch(t, rig, issue.Key, map[string]any{"status": "todo"})
	requireFeedChanges(t, rig.Database, from, "", nil)
	feedIssuePatch(t, rig, issue.Key, map[string]any{"status": "done"})
	requireFeedChanges(t, rig.Database, from, "issue.closed", map[string][]model.ControllerFeedChange{
		apitest.BrokerTestProject: {{Kind: "closed", Issue: issue.Key, Title: issue.Title, Before: new("todo"), After: new("done")}},
	})
}

func TestAVerifiedCloseRouteWritesOneControllerCopy(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCloseRig(t, "FEEDCLOSE")
	api.ServerDepsForTest(rig.Served).ControllerFeedWrites = true
	rig.ApproveVerification(t, apitest.CheckStatesBlock("k1", apitest.CiCheckOrdinary, "The command exits successfully."))
	rig.ProtectedMerge(t, 70)
	rig.Record(t, "k1", "pass", apitest.HeadCommit)
	request, revision := uuid.NewString(), rig.Revision(t)
	from := apitest.LastEventID(t, rig.Database)
	first := rig.Close(t, rig.Daemon, request, revision)
	testserver.WantClosed(t, first, core.CloseOutcomeClosedForTest)
	requireFeedChanges(t, rig.Database, from, "issue.closed", map[string][]model.ControllerFeedChange{
		rig.Project: {{Kind: "closed", Issue: rig.Issue, Title: "A verified close", Before: new("triage"), After: new("done")}},
	})
	if replay := rig.Close(t, rig.Daemon, request, revision); !sameCloseRecord(replay, first) {
		t.Fatalf("verified close replay answered %d %s, want %d %s", replay.Code, replay.Body, first.Code, first.Body)
	}
	requireFeedChanges(t, rig.Database, from, "issue.closed", map[string][]model.ControllerFeedChange{
		rig.Project: {{Kind: "closed", Issue: rig.Issue, Title: "A verified close", Before: new("triage"), After: new("done")}},
	})
}

func TestACancelledCloseRouteWritesOneControllerCopy(t *testing.T) {
	t.Parallel()
	f := newFoldRig(t)
	api.ServerDepsForTest(f.rig.Served).ControllerFeedWrites = true
	from := apitest.LastEventID(t, f.rig.Database)
	testserver.WantCloseRefused(t, f.reasonedClose(t), apicode.CloseChildOpen, f.grandchild)
	requireFeedChanges(t, f.rig.Database, from, "", nil)
	f.rig.MoveAsPerson(t, f.grandchild, "done")
	title := apitest.NewestEventPayload[model.IssueEventPayload](t, f.rig.Database, "issue.updated", f.child).Title
	from = apitest.LastEventID(t, f.rig.Database)
	body := map[string]any{"request_id": uuid.NewString(), "expected_revision": apitest.IssueLastSeq(t, f.rig.Database, f.child), "reason": "The parent cancels this work."}
	close := func() *httptest.ResponseRecorder {
		return f.owner.Send(t, http.MethodPost, "/api/v2/issues/"+f.child+"/close", body)
	}
	first := close()
	testserver.WantClosed(t, first, core.CloseOutcomeClosedForTest)
	if replay := close(); !sameCloseRecord(replay, first) {
		t.Fatalf("cancelled close replay answered %d %s, want %d %s", replay.Code, replay.Body, first.Code, first.Body)
	}
	requireFeedChanges(t, f.rig.Database, from, "issue.closed", map[string][]model.ControllerFeedChange{
		apitest.BrokerTestProject: {{Kind: "closed", Issue: f.child, Title: title, Before: new("testing"), After: new("done")}},
	})
}

func TestAFoldWritesOneControllerCopyAcrossReplay(t *testing.T) {
	t.Parallel()
	f := newFoldRig(t)
	api.ServerDepsForTest(f.rig.Served).ControllerFeedWrites = true
	title := apitest.NewestEventPayload[model.IssueEventPayload](t, f.rig.Database, "issue.updated", f.child).Title
	from := apitest.LastEventID(t, f.rig.Database)
	f.foldChild(t)
	f.foldChild(t)
	requireFeedChanges(t, f.rig.Database, from, "issue.closed", map[string][]model.ControllerFeedChange{
		apitest.BrokerTestProject: {{Kind: "closed", Issue: f.child, Title: title, Before: new("testing"), After: new("done")}},
	})
}

func TestTheControllerFeedWriterStartsDisabled(t *testing.T) {
	t.Parallel()
	rig := testserver.NewControllerAPIRig(t, testserver.TestServerOptions{})
	from := apitest.LastEventID(t, rig.Database)
	issue := rig.Issue(t, apitest.BrokerTestProject, "Written before feed activation", nil)
	if number := apitest.CountRows(t, rig.Database, `select count(*) from events where id > $1 and issue_key = $2 and type = 'issue.created'`, from, issue.Key); number != 1 {
		t.Fatalf("the create wrote %d source events, want 1", number)
	}
	requireFeedChanges(t, rig.Database, from, "", nil)
}

func TestDisabledControllerFeedWritesLeaveTheDependencyLockFree(t *testing.T) {
	t.Parallel()
	rig := testserver.NewControllerAPIRig(t, testserver.TestServerOptions{})
	feedPriority(t, rig, "first", "Already first")
	feedPriority(t, rig, "moved", "Old title")
	issue := rig.Issue(t, apitest.BrokerTestProject, "Existing member", map[string]any{"advances": []string{"moved"}})
	from := apitest.LastEventID(t, rig.Database)
	for _, test := range []struct {
		name   string
		method string
		path   string
		body   any
		status int
	}{
		{"title", http.MethodPatch, "/api/v1/priorities/moved", map[string]any{"title": "New title"}, http.StatusOK},
		{"rank", http.MethodPatch, "/api/v1/priorities/moved", map[string]any{"rank": map[string]any{"before": "first"}}, http.StatusOK},
		{"create with advances", http.MethodPost, "/api/v1/issues", map[string]any{"project": apitest.BrokerTestProject, "title": "New member", "advances": []string{"moved"}, "force": true}, http.StatusCreated},
		{"patch advances", http.MethodPatch, "/api/v1/issues/" + issue.Key, map[string]any{"advances": []string{"first", "moved"}}, http.StatusOK},
		{"delete", http.MethodDelete, "/api/v1/priorities/moved", nil, http.StatusNoContent},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			holder, err := rig.Database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Rollback(ctx)
			if err := issuekit.LockDeploymentIssueDependenciesForTest(ctx, holder); err != nil {
				t.Fatal(err)
			}
			request := apitest.WithPerson(apitest.BrokerRequest(t, test.method, test.path, test.body, "", ""), apitest.BrokerTestPerson).WithContext(ctx)
			answer := make(chan *httptest.ResponseRecorder, 1)
			go func() { answer <- rig.Serve(request) }()
			testwait.Until(t, "the write to answer behind the held deployment dependency lock", func() (int, bool) {
				select {
				case response := <-answer:
					apitest.RequireTaken(t, test.name, response, test.status)
					return 0, true
				default:
				}
				waiters, err := storetest.LockWaiters(ctx, holder)
				if err != nil {
					t.Fatal(err)
				}
				if waiters > 0 {
					cancel()
					apitest.AwaitResponse(t, answer)
					t.Fatalf("%s waited on the deployment dependency lock with feed writes off", test.name)
				}
				return waiters, false
			})
		})
	}
	requireFeedChanges(t, rig.Database, from, "", nil)
}

func TestALevelChangeSendsOneCopyPerProjectForTheWholeCascade(t *testing.T) {
	t.Parallel()
	rig := newFeedRig(t)
	ancestor := rig.Issue(t, apitest.BrokerTestProject, "Source of the priority level", map[string]any{"priority": 2})
	parent := rig.Issue(t, apitest.BrokerTestProject, "Root of the cascade", map[string]any{"parent": ancestor.Key})
	children := []model.Issue{
		rig.Issue(t, apitest.BrokerTestProject, "First inheritor", map[string]any{"parent": parent.Key}),
		rig.Issue(t, apitest.BrokerTestProject, "Second inheritor", map[string]any{"parent": parent.Key}),
		rig.Issue(t, apitest.BrokerTestProject, "Third inheritor", map[string]any{"parent": parent.Key}),
	}
	foreign := rig.Issue(t, apitest.OtherControllerProject, "Foreign inheritor", map[string]any{"parent": children[1].Key})
	rig.Issue(t, apitest.OtherControllerProject, "Not an inheritor", map[string]any{"parent": parent.Key, "priority": 3})
	from := apitest.LastEventID(t, rig.Database)
	feedIssuePatch(t, rig, parent.Key, map[string]any{"parent": nil})
	want := []model.ControllerFeedChange{feedLevel(parent, "resolved_priority", new("2"), nil)}
	for _, child := range children {
		want = append(want, feedLevel(child, "resolved_priority", new("2"), nil))
	}
	requireFeedChanges(t, rig.Database, from, "issue.updated", map[string][]model.ControllerFeedChange{
		apitest.BrokerTestProject: want, apitest.OtherControllerProject: {feedLevel(foreign, "resolved_priority", new("2"), nil)},
	})
}

func TestATitleChangeReachesEachMemberProject(t *testing.T) {
	t.Parallel()
	rig := newFeedRig(t)
	const id = "release"
	feedPriority(t, rig, id, "Release candidate")
	parent := rig.Issue(t, apitest.BrokerTestProject, "Select a candidate", map[string]any{"advances": []string{id}})
	rig.Issue(t, apitest.OtherControllerProject, "Package the candidate", map[string]any{"parent": parent.Key})
	rig.Issue(t, apitest.BrokerTestProject, "Publish the candidate", map[string]any{"parent": parent.Key})
	from := apitest.LastEventID(t, rig.Database)
	feedPriorityPatch(t, rig, id, map[string]any{"title": "Stable release"})
	change := model.ControllerFeedChange{Kind: "priority", Priority: id, Title: "Stable release", Field: "title", Before: new("Release candidate"), After: new("Stable release")}
	requireFeedChanges(t, rig.Database, from, "priority.updated", map[string][]model.ControllerFeedChange{apitest.BrokerTestProject: {change}, apitest.OtherControllerProject: {change}})
	var rawOwnerless, rawQuiet bool
	if err := rig.Database.Pool.QueryRow(t.Context(), `select project_key is null and issue_key is null, not notify from events where id > $1 and type = 'priority.updated'`, from).Scan(&rawOwnerless, &rawQuiet); err != nil || !rawOwnerless || !rawQuiet {
		t.Fatalf("raw priority.updated: ownerless=%t quiet=%t err=%v", rawOwnerless, rawQuiet, err)
	}
}

func TestAMembershipChangeReachesOnlyTheProjectWhoseMemberMoved(t *testing.T) {
	t.Parallel()
	rig := newFeedRig(t)
	feedPriority(t, rig, "old-work", "Work before the move")
	feedPriority(t, rig, "new-work", "Work after the move")
	old := rig.Issue(t, apitest.OtherControllerProject, "Former parent", map[string]any{"advances": []string{"old-work"}})
	next := rig.Issue(t, apitest.OtherControllerProject, "New parent", map[string]any{"advances": []string{"new-work"}})
	child := rig.Issue(t, apitest.BrokerTestProject, "Moved child", map[string]any{"parent": old.Key})
	grandchild := rig.Issue(t, apitest.BrokerTestProject, "Grandchild stays with child", map[string]any{"parent": child.Key})
	from := apitest.LastEventID(t, rig.Database)
	feedIssuePatch(t, rig, child.Key, map[string]any{"parent": next.Key})
	requireFeedChanges(t, rig.Database, from, "issue.updated", map[string][]model.ControllerFeedChange{
		apitest.BrokerTestProject: {feedMembership(child, "new-work", true), feedMembership(child, "old-work", false), feedMembership(grandchild, "new-work", true), feedMembership(grandchild, "old-work", false)},
	})
	from = apitest.LastEventID(t, rig.Database)
	feedIssuePatch(t, rig, child.Key, map[string]any{"advances": []string{"new-work"}})
	requireFeedChanges(t, rig.Database, from, "", nil)
	feedIssuePatch(t, rig, child.Key, map[string]any{"advances": []string{"old-work", "new-work"}})
	requireFeedChanges(t, rig.Database, from, "issue.updated", map[string][]model.ControllerFeedChange{
		apitest.BrokerTestProject: {feedMembership(child, "old-work", true), feedMembership(grandchild, "old-work", true)},
	})
}

func TestADeleteReachesThePreDeleteMemberProjects(t *testing.T) {
	t.Parallel()
	rig := newFeedRig(t)
	const id = "retire"
	feedPriority(t, rig, id, "Retire this priority")
	parent := rig.Issue(t, apitest.BrokerTestProject, "Own member", map[string]any{"advances": []string{id}})
	child := rig.Issue(t, apitest.OtherControllerProject, "Inherited member", map[string]any{"parent": parent.Key})
	feedIssuePatch(t, rig, child.Key, map[string]any{"status": "done"})
	from := apitest.LastEventID(t, rig.Database)
	apitest.RequireTaken(t, "delete a priority", rig.AsPerson(t, http.MethodDelete, "/api/v1/priorities/"+id, nil), http.StatusNoContent)
	change := model.ControllerFeedChange{Kind: "priority", Priority: id, Title: "Retire this priority", Field: "deleted", Before: new("live"), After: new("gone")}
	requireFeedChanges(t, rig.Database, from, "priority.updated", map[string][]model.ControllerFeedChange{apitest.BrokerTestProject: {change}, apitest.OtherControllerProject: {change}})
	if got := apitest.CountRows(t, rig.Database, `select count(*) from priority_members where priority_id = $1`, id); got != 2 {
		t.Fatalf("the deleted priority's retained member pairs = %d, want 2", got)
	}
}

func TestAPriorityCreateSendsNothing(t *testing.T) {
	t.Parallel()
	rig := newFeedRig(t)
	from := apitest.LastEventID(t, rig.Database)
	feedPriority(t, rig, "new-priority", "A priority without members")
	if n := apitest.CountRows(t, rig.Database, `select count(*) from events where id > $1 and type = 'priority.updated'`, from); n != 1 {
		t.Fatalf("raw create events = %d, want one", n)
	}
	requireFeedChanges(t, rig.Database, from, "", nil)
}

func TestStatusCommentPlanAndOwnerEditsSendNothing(t *testing.T) {
	t.Parallel()
	rig := newFeedRig(t)
	const id = "quiet"
	feedPriority(t, rig, id, "Quiet priority")
	issue := rig.Issue(t, apitest.BrokerTestProject, "Ordinary issue updates", map[string]any{"advances": []string{id}, "priority": 1})
	neighbour := rig.Issue(t, apitest.BrokerTestProject, "The next issue on the board", nil)
	from := apitest.LastEventID(t, rig.Database)
	feedIssuePatch(t, rig, issue.Key, map[string]any{"status": "in_progress", "priority": 1})
	feedIssuePatch(t, rig, issue.Key, map[string]any{"rank": map[string]string{"after": neighbour.Key}})
	apitest.RequireTaken(t, "comment", rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{"body": "Work continues."}), http.StatusCreated)
	apitest.RequireTaken(t, "write the plan", rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{"name": "plan.md", "content": "# Plan\n"}), http.StatusCreated)
	feedPriorityPatch(t, rig, id, map[string]any{"title": "Quiet priority", "owner": "bob", "description": "Just details."})
	requireFeedChanges(t, rig.Database, from, "", nil)
}

func TestAProjectWithoutAControllerPublicationQueuesItsFeed(t *testing.T) {
	t.Parallel()
	rig := testserver.NewControllerAPIRig(t, testserver.TestServerOptions{ControllerFeedWrites: true})
	rig.PublishRevision(t, apitest.BrokerTestProject, nil, 0)
	const id = "shared-priority"
	feedPriority(t, rig, id, "Before the edit")
	parent := rig.Issue(t, apitest.BrokerTestProject, "Parent serving the priority", map[string]any{"advances": []string{id}})
	from := apitest.LastEventID(t, rig.Database)
	child := rig.Issue(t, apitest.OtherControllerProject, "Child inherits the priority membership", map[string]any{"parent": parent.Key})
	requireFeedChanges(t, rig.Database, from, "issue.created", map[string][]model.ControllerFeedChange{
		apitest.OtherControllerProject: {
			{Kind: "created", Issue: child.Key, Title: child.Title, After: new("triage")},
			{Kind: "membership", Issue: child.Key, Title: child.Title, Priority: id, Before: new("not served"), After: new("served")},
		},
	})
	from = apitest.LastEventID(t, rig.Database)
	feedIssuePatch(t, rig, child.Key, map[string]any{"status": "done"})
	requireFeedChanges(t, rig.Database, from, "issue.closed", map[string][]model.ControllerFeedChange{
		apitest.OtherControllerProject: {{Kind: "closed", Issue: child.Key, Title: child.Title, Before: new("triage"), After: new("done")}},
	})
	from = apitest.LastEventID(t, rig.Database)
	feedPriorityPatch(t, rig, id, map[string]any{"title": "After the edit"})
	change := model.ControllerFeedChange{Kind: "priority", Priority: id, Title: "After the edit", Field: "title", Before: new("Before the edit"), After: new("After the edit")}
	requireFeedChanges(t, rig.Database, from, "priority.updated", map[string][]model.ControllerFeedChange{
		apitest.BrokerTestProject: {change}, apitest.OtherControllerProject: {change},
	})
}

func TestACloseWithALevelEditIsOneCopy(t *testing.T) {
	t.Parallel()
	rig := newFeedRig(t)
	issue := rig.Issue(t, apitest.BrokerTestProject, "Close and reprioritize", map[string]any{"priority": 3})
	from := apitest.LastEventID(t, rig.Database)
	feedIssuePatch(t, rig, issue.Key, map[string]any{"status": "done", "priority": 1})
	requireFeedChanges(t, rig.Database, from, "issue.closed", map[string][]model.ControllerFeedChange{
		apitest.BrokerTestProject: {
			{Kind: "closed", Issue: issue.Key, Title: issue.Title, Before: new("triage"), After: new("done")},
			feedLevel(issue, "priority", new("3"), new("1")), feedLevel(issue, "resolved_priority", new("3"), new("1")),
		},
	})
}

func TestAFailedWriteLeavesNoCopy(t *testing.T) {
	t.Parallel()
	rig := newFeedRig(t)
	issue := rig.Issue(t, apitest.BrokerTestProject, "Refuse this close at commit", nil)
	from := apitest.LastEventID(t, rig.Database)
	apitest.SeedExec(t, rig.Database, "deferred feed refusal", `
		create function refuse_feed_commit() returns trigger language plpgsql as $$
		begin raise exception 'test refuses the feed at commit'; end; $$`)
	apitest.SeedExec(t, rig.Database, "a deferred constraint on the new copy", `
		create constraint trigger refuse_feed_commit after insert on events
		deferrable initially deferred for each row when (new.type = 'controller.feed')
		execute function refuse_feed_commit()`)
	response := rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{"status": "done"})
	apitest.RequireTaken(t, "refuse at commit", response, http.StatusInternalServerError)
	var status string
	if err := rig.Database.Pool.QueryRow(t.Context(), `select status from issues where key = $1`, issue.Key).Scan(&status); err != nil || status != "triage" {
		t.Fatalf("issue status after refusal = %q, err=%v", status, err)
	}
	if got := apitest.CountRows(t, rig.Database, `select count(*) from events where id > $1 and issue_key = $2`, from, issue.Key); got != 0 {
		t.Fatalf("refused write left %d issue events", got)
	}
	requireFeedChanges(t, rig.Database, from, "", nil)
	apitest.SeedExec(t, rig.Database, "remove the deferred refusal", `drop trigger refuse_feed_commit on events`)
	feedIssuePatch(t, rig, issue.Key, map[string]any{"status": "done"})
	requireFeedChanges(t, rig.Database, from, "issue.closed", map[string][]model.ControllerFeedChange{
		apitest.BrokerTestProject: {{Kind: "closed", Issue: issue.Key, Title: issue.Title, Before: new("triage"), After: new("done")}},
	})
}

func TestAnIssueImportReplaySendsNoSecondCopy(t *testing.T) {
	t.Parallel()
	rig := newFeedRig(t)
	from := apitest.LastEventID(t, rig.Database)
	body := apitest.ControllerIssueBody(apitest.BrokerTestProject, "Import this issue once", map[string]any{"external": "example/widgets#147"})
	for _, status := range []int{http.StatusCreated, http.StatusOK} {
		apitest.RequireTaken(t, "import the same external issue", rig.AsPerson(t, http.MethodPost, "/api/v2/issues", body), status)
	}
	feeds := feedEvents(t, rig.Database, from)
	if len(feeds) != 1 || feeds[0].Write.EventType != "issue.created" || feeds[0].Project != apitest.BrokerTestProject {
		t.Fatalf("replayed creation feeds = %+v, want one issue.created copy", feeds)
	}
}

func TestAPriorityTitleAndRankEditGivesOneCopyWithBothValues(t *testing.T) {
	t.Parallel()
	rig := newFeedRig(t)
	feedPriority(t, rig, "first", "Already first")
	feedPriority(t, rig, "moved", "Old title")
	rig.Issue(t, apitest.BrokerTestProject, "Member of moved only", map[string]any{"advances": []string{"moved"}})
	rig.Issue(t, apitest.OtherControllerProject, "Member of first only", map[string]any{"advances": []string{"first"}})
	var before, after string
	rank := func(dest *string) {
		t.Helper()
		if err := rig.Database.Pool.QueryRow(t.Context(), `select attributes->>'rank' from priority_nodes where id = 'moved' and kind = 'priority'`).Scan(dest); err != nil {
			t.Fatal(err)
		}
	}
	rank(&before)
	from := apitest.LastEventID(t, rig.Database)
	logs, logger := apitest.ServerLog()
	api.ServerDepsForTest(rig.Served).Logger = logger
	ctx := t.Context()
	competing, err := rig.Database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer competing.Rollback(ctx)
	project := store.ProjectOwner(apitest.BrokerTestProject)
	if err := store.LockOwner(ctx, competing, project); err != nil {
		t.Fatal(err)
	}
	request := apitest.WithPerson(apitest.BrokerRequest(t, http.MethodPatch, "/api/v1/priorities/moved", map[string]any{
		"title": "New title", "rank": map[string]any{"before": "first"},
	}, "", ""), apitest.BrokerTestPerson).WithContext(ctx)
	answer := make(chan *httptest.ResponseRecorder, 1)
	go func() { answer <- rig.Serve(request) }()
	waitForFeedWriterOwner(t, competing, project, answer)
	t.Logf("PostgreSQL reported the priority PATCH waiting on the competing %s lock", project.LockKey())
	_, rankErr := competing.Exec(ctx, `select pg_advisory_xact_lock(hashtext('priority-rank'))`)
	if rankErr != nil {
		if err := competing.Rollback(ctx); err != nil {
			t.Fatalf("release the competing transaction after %v: %v", rankErr, err)
		}
		response := apitest.AwaitResponse(t, answer)
		t.Fatalf("competing priority-rank lock: %v. The PATCH answered %d: %s", rankErr, response.Code, response.Body)
	}
	if err := competing.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	response := apitest.AwaitResponse(t, answer)
	if response.Code != http.StatusOK {
		t.Fatalf("priority PATCH answered %d: %s\nDispatch log: %s", response.Code, response.Body, logs.String())
	}
	rank(&after)
	if after >= before || after == "" {
		t.Fatalf("priority did not move up: %q then %q", before, after)
	}
	requireFeedChanges(t, rig.Database, from, "priority.updated", map[string][]model.ControllerFeedChange{
		apitest.BrokerTestProject: {
			{Kind: "priority", Priority: "moved", Title: "New title", Field: "title", Before: new("Old title"), After: new("New title")},
			{Kind: "priority", Priority: "moved", Title: "New title", Field: "rank", Before: &before, After: &after},
		},
	})
}

func TestAFeedWriteAndAProjectWriteDoNotDeadlock(t *testing.T) {
	t.Parallel()
	rig := newFeedRig(t)
	parent := rig.Issue(t, apitest.BrokerTestProject, "Root that changes level", map[string]any{"priority": 1})
	rig.Issue(t, apitest.OtherControllerProject, "Child taking the new level", map[string]any{"parent": parent.Key})
	from := apitest.LastEventID(t, rig.Database)
	for i := range 100 {
		patch := make(chan *httptest.ResponseRecorder, 1)
		publish := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			patch <- rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+parent.Key, map[string]any{"priority": 2 - i%2})
		}()
		go func() {
			publish <- rig.Publish(t, apitest.BrokerTestProject, new(fmt.Sprintf("controller-%d", i)), int64(i+1))
		}()
		apitest.RequireTaken(t, "move the issue level", apitest.AwaitResponse(t, patch), http.StatusOK)
		apitest.RequireTaken(t, "publish during the issue write", apitest.AwaitResponse(t, publish), http.StatusOK)
	}
	if n := len(feedEvents(t, rig.Database, from)); n != 200 {
		t.Fatalf("200 project copies owed after 100 changes, got %d", n)
	}
}

func seedIssueNumberWithLargerOwnerHash(t *testing.T, database *store.Store, project store.Owner) {
	t.Helper()
	var number int
	keyPattern := store.IssueOwner(project.Key + "-__number__").LockKey()
	if err := database.Pool.QueryRow(t.Context(), `
		select n from generate_series(1, 10000) n
		where hashtext(replace($1, '__number__', n::text)) > hashtext($2) order by n limit 1
	`, keyPattern, project.LockKey()).Scan(&number); err != nil {
		t.Fatalf("choose an issue whose lock hash sorts after the project: %v", err)
	}
	apitest.SeedExec(t, database, "select the adverse issue number", `update projects set next_number = $2 where key = $1`, project.Key, number)
}

func TestAFeedPatchAndAMovingThreadReadDoNotDeadlock(t *testing.T) {
	t.Parallel()
	rig := newFeedRig(t)
	project := store.ProjectOwner(apitest.BrokerTestProject)
	seedIssueNumberWithLargerOwnerHash(t, rig.Database, project)
	issue := rig.Issue(t, apitest.BrokerTestProject, "Close during an Inbox mark", nil)
	comment := apitest.CreateThreadComment(t, rig.Handler, issue.Key, map[string]any{"body": "Ready?"}, "alice")
	reply := apitest.SessionComment(t, rig.Handler, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{"body": "Yes.", "reply_to": comment.ID})
	ctx := t.Context()
	mark, err := rig.Database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer mark.Rollback(ctx)
	if err := store.LockOwner(ctx, mark, store.IssueOwner(issue.Key)); err != nil {
		t.Fatal(err)
	}
	changed := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		changed <- rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{"priority": 2})
	}()
	testwait.Until(t, "the priority patch to wait on the thread's issue owner", func() (int, bool) {
		select {
		case response := <-changed:
			t.Fatalf("patch returned %d before the mark released the issue: %s", response.Code, response.Body.String())
		default:
		}
		waiters, err := storetest.LockWaiters(ctx, mark)
		if err != nil {
			t.Fatal(err)
		}
		return waiters, waiters >= 1
	})
	if _, err := mark.Exec(ctx, `set local lock_timeout = '150ms'`); err != nil {
		t.Fatal(err)
	}
	event, err := api.ServerMoveThreadReadInForTest(rig.Served, ctx, mark, model.Actor{Kind: "user", ID: "alice"}, comment.ID, reply.CreatedAt.UTC().Format(time.RFC3339Nano))
	if err != nil {
		t.Fatalf("move the read mark while the feed writer waits: %v", err)
	}
	if event == nil || event.Type != "user_thread_state.updated" {
		t.Fatalf("the test thread's read mark did not move: %+v", event)
	}
	if _, err := api.ServerAppendEventForTest(rig.Served, ctx, mark, *event); err != nil {
		t.Fatal(err)
	}
	if err := mark.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	apitest.RequireTaken(t, "move the priority after the mark commits", apitest.AwaitResponse(t, changed), http.StatusOK)
}

func TestAFeedPatchLocksIssueBeforeItsProjectRegardlessOfHashOrder(t *testing.T) {
	t.Parallel()
	rig := newFeedRig(t)
	project := store.ProjectOwner(apitest.BrokerTestProject)
	seedIssueNumberWithLargerOwnerHash(t, rig.Database, project)
	issue := rig.Issue(t, apitest.BrokerTestProject, "Issue whose owner locks after its project", nil)
	issueOwner := store.IssueOwner(issue.Key)
	blocked := make(chan *httptest.ResponseRecorder, 1)
	start := func() <-chan *httptest.ResponseRecorder {
		go func() {
			blocked <- rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{"priority": 2})
		}()
		return blocked
	}
	proveFeedWriterLockOrder(t, rig.Database, issueOwner, project, start)
	apitest.RequireTaken(t, "move priority after issue owner unlocks", apitest.AwaitResponse(t, blocked), http.StatusOK)
}

func proveFeedWriterLockOrder(t *testing.T, database *store.Store, first, later store.Owner, start func() <-chan *httptest.ResponseRecorder) {
	t.Helper()
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	if err := store.LockOwner(t.Context(), tx, first); err != nil {
		t.Fatal(err)
	}
	try := func(q store.Queryer, owner store.Owner) []store.Owner {
		t.Helper()
		held, err := store.TryLockOwners(t.Context(), q, owner)
		if err != nil {
			t.Fatal(err)
		}
		return held
	}
	if held := try(database.Pool, first); len(held) != 0 {
		t.Fatalf("control expected another transaction not to be able to lock %s", first.LockKey())
	}
	waitForFeedWriterOwner(t, tx, first, start())
	if held := try(tx, later); len(held) != 1 {
		t.Fatalf("the waiting writer already holds %s ahead of %s", later.LockKey(), first.LockKey())
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func waitForFeedWriterOwner(t *testing.T, holder pgx.Tx, owner store.Owner, answer <-chan *httptest.ResponseRecorder) {
	t.Helper()
	testwait.Until(t, "the writer to wait on "+owner.LockKey(), func() (int, bool) {
		select {
		case response := <-answer:
			t.Fatalf("writer answered %d before acquiring %s: %s", response.Code, owner.LockKey(), response.Body.String())
		default:
		}
		waiters, err := storetest.LockWaiters(t.Context(), holder)
		if err != nil {
			t.Fatal(err)
		}
		return waiters, waiters >= 1
	})
}

func TestAPriorityFeedLocksEveryMemberBeforeRecordingTheEdit(t *testing.T) {
	t.Parallel()
	rig := newFeedRig(t)
	feedPriority(t, rig, "shared-order", "Shared priority")
	rig.Issue(t, apitest.BrokerTestProject, "First project's member", map[string]any{"advances": []string{"shared-order"}})
	rig.Issue(t, apitest.OtherControllerProject, "Second project's member", map[string]any{"advances": []string{"shared-order"}})
	eventID := func(t *testing.T) int64 {
		t.Helper()
		var id int64
		if err := rig.Database.Pool.QueryRow(t.Context(), `
			select pg_sequence_last_value(pg_get_serial_sequence('events', 'id')::regclass)
		`).Scan(&id); err != nil {
			t.Fatalf("read the last allocated event ID: %v", err)
		}
		return id
	}
	for _, project := range []string{apitest.BrokerTestProject, apitest.OtherControllerProject} {
		t.Run(project, func(t *testing.T) {
			ctx := t.Context()
			holder, err := rig.Database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Rollback(ctx)
			owner := store.ProjectOwner(project)
			if err := store.LockOwner(ctx, holder, owner); err != nil {
				t.Fatal(err)
			}
			before := eventID(t)
			answer := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				answer <- rig.AsPerson(t, http.MethodPatch, "/api/v1/priorities/shared-order", map[string]any{"title": "Shared priority after " + project})
			}()
			waitForFeedWriterOwner(t, holder, owner, answer)
			if allocated := eventID(t); allocated != before {
				t.Errorf("the edit allocated event ID %d while waiting on %s; the last ID before the edit was %d", allocated, project, before)
			}
			if err := holder.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			apitest.RequireTaken(t, "edit the priority after the project unlocks", apitest.AwaitResponse(t, answer), http.StatusOK)
			if allocated := eventID(t); allocated <= before {
				t.Errorf("the edit allocated no event after %s unlocked", project)
			}
		})
	}
}

type controllerFeedClaims struct{ apitest.ClaimedRole }

func (controllerFeedClaims) RoleClaim(_ context.Context, role string) (envoystore.RoleClaim, error) {
	return envoystore.RoleClaim{HolderSessionID: role + "-holder"}, nil
}

func TestAWriteAnswerDoesNotReportTheControllerCopy(t *testing.T) {
	t.Parallel()
	rig := newFeedRig(t)
	source := rig.Issue(t, apitest.BrokerTestProject, "Issue with a controller feed", map[string]any{"priority": 1})
	claims := controllerFeedClaims{}
	for _, attempt := range []struct {
		name    string
		resolve core.WriteDestinationResolver
		level   int
	}{
		{"resolved", func(ctx context.Context, envoy func() context.Context, ids []int64) ([]model.WriteEventDestinations, error) {
			return outbox.SelectWriteDestinations(ctx, envoy, outbox.Deps{Store: rig.Database, RoleClaims: claims, Sessions: claims}, ids)
		}, 2},
		{"unknown", func(context.Context, func() context.Context, []int64) ([]model.WriteEventDestinations, error) {
			return nil, fmt.Errorf("recipient lookup failed")
		}, 3},
	} {
		t.Run(attempt.name, func(t *testing.T) {
			api.ServerDepsForTest(rig.Served).ResolveWriteDestinations = attempt.resolve
			from := apitest.LastEventID(t, rig.Database)
			written := rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+source.Key, map[string]any{"priority": attempt.level})
			apitest.RequireTaken(t, "change the priority", written, http.StatusOK)
			var ordinaryID, feedID int64
			if err := rig.Database.Pool.QueryRow(t.Context(), `
				select (select id from events where id > $1 and issue_key = $2 and type = 'issue.updated'),
				       (select id from events where id > $1 and project_key = $3 and type = 'controller.feed')
			`, from, source.Key, apitest.BrokerTestProject).Scan(&ordinaryID, &feedID); err != nil {
				t.Fatalf("read the priority edit and its controller copy: %v", err)
			}
			recipients := apitest.DecodeBody[core.WriteRecipientFieldsForTest](t, written).Recipients
			if recipients == nil || !slices.Contains(recipients.EventIDs, ordinaryID) {
				t.Fatalf("write answer lost priority event %d: %s", ordinaryID, written.Body.String())
			}
			if slices.Contains(recipients.EventIDs, feedID) {
				t.Errorf("write answer exposed controller copy %d: %s", feedID, written.Body.String())
			}
			for _, item := range recipients.Items {
				if item.Kind == "role" && item.ID == "legion-brk-controller" {
					t.Errorf("write answer exposed the controller role: %s", written.Body.String())
				}
			}
		})
	}
}

func TestAForeignControllerCopyOmitsPrivateWriterProvenance(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Settle: time.Hour, ControllerFeedWrites: true})
	rig.MakePrivate(t)
	const title = "Private source plan"
	const cwd = "/workspace/private-plan"
	source := rig.Issue(t, apitest.PrivateTestProject, title, map[string]any{"priority": 1})
	child := rig.Issue(t, apitest.BrokerTestProject, "Public inheritor", map[string]any{"parent": source})
	from := apitest.LastEventID(t, rig.Database)
	response := rig.Send(t, apitest.NamingToken, http.MethodPatch, "/api/v1/issues/"+source, map[string]any{
		"priority": 2,
		"actor": map[string]any{
			"kind": "session", "id": apitest.BrokerTestSession,
			"origin": map[string]any{"cwd": cwd, "session_title": title},
		},
	})
	apitest.RequireTaken(t, "change the private issue level", response, http.StatusOK)
	feeds := feedEvents(t, rig.Database, from)
	if len(feeds) != 2 {
		t.Fatalf("expected a copy in each project, got %+v", feeds)
	}
	seenPublic, seenPrivate := false, false
	for _, feed := range feeds {
		switch feed.Project {
		case apitest.BrokerTestProject:
			seenPublic = true
			if len(feed.Changes) != 1 || feed.Changes[0].Issue != child || feed.Write.Actor.Kind != "session" || feed.Write.Actor.ID != apitest.BrokerTestSession || !feed.Write.Actor.Proven {
				t.Fatalf("public payload has the wrong issue or writer identity: %+v", feed)
			}
			encoded, err := json.Marshal(feed)
			if err != nil {
				t.Fatal(err)
			}
			for _, secret := range []string{source, title, cwd, apitest.PrivateTestProject} {
				if strings.Contains(string(encoded), secret) {
					t.Fatalf("the public payload includes %q: %s", secret, encoded)
				}
			}
		case apitest.PrivateTestProject:
			seenPrivate = true
			if feed.Write.Actor.Origin == nil || feed.Write.Actor.Origin.Cwd != cwd || feed.Write.Actor.Project == nil || *feed.Write.Actor.Project != apitest.PrivateTestProject {
				t.Fatalf("the same-project feed lost its writer provenance: %+v", feed.Write.Actor)
			}
		}
	}
	if !seenPublic || !seenPrivate {
		t.Fatalf("expected one copy in each of the public and private projects, got %+v", feeds)
	}
}

func TestAnExistingOutageWriteLocksItsIssueBeforeItsProject(t *testing.T) {
	t.Parallel()
	rig := testserver.NewOutageRig(t)
	api.ServerDepsForTest(rig.Served).ControllerFeedWrites = true
	const project = apitest.BrokerTestProject
	seedIssueNumberWithLargerOwnerHash(t, rig.Database, store.ProjectOwner(project))
	from := apitest.LastEventID(t, rig.Database)
	opened := rig.Send(t, "open", apitest.OutageJoin(1, 11, "first", "Can not start the first worker"))
	apitest.RequireTaken(t, "open the outage", opened, http.StatusOK)
	key := apitest.DecodeBody[core.LegionOutageRecord](t, opened).Issue
	for _, c := range []struct {
		key  string
		body map[string]any
	}{
		{"join", apitest.OutageJoin(1, 12, "second", "Can not start the second worker")},
		{"end", map[string]any{"action": "end", "item": 1, "effect": 13}},
	} {
		t.Run(c.key, func(t *testing.T) {
			answer := make(chan *httptest.ResponseRecorder, 1)
			start := func() <-chan *httptest.ResponseRecorder {
				go func() { answer <- rig.Send(t, c.key, c.body) }()
				return answer
			}
			if c.key == "end" {
				ready := make(chan struct{})
				resume := make(chan struct{})
				release := sync.OnceFunc(func() { close(resume) })
				defer release()
				rig.Served.Hooks.BeforeCloseOwnerLocks = func(ctx context.Context, _ string) {
					close(ready)
					select {
					case <-resume:
					case <-ctx.Done():
					}
				}
				defer func() { rig.Served.Hooks.BeforeCloseOwnerLocks = nil }()
				start()
				testwait.Receive(t, "the outage close to settle its documents", ready)
				start = func() <-chan *httptest.ResponseRecorder {
					release()
					return answer
				}
			}
			proveFeedWriterLockOrder(t, rig.Database, store.IssueOwner(key), store.ProjectOwner(project), start)
			apitest.RequireTaken(t, "write outage "+c.key, apitest.AwaitResponse(t, answer), http.StatusOK)
		})
	}
	apitest.RequireTaken(t, "replay outage end", rig.Send(t, "repeat-end", map[string]any{"action": "end", "item": 1, "effect": 13}), http.StatusOK)
	feeds := feedEvents(t, rig.Database, from)
	if len(feeds) != 2 || feeds[0].Write.EventType != "issue.created" || feeds[1].Write.EventType != "issue.closed" {
		t.Fatalf("outage create, join, end and replay produced %+v, want one creation and one close", feeds)
	}
}

func TestAnOutageCloseLocksRankProjectsInOwnerOrder(t *testing.T) {
	t.Parallel()
	rig := testserver.NewOutageRig(t)
	api.ServerDepsForTest(rig.Served).ControllerFeedWrites = true
	outageProject := store.ProjectOwner(apitest.BrokerTestProject)
	var earlierProject string
	if err := rig.Database.Pool.QueryRow(t.Context(), `
		select 'P' || n from generate_series(1, 10000) n
		where hashtext('project:P' || n) < hashtext($1) order by n limit 1
	`, outageProject.LockKey()).Scan(&earlierProject); err != nil {
		t.Fatalf("choose a project owner that sorts before %s: %v", outageProject.LockKey(), err)
	}
	created := rig.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": earlierProject, "name": earlierProject})
	apitest.RequireTaken(t, "create the earlier project", created, http.StatusCreated)
	blocker := apitest.CreatedIssue(t, "create the foreign blocker", rig.AsPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": earlierProject, "title": "Outage blocker", "force": true,
	}))
	opened := rig.Send(t, "open", apitest.OutageJoin(1, 11, "first", "Can not start the first worker"))
	apitest.RequireTaken(t, "open the outage", opened, http.StatusOK)
	key := apitest.DecodeBody[core.LegionOutageRecord](t, opened).Issue
	linked := rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"blocked_by": []string{blocker.Key}})
	apitest.RequireTaken(t, "link the outage to the foreign blocker", linked, http.StatusOK)

	answer := make(chan *httptest.ResponseRecorder, 1)
	start := func() <-chan *httptest.ResponseRecorder {
		finished := make(chan struct{})
		t.Cleanup(func() { testwait.Receive(t, "the outage close to finish", finished) })
		go func() {
			defer close(finished)
			answer <- rig.Send(t, "end", map[string]any{"action": "end", "item": 1, "effect": 12})
		}()
		return answer
	}
	proveFeedWriterLockOrder(t, rig.Database, store.ProjectOwner(earlierProject), outageProject, start)
	apitest.RequireTaken(t, "close the outage after the earlier project unlocks", apitest.AwaitResponse(t, answer), http.StatusOK)
}
