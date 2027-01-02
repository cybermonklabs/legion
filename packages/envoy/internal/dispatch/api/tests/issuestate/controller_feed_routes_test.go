//go:build testhooks

package issuestate_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
		add(http.MethodPatch, prefix+"/priorities/{id}", exerciseFeedPriorityPatch)
	}
	add(http.MethodPost, "/api/v1/issues/{key}/status-change", exerciseFeedStatusChange)
	add(http.MethodPost, "/api/v2/issues/{key}/status-writes", exerciseFeedMarkedClose)
	add(http.MethodPost, "/api/v2/priorities", exerciseQuietPriorityCreate)
	add(http.MethodDelete, "/api/v2/priorities/{id}", exerciseFeedPriorityDelete)
	add(http.MethodPost, "/api/v2/issues/{key}/close", exerciseFeedIssueClose)
	add(http.MethodPost, "/api/v2/projects/{key}/legion-outages", exerciseFeedOutage)
	add(http.MethodPost, "/api/internal/projects/{key}/outages", exerciseFeedOutage)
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
		switch shape.Request.(type) {
		case issuekit.CreateIssueInput, core.UpdateIssueInput, api.PatchIssueV2InputForTest, issuekit.StatusChangeInput, api.IssueStatusWriteInputForTest,
			core.IssueCloseInput, core.LegionOutageInput, api.CreatePriorityInputForTest, api.PatchPriorityInputForTest:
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

	const marked = "/api/v2/issues/{key}/status-writes"
	index := slices.IndexFunc(routes, func(route core.ApiRoute) bool {
		return route.Method == http.MethodPost && route.Pattern == marked
	})
	if index < 0 {
		t.Fatalf("route census UNKNOWN: the control could not find POST %s in the mounted registry", marked)
	}
	alias := routes[index]
	alias.Pattern += "-alias"
	withAlias := feedMutationInventory(append(slices.Clone(routes), alias))
	want := append(uncovered(inventory), "POST "+alias.Pattern)
	slices.Sort(want)
	if got := uncovered(withAlias); !slices.Equal(got, want) {
		t.Fatalf("census control missed an uncovered matching route: got %v, want %v", got, want)
	}
	t.Logf("census control detected uncovered POST %s", alias.Pattern)

	if !slices.Equal(inventory, fixtures) {
		t.Fatalf("mounted feed-related routes %v; HTTP fixtures %v; uncovered routes %v", inventory, fixtures, uncovered(inventory))
	}
	t.Logf("recognized %d mounted routes with HTTP fixtures: %v", len(inventory), inventory)
}

