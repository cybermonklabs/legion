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
	"github.com/sjawhar/envoy/internal/dispatch/legion"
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

// orgSeenSharedTitle is the title of the issue of SEEN that the org seeds write advancing the
// shared priority.
const orgSeenSharedTitle = "Seen work under the shared priority"

// orgPrivateCrew is the session group the org seeds write holding HIDDEN's session alone, and
// orgSeenSession a session that acted in SEEN alone, which every full member sees.
const (
	orgPrivateCrew = "Private crew"
	orgSeenSession = "session-of-SEEN-0001"
)

// The delivery's pull requests the org seeds write: one naming HIDDEN's issue, written by HIDDEN's
// session, and one naming SEEN's, written by orgSeenSession, whose title names HIDDEN's issue too.
const (
	orgHiddenPullRequest = "acme/widgets#901"
	orgSeenPullRequest   = "acme/widgets#902"
)

// orgSeenPullRequestTitle is the title of SEEN's pull request before HIDDEN's issue key, which the
// seed writes after it.
const orgSeenPullRequestTitle = "Ship the seen work after"

// seedHiddenOrgReads writes, through the fixture's own server and before HIDDEN turns private,
// what the priorities, the delivery reads and the session groups read of HIDDEN: two priorities, an
// issue of SEEN and two of HIDDEN's advancing the first, the second of HIDDEN's parked in backlog,
// a third of HIDDEN's in flight under no priority, HIDDEN's first an open P0 with no owner; the
// delivery settings and a pull request merged an hour ago on each of HIDDEN's and SEEN's issues,
// each written by a session of its project, SEEN's titled with HIDDEN's issue key; and a session
// group holding HIDDEN's session. Any server serves them, the tour's among them, so the walk's
// tour is not read.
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
		{sightSeen, orgSeenSharedTitle, "in_progress", map[string]any{"advances": []string{orgSharedPriority}}},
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
		{902, orgSeenPullRequestTitle + " " + f.hidden.issue, f.seen.issue, orgSeenSession},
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

// The chain the cross-project seeds write (seedHiddenOrgChain), each issue in icebox: a SEEN issue
// under HIDDEN's P0 issue that states nothing, so it takes P0 and the shared priority from HIDDEN
// alone; a HIDDEN step under SEEN's issue that advances the shared priority; under that step a SEEN
// issue that restates the shared priority, which only SEEN's issue above the step carries, and a
// SEEN issue that states orgChainPriority, which nothing above it carries; and orgChainPullRequest,
// a pull request on the first.
const (
	orgSeenUnderP0Title   = "Seen work under the private P0"
	orgPrivateStepTitle   = "Private step under the seen work"
	orgSeenRestatingTitle = "Seen work restating the shared priority below the private step"
	orgSeenBelowStepTitle = "Seen work below the private step"
	orgChainPriority      = "work-below-a-private-step"
	orgChainPullRequest   = "acme/widgets#903"
)

// seedHiddenOrgChain writes the cross-project chain beside the org seeds, before HIDDEN turns
// private. The SEEN issue under HIDDEN's P0 issue is put there by a write of its parent column, as
// other tests write a parent of another project: a create under a P0 parent that states no
// priority of its own asks for the p0 scope.
func seedHiddenOrgChain(t *testing.T, f *sightFixture) {
	t.Helper()
	handler := f.rig.handler
	createTestPriority(t, handler, map[string]any{"id": orgChainPriority, "title": "Work below a private step"}, "alice")
	underP0 := seedPriorityIssue(t, handler, sightSeen, orgSeenUnderP0Title, "icebox", "", nil)
	seedExec(t, f.rig.database, "put SEEN's issue under HIDDEN's P0 issue", `update issues set parent_key = $1 where key = $2`,
		orgIssueKey(t, f, orgPrivateP0Title), underP0)
	step := seedPriorityIssue(t, handler, sightHidden, orgPrivateStepTitle, "icebox", orgIssueKey(t, f, orgSeenSharedTitle), nil)
	seedPriorityIssue(t, handler, sightSeen, orgSeenRestatingTitle, "icebox", step, []string{orgSharedPriority})
	seedPriorityIssue(t, handler, sightSeen, orgSeenBelowStepTitle, "icebox", step, []string{orgChainPriority})
	merged := time.Now().UTC().Add(-time.Hour)
	opened := merged.Add(-time.Hour)
	if err := delivery.UpsertPullRequest(context.Background(), f.rig.database.Pool, delivery.DeliveryPullRequest{
		Repo: "acme/widgets", Number: 903, Title: "Ship the seen work under the private P0",
		URL: "https://github.com/acme/widgets/pull/903", Author: "octocat", CreatedAt: &opened, MergedAt: &merged,
		Additions: new(4), Deletions: new(1), IssueKey: &underP0, Sessions: []string{orgSeenSession},
	}); err != nil {
		t.Fatalf("record pull request 903: %v", err)
	}
}

// newOrgChainSightFixture is newOrgSightFixture with the cross-project chain written too.
func newOrgChainSightFixture(t *testing.T) *sightFixture {
	t.Helper()
	return sightFixtureOn(t, newBrokerTokenRigOn(t, testServerOptions{testHooks: true}), func(f *sightFixture) {
		seedHiddenOrgReads(t, nil, f)
		seedHiddenOrgChain(t, f)
	})
}

// orgIssueKey is the key of the issue titled title, failing t where none is.
func orgIssueKey(t *testing.T, f *sightFixture, title string) string {
	t.Helper()
	key := f.lookup(`select key from issues where title = $1`, title)
	if key == "x" {
		t.Fatalf("no issue is titled %q", title)
	}
	return key
}

