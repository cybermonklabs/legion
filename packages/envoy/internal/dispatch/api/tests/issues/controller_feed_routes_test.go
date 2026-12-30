//go:build testhooks

package issues_test

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type feedMutationFixture struct {
	api.MountedRoute
	write func(*testing.T, *testserver.ControllerAPIRig, api.MountedRoute)
}

func feedMutationFixtures() []feedMutationFixture {
	var fixtures []feedMutationFixture
	add := func(method, pattern string, write func(*testing.T, *testserver.ControllerAPIRig, api.MountedRoute)) {
		fixtures = append(fixtures, feedMutationFixture{api.MountedRoute{Method: method, Pattern: pattern}, write})
	}
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		add(http.MethodPost, prefix+"/issues", exerciseFeedIssueCreate)
		add(http.MethodPatch, prefix+"/issues/{key}", exerciseFeedIssuePatch)
		add(http.MethodPost, prefix+"/issues/{key}/status-writes", exerciseFeedMarkedClose)
		add(http.MethodPost, prefix+"/priorities", exerciseQuietPriorityCreate)
		add(http.MethodPatch, prefix+"/priorities/{id}", exerciseFeedPriorityPatch)
		add(http.MethodDelete, prefix+"/priorities/{id}", exerciseFeedPriorityDelete)
	}
	add(http.MethodPost, "/api/v1/issues/{key}/status-change", exerciseFeedStatusChange)
	add(http.MethodPost, "/api/v2/issues/{key}/close", exerciseFeedIssueClose)
	add(http.MethodPut, "/api/v2/issues/{key}/state", exerciseFeedStatusChange)
	add(http.MethodPost, "/api/v2/projects/{key}/legion-outages", exerciseFeedOutage)
	add(http.MethodPut, "/api/v2/going-runs/{id}/reversal", exerciseFeedGoingReversal)
	return fixtures
}

func feedMutationInventory(routes []core.ApiRoute) []string {
	var found []string
	for _, route := range routes {
		switch route.Method {
		case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		default:
			continue
		}
		shape := route.ShapeForAPI()
		request := shape.Request
		if route.Body.Kind == core.BodyStateUnionForAPI {
			request = route.Body.Arms["done"]
		}
		switch request.(type) {
		case core.CreateIssueInput, core.UpdateIssueInput, api.PatchIssueV2InputForTest, core.StatusChangeInput, api.IssueStatusWriteInputForTest,
			core.IssueCloseInput, issues.StateInput, core.LegionOutageInput, api.CreatePriorityInputForTest, api.PatchPriorityInputForTest:
		case core.ActorInput:
			if route.Method != http.MethodDelete || (route.Resource != "priorities" && route.Successor.Pattern != "/priorities/{id}") {
				continue
			}
		case nil:
			if _, reversal := shape.Response.(goingplan.Undo); !reversal {
				continue
			}
		default:
			continue
		}
		found = append(found, route.Method+" "+route.Pattern)
	}
	slices.Sort(found)
	return found
}

func TestControllerFeedMutationRouteCensus(t *testing.T) {
	t.Parallel()
	routes := api.ServerRoutesForTest(api.NewServerForTest(core.ServerFieldsForTest{}))
	var fixtures []string
	for _, fixture := range feedMutationFixtures() {
		fixtures = append(fixtures, fixture.Method+" "+fixture.Pattern)
	}
	slices.Sort(fixtures)

	inventory := feedMutationInventory(routes)
	if len(inventory) < 3 {
		t.Fatalf("route census UNKNOWN: recognized only %d mounted routes: %v", len(inventory), inventory)
	}
	uncovered := func(list []string) []string {
		return slices.DeleteFunc(slices.Clone(list), func(route string) bool { return slices.Contains(fixtures, route) })
	}

	for _, control := range []api.MountedRoute{
		{Method: http.MethodPost, Pattern: "/api/v2/issues/{key}/status-writes"},
		{Method: http.MethodPut, Pattern: "/api/v2/issues/{key}/state"},
	} {
		index := slices.IndexFunc(routes, func(route core.ApiRoute) bool {
			return route.Method == control.Method && route.Pattern == control.Pattern
		})
		if index < 0 {
			t.Fatalf("route census UNKNOWN: the control could not find %s %s in the mounted registry", control.Method, control.Pattern)
		}
		alias := routes[index]
		alias.Pattern += "-alias"
		withAlias := feedMutationInventory(append(slices.Clone(routes), alias))
		want := append(uncovered(inventory), control.Method+" "+alias.Pattern)
		slices.Sort(want)
		if got := uncovered(withAlias); !slices.Equal(got, want) {
			t.Fatalf("census control missed an uncovered matching route: got %v, want %v", got, want)
		}
		t.Logf("census control detected uncovered %s %s", control.Method, alias.Pattern)
	}

	if !slices.Equal(inventory, fixtures) {
		t.Fatalf("mounted feed-related routes %v; HTTP fixtures %v; uncovered routes %v", inventory, fixtures, uncovered(inventory))
	}
	t.Logf("recognized %d mounted routes with HTTP fixtures: %v", len(inventory), inventory)
}

