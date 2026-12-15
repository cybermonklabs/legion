package api

// sight_org_reads_test.go holds the deployment-wide reads and writes that name a project's issues
// and sessions - the priorities with their acts, the delivery timeline and measures, and the
// session groups - to their caller's sight: a full member not on HIDDEN's list reads none of
// HIDDEN's issues, counts or sessions there, and the control, who is on it, reads them. It also
// writes, for the mounted walk, what of HIDDEN those rows read (seedHiddenOrgReads,
// orgQueries, orgPathValue).

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// The priorities the org seeds write: one an issue of SEEN and two of HIDDEN's advance, which the
// walk reads at SEEN's and HIDDEN's values, and one nothing advances, which it reads at EMPTY's.
const (
	orgSharedPriority = "work-across-projects"
	orgIdlePriority   = "work-nobody-advances"
)

// The titles of the issues the org seeds write into HIDDEN: an open P0 in flight with no owner
// under the shared priority, one parked in backlog that states it, and one in flight under no
// priority. None holds HIDDEN's key, so a test looks for each by its title too.
const (
	orgPrivateP0Title       = "Private P0 under the shared priority"
	orgPrivateParkedTitle   = "Private work parked under the shared priority"
	orgPrivateUnplacedTitle = "Private work under no priority"
)

// orgPrivateCrew is the session group the org seeds write holding HIDDEN's session alone, and
// orgSeenSession a session that acted in SEEN alone, which every full member sees.
const (
	orgPrivateCrew = "Private crew"
	orgSeenSession = "session-of-SEEN-0001"
)

// The delivery's pull requests the org seeds write: one naming HIDDEN's issue, written by HIDDEN's
// session, and one naming SEEN's, written by orgSeenSession.
const (
	orgHiddenPullRequest = "acme/widgets#901"
	orgSeenPullRequest   = "acme/widgets#902"
)

// seedHiddenOrgReads writes, through the fixture's own server and before HIDDEN turns private,
// what the priorities, the delivery reads and the session groups read of HIDDEN: two priorities, an
// issue of SEEN and two of HIDDEN's advancing the first, the second of HIDDEN's parked in backlog,
// a third of HIDDEN's in flight under no priority, HIDDEN's first an open P0 with no owner; the
// delivery settings and a pull request merged an hour ago on each of HIDDEN's and SEEN's issues,
// each written by a session of its project; and a session group holding HIDDEN's session. Any
// server serves them, the tour's among them, so the walk's tour is not read.
func seedHiddenOrgReads(t *testing.T, _ *routeTour, f *sightFixture) {
	t.Helper()
	handler := f.rig.handler
	for _, priority := range []map[string]any{
		{"id": orgSharedPriority, "title": "Work across projects"},
		{"id": orgIdlePriority, "title": "Work nobody advances"},
	} {
		createTestPriority(t, handler, priority, "alice")
	}
	for _, issue := range []struct {
		project, title, status string
		fields                 map[string]any
	}{
		{sightSeen, "Seen work under the shared priority", "in_progress", map[string]any{"advances": []string{orgSharedPriority}}},
		{sightHidden, orgPrivateP0Title, "in_progress", map[string]any{"advances": []string{orgSharedPriority}, "priority": 0}},
		{sightHidden, orgPrivateParkedTitle, "backlog", map[string]any{"advances": []string{orgSharedPriority}}},
		{sightHidden, orgPrivateUnplacedTitle, "in_progress", map[string]any{}},
	} {
		body := issue.fields
		body["project"], body["title"], body["force"] = issue.project, issue.title, true
		moveTestIssue(t, handler, createAdvancingIssue(t, handler, body, "alice").Key, issue.status, "alice")
	}
	seedExec(t, f.rig.database, "place a session in SEEN", `insert into session_projects (session_id, project_key) values ($1, $2)`,
		orgSeenSession, sightSeen)
	ctx := context.Background()
	if _, err := delivery.PutSettings(ctx, f.rig.database.Pool, delivery.DeliverySettings{
		DeployRepo: "acme/widgets", DeployWorkflowPath: ".github/workflows/deploy.yml",
		ProductionJobNames: []string{"release"}, PRChecksWorkflowPath: ".github/workflows/pr-checks.yml",
		PopulationAuthors: []string{"octocat"},
	}, model.Actor{Kind: "system", ID: "sight"}); err != nil {
		t.Fatalf("configure delivery: %v", err)
	}
	merged := time.Now().UTC().Add(-time.Hour)
	opened := merged.Add(-time.Hour)
	for _, pr := range []struct {
		number           int
		title, issue, by string
	}{
		{901, "Ship the private work", f.hidden.issue, f.hiddenSession},
		{902, "Ship the seen work", f.seen.issue, orgSeenSession},
	} {
		if err := delivery.UpsertPullRequest(ctx, f.rig.database.Pool, delivery.DeliveryPullRequest{
			Repo: "acme/widgets", Number: pr.number, Title: pr.title, URL: "https://github.com/acme/widgets/pull/" + strconv.Itoa(pr.number),
			Author: "octocat", CreatedAt: &opened, MergedAt: &merged, Additions: new(12), Deletions: new(3),
			IssueKey: &pr.issue, Sessions: []string{pr.by},
		}); err != nil {
			t.Fatalf("record pull request %d: %v", pr.number, err)
		}
	}
	if created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/delivery/session-groups", map[string]any{
		"name": orgPrivateCrew, "sessions": []string{f.hiddenSession},
	}, "alice"); created.Code != http.StatusCreated {
		t.Fatalf("group HIDDEN's session: %d %s", created.Code, created.Body.String())
	}
}

