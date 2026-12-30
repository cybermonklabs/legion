//go:build testhooks

package delivery_test

import (
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

type groupsTimeline struct {
	PRs []struct {
		ID           string   `json:"id"`
		Issue        *string  `json:"issue"`
		Sessions     []string `json:"sessions"`
		Priority     *string  `json:"priority"`
		PriorityFrom *string  `json:"priority_from"`
		ParentAgent  *string  `json:"parent_agent"`
	} `json:"prs"`
	FacetCounts     map[string]map[string]int `json:"facet_counts"`
	ColorCounts     map[string]map[string]int `json:"color_counts"`
	SessionGroups   []sessionGroupBody        `json:"session_groups"`
	SessionTitles   map[string]string         `json:"session_titles"`
	SessionPRCounts map[string]int            `json:"session_pr_counts"`
	Measures        struct {
		Measures struct {
			ReworkShare float64 `json:"rework_share"`
		} `json:"measures"`
	} `json:"measures"`
}

const groupsWindow = "from=2024-03-01T00:00:00Z&to=2024-03-02T00:00:00Z"

func seedGroupsTimeline(t *testing.T, database *store.Store, firstSessions []string, rework map[int]bool, titles map[string]string) {
	t.Helper()
	ctx := t.Context()
	if _, err := delivery.PutSettings(ctx, database.Pool, delivery.DeliverySettings{
		DeployRepo: "acme/widgets", DeployWorkflowPath: ".github/workflows/deploy.yml",
		ProductionJobNames: []string{"release"}, PRChecksWorkflowPath: ".github/workflows/pr-checks.yml",
		PopulationAuthors: []string{"octocat"},
	}, model.Actor{Kind: "system", ID: "test"}); err != nil {
		t.Fatalf("seed settings: %v", err)
	}
	merged := time.Date(2024, 3, 1, 12, 0, 0, 0, time.UTC)
	for index, session := range firstSessions {
		number := index + 1
		at := merged.Add(time.Duration(number) * time.Minute)
		sessions := []string{}
		if session != "" {
			sessions = []string{session}
		}
		if err := delivery.UpsertPullRequest(ctx, database.Pool, delivery.DeliveryPullRequest{
			Repo: "acme/widgets", Number: number, Title: "change " + strconv.Itoa(number),
			URL: "https://github.com/acme/widgets/pull/" + strconv.Itoa(number), Author: "octocat",
			MergedAt: &at, CreatedAt: &at, Sessions: sessions, Rework: rework[number],
		}); err != nil {
			t.Fatalf("seed PR #%d: %v", number, err)
		}
	}
	recordSessionTitles(t, database, merged.Add(-time.Hour), titles)
}

func readGroupsTimeline(t *testing.T, database *store.Store, query string) groupsTimeline {
	t.Helper()
	return testserver.DecodeDeliveryBody[groupsTimeline](t, database, core.DeliveryLiveTimelineForTest, query)
}

func (body groupsTimeline) parentAgents() map[string]string {
	agents := map[string]string{}
	for _, pr := range body.PRs {
		if pr.ParentAgent == nil {
			agents[pr.ID] = "<null>"
			continue
		}
		agents[pr.ID] = *pr.ParentAgent
	}
	return agents
}

func TestTimelineShowsAGroupAsTheParentAgentOfItsSessionsPRs(t *testing.T) {
	t.Parallel()
	_, database := testserver.NewTestHandlerWithStore(t)
	seedGroupsTimeline(t, database, []string{"s1", "s2", "s3", ""}, map[int]bool{2: true}, map[string]string{
		"s1": "Planner one", "s2": "Planner two", "s3": "Reviewer",
	})
	group := createSessionGroup(t, database, "Planners", "s1", "s2")
	value := "group:" + group.ID

	body := readGroupsTimeline(t, database, groupsWindow)
	wantAgents := map[string]string{
		"acme/widgets#1": value, "acme/widgets#2": value, "acme/widgets#3": "Reviewer", "acme/widgets#4": "<null>",
	}
	if got := body.parentAgents(); !reflect.DeepEqual(got, wantAgents) {
		t.Errorf("parent_agent by PR = %v, want %v", got, wantAgents)
	}
	wantCounts := map[string]int{value: 2, "Reviewer": 1, core.DeliveryNoSessionForTest: 1}
	if got := body.FacetCounts["parent_agent"]; !reflect.DeepEqual(got, wantCounts) {
		t.Errorf("facet_counts.parent_agent = %v, want %v", got, wantCounts)
	}
	if got := body.ColorCounts["parent_agent"]; !reflect.DeepEqual(got, wantCounts) {
		t.Errorf("color_counts.parent_agent = %v, want %v", got, wantCounts)
	}
	if got, want := body.FacetCounts["session"], map[string]int{"s1": 1, "s2": 1, "s3": 1}; !reflect.DeepEqual(got, want) {
		t.Errorf("facet_counts.session = %v, want each session apart %v", got, want)
	}
	if len(body.SessionGroups) != 1 || body.SessionGroups[0].ID != group.ID || body.SessionGroups[0].Name != "Planners" {
		t.Errorf("session_groups = %+v, want the one group", body.SessionGroups)
	}
	if want := map[string]string{"s1": "Planner one", "s2": "Planner two", "s3": "Reviewer"}; !reflect.DeepEqual(body.SessionTitles, want) {
		t.Errorf("session_titles = %v, want %v", body.SessionTitles, want)
	}
	if want := map[string]int{"s1": 1, "s2": 1, "s3": 1}; !reflect.DeepEqual(body.SessionPRCounts, want) {
		t.Errorf("session_pr_counts = %v, want %v", body.SessionPRCounts, want)
	}

	filtered := readGroupsTimeline(t, database, groupsWindow+"&parent_agent="+value)
	if got := deliveryPRIDsOf(filtered); !reflect.DeepEqual(got, []string{"acme/widgets#1", "acme/widgets#2"}) {
		t.Errorf("parent_agent=%s prs = %v, want #1 and #2", value, got)
	}
	if share := filtered.Measures.Measures.ReworkShare; math.Abs(share-0.5) > 1e-9 {
		t.Errorf("rework_share under parent_agent=%s = %v, want 0.5 (#2 of #1 and #2)", value, share)
	}
}

func TestALaterSessionTakingAGroupsNameStandsApart(t *testing.T) {
	t.Parallel()
	_, database := testserver.NewTestHandlerWithStore(t)
	seedGroupsTimeline(t, database, []string{"s1", "s5"}, nil, map[string]string{"s1": "Planner", "s5": "Builder"})
	group := createSessionGroup(t, database, "Planner", "s1")
	recordSessionTitles(t, database, time.Date(2024, 3, 1, 13, 0, 0, 0, time.UTC), map[string]string{"s5": "Planner"})

	body := readGroupsTimeline(t, database, groupsWindow)
	value := "group:" + group.ID
	want := map[string]string{"acme/widgets#1": value, "acme/widgets#2": "Planner (s5)"}
	if got := body.parentAgents(); !reflect.DeepEqual(got, want) {
		t.Errorf("parent_agent by PR = %v, want %v", got, want)
	}
	if got, want := body.FacetCounts["parent_agent"], map[string]int{value: 1, "Planner (s5)": 1}; !reflect.DeepEqual(got, want) {
		t.Errorf("facet_counts.parent_agent = %v, want %v", got, want)
	}
}

func TestGroupedMeasuresMatchTheTimelines(t *testing.T) {
	t.Parallel()
	_, database := testserver.NewTestHandlerWithStore(t)
	seedGroupsTimeline(t, database, []string{"s1", "s2", "s3"}, map[int]bool{2: true}, map[string]string{"s1": "One", "s2": "Two", "s3": "Three"})
	group := createSessionGroup(t, database, "Planners", "s1", "s2")
	query := groupsWindow + "&parent_agent=group:" + group.ID
	timeline := testserver.DecodeDeliveryBody[struct {
		Measures core.DeliveryMeasuresResponseForTest `json:"measures"`
	}](t, database, core.DeliveryLiveTimelineForTest, query)
	got, want := timeline.Measures, getDeliveryMeasures(t, database, query)
	got.ComputedAt, want.ComputedAt = time.Time{}, time.Time{}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("timeline measures = %+v, want the measures view's %+v", got, want)
	}
	if math.Abs(want.Measures.ReworkShare-0.5) > 1e-9 {
		t.Errorf("measures rework_share = %v, want 0.5 over the group's two pull requests", want.Measures.ReworkShare)
	}
}