func TestControllerFeedMutationRoutes(t *testing.T) {
	t.Parallel()
	rig := newFeedRig(t)
	for _, fixture := range feedMutationFixtures() {
		t.Run(fixture.Method+" "+fixture.Pattern, func(t *testing.T) {
			fixture.write(t, rig, fixture.MountedRoute)
		})
	}
}

func feedMutationPath(route api.MountedRoute, value string) string {
	return strings.NewReplacer("{key}", value, "{id}", value).Replace(route.Pattern)
}

func sendFeedMutation(t *testing.T, rig *testserver.ControllerAPIRig, route api.MountedRoute, value string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return rig.AsPerson(t, route.Method, feedMutationPath(route, value), body)
}

func feedMutationVersion(route api.MountedRoute) string {
	version, _, _ := strings.Cut(strings.TrimPrefix(route.Pattern, "/api/"), "/")
	return version
}

func feedClosed(issue model.Issue, before string) model.ControllerFeedChange {
	return model.ControllerFeedChange{Kind: "closed", Issue: issue.Key, Title: issue.Title, Before: &before, After: new("done")}
}

func exerciseFeedIssueCreate(t *testing.T, rig *testserver.ControllerAPIRig, route api.MountedRoute) {
	priority := "create-membership-" + feedMutationVersion(route)
	feedPriority(t, rig, priority, "The new issue serves this priority")
	parent := rig.Issue(t, apitest.OtherControllerProject, "Parent of the new issue", map[string]any{"advances": []string{priority}})
	for _, fields := range []map[string]any{{"parent": parent.Key}, {"external": "example/widgets-" + feedMutationVersion(route) + "#147"}} {
		const title = "Issue filed through the selected route"
		from := apitest.LastEventID(t, rig.Database)
		body := apitest.ControllerIssueBody(apitest.BrokerTestProject, title, fields)
		created := apitest.CreatedIssue(t, "create the issue", sendFeedMutation(t, rig, route, "", body))
		changes := []model.ControllerFeedChange{{Kind: "created", Issue: created.Key, Title: title, After: new("triage")}}
		if fields["parent"] != nil {
			changes = append(changes, feedMembership(created, priority, true))
		} else {
			replay := sendFeedMutation(t, rig, route, "", body)
			apitest.RequireTaken(t, "import the same GitHub issue again", replay, http.StatusOK)
			if again := apitest.DecodeBody[model.Issue](t, replay); again.Key != created.Key {
				t.Fatalf("the repeated import returned %s, want %s", again.Key, created.Key)
			}
		}
		requireFeedChanges(t, rig.Database, from, "issue.created", map[string][]model.ControllerFeedChange{apitest.BrokerTestProject: changes})
	}
}