// orgQueries are the calls the walk sends GET /api/v2/priorities beside its declared keys: the
// fault lists with their issues, of every project and of of's, which the row answers only where
// include names them.
func (f *sightFixture) orgQueries(route apiRoute, of projectFixture) []url.Values {
	if route.Method != http.MethodGet || route.Pattern != "/api/v2/priorities" {
		return nil
	}
	return []url.Values{{"include": {"fault_issues"}}, {"include": {"fault_issues"}, "project": {of.key}}}
}

// orgPathValue is the priority a priority's {id} names at of's values: the one SEEN's and HIDDEN's
// issues advance for either of theirs, and the one nothing advances for any other project's, so
// the control's answer at HIDDEN's values differs from its answer at EMPTY's by HIDDEN's acts.
func (f *sightFixture) orgPathValue(route apiRoute, wildcard string, of projectFixture) (string, bool) {
	if wildcard != "id" || !strings.Contains(route.Pattern, "/priorities/{id}") {
		return "", false
	}
	if of.key == sightHidden || of.key == sightSeen {
		return orgSharedPriority, true
	}
	return orgIdlePriority, true
}

// newOrgSightFixture is the sight fixture with the org seeds written before HIDDEN turned private.
func newOrgSightFixture(t *testing.T) *sightFixture {
	t.Helper()
	return sightFixtureOn(t, newBrokerTokenRigOn(t, testServerOptions{testHooks: true}), func(f *sightFixture) {
		seedHiddenOrgReads(t, nil, f)
	})
}

// orgHiddenTexts is what of HIDDEN an answer to a caller who does not see HIDDEN must not hold:
// its key, which every key of its issues starts with, its session, the titles of its issues the
// org seeds and the fixture wrote, and the group holding its session alone.
func orgHiddenTexts(f *sightFixture) []string {
	return []string{sightHidden, f.hiddenSession, orgPrivateP0Title, orgPrivateParkedTitle, orgPrivateUnplacedTitle,
		"Hidden work", orgPrivateCrew}
}

// orgRead is GET target's answer to login, failing t unless it is 200.
func orgRead(t *testing.T, f *sightFixture, target, login string) string {
	t.Helper()
	response := dispatchRequest(t, f.rig.handler, http.MethodGet, target, nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s as %s answered %d %s, want 200", target, login, response.Code, response.Body.String())
	}
	return response.Body.String()
}

// requireOrgTexts fails t for each of texts body holds where held is false, and for each it does
// not hold where held is true.
func requireOrgTexts(t *testing.T, what, body string, held bool, texts ...string) {
	t.Helper()
	for _, text := range texts {
		if strings.Contains(body, text) != held {
			t.Errorf("%s holds %q: %t, want %t:\n%.1200s", what, text, !held, held, body)
		}
	}
}