func deliveryPRIDsOf(body groupsTimeline) []string {
	ids := make([]string, len(body.PRs))
	for i, pr := range body.PRs {
		ids[i] = pr.ID
	}
	return ids
}

func subscribeRelationshipDeliveryView(t *testing.T, handler http.Handler, view core.DeliveryLiveView, login string) *testserver.SocketClient {
	t.Helper()
	server := httptest.NewServer(handler)
	testcleanup.Add(t, server.Close)
	address := "ws" + strings.TrimPrefix(server.URL, "http") + "/ws/live?" + url.Values{contracts.LiveSocketWebBuildParam: {"dev"}}.Encode()
	client := testserver.OpenLiveSocketAt(t, gws.DefaultDialer, address, apitest.AsUser(login)).Read()
	client.Send(t, testserver.DeliverySubscribe("delivery", view))
	return client
}

func readRelationshipDeliveryView(t *testing.T, handler http.Handler, view core.DeliveryLiveView, login string) json.RawMessage {
	t.Helper()
	client := subscribeRelationshipDeliveryView(t, handler, view, login)
	defer client.Conn.Close()
	return client.Snapshot(t, "delivery").Body
}

func assertRelationshipDeliveryViewRefusal(t *testing.T, handler http.Handler, view core.DeliveryLiveView, login string) {
	t.Helper()
	server := httptest.NewServer(handler)
	testcleanup.Add(t, server.Close)
	rig := &testserver.LiveSocketRig{Url: "ws" + strings.TrimPrefix(server.URL, "http") + "/ws/live"}
	if status := rig.RefusedBuild(t, "dev", apitest.AsUser(login)); status != http.StatusForbidden {
		t.Errorf("the socket of the %s view answers the limited member %s %d, want 403", view.Kind, login, status)
	}
}