// TestControllerFeedMutationRoutes writes through each mounted route that creates or closes an
// issue or changes a priority. Main's trigger gives each project the write affects exactly one
// controller.feed, naming the issues the write touches and no priority, also when the write is
// replayed; a refused close, a dry run, an outage join, a priority creation and an edit of a
// priority's owner and description give none.
func TestControllerFeedMutationRoutes(t *testing.T) {
	t.Parallel()
	rig := newTriggerFeedRig(t)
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

type feedStep struct {
	eventType, issue, text string
}

func requireFeedSequence(t *testing.T, database *store.Store, what string, since int64, project string, steps ...feedStep) {
	t.Helper()
	feeds := feedsSince(t, database, since)
	if len(feeds) != 1 || len(feeds[project]) != len(steps) {
		t.Fatalf("%s: feeds %+v, want %d to %s alone, one per source write", what, feeds, len(steps), project)
	}
	for i, step := range steps {
		feed := feeds[project][i]
		if source := sourceEventID(t, database, step.issue, step.eventType); feed.payload.Write.EventType != step.eventType || feed.payload.Write.EventID != source {
			t.Errorf("%s: feed %d names the write %s %d, want %s %d of %s", what, i, feed.payload.Write.EventType, feed.payload.Write.EventID, step.eventType, source, step.issue)
		}
		requireFeedText(t, what, feed, step.text)
	}
}

func requireOneIssueFeed(t *testing.T, database *store.Store, what string, since int64, eventType, project, issue, kind, text string) {
	t.Helper()
	feeds := requireOneFeedEach(t, database, what, since, eventType, sourceEventID(t, database, issue, eventType), kind, map[string][]string{project: {issue}})
	requireFeedText(t, what, feeds[project], text)
}

// requirePriorityFeeds holds that the latest write of the priority id since wrote one feed to each
// project of members, that says "A strategic priority that KEYS serve was DONE" of that project's
// issues that serve it, holds each of those issues alone with field, and names neither the priority
// nor any of hidden.
func requirePriorityFeeds(t *testing.T, database *store.Store, what string, since int64, id, field, done string, members map[string][]string, hidden ...string) {
	t.Helper()
	feeds := requireOneFeedEach(t, database, what, since, "priority.updated", latestPriorityWrite(t, database, id), "priority", members)
	for project, feed := range feeds {
		serve := " serve"
		if len(members[project]) == 1 {
			serve = " serves"
		}
		requireFeedText(t, what, feed, "A strategic priority that "+strings.Join(members[project], ", ")+serve+" was "+done)
		for _, change := range feed.payload.Changes {
			if change != (model.ControllerFeedChange{Kind: change.Kind, Issue: change.Issue, Field: field}) {
				t.Errorf("%s: %s's feed holds the change %+v, want an issue alone with field %q", what, project, change, field)
			}
		}
		requireFeedOmits(t, what, feed, append([]string{id}, hidden...)...)
	}
}

func priorityRank(t *testing.T, database *store.Store, id string) string {
	t.Helper()
	var rank string
	if err := database.Pool.QueryRow(t.Context(), `select attributes->>'rank' from priority_nodes where id = $1 and kind = 'priority'`, id).Scan(&rank); err != nil {
		t.Fatalf("read the rank of priority %s: %v", id, err)
	}
	return rank
}

func exerciseFeedIssueCreate(t *testing.T, rig *testserver.ControllerAPIRig, route api.MountedRoute) {
	priority := "create-membership-" + feedMutationVersion(route)
	createFeedPriority(t, rig, priority, "The new issue serves this priority")
	parent := rig.Issue(t, apitest.OtherControllerProject, "Parent of the new issue", map[string]any{"advances": []string{priority}})
	for _, fields := range []map[string]any{{"parent": parent.Key}, {"external": "example/widgets-" + feedMutationVersion(route) + "#147"}} {
		const title = "Issue filed through the selected route"
		since := newestEventID(t, rig.Database)
		body := apitest.ControllerIssueBody(apitest.BrokerTestProject, title, fields)
		created := apitest.CreatedIssue(t, "create the issue", sendFeedMutation(t, rig, route, "", body))
		if fields["external"] != nil {
			replay := sendFeedMutation(t, rig, route, "", body)
			apitest.RequireTaken(t, "import the same GitHub issue again", replay, http.StatusOK)
			if again := apitest.DecodeBody[model.Issue](t, replay); again.Key != created.Key {
				t.Fatalf("the repeated import returned %s, want %s", again.Key, created.Key)
			}
		}
		requireOneIssueFeed(t, rig.Database, "a create", since, "issue.created", apitest.BrokerTestProject, created.Key, "created", "Created "+created.Key+": "+title)
	}
}

func exerciseFeedIssuePatch(t *testing.T, rig *testserver.ControllerAPIRig, route api.MountedRoute) {
	const project = apitest.BrokerTestProject
	version := feedMutationVersion(route)
	inherited, added := "patch-membership-"+version, "explicit-membership-"+version
	createFeedPriority(t, rig, inherited, "Priority inherited from a parent")
	createFeedPriority(t, rig, added, "Priority explicitly served by the child")
	parent := rig.Issue(t, project, "Priority inherited here", map[string]any{"priority": 3, "advances": []string{inherited}})
	child := rig.Issue(t, project, "Issue changed through the selected PATCH", nil)
	patch := func(what string, fields map[string]any) int64 {
		t.Helper()
		since := newestEventID(t, rig.Database)
		apitest.RequireTaken(t, what, sendFeedMutation(t, rig, route, child.Key, fields), http.StatusOK)
		return since
	}

	since := patch("gain the parent's priority and membership", map[string]any{"parent": parent.Key})
	requireOneIssueFeed(t, rig.Database, "a move under a parent", since, "issue.updated", project, child.Key, "level",
		"The priority of "+child.Key+" is now P3\n"+child.Key+" now serves another strategic priority")

	since = patch("serve a priority explicitly", map[string]any{"advances": []string{added}})
	requireOneIssueFeed(t, rig.Database, "an explicit membership", since, "issue.updated", project, child.Key, "membership",
		child.Key+" now serves another strategic priority")

	since = patch("give the issue its own priority", map[string]any{"priority": 2})
	requireOneIssueFeed(t, rig.Database, "an own priority", since, "issue.updated", project, child.Key, "level", "The own priority of "+child.Key+" is now P2")

	since = patch("close the issue", map[string]any{"status": "done"})
	requireOneIssueFeed(t, rig.Database, "a close", since, "issue.closed", project, child.Key, "closed", "Closed "+child.Key+": Issue changed through the selected PATCH")

	t.Run("fold", func(t *testing.T) {
		f := newFoldRig(t)
		publishFeeds(t, f.rig.Database, project)
		title := apitest.NewestEventPayload[model.IssueEventPayload](t, f.rig.Database, "issue.updated", f.child).Title
		since := newestEventID(t, f.rig.Database)
		for range 2 {
			apitest.RequireTaken(t, "fold the child", f.owner.Send(t, route.Method, feedMutationPath(route, f.child), f.fold), http.StatusOK)
		}
		requireOneIssueFeed(t, f.rig.Database, "a fold and its replay", since, "issue.closed", project, f.child, "closed", "Closed "+f.child+": "+title)
	})
	if route.Pattern == "/api/v2/issues/{key}" {
		exerciseFeedStatusChange(t, rig, route)
	}
}

func exerciseFeedStatusChange(t *testing.T, rig *testserver.ControllerAPIRig, route api.MountedRoute) {
	const project = apitest.BrokerTestProject
	if route.Method == http.MethodPost {
		const title = "Close one issue through the status change form"
		issue := rig.Issue(t, project, title, nil)
		since := newestEventID(t, rig.Database)
		apitest.RequireTaken(t, "apply the status change without options", sendFeedMutation(t, rig, route, issue.Key, map[string]any{"status": "done"}), http.StatusOK)
		requireOneIssueFeed(t, rig.Database, "a status change", since, "issue.closed", project, issue.Key, "closed", "Closed "+issue.Key+": "+title)
	}
	for _, option := range []string{"include_children", "unlink_children"} {
		t.Run(option, func(t *testing.T) {
			const parentTitle, childTitle = "Close the parent through the status change form", "Apply the selected option to the child"
			parent := rig.Issue(t, project, parentTitle, map[string]any{"priority": 3})
			child := rig.Issue(t, project, childTitle, map[string]any{"parent": parent.Key})
			since := newestEventID(t, rig.Database)
			body := map[string]any{"status": "done", option: true, "dry_run": true}
			apitest.RequireTaken(t, "preview the status change", sendFeedMutation(t, rig, route, parent.Key, body), http.StatusOK)
			requireNoFeeds(t, rig.Database, "a dry run", since)
			delete(body, "dry_run")
			apitest.RequireTaken(t, "apply the status change", sendFeedMutation(t, rig, route, parent.Key, body), http.StatusOK)
			first := feedStep{"issue.closed", child.Key, "Closed " + child.Key + ": " + childTitle}
			if option == "unlink_children" {
				first = feedStep{"issue.updated", child.Key, "The priority of " + child.Key + " is now none"}
			}
			requireFeedSequence(t, rig.Database, option, since, project, first, feedStep{"issue.closed", parent.Key, "Closed " + parent.Key + ": " + parentTitle})
		})
	}
}

func exerciseFeedMarkedClose(t *testing.T, rig *testserver.ControllerAPIRig, route api.MountedRoute) {
	const title = "Close through a marked status write"
	issue := rig.Issue(t, apitest.BrokerTestProject, title, nil)
	since := newestEventID(t, rig.Database)
	writeID := uuid.NewString()
	body := map[string]any{"status": "done", "expected_sequence": apitest.IssueLastSeq(t, rig.Database, issue.Key), "write_id": writeID}
	apitest.RequireTaken(t, "close with the current sequence and a write ID", sendFeedMutation(t, rig, route, issue.Key, body), http.StatusOK)
	if source := apitest.NewestEventPayload[model.IssueEventPayload](t, rig.Database, "issue.closed", issue.Key); source.WriteID != writeID {
		t.Fatalf("source close carried write_id %q, want %q", source.WriteID, writeID)
	}
	requireOneIssueFeed(t, rig.Database, "a marked close", since, "issue.closed", apitest.BrokerTestProject, issue.Key, "closed", "Closed "+issue.Key+": "+title)
}

func exerciseFeedIssueClose(t *testing.T, _ *testserver.ControllerAPIRig, route api.MountedRoute) {
	t.Run("verified", func(t *testing.T) {
		rig := testserver.NewCloseRig(t, "FEEDCLOSE")
		publishFeeds(t, rig.Database, rig.Project)
		rig.ApproveVerification(t, apitest.CheckStatesBlock("k1", apitest.CiCheckOrdinary, "The command exits successfully."))
		rig.ProtectedMerge(t, 70)
		rig.Record(t, "k1", "pass", apitest.HeadCommit)
		since := newestEventID(t, rig.Database)
		endpoint := core.ApiRoute{RouteRow: core.RouteRow{Method: route.Method, Pattern: feedMutationPath(route, rig.Issue)}}
		request := testserver.TourRequest{As: rig.Daemon, Body: map[string]any{"request_id": uuid.NewString(), "expected_revision": rig.Revision(t)}}
		first := rig.Serve(rig.Request(t, endpoint, request, ""))
		testserver.WantClosed(t, first, core.CloseOutcomeClosedForTest)
		if again := rig.Serve(rig.Request(t, endpoint, request, "")); !sameCloseRecord(again, first) {
			t.Fatalf("verified close replay answered %d %s, want %d %s", again.Code, again.Body, first.Code, first.Body)
		}
		requireOneIssueFeed(t, rig.Database, "a verified close and its replay", since, "issue.closed", rig.Project, rig.Issue, "closed", "Closed "+rig.Issue+": A verified close")
	})
	t.Run("cancelled", func(t *testing.T) {
		f := newFoldRig(t)
		publishFeeds(t, f.rig.Database, apitest.BrokerTestProject)
		send := func(body map[string]any) *httptest.ResponseRecorder {
			return f.owner.Send(t, route.Method, feedMutationPath(route, f.child), body)
		}
		cancel := func() map[string]any {
			return map[string]any{"request_id": uuid.NewString(), "expected_revision": apitest.IssueLastSeq(t, f.rig.Database, f.child), "reason": "The parent cancels this work."}
		}
		since := newestEventID(t, f.rig.Database)
		testserver.WantCloseRefused(t, send(cancel()), apicode.CloseChildOpen, f.grandchild)
		requireNoFeeds(t, f.rig.Database, "a cancelled close refused for an open child", since)

		f.rig.MoveAsPerson(t, f.grandchild, "done")
		title := apitest.NewestEventPayload[model.IssueEventPayload](t, f.rig.Database, "issue.updated", f.child).Title
		since = newestEventID(t, f.rig.Database)
		body := cancel()
		first := send(body)
		testserver.WantClosed(t, first, core.CloseOutcomeClosedForTest)
		if again := send(body); !sameCloseRecord(again, first) {
			t.Fatalf("cancelled close replay answered %d %s, want %d %s", again.Code, again.Body, first.Code, first.Body)
		}
		requireOneIssueFeed(t, f.rig.Database, "a cancelled close and its replay", since, "issue.closed", apitest.BrokerTestProject, f.child, "closed", "Closed "+f.child+": "+title)
	})
}

func exerciseFeedOutage(t *testing.T, _ *testserver.ControllerAPIRig, route api.MountedRoute) {
	rig := testserver.NewOutageRig(t)
	const project = apitest.BrokerTestProject
	path := feedMutationPath(route, project)
	publishFeeds(t, rig.Database, project)
	since := newestEventID(t, rig.Database)
	opened := rig.SendTo(t, route.Method, path, "open", apitest.OutageJoin(1, 11, "first", "Cannot start the first worker"))
	apitest.RequireTaken(t, "open a new outage issue", opened, http.StatusOK)
	key := apitest.DecodeBody[core.LegionOutageRecord](t, opened).Issue
	requireOneIssueFeed(t, rig.Database, "an outage opened", since, "issue.created", project, key, "created", "Created "+key+": Legion outage 1")

	since = newestEventID(t, rig.Database)
	apitest.RequireTaken(t, "join the existing outage", rig.SendTo(t, route.Method, path, "join", apitest.OutageJoin(1, 12, "second", "Cannot start the second worker")), http.StatusOK)
	requireNoFeeds(t, rig.Database, "an outage join", since)
	end := map[string]any{"action": "end", "item": 1, "effect": 13}
	apitest.RequireTaken(t, "end the outage", rig.SendTo(t, route.Method, path, "end", end), http.StatusOK)
	apitest.RequireTaken(t, "replay the ended effect under a new key", rig.SendTo(t, route.Method, path, "repeat-end", end), http.StatusOK)
	requireOneIssueFeed(t, rig.Database, "an outage ended and replayed", since, "issue.closed", project, key, "closed", "Closed "+key+": Legion outage 1")
}

func exerciseFeedGoingReversal(t *testing.T, _ *testserver.ControllerAPIRig, route api.MountedRoute) {
	w := testserver.NewCommandWitness(t)
	const project = apitest.CommandWitnessProject
	parent := testserver.CreateTestIssue(t, w.Alice, project, "Tide forecast") // the witness's project exists from here
	publishFeeds(t, w.Db, project)
	apitest.RequireCommandStatus(t, "give the parent a priority", apitest.DispatchRequest(t, w.Alice, http.MethodPatch,
		"/api/v2/issues/"+parent, map[string]any{"priority": 3}, ""), http.StatusOK)
	const childTitle, createdTitle = "Check pier depth", "Publish the sailing timetable"
	child := w.NewChild(t, childTitle, parent)
	path, client := w.Propose(t, "File timetable work and detach the pier check",
		agentwire.PlanChange{Tool: "dispatch_issue", Arguments: apitest.CommandJSON(t, map[string]string{"project": project, "title": createdTitle})},
		agentwire.PlanChange{Tool: "dispatch_issue_update", Arguments: apitest.CommandJSON(t, map[string]any{"issue": child, "parent": nil})},
	)
	plan := w.ReadPlan(t, path)
	apitest.RequireCommandStatus(t, "approve both writes", w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}, apitest.CommandTick{Row: 1, Tick: true}), http.StatusOK)
	apitest.ApplyCommandRows(t, client, plan.Run, []int{0, 1})
	issues := w.Issues(t)
	index := slices.IndexFunc(issues, func(issue apitest.CommandIssue) bool { return issue.Title == createdTitle && issue.Status == "triage" })
	if index < 0 {
		t.Fatalf("the finished Going run did not create an open issue called %q: %+v", createdTitle, issues)
	}
	created := issues[index].Key
	since := newestEventID(t, w.Db)
	for range 2 {
		answer := httptest.NewRecorder()
		w.Alice.ServeHTTP(answer, httptest.NewRequest(route.Method, feedMutationPath(route, plan.Run), nil))
		apitest.RequireCommandStatus(t, "reverse both landed issue writes", answer, http.StatusOK)
		undo := apitest.DecodeBody[goingplan.Undo](t, answer)
		if undo.Run != plan.Run || len(undo.Lines) != 2 {
			t.Fatalf("reversal did not return both rows: %s", answer.Body)
		}
	}
	requireFeedSequence(t, w.Db, "a Going reversal and its replay", since, project,
		feedStep{"issue.updated", child, "The priority of " + child + " is now P3"},
		feedStep{"issue.closed", created, "Closed " + created + ": " + createdTitle},
	)
}