// orgPriorities is GET /api/v1/priorities?query as login, decoded.
func orgPriorities(t *testing.T, f *sightFixture, query, login string) displaymodel.Priorities {
	t.Helper()
	response := dispatchRequest(t, f.rig.handler, http.MethodGet, "/api/v1/priorities?"+query, nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/priorities?%s as %s answered %d %s", query, login, response.Code, response.Body.String())
	}
	return decodeBody[displaymodel.Priorities](t, response)
}

// TestThePriorityListsCountNoIssueOfAProjectTheCallerDoesNotSee: both versions of the priority list
// answer sightOutsider, a full member not on HIDDEN's list, no key, title or count of HIDDEN's
// issues - not under the shared priority, not in either fault, not by project - and a named
// HIDDEN exactly as a project nobody holds; sightControl, on HIDDEN's list, reads them all, one
// more issue in flight and one more parked under the shared priority, one more in each fault.
// Once HIDDEN is public the outsider reads the control's bytes.
//
// Control: in readPriorities, replace `projects, counts := priorityProjectsSeen(ctx, projects)`
// with `counts := true`; the outsider's list then holds HIDDEN's keys and the test fails at
// "GET /api/v1/priorities as outsider@example.com holds \"HIDDEN\"".
func TestThePriorityListsCountNoIssueOfAProjectTheCallerDoesNotSee(t *testing.T) {
	t.Parallel()
	f := newOrgSightFixture(t)
	for _, target := range []string{"/api/v1/priorities", "/api/v2/priorities?include=fault_issues", "/api/v1/priorities?project=" + sightHidden} {
		requireOrgTexts(t, "GET "+target+" as "+sightControl, orgRead(t, f, target, sightControl), true,
			sightHidden, orgPrivateParkedTitle)
		requireOrgTexts(t, "GET "+target+" as "+sightOutsider, orgRead(t, f, target, sightOutsider), false, orgHiddenTexts(f)...)
	}
	requireOrgTexts(t, "GET /api/v1/priorities as "+sightControl, orgRead(t, f, "/api/v1/priorities", sightControl), true,
		orgPrivateUnplacedTitle)

	control, outsider := orgPriorities(t, f, "", sightControl), orgPriorities(t, f, "", sightOutsider)
	controlWork, outsiderWork := priorityRow(t, control, orgSharedPriority).Work, priorityRow(t, outsider, orgSharedPriority).Work
	for status, more := range map[string]int{"in_progress": 1, "backlog": 1} {
		if got := controlWork.ByStatus[status] - outsiderWork.ByStatus[status]; got != more {
			t.Errorf("the shared priority's %s issues: the control counts %d, the outsider %d, want the control %d more",
				status, controlWork.ByStatus[status], outsiderWork.ByStatus[status], more)
		}
	}
	if got := control.WorkUnderNoPriority.Count - outsider.WorkUnderNoPriority.Count; got != 1 {
		t.Errorf("work under no priority: the control counts %d, the outsider %d, want the control 1 more",
			control.WorkUnderNoPriority.Count, outsider.WorkUnderNoPriority.Count)
	}
	if got := control.PriorityWorkParked.ByPriority[orgSharedPriority] - outsider.PriorityWorkParked.ByPriority[orgSharedPriority]; got != 1 {
		t.Errorf("parked under the shared priority: the control counts %d, the outsider %d, want the control 1 more",
			control.PriorityWorkParked.ByPriority[orgSharedPriority], outsider.PriorityWorkParked.ByPriority[orgSharedPriority])
	}
	if counted, held := outsider.WorkUnderNoPriority.ByProject[sightHidden]; held {
		t.Errorf("work under no priority counts %d of HIDDEN's to the outsider, want no count", counted)
	}
	controlSummary, outsiderSummary := orgPriorities(t, f, "summary=true", sightControl), orgPriorities(t, f, "summary=true", sightOutsider)
	if controlSummary.WorkUnderNoPriority.Count-outsiderSummary.WorkUnderNoPriority.Count != 1 ||
		controlSummary.PriorityWorkParked.Count-outsiderSummary.PriorityWorkParked.Count != 1 {
		t.Errorf("the summary counts %d and %d to the control, %d and %d to the outsider, want the control 1 more of each",
			controlSummary.WorkUnderNoPriority.Count, controlSummary.PriorityWorkParked.Count,
			outsiderSummary.WorkUnderNoPriority.Count, outsiderSummary.PriorityWorkParked.Count)
	}

	if hidden, missing := orgRead(t, f, "/api/v1/priorities?project="+sightHidden, sightOutsider),
		orgRead(t, f, "/api/v1/priorities?project=NOPE", sightOutsider); hidden != missing {
		t.Errorf("?project=HIDDEN answers the outsider\n%s\nwant what ?project=NOPE answers\n%s", hidden, missing)
	}

	f.hiddenNoLonger(t)
	if got, want := orgRead(t, f, "/api/v1/priorities", sightOutsider), orgRead(t, f, "/api/v1/priorities", sightControl); got != want {
		t.Errorf("with HIDDEN public the outsider reads\n%s\nwant the control's\n%s", got, want)
	}
}