func TestDeliveryTimelineHidesGroupsWithHiddenMembers(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	apitest.SeedExec(t, rig.Database, "a visible timeline session", `
		insert into agent_sessions (id, project_key, placed_by_broker, person)
		values ('timeline-visible', $1, true, 'alice'), ('timeline-readable-group', $1, true, 'alice')`, apitest.BrokerTestProject)
	apitest.SeedExec(t, rig.Database, "a hidden timeline session", `
		insert into agent_sessions (id, project_key, placed_by_broker, person)
		values ('timeline-hidden', $1, true, 'alice')`, apitest.PrivateTestProject)
	seedGroupsTimeline(t, rig.Database, []string{"timeline-visible", "timeline-hidden", "timeline-visible", "timeline-visible"}, nil, map[string]string{
		"timeline-visible": "Visible planner", "timeline-hidden": "Hidden planner",
	})
	group := createSessionGroup(t, rig.Database, "Mixed crew", "timeline-visible", "timeline-hidden")
	readable := createSessionGroup(t, rig.Database, "Visible crew", "timeline-readable-group")
	hiddenIssue := rig.Issue(t, apitest.PrivateTestProject, "Hidden delivery attribution", map[string]any{"priority": 2})
	visibleIssue := rig.Issue(t, apitest.BrokerTestProject, "Visible inherited delivery", map[string]any{"parent": hiddenIssue})
	apitest.SeedExec(t, rig.Database, "hidden pull-request attribution", `
		update delivery_pull_requests set issue_key = $1, title = 'Private delivery payload'
		where repo = 'acme/widgets' and number = 3`, hiddenIssue)
	apitest.SeedExec(t, rig.Database, "visible pull-request inherited priority", `
		update delivery_pull_requests set issue_key = $1 where repo = 'acme/widgets' and number = 4`, visibleIssue)
	for _, read := range []struct {
		number           int
		sessions, branch []string
	}{
		{1, []string{"timeline-visible", "timeline-hidden"}, nil},
		{2, []string{"timeline-hidden", "timeline-visible"}, nil},
		{4, []string{"timeline-visible"}, []string{visibleIssue}},
	} {
		var updated time.Time
		if err := rig.Database.Pool.QueryRow(t.Context(), `select updated_at from delivery_pull_requests where repo = 'acme/widgets' and number = $1`, read.number).Scan(&updated); err != nil {
			t.Fatal(err)
		}
		if err := delivery.StoreAttributionInputs(t.Context(), rig.Database.Pool, "acme/widgets", read.number, updated,
			delivery.AttributionInputs{BranchKeys: read.branch, HeadRepo: new("acme/widgets")}, read.sessions); err != nil {
			t.Fatal(err)
		}
	}
	rig.MakePrivate(t)
	testserver.SeedMember(t, rig.Database, rig.Deps, "bob", "full", "")
	testserver.SeedMember(t, rig.Database, rig.Deps, "limited-timeline@example.com", "restricted", apitest.BrokerTestProject)
	testserver.SeedMember(t, rig.Database, rig.Deps, "limited-timeline@example.com", "restricted", "ACME")
	from := time.Date(2024, 3, 1, 0, 0, 0, 0, time.UTC)
	view := testserver.TimelineRange(from, from.Add(24*time.Hour), "")
	var closed groupsTimeline
	if err := json.Unmarshal(readRelationshipDeliveryView(t, rig.Handler, testserver.TimelineRange(from, from.Add(25*time.Hour), ""), "bob"), &closed); err != nil {
		t.Fatalf("decode the timeline of a closed repository: %v", err)
	}
	if got := deliveryPRIDsOf(closed); !reflect.DeepEqual(got, []string{"acme/widgets#4"}) {
		t.Errorf("bob reads %v where a hidden project alone names the repository; want only #4, whose branch names a visible issue", got)
	}
	apitest.SeedExec(t, rig.Database, "open the repository to the visible project",
		`update projects set default_repo = 'acme/widgets' where key = $1`, apitest.BrokerTestProject)
	filteredView := view
	query := "parent_agent=group:" + group.ID
	filteredView.Query = &query
	for _, person := range []string{"bob", "limited-timeline@example.com"} {
		if person == "limited-timeline@example.com" {
			assertRelationshipDeliveryViewRefusal(t, rig.Handler, view, person)
			assertRelationshipDeliveryViewRefusal(t, rig.Handler, filteredView, person)
			continue
		}
		response := readRelationshipDeliveryView(t, rig.Handler, view, person)
		var body groupsTimeline
		if err := json.Unmarshal(response, &body); err != nil {
			t.Fatalf("decode timeline as %s: %v", person, err)
		}
		if len(body.SessionGroups) != 1 || body.SessionGroups[0].ID != readable.ID || body.SessionGroups[0].Name != "Visible crew" ||
			!reflect.DeepEqual(body.SessionGroups[0].Sessions, []string{"timeline-readable-group"}) {
			t.Errorf("%s reads session groups %+v; want the whole visible crew", person, body.SessionGroups)
		}
		if strings.Contains(string(response), "Mixed crew") || strings.Contains(string(response), group.ID) {
			t.Errorf("%s timeline discloses hidden group %s: %s", person, group.ID, response)
		}
		for _, hidden := range []string{"timeline-hidden", "Hidden planner", hiddenIssue, "Private delivery payload", "acme/widgets#3"} {
			if strings.Contains(string(response), hidden) {
				t.Errorf("%s timeline discloses hidden nested identity %q: %s", person, hidden, response)
			}
		}
		for _, pr := range body.PRs {
			switch pr.ID {
			case "acme/widgets#1":
				if !reflect.DeepEqual(pr.Sessions, []string{"timeline-visible"}) {
					t.Errorf("%s visible first session PR retains hidden second session: %v", person, pr.Sessions)
				}
			case "acme/widgets#2":
				if !reflect.DeepEqual(pr.Sessions, []string{"timeline-visible"}) || pr.ParentAgent == nil || *pr.ParentAgent != "Visible planner" {
					t.Errorf("%s reads sessions=%v parent_agent=%s behind a hidden first session; want the visible session as the parent", person, pr.Sessions, body.parentAgents()[pr.ID])
				}
			case "acme/widgets#4":
				if pr.Issue == nil || *pr.Issue != visibleIssue || pr.Priority == nil || *pr.Priority != "P2" || pr.PriorityFrom != nil {
					t.Errorf("%s visible inherited PR lost its value or exposed its source: %+v", person, pr)
				}
			}
		}
		if got := deliveryPRIDsOf(body); !reflect.DeepEqual(got, []string{"acme/widgets#1", "acme/widgets#2", "acme/widgets#4"}) {
			t.Errorf("%s visible PRs = %v; want unchanged order without the hidden-attributed PR", person, got)
		}
		if got := body.parentAgents()["acme/widgets#1"]; got != "Visible planner" {
			t.Errorf("%s visible PR parent_agent = %q; want Visible planner", person, got)
		}
		if _, found := body.SessionTitles["timeline-hidden"]; found {
			t.Errorf("%s session_titles discloses the hidden session: %v", person, body.SessionTitles)
		}
		if _, found := body.SessionPRCounts["timeline-hidden"]; found {
			t.Errorf("%s session_pr_counts discloses the hidden session: %v", person, body.SessionPRCounts)
		}
		if got := body.FacetCounts["session"]["timeline-hidden"]; got != 0 {
			t.Errorf("%s session facet counts the hidden session %d times", person, got)
		}
		filtered := readRelationshipDeliveryView(t, rig.Handler, filteredView, person)
		var selected groupsTimeline
		if err := json.Unmarshal(filtered, &selected); err != nil {
			t.Fatalf("decode filtered timeline as %s: %v", person, err)
		}
		if len(selected.PRs) != 0 {
			t.Errorf("%s parent_agent=group:%s selected %+v; want no PRs", person, group.ID, selected.PRs)
		}
	}
	authorized := readRelationshipDeliveryView(t, rig.Handler, view, apitest.BrokerTestPerson)
	var inside groupsTimeline
	if err := json.Unmarshal(authorized, &inside); err != nil {
		t.Fatalf("decode authorized timeline: %v", err)
	}
	if len(inside.SessionGroups) != 2 || inside.SessionGroups[0].ID != group.ID || inside.SessionGroups[1].ID != readable.ID {
		t.Fatalf("authorized timeline reader session_groups = %+v; want %s and %s", inside.SessionGroups, group.ID, readable.ID)
	}
	if got := deliveryPRIDsOf(inside); !reflect.DeepEqual(got, []string{"acme/widgets#1", "acme/widgets#2", "acme/widgets#3", "acme/widgets#4"}) {
		t.Errorf("authorized reader lost attributed pull requests: %v", got)
	}
	var storedSessions []string
	if err := rig.Database.Pool.QueryRow(t.Context(), `select sessions from delivery_pull_requests where repo = 'acme/widgets' and number = 2`).Scan(&storedSessions); err != nil || !reflect.DeepEqual(storedSessions, []string{"timeline-hidden", "timeline-visible"}) {
		t.Errorf("reader projection changed stored sessions to %v: %v", storedSessions, err)
	}
}

