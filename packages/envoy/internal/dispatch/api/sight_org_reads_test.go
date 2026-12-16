package api

// sight_org_reads_test.go holds the org seeds and the helpers of the tests that hold the
// deployment-wide reads and writes that name a project's issues and sessions to their caller's
// sight - the priorities with their acts (sight_priority_reads_test.go), the delivery timeline and
// measures (sight_delivery_reads_test.go), the architecture tree, the Legion board and the merge
// bot's ranks (sight_board_reads_test.go), and the session groups
// (sight_session_group_writes_test.go): a full member not on HIDDEN's list reads none of HIDDEN's
// issues, counts or sessions there, and the control, who is on it, reads them. It also writes, for
// the mounted walk, what of HIDDEN those rows read (seedHiddenOrgReads, orgQueries, orgPathValue).

import (
	"context"
	"net/http"
	"net/url"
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

// orgTimeline is GET target as login, decoded as the timeline answers.
func orgTimeline(t *testing.T, f *sightFixture, target, login string) deliveryTimelineWithMeasures {
	t.Helper()
	response := dispatchRequest(t, f.rig.handler, http.MethodGet, target, nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s as %s answered %d %s", target, login, response.Code, response.Body.String())
	}
	return decodeBody[deliveryTimelineWithMeasures](t, response)
}

// orgPointed is what p points at, or "none" where it is nil.
func orgPointed(p *string) string {
	if p == nil {
		return "none"
	}
	return *p
}