// TestAPrioritysActsNameNoIssueOfAProjectTheCallerDoesNotSee: the shared priority's history and
// acts answer sightOutsider its own acts and SEEN's issue's, and none of the two HIDDEN issues
// that advance it, while sightControl reads those two acts as well; once HIDDEN is public the
// outsider reads the control's bytes.
//
// Control: in priorityActsOf, add `|| len(acts) > 0` to the condition that returns every act; the
// outsider's history then names HIDDEN's issues and the test fails at
// "GET /api/v1/priorities/work-across-projects/history as outsider@example.com holds \"HIDDEN\"".
func TestAPrioritysActsNameNoIssueOfAProjectTheCallerDoesNotSee(t *testing.T) {
	t.Parallel()
	f := newOrgSightFixture(t)
	history := "/api/v1/priorities/" + orgSharedPriority + "/history"
	acts := "/api/v2/priorities/" + orgSharedPriority + "/acts?limit=200"
	seenIssue := f.lookup(`select key from issues where title = $1`, "Seen work under the shared priority")
	for _, target := range []string{history, acts} {
		requireOrgTexts(t, "GET "+target+" as "+sightControl, orgRead(t, f, target, sightControl), true, sightHidden, seenIssue)
		outsider := orgRead(t, f, target, sightOutsider)
		requireOrgTexts(t, "GET "+target+" as "+sightOutsider, outsider, false, orgHiddenTexts(f)...)
		requireOrgTexts(t, "GET "+target+" as "+sightOutsider, outsider, true, seenIssue)
	}
	issuesOf := func(login string) []string {
		response := dispatchRequest(t, f.rig.handler, http.MethodGet, history, nil, login)
		var named []string
		for _, act := range decodeBody[[]model.PriorityAct](t, response) {
			if act.Issue != "" {
				named = append(named, act.Issue)
			}
		}
		slices.Sort(named)
		return named
	}
	control, outsider := issuesOf(sightControl), issuesOf(sightOutsider)
	if len(control)-len(outsider) != 2 || !slices.Equal(outsider, []string{seenIssue}) {
		t.Errorf("the history's advances acts name %v to the control and %v to the outsider, want the outsider %s's alone and the control two more",
			control, outsider, seenIssue)
	}

	f.hiddenNoLonger(t)
	if got, want := orgRead(t, f, history, sightOutsider), orgRead(t, f, history, sightControl); got != want {
		t.Errorf("with HIDDEN public the outsider reads\n%s\nwant the control's\n%s", got, want)
	}
}

// orgTimeline is GET target as login, decoded as the timeline answers.
func orgTimeline(t *testing.T, f *sightFixture, target, login string) deliveryTimelineWithMeasures {
	t.Helper()
	response := dispatchRequest(t, f.rig.handler, http.MethodGet, target, nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s as %s answered %d %s", target, login, response.Code, response.Body.String())
	}
	return decodeBody[deliveryTimelineWithMeasures](t, response)
}