func TestAHiddenSessionLeavesNoGapInTheDeliveryViews(t *testing.T) {
	t.Parallel()
	const visible, hidden, outsider = "gap-visible", "gap-hidden", "bob"
	from := time.Date(2024, 3, 1, 0, 0, 0, 0, time.UTC)
	merged := from.Add(12 * time.Hour)
	world := func(withHidden bool) *testserver.PrivateProjectRig {
		rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
		projects, titles := map[string]string{visible: apitest.BrokerTestProject}, map[string]string{visible: "Visible planner"}
		if withHidden {
			projects[hidden], titles[hidden] = apitest.PrivateTestProject, "Hidden planner"
		}
		for session, project := range projects {
			apitest.SeedExec(t, rig.Database, "the session "+session, `
				insert into agent_sessions (id, project_key, placed_by_broker, person) values ($1, $2, true, 'alice')`, session, project)
		}
		seedGroupsTimeline(t, rig.Database, nil, nil, titles)
		for index, sessions := range [][]string{{hidden, visible}, {hidden}, {visible}, {}} {
			if !withHidden {
				sessions = slices.DeleteFunc(sessions, func(id string) bool { return id == hidden })
			}
			number := index + 1
			at := merged.Add(time.Duration(number) * time.Minute)
			if err := delivery.UpsertPullRequest(t.Context(), rig.Database.Pool, delivery.DeliveryPullRequest{
				Repo: "acme/widgets", Number: number, Title: "change " + strconv.Itoa(number),
				URL: "https://github.com/acme/widgets/pull/" + strconv.Itoa(number), Author: "octocat",
				MergedAt: &at, CreatedAt: &at,
			}); err != nil {
				t.Fatalf("seed PR #%d: %v", number, err)
			}
			var updated time.Time
			if err := rig.Database.Pool.QueryRow(t.Context(), `select updated_at from delivery_pull_requests where repo = 'acme/widgets' and number = $1`, number).Scan(&updated); err != nil {
				t.Fatal(err)
			}
			if err := delivery.StoreAttributionInputs(t.Context(), rig.Database.Pool, "acme/widgets", number, updated,
				delivery.AttributionInputs{HeadRepo: new("acme/widgets")}, sessions); err != nil {
				t.Fatalf("attribute PR #%d to %v: %v", number, sessions, err)
			}
		}
		apitest.SeedExec(t, rig.Database, "the repository of the visible project",
			`update projects set default_repo = 'acme/widgets' where key = $1`, apitest.BrokerTestProject)
		rig.MakePrivate(t)
		testserver.SeedMember(t, rig.Database, rig.Deps, outsider, "full", "")
		return rig
	}
	holding, never := world(true), world(false)
	timeline := func(rig *testserver.PrivateProjectRig, login string) groupsTimeline {
		var body groupsTimeline
		if err := json.Unmarshal(readRelationshipDeliveryView(t, rig.Handler, testserver.TimelineRange(from, from.Add(24*time.Hour), ""), login), &body); err != nil {
			t.Fatalf("decode the timeline as %s: %v", login, err)
		}
		return body
	}

	if inside := timeline(holding, apitest.BrokerTestPerson); !reflect.DeepEqual(inside.SessionPRCounts, map[string]int{hidden: 2, visible: 1}) {
		t.Fatalf("a reader of both projects reads session_pr_counts %v, want the hidden session first on two pull requests", inside.SessionPRCounts)
	}
	outside := timeline(holding, outsider)
	if got, want := outside.parentAgents(), map[string]string{
		"acme/widgets#1": "Visible planner", "acme/widgets#2": "<null>", "acme/widgets#3": "Visible planner", "acme/widgets#4": "<null>",
	}; !reflect.DeepEqual(got, want) {
		t.Errorf("the outsider's parent_agent by PR = %v, want %v", got, want)
	}
	if got, want := outside.FacetCounts["parent_agent"], map[string]int{"Visible planner": 2, core.DeliveryNoSessionForTest: 2}; !reflect.DeepEqual(got, want) {
		t.Errorf("the outsider's facet_counts.parent_agent = %v, want %v", got, want)
	}
	if want := map[string]int{visible: 2}; !reflect.DeepEqual(outside.SessionPRCounts, want) {
		t.Errorf("the outsider's session_pr_counts = %v, want %v", outside.SessionPRCounts, want)
	}
	if want := map[string]string{visible: "Visible planner"}; !reflect.DeepEqual(outside.SessionTitles, want) {
		t.Errorf("the outsider's session_titles = %v, want %v", outside.SessionTitles, want)
	}

	byPlanner := "parent_agent=" + url.QueryEscape("Visible planner")
	for _, read := range []struct {
		name string
		view core.DeliveryLiveView
	}{
		{"every pull request", testserver.TimelineRange(from, from.Add(24*time.Hour), "")},
		{"one parent agent", testserver.TimelineRange(from, from.Add(24*time.Hour), byPlanner)},
		{"no session", testserver.TimelineRange(from, from.Add(24*time.Hour), "parent_agent="+core.DeliveryNoSessionForTest)},
		{"the hidden session", testserver.TimelineRange(from, from.Add(24*time.Hour), "session="+hidden)},
		{"waiting under one parent agent", testserver.TimelineRange(merged.Add(time.Hour), merged.Add(25*time.Hour), byPlanner)},
		{"the measures of one parent agent", testserver.MeasuresRange(from, from.Add(24*time.Hour), byPlanner)},
	} {
		t.Run(read.name, func(t *testing.T) {
			got := readRelationshipDeliveryView(t, holding.Handler, read.view, outsider)
			want := readRelationshipDeliveryView(t, never.Handler, read.view, outsider)
			if !reflect.DeepEqual(apitest.WithoutComputedAt(t, got), apitest.WithoutComputedAt(t, want)) {
				t.Errorf("the hidden session shows in the outsider's answer:\nwith it:    %s\nwithout it: %s", got, want)
			}
		})
	}
}