func exerciseFeedIssuePatch(t *testing.T, rig *testserver.ControllerAPIRig, route api.MountedRoute) {
	const project = apitest.BrokerTestProject
	version := feedMutationVersion(route)
	priority, added := "patch-membership-"+version, "explicit-membership-"+version
	feedPriority(t, rig, priority, "Priority inherited from a parent")
	feedPriority(t, rig, added, "Priority explicitly served by the child")
	parent := rig.Issue(t, project, "Priority inherited here", map[string]any{"priority": 3, "advances": []string{priority}})
	child := rig.Issue(t, project, "Issue changed through the selected PATCH", nil)
	from := apitest.LastEventID(t, rig.Database)
	apitest.RequireTaken(t, "gain the parent's level and membership", sendFeedMutation(t, rig, route, child.Key, map[string]any{"parent": parent.Key}), http.StatusOK)
	requireFeedChanges(t, rig.Database, from, "issue.updated", map[string][]model.ControllerFeedChange{
		project: {feedLevel(child, "resolved_priority", nil, new("3")), feedMembership(child, priority, true)},
	})
	from = apitest.LastEventID(t, rig.Database)
	apitest.RequireTaken(t, "add explicit priority membership", sendFeedMutation(t, rig, route, child.Key, map[string]any{"advances": []string{added}}), http.StatusOK)
	requireFeedChanges(t, rig.Database, from, "issue.updated", map[string][]model.ControllerFeedChange{
		project: {feedMembership(child, added, true)},
	})
	from = apitest.LastEventID(t, rig.Database)
	apitest.RequireTaken(t, "give the issue its own priority level", sendFeedMutation(t, rig, route, child.Key, map[string]any{"priority": 2}), http.StatusOK)
	requireFeedChanges(t, rig.Database, from, "issue.updated", map[string][]model.ControllerFeedChange{
		project: {feedLevel(child, "priority", nil, new("2")), feedLevel(child, "resolved_priority", new("3"), new("2"))},
	})
	from = apitest.LastEventID(t, rig.Database)
	apitest.RequireTaken(t, "close the issue", sendFeedMutation(t, rig, route, child.Key, map[string]any{"status": "done"}), http.StatusOK)
	requireFeedChanges(t, rig.Database, from, "issue.closed", map[string][]model.ControllerFeedChange{project: {feedClosed(child, "triage")}})

	t.Run("fold", func(t *testing.T) {
		f := newFoldRig(t)
		api.ServerDepsForTest(f.rig.Served).ControllerFeedWrites = true
		issue := apitest.NewestEventPayload[model.IssueEventPayload](t, f.rig.Database, "issue.updated", f.child).Issue
		from := apitest.LastEventID(t, f.rig.Database)
		for range 2 {
			apitest.RequireTaken(t, "fold the child", f.owner.Send(t, route.Method, feedMutationPath(route, f.child), f.fold), http.StatusOK)
		}
		requireFeedChanges(t, f.rig.Database, from, "issue.closed", map[string][]model.ControllerFeedChange{project: {feedClosed(issue, "testing")}})
	})
	if route.Pattern == "/api/v2/issues/{key}" {
		exerciseFeedStatusChange(t, rig, route)
	}
}

func exerciseFeedStatusChange(t *testing.T, rig *testserver.ControllerAPIRig, route api.MountedRoute) {
	statusField := "status"
	if route.Method == http.MethodPut {
		statusField = "state"
	}
	if route.Method != http.MethodPatch {
		issue := rig.Issue(t, apitest.BrokerTestProject, "Close one issue through the status change form", nil)
		from := apitest.LastEventID(t, rig.Database)
		apitest.RequireTaken(t, "apply the status change without options", sendFeedMutation(t, rig, route, issue.Key, map[string]any{statusField: "done"}), http.StatusOK)
		requireFeedChanges(t, rig.Database, from, "issue.closed", map[string][]model.ControllerFeedChange{apitest.BrokerTestProject: {feedClosed(issue, "triage")}})
	}
	for _, option := range []string{"include_children", "unlink_children"} {
		t.Run(option, func(t *testing.T) {
			const project = apitest.BrokerTestProject
			parent := rig.Issue(t, project, "Close the parent through the status change form", map[string]any{"priority": 3})
			child := rig.Issue(t, project, "Apply the selected option to the child", map[string]any{"parent": parent.Key})
			from := apitest.LastEventID(t, rig.Database)
			body := map[string]any{statusField: "done", option: true, "dry_run": true}
			apitest.RequireTaken(t, "preview the status change", sendFeedMutation(t, rig, route, parent.Key, body), http.StatusOK)
			requireFeedChanges(t, rig.Database, from, "", nil)
			delete(body, "dry_run")
			apitest.RequireTaken(t, "apply the status change", sendFeedMutation(t, rig, route, parent.Key, body), http.StatusOK)
			wantChild, childEvent := feedClosed(child, "triage"), "issue.closed"
			if option == "unlink_children" {
				wantChild, childEvent = feedLevel(child, "resolved_priority", new("3"), nil), "issue.updated"
			}
			requireFeedMutationWrites(t, project, feedEvents(t, rig.Database, from),
				feedMutationWrite{childEvent, wantChild},
				feedMutationWrite{"issue.closed", feedClosed(parent, "triage")},
			)
		})
	}
}

type feedMutationWrite struct {
	event  string
	change model.ControllerFeedChange
}