// orgPullRequest is the pull request id of the timeline body, failing t where it holds none.
func orgPullRequest(t *testing.T, body deliveryTimelineWithMeasures, id string) delivery.DeliveryPRView {
	t.Helper()
	for _, pr := range body.PRs {
		if pr.ID == id {
			return pr
		}
	}
	t.Fatalf("the timeline holds no pull request %s: %+v", id, body.PRs)
	return delivery.DeliveryPRView{}
}

// TestTheDeliveryReadsCarryNothingOfAnIssueOrSessionTheCallerDoesNotSee: the delivery timeline and
// measures of both versions answer sightOutsider HIDDEN's pull request with nothing of its issue
// and its session, no selection by that issue keeps it, the group holding HIDDEN's session alone is
// left out, and HIDDEN's open P0 issue with no owner is not listed; SEEN's pull request keeps its
// issue and its session. sightControl reads all of HIDDEN's. Once HIDDEN is public the outsider
// reads HIDDEN's pull request whole.
//
// Control: in getDeliveryTimeline, delete the call of deliveryPopulationSeen; the outsider's
// timeline then names HIDDEN's issue and the test fails at "GET /api/v1/delivery/timeline as
// outsider@example.com holds \"HIDDEN\"".
func TestTheDeliveryReadsCarryNothingOfAnIssueOrSessionTheCallerDoesNotSee(t *testing.T) {
	t.Parallel()
	f := newOrgSightFixture(t)
	p0 := f.lookup(`select key from issues where title = $1`, orgPrivateP0Title)
	for _, target := range []string{"/api/v1/delivery/timeline", "/api/v2/delivery/timeline", "/api/v1/delivery/measures", "/api/v2/delivery/measures"} {
		requireOrgTexts(t, "GET "+target+" as "+sightControl, orgRead(t, f, target, sightControl), true, sightHidden, p0)
		requireOrgTexts(t, "GET "+target+" as "+sightOutsider, orgRead(t, f, target, sightOutsider), false, orgHiddenTexts(f)...)
	}
	requireOrgTexts(t, "GET /api/v1/delivery/timeline as "+sightControl, orgRead(t, f, "/api/v1/delivery/timeline", sightControl), true,
		f.hiddenSession, orgPrivateCrew, "Hidden work")

	control, outsider := orgTimeline(t, f, "/api/v1/delivery/timeline", sightControl), orgTimeline(t, f, "/api/v1/delivery/timeline", sightOutsider)
	if pr := orgPullRequest(t, control, orgHiddenPullRequest); pr.Issue == nil || *pr.Issue != f.hidden.issue || pr.IssueTitle == nil ||
		!slices.Equal(pr.Sessions, []string{f.hiddenSession}) {
		t.Errorf("HIDDEN's pull request answers the control %+v, want its issue %s, the issue's title and its session", pr, f.hidden.issue)
	}
	if pr := orgPullRequest(t, outsider, orgHiddenPullRequest); pr.Issue != nil || pr.IssueTitle != nil || pr.Priority != nil ||
		len(pr.Components) != 0 || len(pr.Sessions) != 0 || pr.ParentAgent != nil {
		t.Errorf("HIDDEN's pull request answers the outsider %+v, want no issue, no issue title, priority or component, no session and no Parent agent", pr)
	}
	for _, body := range []deliveryTimelineWithMeasures{control, outsider} {
		if pr := orgPullRequest(t, body, orgSeenPullRequest); pr.Issue == nil || *pr.Issue != f.seen.issue ||
			!slices.Equal(pr.Sessions, []string{orgSeenSession}) {
			t.Errorf("SEEN's pull request answers %+v, want its issue %s and its session %s", pr, f.seen.issue, orgSeenSession)
		}
	}
	grouped := func(body deliveryTimelineWithMeasures) bool {
		return slices.ContainsFunc(body.SessionGroups, func(group delivery.SessionGroup) bool { return group.Name == orgPrivateCrew })
	}
	if !grouped(control) || grouped(outsider) {
		t.Errorf("the group holding HIDDEN's session alone is listed to the control %t and to the outsider %t, want the control alone",
			grouped(control), grouped(outsider))
	}
	listed := func(body deliveryTimelineWithMeasures) bool {
		return slices.ContainsFunc(body.Measures.UnownedP0, func(issue delivery.UnownedIssue) bool { return issue.Key == p0 })
	}
	if !listed(control) || listed(outsider) {
		t.Errorf("HIDDEN's open P0 %s is listed to the control %t and to the outsider %t, want the control alone", p0, listed(control), listed(outsider))
	}
	selected := "/api/v1/delivery/timeline?" + url.Values{"issue": {f.hidden.issue}}.Encode()
	if got := len(orgTimeline(t, f, selected, sightControl).PRs); got != 1 {
		t.Errorf("a selection by HIDDEN's issue keeps %d pull requests for the control, want 1", got)
	}
	if got := len(orgTimeline(t, f, selected, sightOutsider).PRs); got != 0 {
		t.Errorf("a selection by HIDDEN's issue keeps %d pull requests for the outsider, want none", got)
	}

	f.hiddenNoLonger(t)
	if pr := orgPullRequest(t, orgTimeline(t, f, "/api/v1/delivery/timeline", sightOutsider), orgHiddenPullRequest); pr.Issue == nil ||
		*pr.Issue != f.hidden.issue || !slices.Equal(pr.Sessions, []string{f.hiddenSession}) {
		t.Errorf("with HIDDEN public its pull request answers the outsider %+v, want its issue %s and its session", pr, f.hidden.issue)
	}
}