func TestSessionGroupSocketReadUsesItsReader(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	apitest.SeedExec(t, rig.Database, "a hidden socket group member", `
		insert into agent_sessions (id, project_key, placed_by_broker, person)
		values ('socket-hidden-session', $1, true, 'alice')`, apitest.PrivateTestProject)
	createSessionGroup(t, rig.Database, "Socket private crew", "socket-hidden-session")
	apitest.SeedExec(t, rig.Database, "a visible socket group member", `
		insert into agent_sessions (id, project_key, placed_by_broker, person)
		values ('socket-visible-session', $1, true, 'alice')`, apitest.BrokerTestProject)
	readable := createSessionGroup(t, rig.Database, "Socket visible crew", "socket-visible-session")
	rig.MakePrivate(t)
	requests := storetest.Request(t, rig.Database)
	for _, viewer := range []*model.Viewer{
		nil,
		{Open: true, Person: "bob", Sees: []string{apitest.BrokerTestProject}},
		{Person: "limited-socket", Sees: []string{apitest.BrokerTestProject}},
	} {
		ctx := model.WithSocketReader(store.WithSystemWork(t.Context()), model.Actor{Kind: "user", ID: "bob", Viewer: viewer})
		groups, err := delivery.ListSessionGroups(ctx, requests.Pool)
		if err != nil {
			t.Fatal(err)
		}
		if viewer == nil {
			if len(groups) != 0 {
				t.Fatalf("a socket without a viewer reads groups %+v; want none", groups)
			}
			continue
		}
		if len(groups) != 1 || groups[0].ID != readable.ID || groups[0].Name != "Socket visible crew" ||
			!reflect.DeepEqual(groups[0].Sessions, []string{"socket-visible-session"}) {
			t.Fatalf("socket reader %+v reads groups %+v; want the whole visible crew", viewer, groups)
		}
	}
	ctx := model.WithSocketReader(store.WithSystemWork(t.Context()), model.Actor{
		Kind: "user", ID: "alice",
		Viewer: &model.Viewer{Open: true, Person: "alice", Sees: []string{apitest.BrokerTestProject, apitest.PrivateTestProject}},
	})
	groups, err := delivery.ListSessionGroups(ctx, requests.Pool)
	if err != nil || len(groups) != 2 || groups[0].Name != "Socket private crew" ||
		groups[1].ID != readable.ID || groups[1].Name != "Socket visible crew" ||
		!reflect.DeepEqual(groups[1].Sessions, []string{"socket-visible-session"}) {
		t.Fatalf("authorized socket reader reads groups %+v, error %v; want both crews", groups, err)
	}
}