func requireFeedMutationWrites(t *testing.T, project string, feeds []model.ControllerFeedEventPayload, writes ...feedMutationWrite) {
	t.Helper()
	if len(feeds) != len(writes) {
		t.Fatalf("got %d feeds, want one per source write (%d): %+v", len(feeds), len(writes), feeds)
	}
	var previous int64
	for i, write := range writes {
		feed := feeds[i]
		if feed.Project != project || feed.Write.EventType != write.event || !reflect.DeepEqual(feed.Changes, []model.ControllerFeedChange{write.change}) {
			t.Fatalf("feed %d = %+v, want one %s copy in %s for %+v", i, feed, write.event, project, write.change)
		}
		if feed.Write.EventID <= previous {
			t.Fatalf("feed %d claims source event %d after source event %d, want a later source event", i, feed.Write.EventID, previous)
		}
		previous = feed.Write.EventID
	}
}

func exerciseFeedMarkedClose(t *testing.T, rig *testserver.ControllerAPIRig, route api.MountedRoute) {
	issue := rig.Issue(t, apitest.BrokerTestProject, "Close through a marked status write", nil)
	from := apitest.LastEventID(t, rig.Database)
	writeID := uuid.NewString()
	body := map[string]any{"status": "done", "expected_sequence": apitest.IssueLastSeq(t, rig.Database, issue.Key), "write_id": writeID}
	apitest.RequireTaken(t, "close with the current sequence and a write ID", sendFeedMutation(t, rig, route, issue.Key, body), http.StatusOK)
	if source := apitest.NewestEventPayload[model.IssueEventPayload](t, rig.Database, "issue.closed", issue.Key); source.WriteID != writeID {
		t.Fatalf("source close carried write_id %q, want %q", source.WriteID, writeID)
	}
	requireFeedChanges(t, rig.Database, from, "issue.closed", map[string][]model.ControllerFeedChange{apitest.BrokerTestProject: {feedClosed(issue, "triage")}})
}

func exerciseFeedIssueClose(t *testing.T, _ *testserver.ControllerAPIRig, route api.MountedRoute) {
	t.Run("verified", func(t *testing.T) {
		rig := testserver.NewCloseRig(t, "FEEDCLOSE")
		api.ServerDepsForTest(rig.Served).ControllerFeedWrites = true
		rig.ApproveVerification(t, apitest.CheckStatesBlock("k1", apitest.CiCheckOrdinary, "The command exits successfully."))
		rig.ProtectedMerge(t, 70)
		rig.Record(t, "k1", "pass", apitest.HeadCommit)
		from := apitest.LastEventID(t, rig.Database)
		endpoint := core.ApiRoute{RouteRow: core.RouteRow{Method: route.Method, Pattern: feedMutationPath(route, rig.Issue)}}
		body := map[string]any{"request_id": uuid.NewString(), "expected_revision": rig.Revision(t)}
		request := testserver.TourRequest{As: rig.Daemon, Body: body}
		first := rig.Serve(rig.Request(t, endpoint, request, ""))
		testserver.WantClosed(t, first, core.CloseOutcomeClosedForTest)
		if again := rig.Serve(rig.Request(t, endpoint, request, "")); !sameCloseRecord(again, first) {
			t.Fatalf("verified close replay answered %d %s, want %d %s", again.Code, again.Body, first.Code, first.Body)
		}
		issue := model.Issue{Key: rig.Issue, Title: "A verified close"}
		requireFeedChanges(t, rig.Database, from, "issue.closed", map[string][]model.ControllerFeedChange{rig.Project: {feedClosed(issue, "triage")}})
	})
	t.Run("cancelled", func(t *testing.T) {
		f := newFoldRig(t)
		api.ServerDepsForTest(f.rig.Served).ControllerFeedWrites = true
		f.rig.MoveAsPerson(t, f.grandchild, "done")
		issue := apitest.NewestEventPayload[model.IssueEventPayload](t, f.rig.Database, "issue.updated", f.child).Issue
		from := apitest.LastEventID(t, f.rig.Database)
		body := map[string]any{"request_id": uuid.NewString(), "expected_revision": apitest.IssueLastSeq(t, f.rig.Database, f.child), "reason": "The parent cancels this work."}
		first := f.owner.Send(t, route.Method, feedMutationPath(route, f.child), body)
		testserver.WantClosed(t, first, core.CloseOutcomeClosedForTest)
		if again := f.owner.Send(t, route.Method, feedMutationPath(route, f.child), body); !sameCloseRecord(again, first) {
			t.Fatalf("cancelled close replay answered %d %s, want %d %s", again.Code, again.Body, first.Code, first.Body)
		}
		requireFeedChanges(t, f.rig.Database, from, "issue.closed", map[string][]model.ControllerFeedChange{apitest.BrokerTestProject: {feedClosed(issue, "testing")}})
	})
}