func exerciseQuietPriorityCreate(t *testing.T, rig *testserver.ControllerAPIRig, route api.MountedRoute) {
	id := "quiet-create-" + feedMutationVersion(route)
	since := newestEventID(t, rig.Database)
	apitest.RequireTaken(t, "create a named priority with no members", sendFeedMutation(t, rig, route, "", map[string]any{"id": id, "title": "New priority"}), http.StatusCreated)
	if n := apitest.CountRows(t, rig.Database, `select count(*) from events where id > $1 and type = 'priority.updated' and payload->>'id' = $2 and payload->>'change' = 'created'`, since, id); n != 1 {
		t.Fatalf("priority create wrote %d ordinary events, want one", n)
	}
	requireNoFeeds(t, rig.Database, "a priority creation", since)
}

func exerciseFeedPriorityPatch(t *testing.T, rig *testserver.ControllerAPIRig, route api.MountedRoute) {
	id, anchor := "edit-"+feedMutationVersion(route), "first-"+feedMutationVersion(route)
	createFeedPriority(t, rig, anchor, "Earlier priority")
	createFeedPriority(t, rig, id, "Old name")
	members := map[string][]string{}
	for _, project := range []string{apitest.BrokerTestProject, apitest.OtherControllerProject} {
		members[project] = []string{rig.Issue(t, project, "Issue serving the edited priority", map[string]any{"advances": []string{id}}).Key}
	}
	since := newestEventID(t, rig.Database)
	apitest.RequireTaken(t, "edit only the owner and description", sendFeedMutation(t, rig, route, id, map[string]any{"owner": "bob", "description": "New details."}), http.StatusOK)
	requireNoFeeds(t, rig.Database, "an edit of a priority's owner and description", since)

	since = newestEventID(t, rig.Database)
	apitest.RequireTaken(t, "rename the priority", sendFeedMutation(t, rig, route, id, map[string]any{"title": "New name"}), http.StatusOK)
	requirePriorityFeeds(t, rig.Database, "a priority rename", since, id, "title", "renamed", members, "Old name", "New name")

	before := priorityRank(t, rig.Database, id)
	since = newestEventID(t, rig.Database)
	apitest.RequireTaken(t, "reorder the priority without renaming it", sendFeedMutation(t, rig, route, id, map[string]any{"rank": map[string]any{"before": anchor}}), http.StatusOK)
	after := priorityRank(t, rig.Database, id)
	if after == "" || after >= before {
		t.Fatalf("priority order moved from %q to %q, want an earlier rank", before, after)
	}
	requirePriorityFeeds(t, rig.Database, "a priority move", since, id, "rank", "moved to another rank", members, "New name", anchor, "Earlier priority")
}

func exerciseFeedPriorityDelete(t *testing.T, rig *testserver.ControllerAPIRig, route api.MountedRoute) {
	id := "delete-" + feedMutationVersion(route)
	const title = "Priority to be deleted"
	createFeedPriority(t, rig, id, title)
	member := rig.Issue(t, apitest.BrokerTestProject, "Issue serving the deleted priority", map[string]any{"advances": []string{id}})
	since := newestEventID(t, rig.Database)
	apitest.RequireTaken(t, "delete a priority with a member", sendFeedMutation(t, rig, route, id, nil), http.StatusNoContent)
	requirePriorityFeeds(t, rig.Database, "a priority deletion", since, id, "deleted", "deleted", map[string][]string{apitest.BrokerTestProject: {member.Key}}, title)
}