// orgHiddenTexts is what of HIDDEN an answer to a caller who does not see HIDDEN must not hold:
// its key, which every key of its issues starts with, its session, the titles of its issues the
// org seeds, the chain seeds and the fixture wrote, and the group holding its session alone.
func orgHiddenTexts(f *sightFixture) []string {
	return []string{sightHidden, f.hiddenSession, orgPrivateP0Title, orgPrivateParkedTitle, orgPrivateUnplacedTitle,
		orgPrivateStepTitle, "Hidden work", orgPrivateCrew}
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
// Control: in readPriorities, replace `projects, counts, sight := priorityProjectsSeen(ctx, projects)`
// with `counts, sight := true, []byte(nil)`; the outsider's list then holds HIDDEN's keys and the
// test fails at "GET /api/v1/priorities as outsider@example.com holds \"HIDDEN\"".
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
	seenIssue := orgIssueKey(t, f, orgSeenSharedTitle)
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

// TestAPriorityCountsNoIssueThroughAnIssueTheCallerDoesNotSee: to sightOutsider an issue of a
// project it sees answers as if no issue of HIDDEN stood above it (seedHiddenOrgChain). The shared
// priority counts in icebox, to sightControl, the SEEN issue under HIDDEN's P0 issue, HIDDEN's step
// and the two SEEN issues below the step, and to the outsider only the one of them that states the
// priority itself. That one is a parked fault to the outsider, since the one issue above it that
// carries the priority stands above HIDDEN's step, and is none to the control; and the SEEN issue
// below the step that states orgChainPriority carries the shared priority as inherited to the
// control alone. Once HIDDEN is public the outsider reads the control's bytes.
//
// Controls, each a scratch change that fails the test:
//   - in priorityMemberTermsSeenBy, leave seeds empty: the outsider counts the SEEN issue under
//     HIDDEN's P0 issue, and the test fails at "the shared priority's icebox issues: the control
//     counts 4 and the outsider 2, want 4 and 1";
//   - in priorityMemberTermsSeenBy, leave children empty: the outsider counts the SEEN issue below
//     the step, failing at the same line;
//   - in priorityBacklogTerms, leave climb empty: the restating issue is no fault to the outsider,
//     failing at "the restating issue is a parked fault to the control false and to the outsider
//     false, want the outsider alone";
//   - in priorityAdvancesColumns, return issueAdvancesColumns whatever viewerParam: failing at "the
//     issue below the step carries the shared priority as inherited to the control true and to the
//     outsider true, want the control alone".
func TestAPriorityCountsNoIssueThroughAnIssueTheCallerDoesNotSee(t *testing.T) {
	t.Parallel()
	f := newOrgChainSightFixture(t)
	restating, below := orgIssueKey(t, f, orgSeenRestatingTitle), orgIssueKey(t, f, orgSeenBelowStepTitle)
	control, outsider := orgPriorities(t, f, "", sightControl), orgPriorities(t, f, "", sightOutsider)
	iced := func(body displaymodel.Priorities) int {
		return priorityRow(t, body, orgSharedPriority).Work.ByStatus["icebox"]
	}
	if iced(control) != 4 || iced(outsider) != 1 {
		t.Errorf("the shared priority's icebox issues: the control counts %d and the outsider %d, want 4 and 1", iced(control), iced(outsider))
	}
	parked := func(body displaymodel.Priorities, key string) (model.PriorityIssue, bool) {
		for _, issue := range body.PriorityWorkParked.Issues {
			if issue.Key == key {
				return issue, true
			}
		}
		return model.PriorityIssue{}, false
	}
	_, controlParked := parked(control, restating)
	_, outsiderParked := parked(outsider, restating)
	if controlParked || !outsiderParked {
		t.Errorf("the restating issue is a parked fault to the control %t and to the outsider %t, want the outsider alone",
			controlParked, outsiderParked)
	}
	inherits := func(body displaymodel.Priorities) bool {
		issue, held := parked(body, below)
		if !held {
			t.Fatalf("the issue below the step, which states a priority nothing above it carries, is no parked fault: %+v", body.PriorityWorkParked)
		}
		return slices.Contains(issue.Advances, model.IssueAdvance{ID: orgSharedPriority, Inherited: true})
	}
	if !inherits(control) || inherits(outsider) {
		t.Errorf("the issue below the step carries the shared priority as inherited to the control %t and to the outsider %t, want the control alone",
			inherits(control), inherits(outsider))
	}
	requireOrgTexts(t, "GET /api/v1/priorities as "+sightOutsider, orgRead(t, f, "/api/v1/priorities", sightOutsider), false, orgHiddenTexts(f)...)

	f.hiddenNoLonger(t)
	if got, want := orgRead(t, f, "/api/v1/priorities", sightOutsider), orgRead(t, f, "/api/v1/priorities", sightControl); got != want {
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
// issue and its session, and its title keeps every word but HIDDEN's issue key, which no search
// finds it by. sightControl reads all of HIDDEN's. Once HIDDEN is public the outsider reads HIDDEN's
// pull request whole, and SEEN's title with HIDDEN's key.
//
// Controls, each a scratch change that fails the test:
//   - in getDeliveryTimeline, delete the call of deliveryPopulationSeen: the outsider's timeline
//     names HIDDEN's issue, failing at "GET /api/v1/delivery/timeline as outsider@example.com holds
//     \"HIDDEN\"";
//   - in deliveryPopulationSeen, delete `pr.Title = deliveryTitleSeen(pr.Title, hiddenKey)`: failing at
//     "SEEN's pull request's title answers the outsider \"Ship the seen work after HIDDEN-1\"".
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
	if title := orgPullRequest(t, control, orgSeenPullRequest).Title; title != orgSeenPullRequestTitle+" "+f.hidden.issue {
		t.Errorf("SEEN's pull request's title answers the control %q, want %q", title, orgSeenPullRequestTitle+" "+f.hidden.issue)
	}
	if title := orgPullRequest(t, outsider, orgSeenPullRequest).Title; strings.Contains(strings.ToUpper(title), sightHidden) ||
		!strings.HasPrefix(title, orgSeenPullRequestTitle) {
		t.Errorf("SEEN's pull request's title answers the outsider %q, want %q with no HIDDEN issue key after it", title, orgSeenPullRequestTitle)
	}
	searched := "/api/v1/delivery/timeline?" + url.Values{"q": {f.hidden.issue}}.Encode()
	found := func(login string) bool {
		return slices.ContainsFunc(orgTimeline(t, f, searched, login).PRs, func(pr delivery.DeliveryPRView) bool { return pr.ID == orgSeenPullRequest })
	}
	if !found(sightControl) || found(sightOutsider) {
		t.Errorf("a search for HIDDEN's issue key finds SEEN's pull request for the control %t and for the outsider %t, want the control alone",
			found(sightControl), found(sightOutsider))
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
	if title := orgPullRequest(t, orgTimeline(t, f, "/api/v1/delivery/timeline", sightOutsider), orgSeenPullRequest).Title; title != orgSeenPullRequestTitle+" "+f.hidden.issue {
		t.Errorf("with HIDDEN public SEEN's pull request's title answers the outsider %q, want %q", title, orgSeenPullRequestTitle+" "+f.hidden.issue)
	}
}

// orgPointed is what p points at, or "none" where it is nil.
func orgPointed(p *string) string {
	if p == nil {
		return "none"
	}
	return *p
}

// TestADeliveryPriorityFromAnIssueTheCallerDoesNotSeeAnswersNone: a pull request on a SEEN issue
// whose P0 comes from HIDDEN's P0 issue above it (seedHiddenOrgChain) answers sightControl P0 from
// that issue and sightOutsider no priority and no source, as the issue read answers such an issue;
// no selection by P0 keeps it for the outsider; and the SEEN issue is an open P0 with no owner to
// the control alone. Once HIDDEN is public the outsider reads P0 from HIDDEN's issue.
//
// Controls, each a scratch change that fails the test:
//   - in deliveryPopulationSeen, write `issue.resolvedPriority, issue.priorityFrom` for the call
//     of priorityFromSeen in the loop over pop.issues: failing at "the pull request on SEEN's
//     issue under HIDDEN's P0 issue answers the outsider P0";
//   - in readsP0, write `resolved := issue.resolvedPriority` for its call of priorityFromSeen:
//     failing at "the SEEN issue under HIDDEN's P0 issue is an open P0 with no owner to the
//     control true and to the outsider true".
func TestADeliveryPriorityFromAnIssueTheCallerDoesNotSeeAnswersNone(t *testing.T) {
	t.Parallel()
	f := newOrgChainSightFixture(t)
	p0, underP0 := orgIssueKey(t, f, orgPrivateP0Title), orgIssueKey(t, f, orgSeenUnderP0Title)
	timeline := "/api/v1/delivery/timeline"
	control, outsider := orgTimeline(t, f, timeline, sightControl), orgTimeline(t, f, timeline, sightOutsider)
	if pr := orgPullRequest(t, control, orgChainPullRequest); orgPointed(pr.Priority) != "P0" || orgPointed(pr.PriorityFrom) != p0 {
		t.Errorf("the pull request on SEEN's issue under HIDDEN's P0 issue answers the control %s from %s, want P0 from %s",
			orgPointed(pr.Priority), orgPointed(pr.PriorityFrom), p0)
	}
	if pr := orgPullRequest(t, outsider, orgChainPullRequest); orgPointed(pr.Issue) != underP0 || pr.Priority != nil || pr.PriorityFrom != nil {
		t.Errorf("the pull request on SEEN's issue under HIDDEN's P0 issue answers the outsider %s from %s on %s, want no priority on %s",
			orgPointed(pr.Priority), orgPointed(pr.PriorityFrom), orgPointed(pr.Issue), underP0)
	}
	selected := timeline + "?" + url.Values{"issue": {underP0}, "priority": {"P0"}}.Encode()
	if kept := [2]int{len(orgTimeline(t, f, selected, sightControl).PRs), len(orgTimeline(t, f, selected, sightOutsider).PRs)}; kept != [2]int{1, 0} {
		t.Errorf("a selection of SEEN's issue under HIDDEN's P0 issue at P0 keeps %d pull requests for the control and %d for the outsider, want 1 and 0",
			kept[0], kept[1])
	}
	listed := func(body deliveryTimelineWithMeasures) bool {
		return slices.ContainsFunc(body.Measures.UnownedP0, func(issue delivery.UnownedIssue) bool { return issue.Key == underP0 })
	}
	if !listed(control) || listed(outsider) {
		t.Errorf("the SEEN issue under HIDDEN's P0 issue is an open P0 with no owner to the control %t and to the outsider %t, want the control alone",
			listed(control), listed(outsider))
	}
	requireOrgTexts(t, "GET "+timeline+" as "+sightOutsider, orgRead(t, f, timeline, sightOutsider), false, orgHiddenTexts(f)...)

	f.hiddenNoLonger(t)
	if pr := orgPullRequest(t, orgTimeline(t, f, timeline, sightOutsider), orgChainPullRequest); orgPointed(pr.Priority) != "P0" || orgPointed(pr.PriorityFrom) != p0 {
		t.Errorf("with HIDDEN public the pull request on SEEN's issue under HIDDEN's P0 issue answers the outsider %s from %s, want P0 from %s",
			orgPointed(pr.Priority), orgPointed(pr.PriorityFrom), p0)
	}
}

// orgSeenBlockedTitle is the title of the SEEN issue the board seed reports admitted and held by a
// blocker link on HIDDEN's P0 issue, on orgUnheldBlocker, a key of SEEN that no issue holds, and on
// orgHiddenUnheldBlocker, a key of HIDDEN that no issue holds.
const (
	orgSeenBlockedTitle    = "Seen work a private issue blocks"
	orgUnheldBlocker       = "SEEN-9999"
	orgHiddenUnheldBlocker = "HIDDEN-9999"
)

// seedSeenTreeAndBoard gives SEEN what its architecture read and its Legion board read of the
// SEEN issue under HIDDEN's P0 issue (seedHiddenOrgChain): an architecture source whose one
// component that issue names, and a Legion daemon whose read reports the issue implementing in a
// slot, and a second SEEN issue admitted and blocked on HIDDEN's P0 issue and on a key of SEEN's
// and one of HIDDEN's that no issue holds, written as the read records it (seedLegionBoard).
func seedSeenTreeAndBoard(t *testing.T, f *sightFixture) {
	t.Helper()
	underP0 := orgIssueKey(t, f, orgSeenUnderP0Title)
	// SEEN may already hold an architecture source, which another seed of the same fixture writes
	// (seedHiddenReads): its id is the sequence's, and a second source of an id of this seed's own
	// choosing would collide with it. So this seed writes one only where SEEN holds none, and the
	// component takes the source the project holds, whichever seed wrote it.
	for what, statement := range map[string]string{
		"SEEN's architecture source": `insert into architecture_sources (project_key, repo, branch, installation_id, created_by)
			select $1, 'acme/seen-model', 'main', 1, '{"kind":"system","id":"test"}'
			where not exists (select from architecture_sources where project_key = $1)`,
		"SEEN's architecture snapshot": `insert into architecture_snapshots (project_key, commit, files) values ($1, 'c1', '{}')`,
	} {
		seedExec(t, f.rig.database, what, statement, sightSeen)
	}
	seedExec(t, f.rig.database, "SEEN's component", `insert into components (project_key, id, title, prose, parent, snapshot_id, source_id)
		select s.project_key, 'core', 'Core', '', null, s.id, (select min(a.id) from architecture_sources a where a.project_key = s.project_key)
		from architecture_snapshots s where s.project_key = $1 and s.commit = 'c1'`, sightSeen)
	seedExec(t, f.rig.database, "attach the issue", `insert into issue_components (issue_key, mode, reason) values ($1, 'explicit', null)`, underP0)
	seedExec(t, f.rig.database, "attach the issue to core", `insert into issue_component_members (issue_key, project_key, component_id)
		values ($1, $2, 'core')`, underP0, sightSeen)
	if named := dispatchRequest(t, f.rig.handler, http.MethodPut, "/api/v1/projects/"+sightSeen+"/legion/daemon",
		map[string]any{"state_url": sightHiddenDaemon(t)}, "alice"); named.Code != http.StatusOK {
		t.Fatalf("name SEEN's Legion daemon: %d %s", named.Code, named.Body.String())
	}
	blocked := seedPriorityIssue(t, f.rig.handler, sightSeen, orgSeenBlockedTitle, "", "", nil)
	p0 := orgIssueKey(t, f, orgPrivateP0Title)
	// Half an hour ago, so a read of the last hour, as the mounted walk's window of the
	// observations is, holds every observation.
	at := time.Now().UTC().Add(-30 * time.Minute)
	seedLegionObservation(t, f.rig.database, sightSeen, underP0, legion.FieldPhase, `"implementing"`, at)
	seedLegionObservation(t, f.rig.database, sightSeen, underP0, legion.FieldSlot, `0`, at)
	// SEEN's daemon runs HIDDEN's P0 issue too, and names it the root of SEEN's issue under it.
	seedLegionObservation(t, f.rig.database, sightSeen, underP0, legion.FieldTree, strconv.Quote(p0), at)
	seedLegionObservation(t, f.rig.database, sightSeen, p0, legion.FieldPhase, `"implementing"`, at)
	seedLegionObservation(t, f.rig.database, sightSeen, blocked, legion.FieldPhase, `"admitted"`, at)
	seedLegionObservation(t, f.rig.database, sightSeen, legion.AdmissionKey, legion.FieldAdmission,
		`{"cap": 4, "active": [`+strconv.Quote(underP0)+`], "waiting": [], "blocked": [{"issue": `+strconv.Quote(blocked)+
			`, "blockedBy": [`+strconv.Quote(p0)+`, `+strconv.Quote(orgUnheldBlocker)+`, `+
			strconv.Quote(orgHiddenUnheldBlocker)+`]}]}`, at)
	seedLegionRead(t, f.rig.database, sightSeen, time.Now().UTC(), "")
}

// TestAPriorityFromAnIssueTheCallerDoesNotSeeAnswersNoneOnEveryReader: the architecture tree, the
// Legion board and the merge bot's ranks answer the priority of the SEEN issue under HIDDEN's P0
// issue (seedHiddenOrgChain) as the delivery reads do (priorityFromSeen): P0 from HIDDEN's issue to
// sightControl, and no priority and no source to sightOutsider, whom each read of SEEN otherwise
// serves, and the tree names no parent of the issue to the outsider either. The board's card of a
// SEEN issue blocked on HIDDEN's P0 issue names that blocker, in its blockers, needs and waiting
// lists, to the control alone, as it does a key of HIDDEN's that no issue holds, and a key of
// SEEN's that no issue holds to both.
//
// Controls, each a scratch change that fails the test:
//   - in priorityFromSeen, return resolved, from first: the tree, board and merge bot subtests
//     fail at "... answers the outsider 0 from HIDDEN-...";
//   - in getArchitectureTree, delete the call of treeIssuesSeen: the tree subtest fails;
//   - in getLegionBoard, delete the call of legionBoardCardsSeen: both board subtests fail;
//   - in legionBoardCardsSeen, make seenKeys return keys as they are: the blockers subtest fails
//     at "the board's card of SEEN-... names the outsider the blockers [HIDDEN-... SEEN-9999],
//     want no HIDDEN-...";
//   - in issueKeysHiddenFrom, write `false` for the else arm's `exists (...)`: the blockers subtest
//     fails at "the board's card of SEEN-... names the outsider the blockers [SEEN-9999
//     HIDDEN-9999], want no HIDDEN-9999";
//   - in admissionBlocksSeen, return nil first: the admission blocks subtest fails at "SEEN's
//     admission block to the outsider holds \"HIDDEN\"";
//   - in listLegionObservations, write `held := false`: the observations subtest fails at "SEEN's
//     observations to the outsider holds \"HIDDEN\"" and at its count of HIDDEN's observation;
//   - in legionObservationsSeen, return nil first: the observations subtest fails at "SEEN's
//     observations to the outsider holds \"HIDDEN\"", from the admission block and the tree;
//   - in holdMergeBotPrioritySources, return nil first: the merge bot subtest fails.
func TestAPriorityFromAnIssueTheCallerDoesNotSeeAnswersNoneOnEveryReader(t *testing.T) {
	t.Parallel()
	f := sightFixtureOn(t, newBrokerTokenRigOn(t, testServerOptions{testHooks: true}), func(f *sightFixture) {
		seedHiddenOrgReads(t, nil, f)
		seedHiddenOrgChain(t, f)
		seedSeenTreeAndBoard(t, f)
	})
	p0, underP0 := orgIssueKey(t, f, orgPrivateP0Title), orgIssueKey(t, f, orgSeenUnderP0Title)
	number := func(p *int) string {
		if p == nil {
			return "none"
		}
		return strconv.Itoa(*p)
	}
	// requireSource fails t unless what answers the control P0 from HIDDEN's issue and the outsider
	// no priority and no source.
	requireSource := func(t *testing.T, what, login string, resolved *int, from *string) {
		t.Helper()
		if login == sightControl && (number(resolved) != "0" || orgPointed(from) != p0) {
			t.Errorf("%s answers the control %s from %s, want 0 from %s", what, number(resolved), orgPointed(from), p0)
		}
		if login == sightOutsider && (resolved != nil || from != nil) {
			t.Errorf("%s answers the outsider %s from %s, want no priority and no source", what, number(resolved), orgPointed(from))
		}
	}

	t.Run("the architecture tree", func(t *testing.T) {
		for _, login := range []string{sightControl, sightOutsider} {
			response := dispatchRequest(t, f.rig.handler, http.MethodGet, "/api/v1/projects/"+sightSeen+"/architecture", nil, login)
			if response.Code != http.StatusOK {
				t.Fatalf("GET SEEN's architecture as %s answered %d %s", login, response.Code, response.Body.String())
			}
			if login == sightOutsider {
				requireOrgTexts(t, "SEEN's architecture to the outsider", response.Body.String(), false, orgHiddenTexts(f)...)
			}
			var found *model.ArchitectureTreeIssue
			for _, component := range decodeBody[architectureTreeRead](t, response).Components {
				for index, issue := range component.Issues {
					if issue.Key == underP0 {
						found = &component.Issues[index]
					}
				}
			}
			if found == nil {
				t.Fatalf("SEEN's architecture lists no %s to %s under its component", underP0, login)
			}
			requireSource(t, "the tree's row of "+underP0, login, found.ResolvedPriority, found.PriorityFrom)
			if parent := orgPointed(found.Parent); (login == sightControl) != (parent == p0) {
				t.Errorf("the tree's row of %s names %s the parent %s, want %s to the control alone", underP0, login, parent, p0)
			}
		}
	})

	t.Run("the Legion board", func(t *testing.T) {
		for _, login := range []string{sightControl, sightOutsider} {
			response := dispatchRequest(t, f.rig.handler, http.MethodGet, "/api/v1/projects/"+sightSeen+"/legion/board", nil, login)
			if response.Code != http.StatusOK {
				t.Fatalf("GET SEEN's board as %s answered %d %s", login, response.Code, response.Body.String())
			}
			if login == sightOutsider {
				requireOrgTexts(t, "SEEN's board to the outsider", response.Body.String(), false, orgHiddenTexts(f)...)
			}
			card := legionCard(t, decodeBody[legionBoardResponse](t, response), underP0)
			requireSource(t, "the board's card of "+underP0, login, card.ResolvedPriority, card.PriorityFrom)
		}
	})

	t.Run("the Legion board's blockers", func(t *testing.T) {
		blocked := orgIssueKey(t, f, orgSeenBlockedTitle)
		for _, login := range []string{sightControl, sightOutsider} {
			response := dispatchRequest(t, f.rig.handler, http.MethodGet, "/api/v1/projects/"+sightSeen+"/legion/board", nil, login)
			if response.Code != http.StatusOK {
				t.Fatalf("GET SEEN's board as %s answered %d %s", login, response.Code, response.Body.String())
			}
			card := legionCard(t, decodeBody[legionBoardResponse](t, response), blocked)
			if login == sightControl && (!slices.Contains(card.BlockedBy, p0) || !slices.Contains(card.BlockedBy, orgHiddenUnheldBlocker)) {
				t.Errorf("the board's card of %s names the control the blockers %v, want %s and %s among them", blocked, card.BlockedBy, p0, orgHiddenUnheldBlocker)
			}
			lists := map[string][]string{"blockers": card.BlockedBy, "needs": card.Needs}
			if card.Waiting != nil {
				lists["waiting blockers"], lists["waiting needs"] = card.Waiting.BlockedBy, card.Waiting.Needs
			}
			for what, keys := range lists {
				for _, hidden := range []string{p0, orgHiddenUnheldBlocker} {
					if login == sightOutsider && slices.Contains(keys, hidden) {
						t.Errorf("the board's card of %s names the outsider the %s %v, want no %s", blocked, what, keys, hidden)
					}
				}
			}
			if !slices.Contains(card.BlockedBy, orgUnheldBlocker) {
				t.Errorf("the board's card of %s names %s the blockers %v, want %s, which no issue holds, kept", blocked, login, card.BlockedBy, orgUnheldBlocker)
			}
		}
	})

	t.Run("the admission blocks", func(t *testing.T) {
		blocked := orgIssueKey(t, f, orgSeenBlockedTitle)
		for _, login := range []string{sightControl, sightOutsider} {
			response := dispatchRequest(t, f.rig.handler, http.MethodGet, "/api/v2/legion/admission-blocks", nil, login)
			if response.Code != http.StatusOK {
				t.Fatalf("GET the admission blocks as %s answered %d %s", login, response.Code, response.Body.String())
			}
			var seen *legion.AdmissionBlock
			for _, block := range decodeBody[legionAdmissionBlocksResponse](t, response).Projects {
				if block.Project == sightSeen {
					seen = &block
				}
			}
			if seen == nil || seen.Admission == nil {
				t.Fatalf("the admission blocks name the %s no block of SEEN: %s", login, response.Body.String())
			}
			index := slices.IndexFunc(seen.Admission.Blocked, func(entry legion.BlockedIssue) bool { return entry.Issue == blocked })
			if index < 0 {
				t.Fatalf("SEEN's admission block names the %s no blocked entry of %s: %+v", login, blocked, seen.Admission.Blocked)
			}
			blockers := seen.Admission.Blocked[index].BlockedBy
			if login == sightControl && (!slices.Contains(blockers, p0) || !slices.Contains(blockers, orgHiddenUnheldBlocker)) {
				t.Errorf("SEEN's admission block names the control the blockers %v of %s, want %s and %s among them", blockers, blocked, p0, orgHiddenUnheldBlocker)
			}
			if login == sightOutsider {
				requireOrgTexts(t, "SEEN's admission block to the outsider", response.Body.String(), false, orgHiddenTexts(f)...)
			}
			if !slices.Contains(blockers, orgUnheldBlocker) {
				t.Errorf("SEEN's admission block names the %s the blockers %v of %s, want %s, which no issue holds, kept", login, blockers, blocked, orgUnheldBlocker)
			}
		}
	})

	t.Run("the observations", func(t *testing.T) {
		window := url.Values{
			"from": {time.Now().UTC().Add(-2 * time.Hour).Format(time.RFC3339)},
			"to":   {time.Now().UTC().Add(time.Hour).Format(time.RFC3339)},
		}
		target := "/api/v1/projects/" + sightSeen + "/legion/observations?" + window.Encode()
		type observations struct {
			Items []legionObservationItem `json:"items"`
			Total int                     `json:"total"`
		}
		read := map[string]observations{}
		for _, login := range []string{sightControl, sightOutsider} {
			response := dispatchRequest(t, f.rig.handler, http.MethodGet, target, nil, login)
			if response.Code != http.StatusOK {
				t.Fatalf("GET SEEN's observations as %s answered %d %s", login, response.Code, response.Body.String())
			}
			body := response.Body.String()
			if login == sightControl {
				requireOrgTexts(t, "SEEN's observations to the control", body, true, p0, orgHiddenUnheldBlocker)
			} else {
				requireOrgTexts(t, "SEEN's observations to the outsider", body, false, orgHiddenTexts(f)...)
			}
			requireOrgTexts(t, "SEEN's observations to "+login, body, true, orgUnheldBlocker)
			read[login] = decodeBody[observations](t, response)
		}
		of := func(answer observations) int {
			return len(slices.DeleteFunc(slices.Clone(answer.Items), func(item legionObservationItem) bool { return item.Issue != p0 }))
		}
		control, outsider := read[sightControl], read[sightOutsider]
		if of(control) != 1 || of(outsider) != 0 || control.Total-outsider.Total != 1 || outsider.Total != len(outsider.Items) {
			t.Errorf("SEEN's observations of %s: the control reads %d of %d, the outsider %d of %d in %d items, want 1, 0 and one fewer counted",
				p0, of(control), control.Total, of(outsider), outsider.Total, len(outsider.Items))
		}
	})

	t.Run("the merge bot's ranks", func(t *testing.T) {
		// The rank records the priority and not its source, so the control reads the 0 the bot
		// recorded and the outsider none.
		for login, sees := range map[string][]string{sightControl: {sightSeen, sightHidden}, sightOutsider: {sightSeen}} {
			zero := 0
			groups := []mergeBotGroupV2{{Members: []mergeBotMemberV2{{Number: 903, Head: "head-903", Rank: mergeBotRankV2{
				Known: true, HasIssue: true, IssueKey: underP0, Project: sightSeen, ResolvedPriority: &zero,
			}}}}}
			viewer := model.Viewer{Person: login, Open: true, Sees: sees, AnyPrivate: true}
			if err := holdMergeBotPrioritySources(context.Background(), f.rig.database.Pool, viewer, groups); err != nil {
				t.Fatalf("hold the ranks to %s: %v", login, err)
			}
			got, want := number(groups[0].Members[0].Rank.ResolvedPriority), "0"
			if login == sightOutsider {
				want = "none"
			}
			if got != want {
				t.Errorf("the merge bot's rank of %s answers %s the priority %s, want %s", underP0, login, got, want)
			}
		}
	})
}

// The sessions the group tests place besides the org seeds' (orgPlaceGroupSessions), and the id
// orgNobodySession of one nobody holds.
const (
	orgHiddenOtherSession = "session-of-HIDDEN-0002"
	orgSeenFirstSession   = "session-of-SEEN-0002"
	orgSeenSecondSession  = "session-of-SEEN-0003"
	orgNobodySession      = "session-nobody-holds"
	orgGroups             = "/api/v1/delivery/session-groups"
)

// orgPlaceGroupSessions places a second session in HIDDEN and two in SEEN.
func orgPlaceGroupSessions(t *testing.T, f *sightFixture) {
	t.Helper()
	for session, project := range map[string]string{orgHiddenOtherSession: sightHidden, orgSeenFirstSession: sightSeen, orgSeenSecondSession: sightSeen} {
		seedExec(t, f.rig.database, "place "+session, `insert into session_projects (session_id, project_key) values ($1, $2)`, session, project)
	}
}

// orgGroupWrite is one group write's answer to login.
func orgGroupWrite(t *testing.T, f *sightFixture, method, target string, body any, login string) *deliveryGroupAnswer {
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

// sameRefusal is whether two answers are the one answer: one status, one code and one text.
func (a *deliveryGroupAnswer) sameRefusal(b *deliveryGroupAnswer) bool {
	return a.status == b.status && a.code == b.code && a.text == b.text
}

// TestASessionGroupWriteNamesNoSessionTheCallerDoesNotSee: a group write answers sightOutsider as
// if HIDDEN's sessions did not exist. A name that is the title of HIDDEN's session is refused the
// control and taken from the outsider; a create naming HIDDEN's grouped session alone is refused
// the control as SESSION_IN_GROUP naming its group, and answers the outsider as one naming a
// session nobody holds; an edit of a group holding a session of HIDDEN's and one of SEEN's answers
// the outsider SEEN's alone and the control both; and a group holding HIDDEN's session alone
// answers the outsider's edit and delete as a group nobody holds.
//
// Control: in refuseTitleClash, pass nil in place of writer to sessionsSeenByWriter; the
// outsider's create of the title is then 409 and the test fails at "the outsider's create of a
// group named as HIDDEN's session answered 409".
func TestASessionGroupWriteNamesNoSessionTheCallerDoesNotSee(t *testing.T) {
	t.Parallel()
	f := newOrgSightFixture(t)
	const (
		title          = "Private planner"
		titleRefusal   = "SESSION_GROUP_NAME_IS_SESSION_TITLE"
		inGroupRefusal = "SESSION_IN_GROUP"
	)
	seedExec(t, f.rig.database, "title HIDDEN's session", `insert into session_titles (session_id, title, titled_at) values ($1, $2, now())`,
		f.hiddenSession, title)
	orgPlaceGroupSessions(t, f)

	titled := map[string]any{"name": title, "sessions": []string{orgSeenFirstSession}}
	if refused := orgGroupWrite(t, f, http.MethodPost, orgGroups, titled, sightControl); refused.code != titleRefusal || !strings.Contains(refused.text, f.hiddenSession) {
		t.Errorf("the control's create of a group named as HIDDEN's session answered %d %s, want 409 %s naming it", refused.status, refused.body, titleRefusal)
	}
	if taken := orgGroupWrite(t, f, http.MethodPost, orgGroups, titled, sightOutsider); taken.status != http.StatusCreated {
		t.Errorf("the outsider's create of a group named as HIDDEN's session answered %d %s, want 201: no session it sees has that title",
			taken.status, taken.body)
	} else {
		requireOrgTexts(t, "the outsider's created group", taken.body, false, f.hiddenSession)
	}

	grouping := func(session string) map[string]any {
		return map[string]any{"name": "Crew of one", "sessions": []string{session}}
	}
	if refused := orgGroupWrite(t, f, http.MethodPost, orgGroups, grouping(f.hiddenSession), sightControl); refused.code != inGroupRefusal ||
		!strings.Contains(refused.text, orgPrivateCrew) {
		t.Errorf("the control's create naming HIDDEN's grouped session answered %d %s, want 409 %s naming %q", refused.status, refused.body, inGroupRefusal, orgPrivateCrew)
	}
	hidden := orgGroupWrite(t, f, http.MethodPost, orgGroups, grouping(f.hiddenSession), sightOutsider)
	missing := orgGroupWrite(t, f, http.MethodPost, orgGroups, grouping(orgNobodySession), sightOutsider)
	if !hidden.sameRefusal(missing) || hidden.status != http.StatusBadRequest {
		t.Errorf("the outsider's create naming HIDDEN's grouped session answered %d %s, want 400 as a create naming a session nobody holds answers, %d %s",
			hidden.status, hidden.body, missing.status, missing.body)
	}

	mixed := orgGroupWrite(t, f, http.MethodPost, orgGroups, map[string]any{"name": "Mixed crew", "sessions": []string{orgHiddenOtherSession, orgSeenSecondSession}}, sightControl)
	if mixed.status != http.StatusCreated {
		t.Fatalf("the control's create of a mixed group answered %d %s", mixed.status, mixed.body)
	}
	if renamed := orgGroupWrite(t, f, http.MethodPatch, orgGroups+"/"+mixed.group.ID, map[string]any{"name": "Mixed crew renamed"}, sightOutsider); renamed.status != http.StatusOK ||
		!slices.Equal(renamed.group.Sessions, []string{orgSeenSecondSession}) {
		t.Errorf("the outsider's rename of the mixed group answered %d %s, want 200 holding %s alone", renamed.status, renamed.body, orgSeenSecondSession)
	}
	if renamed := orgGroupWrite(t, f, http.MethodPatch, orgGroups+"/"+mixed.group.ID, map[string]any{"name": "Mixed crew"}, sightControl); renamed.status != http.StatusOK ||
		!slices.Contains(renamed.group.Sessions, orgHiddenOtherSession) {
		t.Errorf("the control's rename of the mixed group answered %d %s, want 200 holding %s", renamed.status, renamed.body, orgHiddenOtherSession)
	}

	private := f.lookup(`select id::text from delivery_session_groups where name = $1`, orgPrivateCrew)
	nobody := "00000000-0000-4000-8000-000000000000"
	for _, method := range []string{http.MethodPatch, http.MethodDelete} {
		var body any
		if method == http.MethodPatch {
			body = map[string]any{"name": "Renamed crew"}
		}
		hidden, missing := orgGroupWrite(t, f, method, orgGroups+"/"+private, body, sightOutsider), orgGroupWrite(t, f, method, orgGroups+"/"+nobody, body, sightOutsider)
		if !hidden.sameRefusal(missing) {
			t.Errorf("%s of the group holding HIDDEN's session alone answered the outsider %d %s, want what one nobody holds answers, %d %s",
				method, hidden.status, hidden.body, missing.status, missing.body)
		}
	}
	if renamed := orgGroupWrite(t, f, http.MethodPatch, orgGroups+"/"+private, map[string]any{"name": "Private crew renamed"}, sightControl); renamed.status != http.StatusOK ||
		!slices.Equal(renamed.group.Sessions, []string{f.hiddenSession}) {
		t.Errorf("the control's rename of the group holding HIDDEN's session alone answered %d %s, want 200 holding %s",
			renamed.status, renamed.body, f.hiddenSession)
	}
}

// TestASessionGroupWriteChangesNoMembershipOfASessionTheCallerDoesNotSee: sightOutsider's writes
// of a group holding a session of HIDDEN's and one of SEEN's change nothing of HIDDEN's session.
// An edit that removes HIDDEN's session from it, or adds HIDDEN's session another group holds,
// answers as the same edit naming a session nobody holds and leaves both groups as they stood, as
// sightControl reads them. The outsider's delete of the mixed group answers 204, takes out SEEN's
// session alone, and leaves the group to HIDDEN's session under its name, which the control reads
// and the outsider's next edit of it answers as a group nobody holds.
//
// Controls, each a scratch change that fails the test:
//   - in UpdateSessionGroup, drop `seen[session] &&` from the loop that collects removed: failing
//     at "after the outsider's edits the mixed group holds [session-of-SEEN-0003] to the control";
//   - in DeleteSessionGroupAs, return DeleteSessionGroup(ctx, tx, id) first: failing at "after the
//     outsider's delete the control's read of the mixed group answered 404".
func TestASessionGroupWriteChangesNoMembershipOfASessionTheCallerDoesNotSee(t *testing.T) {
	t.Parallel()
	f := newOrgSightFixture(t)
	orgPlaceGroupSessions(t, f)
	mixed := orgGroupWrite(t, f, http.MethodPost, orgGroups, map[string]any{"name": "Mixed crew", "sessions": []string{orgHiddenOtherSession, orgSeenSecondSession}}, sightControl)
	if mixed.status != http.StatusCreated {
		t.Fatalf("the control's create of a mixed group answered %d %s", mixed.status, mixed.body)
	}
	path := orgGroups + "/" + mixed.group.ID
	private := orgGroups + "/" + f.lookup(`select id::text from delivery_session_groups where name = $1`, orgPrivateCrew)
	sessionsOf := func(target, login string) []string {
		t.Helper()
		read := orgGroupWrite(t, f, http.MethodPatch, target, map[string]any{}, login)
		if read.status != http.StatusOK {
			t.Fatalf("an edit that changes nothing of %s answered %s %d %s, want 200", target, login, read.status, read.body)
		}
		return read.group.Sessions
	}

	for field, session := range map[string]string{"remove": orgHiddenOtherSession, "add": f.hiddenSession} {
		hidden := orgGroupWrite(t, f, http.MethodPatch, path, map[string]any{field: []string{session}}, sightOutsider)
		missing := orgGroupWrite(t, f, http.MethodPatch, path, map[string]any{field: []string{orgNobodySession}}, sightOutsider)
		if !hidden.sameRefusal(missing) || !slices.Equal(hidden.group.Sessions, missing.group.Sessions) || hidden.status != http.StatusOK {
			t.Errorf("the outsider's edit with %s naming HIDDEN's session answered %d %s, want 200 as the edit naming a session nobody holds answers, %d %s",
				field, hidden.status, hidden.body, missing.status, missing.body)
		}
	}
	if sessions := sessionsOf(path, sightControl); !slices.Contains(sessions, orgHiddenOtherSession) || slices.Contains(sessions, f.hiddenSession) {
		t.Errorf("after the outsider's edits the mixed group holds %v to the control, want %s in it and %s not", sessions, orgHiddenOtherSession, f.hiddenSession)
	}
	if sessions := sessionsOf(private, sightControl); !slices.Equal(sessions, []string{f.hiddenSession}) {
		t.Errorf("after the outsider's edits the group holding HIDDEN's session holds %v to the control, want %s alone", sessions, f.hiddenSession)
	}

	if deleted := orgGroupWrite(t, f, http.MethodDelete, path, nil, sightOutsider); deleted.status != http.StatusNoContent {
		t.Fatalf("the outsider's delete of the mixed group answered %d %s, want 204", deleted.status, deleted.body)
	}
	read := orgGroupWrite(t, f, http.MethodPatch, path, map[string]any{}, sightControl)
	if read.status != http.StatusOK || !slices.Equal(read.group.Sessions, []string{orgHiddenOtherSession}) || read.group.Name != "Mixed crew" {
		t.Errorf("after the outsider's delete the control's read of the mixed group answered %d %s, want 200 Mixed crew holding %s alone",
			read.status, read.body, orgHiddenOtherSession)
	}
	again := orgGroupWrite(t, f, http.MethodPatch, path, map[string]any{"name": "Mixed crew again"}, sightOutsider)
	nobody := orgGroupWrite(t, f, http.MethodPatch, orgGroups+"/00000000-0000-4000-8000-000000000000", map[string]any{"name": "Mixed crew again"}, sightOutsider)
	if !again.sameRefusal(nobody) {
		t.Errorf("after its delete the outsider's edit of the mixed group answered %d %s, want what a group nobody holds answers, %d %s",
			again.status, again.body, nobody.status, nobody.body)
	}
}

// TestAWriterThatIsASessionTheCallerDoesNotSeeAnswersBlank: where HIDDEN's session made the idle
// priority, wrote each of its acts, claimed a SEEN issue in flight under no priority, and created
// and last edited a group holding a session of HIDDEN's and one of SEEN's, sightOutsider reads each
// of those rows with that writer blank (a session with no id) and sightControl reads HIDDEN's session as
// the writer: the priority list's maker and its fault row's claimer, the history's acts, the
// timeline's group and an edit's answer, and a priority edit's answer.
//
// Control: make holdAnswers (answer_hold.go) hand next the writer unwrapped for every caller:
// every subtest fails, the first at "the idle priority's made_by answers the outsider session
// session-...".
func TestAWriterThatIsASessionTheCallerDoesNotSeeAnswersBlank(t *testing.T) {
	t.Parallel()
	f := newOrgSightFixture(t)
	orgPlaceGroupSessions(t, f)
	mixed := orgGroupWrite(t, f, http.MethodPost, orgGroups, map[string]any{"name": "Mixed crew", "sessions": []string{orgHiddenOtherSession, orgSeenSecondSession}}, sightControl)
	if mixed.status != http.StatusCreated {
		t.Fatalf("the control's create of a mixed group answered %d %s", mixed.status, mixed.body)
	}
	claimed := seedPriorityIssue(t, f.rig.handler, sightSeen, "Seen work HIDDEN's session claimed", "in_progress", "", nil)
	writer := `{"kind":"session","id":"` + f.hiddenSession + `"}`
	seedExec(t, f.rig.database, "make the idle priority HIDDEN's session's", `update priority_nodes set made_by = $1::jsonb where id = $2`, writer, orgIdlePriority)
	seedExec(t, f.rig.database, "write the idle priority's acts as HIDDEN's session", `update priority_tuples set who = $1::jsonb where from_id = $2 or to_id = $2`,
		writer, orgIdlePriority)
	seedExec(t, f.rig.database, "write the mixed group as HIDDEN's session", `update delivery_session_groups set created_by = $1::jsonb, updated_by = $1::jsonb where id = $2::uuid`,
		writer, mixed.group.ID)
	seedExec(t, f.rig.database, "claim SEEN's issue as HIDDEN's session", `update issues set claimed_by = $1::jsonb, claimed_at = now() where key = $2`,
		writer, claimed)
	logins := []string{sightControl, sightOutsider}
	// writtenBy is whether actor is what login reads of HIDDEN's session's writes.
	writtenBy := func(login string, actor model.Actor) bool {
		if login == sightControl {
			return actor.Kind == "session" && actor.ID == f.hiddenSession
		}
		return actor.Kind == "session" && actor.ID == ""
	}

	t.Run("the priority list", func(t *testing.T) {
		for _, login := range logins {
			body := orgPriorities(t, f, "", login)
			if made := priorityRow(t, body, orgIdlePriority).MadeBy; !writtenBy(login, made) {
				t.Errorf("the idle priority's made_by answers the %s %s %s", login, made.Kind, made.ID)
			}
			index := slices.IndexFunc(body.WorkUnderNoPriority.Issues, func(issue model.PriorityIssue) bool { return issue.Key == claimed })
			if index < 0 {
				t.Fatalf("the work under no priority lists the %s no %s: %+v", login, claimed, body.WorkUnderNoPriority.Issues)
			}
			if claim := body.WorkUnderNoPriority.Issues[index].Claim; claim == nil || !writtenBy(login, claim.Actor) {
				t.Errorf("the claim of %s answers the %s %+v", claimed, login, claim)
			}
		}
	})

	t.Run("the priority history", func(t *testing.T) {
		for _, login := range logins {
			response := dispatchRequest(t, f.rig.handler, http.MethodGet, "/api/v1/priorities/"+orgIdlePriority+"/history", nil, login)
			acts := decodeBody[[]model.PriorityAct](t, response)
			if len(acts) == 0 {
				t.Fatalf("the idle priority's history answers the %s no act: %s", login, response.Body.String())
			}
			for _, act := range acts {
				if !writtenBy(login, act.Actor) {
					t.Errorf("the idle priority's %s act answers the %s the writer %s %s", act.Field, login, act.Actor.Kind, act.Actor.ID)
				}
			}
		}
	})

	t.Run("the session group", func(t *testing.T) {
		for _, login := range logins {
			timeline := orgTimeline(t, f, "/api/v1/delivery/timeline", login)
			index := slices.IndexFunc(timeline.SessionGroups, func(group delivery.SessionGroup) bool { return group.ID == mixed.group.ID })
			if index < 0 {
				t.Fatalf("the timeline lists the %s no mixed group", login)
			}
			edited := orgGroupWrite(t, f, http.MethodPatch, orgGroups+"/"+mixed.group.ID, map[string]any{}, login)
			for what, group := range map[string]delivery.SessionGroup{"the timeline's": timeline.SessionGroups[index], "an edit's answer's": edited.group} {
				if !writtenBy(login, group.CreatedBy) || !writtenBy(login, group.UpdatedBy) {
					t.Errorf("%s mixed group answers the %s the writers %+v and %+v", what, login, group.CreatedBy, group.UpdatedBy)
				}
			}
		}
	})

	t.Run("a priority edit's answer", func(t *testing.T) {
		for _, login := range logins {
			response := dispatchRequest(t, f.rig.handler, http.MethodPatch, "/api/v1/priorities/"+orgIdlePriority,
				map[string]any{"title": "Work nobody advances, as " + login + " names it"}, login)
			if response.Code != http.StatusOK {
				t.Fatalf("the %s's edit of the idle priority answered %d %s", login, response.Code, response.Body.String())
			}
			if made := decodeBody[displaymodel.Priority](t, response).MadeBy; !writtenBy(login, made) {
				t.Errorf("the idle priority's made_by answers the %s's edit %s %s", login, made.Kind, made.ID)
			}
		}
	})
}

// deliveryGroupAnswer is one group write's answer: its status and body, the group a success
// answers, and a refusal's code and text.
type deliveryGroupAnswer struct {
	status     int
	body       string
	group      delivery.SessionGroup
	code, text string
}