func exerciseFeedOutage(t *testing.T, _ *testserver.ControllerAPIRig, route api.MountedRoute) {
	rig := testserver.NewOutageRig(t)
	path := feedMutationPath(route, apitest.BrokerTestProject)
	api.ServerDepsForTest(rig.Served).ControllerFeedWrites = true
	from := apitest.LastEventID(t, rig.Database)
	opened := rig.SendTo(t, route.Method, path, "open", apitest.OutageJoin(1, 11, "first", "Cannot start the first worker"))
	apitest.RequireTaken(t, "open a new outage issue", opened, http.StatusOK)
	issue := model.Issue{Key: apitest.DecodeBody[core.LegionOutageRecord](t, opened).Issue, Title: "Legion outage 1"}
	requireFeedChanges(t, rig.Database, from, "issue.created", map[string][]model.ControllerFeedChange{
		apitest.BrokerTestProject: {{Kind: "created", Issue: issue.Key, Title: issue.Title, After: new("triage")}},
	})
	from = apitest.LastEventID(t, rig.Database)
	apitest.RequireTaken(t, "join the existing outage", rig.SendTo(t, route.Method, path, "join", apitest.OutageJoin(1, 12, "second", "Cannot start the second worker")), http.StatusOK)
	requireFeedChanges(t, rig.Database, from, "", nil)
	end := map[string]any{"action": "end", "item": 1, "effect": 13}
	apitest.RequireTaken(t, "end the outage", rig.SendTo(t, route.Method, path, "end", end), http.StatusOK)
	apitest.RequireTaken(t, "replay the ended effect under a new key", rig.SendTo(t, route.Method, path, "repeat-end", end), http.StatusOK)
	requireFeedChanges(t, rig.Database, from, "issue.closed", map[string][]model.ControllerFeedChange{apitest.BrokerTestProject: {feedClosed(issue, "triage")}})
}

func exerciseFeedGoingReversal(t *testing.T, _ *testserver.ControllerAPIRig, route api.MountedRoute) {
	w := testserver.NewCommandWitness(t)
	api.ServerDepsForTest(w.Server).ControllerFeedWrites = true
	const project = apitest.CommandWitnessProject
	parent := testserver.CreateTestIssue(t, w.Alice, project, "Tide forecast")
	apitest.RequireCommandStatus(t, "give the parent a priority", apitest.DispatchRequest(t, w.Alice, http.MethodPatch,
		"/api/v2/issues/"+parent, map[string]any{"priority": 3}, ""), http.StatusOK)
	const childTitle, createdTitle = "Check pier depth", "Publish the sailing timetable"
	child := model.Issue{Key: w.NewChild(t, childTitle, parent), Title: childTitle}
	path, client := w.Propose(t, "File timetable work and detach the pier check",
		agentwire.PlanChange{Tool: "dispatch_issue", Arguments: apitest.CommandJSON(t, map[string]string{"project": project, "title": createdTitle})},
		agentwire.PlanChange{Tool: "dispatch_issue_update", Arguments: apitest.CommandJSON(t, map[string]any{"issue": child.Key, "parent": nil})},
	)
	plan := w.ReadPlan(t, path)
	apitest.RequireCommandStatus(t, "approve both writes", w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}, apitest.CommandTick{Row: 1, Tick: true}), http.StatusOK)
	apitest.ApplyCommandRows(t, client, plan.Run, []int{0, 1})
	issues := w.Issues(t)
	index := slices.IndexFunc(issues, func(issue apitest.CommandIssue) bool { return issue.Title == createdTitle && issue.Status == "triage" })
	if index < 0 {
		t.Fatalf("the finished Going run did not create an open issue called %q: %+v", createdTitle, issues)
	}
	created := model.Issue{Key: issues[index].Key, Title: createdTitle}
	from := apitest.LastEventID(t, w.Db)
	for range 2 {
		answer := httptest.NewRecorder()
		w.Alice.ServeHTTP(answer, httptest.NewRequest(route.Method, feedMutationPath(route, plan.Run), nil))
		apitest.RequireCommandStatus(t, "reverse both landed issue writes", answer, http.StatusOK)
		undo := apitest.DecodeBody[goingplan.Undo](t, answer)
		if undo.Run != plan.Run || len(undo.Lines) != 2 {
			t.Fatalf("reversal did not return both rows: %s", answer.Body)
		}
	}
	requireFeedMutationWrites(t, project, feedEvents(t, w.Db, from),
		feedMutationWrite{"issue.updated", feedLevel(child, "resolved_priority", nil, new("3"))},
		feedMutationWrite{"issue.closed", feedClosed(created, "triage")},
	)
}