// TestASessionGroupWriteNamesNoSessionTheCallerDoesNotSee: a group write answers sightOutsider as
// if HIDDEN's sessions did not exist. A name that is the title of HIDDEN's session is refused the
// control and taken from the outsider; naming HIDDEN's grouped session is refused both, naming its
// group to the control alone; an edit of a group holding a session of HIDDEN's and one of SEEN's
// answers the outsider SEEN's alone and the control both; and a group holding HIDDEN's session
// alone answers the outsider's edit and delete as a group nobody holds.
//
// Control: in refuseTitleClash, pass nil in place of writer to sessionsSeenByWriter; the
// outsider's create of the title is then 409 and the test fails at "the outsider's create of a
// group named as HIDDEN's session answered 409".
func TestASessionGroupWriteNamesNoSessionTheCallerDoesNotSee(t *testing.T) {
	t.Parallel()
	f := newOrgSightFixture(t)
	const (
		title             = "Private planner"
		hiddenOther       = "session-of-HIDDEN-0002"
		seenFirst         = "session-of-SEEN-0002"
		seenSecond        = "session-of-SEEN-0003"
		groups            = "/api/v1/delivery/session-groups"
		titleRefusal      = "SESSION_GROUP_NAME_IS_SESSION_TITLE"
		inGroupRefusal    = "SESSION_IN_GROUP"
		sessionTitleWrite = `insert into session_titles (session_id, title, titled_at) values ($1, $2, now())`
	)
	seedExec(t, f.rig.database, "title HIDDEN's session", sessionTitleWrite, f.hiddenSession, title)
	for session, project := range map[string]string{hiddenOther: sightHidden, seenFirst: sightSeen, seenSecond: sightSeen} {
		seedExec(t, f.rig.database, "place "+session, `insert into session_projects (session_id, project_key) values ($1, $2)`, session, project)
	}
	write := func(method, target string, body any, login string) *deliveryGroupAnswer {
		t.Helper()
		response := dispatchRequest(t, f.rig.handler, method, target, body, login)
		answer := &deliveryGroupAnswer{status: response.Code, body: response.Body.String()}
		if response.Code < 300 && response.Code != http.StatusNoContent {
			answer.group = decodeBody[delivery.SessionGroup](t, response)
		} else if response.Code >= 400 {
			answer.code, answer.text = refusalOf(t, response)
		}
		return answer
	}

	titled := map[string]any{"name": title, "sessions": []string{seenFirst}}
	if refused := write(http.MethodPost, groups, titled, sightControl); refused.code != titleRefusal || !strings.Contains(refused.text, f.hiddenSession) {
		t.Errorf("the control's create of a group named as HIDDEN's session answered %d %s, want 409 %s naming it", refused.status, refused.body, titleRefusal)
	}
	if taken := write(http.MethodPost, groups, titled, sightOutsider); taken.status != http.StatusCreated {
		t.Errorf("the outsider's create of a group named as HIDDEN's session answered %d %s, want 201: no session it sees has that title",
			taken.status, taken.body)
	} else {
		requireOrgTexts(t, "the outsider's created group", taken.body, false, f.hiddenSession)
	}

	grouping := func(login string) map[string]any {
		return map[string]any{"name": "Crew of " + login, "sessions": []string{f.hiddenSession}}
	}
	if refused := write(http.MethodPost, groups, grouping(sightControl), sightControl); refused.code != inGroupRefusal || !strings.Contains(refused.text, orgPrivateCrew) {
		t.Errorf("the control's create naming HIDDEN's grouped session answered %d %s, want 409 %s naming %q", refused.status, refused.body, inGroupRefusal, orgPrivateCrew)
	}
	if refused := write(http.MethodPost, groups, grouping(sightOutsider), sightOutsider); refused.code != inGroupRefusal {
		t.Errorf("the outsider's create naming HIDDEN's grouped session answered %d %s, want 409 %s", refused.status, refused.body, inGroupRefusal)
	} else {
		requireOrgTexts(t, "the outsider's refusal", refused.body, false, orgPrivateCrew)
	}

	mixed := write(http.MethodPost, groups, map[string]any{"name": "Mixed crew", "sessions": []string{hiddenOther, seenSecond}}, sightControl)
	if mixed.status != http.StatusCreated {
		t.Fatalf("the control's create of a mixed group answered %d %s", mixed.status, mixed.body)
	}
	if renamed := write(http.MethodPatch, groups+"/"+mixed.group.ID, map[string]any{"name": "Mixed crew renamed"}, sightOutsider); renamed.status != http.StatusOK ||
		!slices.Equal(renamed.group.Sessions, []string{seenSecond}) {
		t.Errorf("the outsider's rename of the mixed group answered %d %s, want 200 holding %s alone", renamed.status, renamed.body, seenSecond)
	}
	if renamed := write(http.MethodPatch, groups+"/"+mixed.group.ID, map[string]any{"name": "Mixed crew"}, sightControl); renamed.status != http.StatusOK ||
		!slices.Contains(renamed.group.Sessions, hiddenOther) {
		t.Errorf("the control's rename of the mixed group answered %d %s, want 200 holding %s", renamed.status, renamed.body, hiddenOther)
	}

	private := f.lookup(`select id::text from delivery_session_groups where name = $1`, orgPrivateCrew)
	nobody := "00000000-0000-4000-8000-000000000000"
	for _, method := range []string{http.MethodPatch, http.MethodDelete} {
		var body any
		if method == http.MethodPatch {
			body = map[string]any{"name": "Renamed crew"}
		}
		hidden, missing := write(method, groups+"/"+private, body, sightOutsider), write(method, groups+"/"+nobody, body, sightOutsider)
		if hidden.status != missing.status || hidden.code != missing.code || hidden.text != missing.text {
			t.Errorf("%s of the group holding HIDDEN's session alone answered the outsider %d %s, want what one nobody holds answers, %d %s",
				method, hidden.status, hidden.body, missing.status, missing.body)
		}
	}
	if renamed := write(http.MethodPatch, groups+"/"+private, map[string]any{"name": "Private crew renamed"}, sightControl); renamed.status != http.StatusOK ||
		!slices.Equal(renamed.group.Sessions, []string{f.hiddenSession}) {
		t.Errorf("the control's rename of the group holding HIDDEN's session alone answered %d %s, want 200 holding %s",
			renamed.status, renamed.body, f.hiddenSession)
	}
}

// deliveryGroupAnswer is one group write's answer: its status and body, the group a success
// answers, and a refusal's code and text.
type deliveryGroupAnswer struct {
	status     int
	body       string
	group      delivery.SessionGroup
	code, text string
}