func exerciseQuietPriorityCreate(t *testing.T, rig *testserver.ControllerAPIRig, route api.MountedRoute) {
	id := "quiet-create-" + feedMutationVersion(route)
	from := apitest.LastEventID(t, rig.Database)
	apitest.RequireTaken(t, "create a named priority with no members", sendFeedMutation(t, rig, route, "", map[string]any{"id": id, "title": "New priority"}), http.StatusCreated)
	if n := apitest.CountRows(t, rig.Database, `select count(*) from events where id > $1 and type = 'priority.updated' and payload->>'id' = $2 and payload->>'change' = 'created'`, from, id); n != 1 {
		t.Fatalf("priority create wrote %d ordinary events, want one", n)
	}
	requireFeedChanges(t, rig.Database, from, "", nil)
}

func exerciseFeedPriorityPatch(t *testing.T, rig *testserver.ControllerAPIRig, route api.MountedRoute) {
	id, anchor := "edit-"+feedMutationVersion(route), "first-"+feedMutationVersion(route)
	feedPriority(t, rig, anchor, "Earlier priority")
	feedPriority(t, rig, id, "Old name")
	for _, project := range []string{apitest.BrokerTestProject, apitest.OtherControllerProject} {
		rig.Issue(t, project, "Issue serving the edited priority", map[string]any{"advances": []string{id}})
	}
	from := apitest.LastEventID(t, rig.Database)
	apitest.RequireTaken(t, "edit only the owner and description", sendFeedMutation(t, rig, route, id, map[string]any{"owner": "bob", "description": "New details."}), http.StatusOK)
	requireFeedChanges(t, rig.Database, from, "", nil)

	from = apitest.LastEventID(t, rig.Database)
	apitest.RequireTaken(t, "rename the priority", sendFeedMutation(t, rig, route, id, map[string]any{"title": "New name"}), http.StatusOK)
	title := model.ControllerFeedChange{Kind: "priority", Priority: id, Title: "New name", Field: "title", Before: new("Old name"), After: new("New name")}
	requireFeedChanges(t, rig.Database, from, "priority.updated", map[string][]model.ControllerFeedChange{apitest.BrokerTestProject: {title}, apitest.OtherControllerProject: {title}})

	rank := func() string {
		t.Helper()
		var result string
		if err := rig.Database.Pool.QueryRow(t.Context(), `select attributes->>'rank' from priority_nodes where id = $1 and kind = 'priority'`, id).Scan(&result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	before := rank()
	body := map[string]any{"rank": map[string]any{"before": anchor}}
	from = apitest.LastEventID(t, rig.Database)
	apitest.RequireTaken(t, "reorder the priority without renaming it", sendFeedMutation(t, rig, route, id, body), http.StatusOK)
	after := rank()
	if after == "" || after >= before {
		t.Fatalf("priority order moved from %q to %q, want an earlier rank", before, after)
	}
	change := model.ControllerFeedChange{Kind: "priority", Priority: id, Title: "New name", Field: "rank", Before: &before, After: &after}
	requireFeedChanges(t, rig.Database, from, "priority.updated", map[string][]model.ControllerFeedChange{apitest.BrokerTestProject: {change}, apitest.OtherControllerProject: {change}})
}

func exerciseFeedPriorityDelete(t *testing.T, rig *testserver.ControllerAPIRig, route api.MountedRoute) {
	id := "delete-" + feedMutationVersion(route)
	const title = "Priority to be deleted"
	feedPriority(t, rig, id, title)
	rig.Issue(t, apitest.BrokerTestProject, "Issue serving the deleted priority", map[string]any{"advances": []string{id}})
	from := apitest.LastEventID(t, rig.Database)
	apitest.RequireTaken(t, "delete a priority with a member", sendFeedMutation(t, rig, route, id, nil), http.StatusNoContent)
	requireFeedChanges(t, rig.Database, from, "priority.updated", map[string][]model.ControllerFeedChange{
		apitest.BrokerTestProject: {{Kind: "priority", Priority: id, Title: title, Field: "deleted", Before: new("live"), After: new("gone")}},
	})
}
