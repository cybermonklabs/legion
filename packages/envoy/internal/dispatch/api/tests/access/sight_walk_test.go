//go:build testhooks

package access_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
)

var sightOutsiderSeeded = []string{"GET /api/v2/me/answers"}

var sightKnownLeaks = map[string][]string{}

const sightAgentRoutesHeldBy = "TestAPrivateProjectsAgentReadsToAnOutsiderAsOneNobodyKnows reads an agent of a private project as its member and as an outsider"

var sightEchoedProject = []string{"GET /api/v1/near-copy-checks", "GET /api/v2/related-check-stats"}

var sightBlindExempt = map[string]string{
	"GET /api/v1/credential-requests":                          "a credential request names a machine and the person asked, never a project's row",
	"GET /api/v2/credential-requests":                          "a credential request names a machine and the person asked, never a project's row",
	"GET /api/v1/github/app-installation/{owner}/{repo}":       "the GitHub App's installation on a repository, no project's row",
	"GET /api/v2/repositories/{owner}/{repo}/app-installation": "the GitHub App's installation on a repository, no project's row",
	"GET /api/v2/repositories/{owner}/{repo}/forward-merge":    "a repository's forward-merge state, read from GitHub, no project's row",
	"GET /api/v2/merge-bot/groups": "the merge bot's queue of pull requests, which the walk's server does not record; " +
		"TestAnOutsiderFindsNoWordOfAPrivateProjectInTheMergeBotsPages holds it",
	"GET /api/v2/merge-bot/shadow": "the merge bot's shadow queue of pull requests, which the walk's server does not record; " +
		"TestAnOutsiderFindsNoWordOfAPrivateProjectInTheMergeBotsPages holds it",
	"GET /api/v2/merge-bot/staging": "the merge bot's stagings of pull requests, which the walk's server does not record; " +
		"TestAnOutsiderFindsNoWordOfAPrivateProjectInTheMergeBotsPages holds it",
	"GET /api/v2/merge-bot/journal": "the merge bot's journal of the units it landed, which the walk's server does not record; " +
		"TestAnOutsiderFindsNoWordOfAPrivateProjectInTheMergeBotsPages holds it",
	"GET /api/v2/merge-bot/tree-checks": "the merge bot's tested-tree checks of pull requests, which the walk's server does not record; " +
		"TestAnOutsiderFindsNoWordOfAPrivateProjectInTheMergeBotsPages holds it",
	"GET /api/v2/merge-window/labels": "the merge window's writes of its held label on pull requests, which the walk's server does not record; " +
		"TestAnOutsiderFindsNoWordOfAPrivateProjectOnTheQuietDeliveryRoutes holds it",
	"GET /api/v1/issues/resolve": "it answers the key of the issue its reference names, which is the key the walk sends; " +
		"TestResolveFindsAHiddenIssueOnlyForItsReaders reads it by a pull request",
	"GET /api/v1/people": "everyone who has signed in, no project's row",
	"GET /api/v1/users":  "everyone who has signed in, no project's row",
	"GET /api/v2/users":  "everyone who has signed in, no project's row",
	"GET /api/v2/words": "a person reads their own words alone, and none of the walk's people asked about one: " +
		"TestAnAgentReadsNoWordThatWasAskedAboutInAHiddenProject reads them with an agent's token",
	"GET /api/v2/covered-repositories": "a service caller's alone: every person, the control viewer among them, is refused " +
		"403 SERVICE_CALLER_REQUIRED before anything is read",
	"GET /api/v1/covered-repositories": "a service caller's alone: every person, the control viewer among them, is refused " +
		"403 SERVICE_CALLER_REQUIRED before anything is read",
	"GET /api/v2/merge-window/tail": "the merge queue's entries by number and commit, which the walk's server does not record; " +
		"TestAnOutsiderFindsNoWordOfAPrivateProjectInTheMergeWindowsTail holds it",
	"GET /api/v2/access/projects/{key}/repositories": "a listed reader's alone: every person, the control viewer among them, is refused " +
		"403 PROJECT_REPOSITORY_READER_REQUIRED before anything is read",
	"GET /api/v2/members": "an administrator's alone: every other person, the control viewer among them, is refused 403 ADMIN_REQUIRED " +
		"before anything is read, and a member is a person, no project's row",
	"GET /api/v1/access/person": "a person's member kind, no project's row, read by the service accounts DISPATCH_ACCESS_ACCOUNTS names alone: " +
		"every person, the control viewer among them, is refused 403 ACCESS_ACCOUNT_REQUIRED before anything is read",
	"GET /api/v2/access/person": "a person's member kind, no project's row, read by the service accounts DISPATCH_ACCESS_ACCOUNTS names alone: " +
		"every person, the control viewer among them, is refused 403 ACCESS_ACCOUNT_REQUIRED before anything is read",
	"GET /api/v1/projects/{key}/membership": "the secrets broker's answer, read by the service accounts DISPATCH_ACCESS_ACCOUNTS names alone: every " +
		"person, the control viewer among them, is refused 403 ACCESS_ACCOUNT_REQUIRED before anything is read; " +
		"TestTheAccessAnswersAdmitOnlyTheAccessAccounts holds it",
	"GET /api/v2/projects/{key}/membership": "the secrets broker's answer, read by the service accounts DISPATCH_ACCESS_ACCOUNTS names alone: every " +
		"person, the control viewer among them, is refused 403 ACCESS_ACCOUNT_REQUIRED before anything is read; " +
		"TestTheAccessAnswersAdmitOnlyTheAccessAccounts holds it",
	"GET /api/v2/projects/{key}/privacy-state": "the control viewer is not a listed store; TestThePrivacyStateAnswersOnlyListedStores uses a listed store as the control",
	"GET /api/v2/projects/{key}/exclusion-roster": "read by the one service DISPATCH_EXCLUSION_ROSTER_READERS names for the project: the control viewer is refused 403 " +
		"SERVICE_CALLER_REQUIRED; TestProjectExclusionRosterAdmitsOnlyTheProjectReader reads it as that service while the project is private",
	"GET /api/v2/projects/{key}/outside-task-grants": "the path project's own proven daemon's alone: every person, the control viewer among them, " +
		"is refused 403 RUN_REPORT_FORBIDDEN before anything is read (gateRunReport); TestOutsideTaskRosterReturnsOnlyTheExecutingProjectGrants " +
		"uses that daemon as the control and holds a grant withheld from it once the grant's source project is private",
	"GET /api/v2/ci-verification": "the walk's query values fail its required issue, owner, repo, number and sha with 400 before " +
		"its viewer statement runs; TestCIVerificationAuthorizesBeforeReadingCI holds a hidden issue as 404, with a naming token as its control",
	"GET /api/v1/agents/states":                                          "the walk's server has no listener to list an agent; " + sightAgentRoutesHeldBy,
	"GET /api/v1/agents/pods":                                            "the walk's server has no listener to list an agent; " + sightAgentRoutesHeldBy,
	"GET /api/v1/agents/{session_id}/messages":                           "HIDDEN's agent has no message in the walk's data; " + sightAgentRoutesHeldBy,
	"GET /api/v2/agents/states":                                          "the walk's server has no listener to list an agent; " + sightAgentRoutesHeldBy,
	"GET /api/v2/agents/pods":                                            "the walk's server has no listener to list an agent; " + sightAgentRoutesHeldBy,
	"GET /api/v2/agents/{session_id}/messages":                           "HIDDEN's agent has no message in the walk's data; " + sightAgentRoutesHeldBy,
	"GET /api/v1/agents/{session_id}/artifacts":                          "HIDDEN's agent has no file in the walk's data; " + sightAgentRoutesHeldBy,
	"GET /api/v2/agents/{session_id}/artifacts":                          "HIDDEN's agent has no file in the walk's data; " + sightAgentRoutesHeldBy,
	"GET /api/v1/agents/{session_id}/stream/history":                     "the walk's server has no agent conversation relay; " + sightAgentRoutesHeldBy,
	"GET /api/v2/agents/{session_id}/stream/history":                     "the walk's server has no agent conversation relay; " + sightAgentRoutesHeldBy,
	"GET /api/v1/agents/{session_id}/artifacts/{slug}":                   "the walk's path names no file of HIDDEN's agent; " + sightAgentRoutesHeldBy,
	"GET /api/v1/agents/{session_id}/artifacts/{slug}/versions/{number}": "the walk's path names no file of HIDDEN's agent; " + sightAgentRoutesHeldBy,
	"GET /api/v1/deploys": "deploys of a repository's commits, which the walk's server does not record; " +
		"TestAnOutsiderFindsNoWordOfAPrivateProjectOnTheQuietDeliveryRoutes holds it",
	"GET /api/v2/deploys": "deploys of a repository's commits, which the walk's server does not record; " +
		"TestAnOutsiderFindsNoWordOfAPrivateProjectOnTheQuietDeliveryRoutes holds it",
	"GET /api/v2/ci-reconcile-passes": "the CI reconcile passes, which the walk's server does not record; " +
		"TestAnOutsiderFindsNoWordOfAPrivateProjectOnTheQuietDeliveryRoutes holds it",
	"GET /api/v1/merge-window/repos/{owner}/{name}/tail": "the merge queue's entries past its cap, by number, which the walk's server does not record; " +
		"TestAnOutsiderFindsNoWordOfAPrivateProjectOnTheQuietDeliveryRoutes holds it",
	"GET /api/v2/merge-window/decisions": "the merge window's decisions on pull requests, which the walk's server does not record; " +
		"TestAnOutsiderFindsNoWordOfAPrivateProjectOnTheQuietDeliveryRoutes holds it",
	"GET /api/v1/settings/delivery": "the delivery settings, whose last error can name an issue and whose last writer can be an agent, both of which the walk's server leaves empty; " +
		"TestAnOutsiderFindsNoWordOfAPrivateProjectOnTheQuietDeliveryRoutes holds the error and " +
		"TestAnOutsiderFindsNoWordOfAPrivateProjectOnTheQuietDeliveryRoutesThroughItsAgent the writer",
	"GET /api/v2/settings/delivery": "the delivery settings, whose last error can name an issue and whose last writer can be an agent, both of which the walk's server leaves empty; " +
		"TestAnOutsiderFindsNoWordOfAPrivateProjectOnTheQuietDeliveryRoutes holds the error and " +
		"TestAnOutsiderFindsNoWordOfAPrivateProjectOnTheQuietDeliveryRoutesThroughItsAgent the writer",
}

func seedEmptyProject(t *testing.T, rig *testserver.BrokerTokenRig) apitest.ProjectFixture {
	t.Helper()
	if created := rig.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": "EMPTY", "name": "Empty"}); created.Code != http.StatusCreated {
		t.Fatalf("create EMPTY: %d %s", created.Code, created.Body.String())
	}
	empty := apitest.ProjectFixture{Key: "EMPTY", Ask: uuid.NewString(), Comment: uuid.NewString(), Message: uuid.NewString(), Result: uuid.NewString()}
	empty.Issue = apitest.CreatedIssue(t, "file EMPTY's issue", rig.AsPerson(t, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "EMPTY", "title": "Empty work", "spec": "# Spec\n\nAn empty project's passage."})).Key
	document := rig.AsPerson(t, http.MethodPost, "/api/v1/projects/EMPTY/artifacts", map[string]any{
		"name": "notes.md", "content": "# Notes\n\nAn empty project's document.",
	})
	empty.Document = apitest.DecodeBody[struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}](t, document).Artifact.ID
	if empty.Document == "" {
		t.Fatalf("upload EMPTY's document: %d %s", document.Code, document.Body.String())
	}
	return empty
}

// TestTheMountedServerHoldsAHiddenViewerOnEveryRowPart1 to Part8 walk every row the registered
// server mounts but its test hooks, through the server whole:
//
//   - sightRestricted is sent every read, and every write the row's class refuses it, at HIDDEN's
//     values, and every read at SEEN's, including its issue blocked by HIDDEN and its child of
//     HIDDEN's issue: no field of an answer holds anything of HIDDEN (hiddenMarkers) beyond the
//     values the request sent and the fields sightKnownLeaks names. Where a sightPath row refuses it, its answer is its answer at
//     the values of rows nobody holds (sightMissing), byte for byte once each value is a
//     placeholder (sightNormalized), and where another class refuses it the answer is 403
//     RESTRICTED_MEMBER;
//   - sightOutsider, a full member who does not see HIDDEN, is held the same way on every row but
//     a sightUntilPrivate one. There the gate admits every full member, since no statement holds
//     those rows to a viewer yet, so the walk holds such a row to admitting it and counts it
//     (unheld): its answer may name HIDDEN, as main's answer to every caller does, until
//     INFRA-6168's row policies (slices 2, 3, 9 and 11) and Wave E's E3 hold those rows to what
//     their caller sees. The restricted member is refused there, and that refusal is checked;
//   - on a row where a person at a browser meets its caller rule's own refusal whatever row its
//     path names (answersEveryBrowserItsRule), both are answered that refusal: by the caller gate
//     in front of the sight gate, or by its late part behind a sight gate that passes a browser
//     on; on a sightPath row that answer is its answer at the values of rows nobody holds, byte
//     for byte once each value is a placeholder;
//   - the bound worker controls launch and report reads; sightControl, who sees HIDDEN, is sent
//     every other read at HIDDEN's values: a sightOwn or sightDeployment row answers nothing of
//     HIDDEN, and every sightPath, sightFiltered and
//     sightOpenOnly row but those sightBlindExempt names must read HIDDEN in at least one call: its
//     answer holds something of HIDDEN, or differs from its answer at EMPTY's values (asEmpty),
//     which a count does; a call that names no row of either project, the same call at both, reads
//     HIDDEN when the control's answer differs from sightOutsider's. A row that does none of these
//     is blind and fails, since a walk that read nothing of HIDDEN there could not have seen a leak
//     of it. A sightUntilPrivate row is not held to reading HIDDEN: the walk checks no full
//     member's answer there for a leak, so reading HIDDEN would prove nothing of it.
//
// After the walk HIDDEN is made public, and each row sightOutsiderSeeded names must then answer
// sightOutsider something of HIDDEN: else the seeds gave the outsider no row there, and the walk's
// check of that row as the outsider could not have seen a leak.
//
// The walk is dealt to sightWalkParts parts, each a test of its own (sightWalkDeal says which
// rows each walks, from the route list alone, with the search and related rows together in the
// last part), and each part holds the deal to the rows the server mounts: every row the server
// lists is dealt to exactly one of the parts, the part walks or leaves out as a test hook every
// row dealt to it, and it walks each report row dealt to it (holdSightWalkPart).
func TestTheMountedServerHoldsAHiddenViewerOnEveryRowPart1(t *testing.T) { holdSightWalkPart(t) }

func TestTheMountedServerHoldsAHiddenViewerOnEveryRowPart2(t *testing.T) { holdSightWalkPart(t) }

func TestTheMountedServerHoldsAHiddenViewerOnEveryRowPart3(t *testing.T) { holdSightWalkPart(t) }

func TestTheMountedServerHoldsAHiddenViewerOnEveryRowPart4(t *testing.T) { holdSightWalkPart(t) }

func TestTheMountedServerHoldsAHiddenViewerOnEveryRowPart5(t *testing.T) { holdSightWalkPart(t) }

func TestTheMountedServerHoldsAHiddenViewerOnEveryRowPart6(t *testing.T) { holdSightWalkPart(t) }

func TestTheMountedServerHoldsAHiddenViewerOnEveryRowPart7(t *testing.T) { holdSightWalkPart(t) }

func TestTheMountedServerHoldsAHiddenViewerOnEveryRowPart8(t *testing.T) { holdSightWalkPart(t) }

// sightWalkTests is the sight walk's parts in their order, which testPartOf holds to
// sightWalkParts.
func sightWalkTests() []func(*testing.T) {
	return []func(*testing.T){
		TestTheMountedServerHoldsAHiddenViewerOnEveryRowPart1,
		TestTheMountedServerHoldsAHiddenViewerOnEveryRowPart2,
		TestTheMountedServerHoldsAHiddenViewerOnEveryRowPart3,
		TestTheMountedServerHoldsAHiddenViewerOnEveryRowPart4,
		TestTheMountedServerHoldsAHiddenViewerOnEveryRowPart5,
		TestTheMountedServerHoldsAHiddenViewerOnEveryRowPart6,
		TestTheMountedServerHoldsAHiddenViewerOnEveryRowPart7,
		TestTheMountedServerHoldsAHiddenViewerOnEveryRowPart8,
	}
}

// sightWorkflowRow is the row whose answer to the control viewer must name HIDDEN's seeded task
// and attempt.
const sightWorkflowRow = "GET /api/v2/issues/{key}/workflow"

// sightRunReportRow reports whether route is one of the run report GET rows that
// WitnessRunReportRead reads as HIDDEN's proven worker and the proven outsider: the launch, the
// standing report and the exact receipt.
func sightRunReportRow(route core.ApiRouteForTest) bool {
	const run = "/api/v2/issues/{key}/runs/{run}"
	return route.Method == http.MethodGet && slices.Contains([]string{run + "/launches/{number}", run + "/report", run + "/reports/{receipt}"}, route.Pattern)
}

// holdSightWalkPart takes its part's place from the running test's name among the parts
// (sightWalkTests, testPartOf), seeds the walk's tour, server, database and fixture, deals every
// row its server lists to the parts (sightWalkDeal), walks the rows dealt to its part in the
// order the server lists them, and holds them to the deal: the server lists every row it mounts,
// the deal deals each row to exactly one part and leaves no part empty (dealProblems), the last
// part holds the search and related rows in the server's order and the parts before it the rest
// in the server's order, both versions of a row in one part (sightDealShape), each report row is a
// listed row, the server lists the three run report GET rows and the workflow row, and the part
// walks or leaves out as a test hook every row dealt to it, walks each report row dealt to it,
// witnesses each run report GET row dealt to it and reads HIDDEN's workflow where that row is
// dealt to it.
func holdSightWalkPart(t *testing.T) {
	t.Parallel()
	part := testPartOf(t, sightWalkParts, sightWalkTests())
	tour := testserver.NewRouteTourServing(t, apptest.RegisterModules)
	var seenChild, reportIssue, hiddenResult string
	f := testserver.SightFixtureOn(t, sightTourRig(tour), func(f *testserver.SightFixture) {
		seedHiddenReads(t, tour, f)
		seedHiddenAnswers(t, tour, f)
		seenChild = apitest.CreatedIssue(t, "file SEEN's child of HIDDEN's issue", f.Rig.AsPerson(t, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": apitest.SightSeen, "title": "Cross-project child", "parent": f.Hidden.Issue, "force": true})).Key
		reportIssue = apitest.CreatedIssue(t, "file HIDDEN's issue for the report walk", f.Rig.AsPerson(t, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": apitest.SightHidden, "title": "Private report for the sight walk", "force": true})).Key
		apitest.UploadDocument(t, f.Rig.Handler, "/api/v1/issues/"+f.Seen.Issue, "verification.md", apitest.TwoChecks)
		seenCheck := "dispatch://" + f.Seen.Issue + "/artifact/verification-md#b-k1"
		seenResult := apitest.RecordBranchResultAsPerson(t, f.Rig.Handler, f.Seen.Issue, apitest.SightControl, apitest.ResultBody(seenCheck, "pass", apitest.HeadCommit, nil))
		hiddenResult = apitest.RecordBranchResultAsPerson(t, f.Rig.Handler, f.HiddenChild, apitest.SightControl, apitest.ResultBody(seenCheck, "pass", apitest.HeadCommit, nil)).ID
		apitest.SeedExec(t, f.Rig.Database, "let SEEN's result replace HIDDEN's", hiddenSupersession, seenResult.ID, hiddenResult)
		f.WalkMarkers = append(f.WalkMarkers, hiddenResult)
	})
	const privateReportText = "private-report-body-for-the-sight-walk"
	privateReport := testserver.SeedStepReportRead(t, f.Rig, reportIssue, apitest.SightControl, `{"summary":"`+privateReportText+`"}`)
	if _, err := legion.RaiseFence(t.Context(), tour.Database.Pool, apitest.SightHidden, 1, apitest.SightHiddenSession, legion.RaiseHooks{}); err != nil {
		t.Fatalf("raise HIDDEN's fence to 1: %v", err)
	}
	reportPaths := privateReport.Paths()
	otherWorker := testserver.NewReportReadWorker(t, f.Rig, apitest.SightSeen, apitest.SightOutsider)
	reportMarkers := []string{apitest.SightHidden, privateReport.ID, privateReport.Run, privateReport.HandoffID, privateReport.Session, privateReport.Summary, privateReportText}
	f.Empty = seedEmptyProject(t, f.Rig)
	if searched := apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, "/api/v2/search-results?q=Hidden+work", nil, apitest.SightControl); searched.Code != http.StatusOK {
		t.Fatalf("search HIDDEN's work as %s: %d %s", apitest.SightControl, searched.Code, searched.Body.String())
	}
	testserver.AwaitBackgroundWrites(t, f.Rig.Served)
	markers := f.HiddenMarkers()
	markersIn := func(name string) []string {
		if name == "GET /api/v1/issues/{key}/events" || name == "GET /api/v2/issues/{key}/events" {
			return slices.DeleteFunc(slices.Clone(markers), func(marker string) bool { return marker == hiddenResult })
		}
		return markers
	}
	routes := testserver.ServedRoutes(f.Rig.Served)
	mounted := len(api.ServerRouteIndexForTest(f.Rig.Served)) + len(api.ServerRouteIndexV2ForTest(f.Rig.Served))
	names := make([]string, len(routes))
	for at, route := range routes {
		names[at] = route.Method + " " + route.Pattern
	}
	mine := map[string]bool{}
	// No part is dealt a composed route that the server's list lacks, so every part counts it as missed.
	visits := apptest.VisitsOf(t, false, func(route core.ApiRouteForTest) bool {
		name := apptest.RouteName(route)
		return (mine[name] || !slices.Contains(names, name)) &&
			(route.Method == http.MethodGet || answersEveryBrowserItsRule(route) ||
				sightWalkWant(route, apitest.SightRestricted, true) || sightWalkWant(route, apitest.SightOutsider, true))
	})
	if len(routes) != mounted {
		t.Fatalf("the server lists %d rows and mounts %d, want a list of every row it mounts", len(routes), mounted)
	}
	dealt := sightWalkDeal(names, routes)
	if problems := dealProblems(names, dealt, sightWalkParts, sightPartName); len(problems) != 0 {
		t.Fatalf("the deal of the %d rows the server lists to the %d parts: %s", len(names), sightWalkParts, strings.Join(problems, "; "))
	}
	if problems := sightDealShape(dealt, names, routes); len(problems) != 0 {
		t.Fatalf("the shape of the deal: %s", strings.Join(problems, "; "))
	}
	for _, name := range dealt[part] {
		mine[name] = true
	}
	unlisted, reportsHere := maps.Clone(reportPaths), map[string]bool{}
	for _, name := range names {
		if _, report := unlisted[name]; report {
			delete(unlisted, name)
			reportsHere[name] = mine[name]
		}
	}
	if len(unlisted) != 0 {
		t.Errorf("the report rows %v are no rows the server lists, so no part walks them", slices.Sorted(maps.Keys(unlisted)))
	}
	runReportRows, runReportRowsHere, workflowRowsHere := 0, 0, 0
	for at, route := range routes {
		if sightRunReportRow(route) {
			runReportRows++
			if mine[names[at]] {
				runReportRowsHere++
			}
		}
		if names[at] == sightWorkflowRow && mine[names[at]] {
			workflowRowsHere++
		}
	}
	if runReportRows != 3 {
		t.Errorf("the server lists %d run report GET rows, want the launch, standing report and exact receipt", runReportRows)
	}
	if !slices.Contains(names, sightWorkflowRow) {
		t.Errorf("the server lists no %s row, so no part reads HIDDEN's workflow", sightWorkflowRow)
	}
	walked, hooks, blind, reportReads, reportRows := 0, 0, 0, 0, 0
	unheld := map[string]bool{}
	workflowReads := 0
	checkLeaks := func(route core.ApiRouteForTest, call apitest.SightCall, login string, response *httptest.ResponseRecorder) {
		name := route.Method + " " + route.Pattern
		for _, field := range apitest.LeakedFields(pastSentProject(t, name, call, response), markersIn(name), call) {
			if !slices.Contains(sightKnownLeaks[name], field) {
				t.Errorf("%s (%s) at %s as %s: field %q names HIDDEN, and sightKnownLeaks does not list it: %d %.600s", name,
					route.Sight, call.Target, login, field, response.Code, response.Body.String())
			}
		}
	}
	waiting := f.Seen
	waiting.Issue = f.SeenWaiting
	child := f.Seen
	child.Issue = seenChild
	walkedRoutes := map[string]core.ApiRouteForTest{}
	// Each part walks the rows dealt to it in the order the server lists them.
	for _, route := range routes {
		name := route.Method + " " + route.Pattern
		walkedRoutes[name] = route
		if !mine[name] {
			continue
		}
		if strings.Contains(route.Pattern, "~test") || strings.Contains(route.Pattern, "/_test") {
			hooks++
			continue
		}
		walked++
		read := route.Method == http.MethodGet
		for _, call := range f.Calls(route, f.Hidden) {
			for _, login := range []string{apitest.SightRestricted, apitest.SightOutsider} {
				if answersEveryBrowserItsRule(route) {
					response := f.Serve(route, call, login)
					visits.Add(route)
					if !apitest.AnswersCode(apitest.GateRefusalOf(response).Code, core.CallerRuleRefusalCodeForTest(route.Caller)) {
						t.Errorf("%s at %s as %s answered %d %.600s, want its caller rule's refusal, %s", name, call.Target, login,
							response.Code, response.Body.String(), core.CallerRuleRefusalCodeForTest(route.Caller))
					}
					if route.Sight != core.SightPathForTest || call.Short {
						checkLeaks(route, call, login, response)
						continue
					}
					missingCall := f.MissingCall(route, call)
					missing := f.Serve(route, missingCall, login)
					hidden, absent := apitest.SightNormalized(response.Body.String(), call), apitest.SightNormalized(missing.Body.String(), missingCall)
					if response.Code != missing.Code || hidden != absent || !apitest.SightSameHeaders(response.Header(), call, missing.Header(), missingCall) {
						t.Errorf("%s at %s as %s answered %d %v %.600s, and at a row nobody holds (%s) %d %v %.600s; want one answer for both",
							name, call.Target, login, response.Code, response.Header(), hidden, missingCall.Target, missing.Code, missing.Header(), absent)
					}
					continue
				}
				refused := sightWalkWant(route, login, true)
				if !read && !refused {
					continue
				}
				response := f.Serve(route, call, login)
				visits.Add(route)
				if route.Sight == core.SightUntilPrivateForTest && !refused {
					if testserver.RefusedByTheGate(route, response) {
						t.Errorf("%s (%s) at %s as %s answered %d %.600s, want the gate to admit a full member", name, route.Sight,
							call.Target, login, response.Code, response.Body.String())
					}
					unheld[name] = true
					continue
				}
				checkLeaks(route, call, login, response)
				switch {
				case !refused, call.Short:
				case route.Sight == core.SightProjectSettingsForTest && login == apitest.SightRestricted:
					missing := f.Serve(route, f.MissingCall(route, call), login)
					if response.Code != http.StatusForbidden || apitest.GateRefusalOf(response).Code != apicode.RestrictedMember.Name() ||
						missing.Code != response.Code || missing.Body.String() != response.Body.String() {
						t.Errorf("%s as the limited member: hidden project %d %s, missing project %d %s; want one RESTRICTED_MEMBER refusal",
							name, response.Code, response.Body.String(), missing.Code, missing.Body.String())
					}
				case route.Sight == core.SightPathForTest || route.Sight == core.SightProjectSettingsForTest:
					// hidden-target check holds (withinSeenTarget), the route's own answer of a
					missingCall := f.MissingCall(route, call)
					missing := f.Serve(route, missingCall, login)
					hidden, absent := apitest.SightNormalized(response.Body.String(), call), apitest.SightNormalized(missing.Body.String(), missingCall)
					judged := api.ServerHeldByTheHiddenTargetCheckForTest(f.Rig.Served, route) || testserver.RefusedByTheGate(route, response)
					if response.Code != missing.Code || hidden != absent || !apitest.SightSameHeaders(response.Header(), call, missing.Header(), missingCall) || !judged {
						t.Errorf("%s at %s as %s answered %d %v %.600s, and at a row nobody holds (%s) %d %v %.600s; want one answer for both, the gate's 404 or the hidden-target check's",
							name, call.Target, login, response.Code, response.Header(), hidden, missingCall.Target, missing.Code, missing.Header(), absent)
					}
				case !testserver.RefusedByTheGate(route, response):
					t.Errorf("%s (%s) at %s as %s answered %d %.600s, want 403 RESTRICTED_MEMBER", name, route.Sight, call.Target, login,
						response.Code, response.Body.String())
				}
			}
		}
		if !read {
			continue
		}
		if reportPath, signed := reportPaths[name]; signed {
			delete(reportPaths, name)
			worker := privateReport.Worker
			privateReport.RequireReceipt(t, reportPath, f.Rig.Serve(worker.Broker.Presenting(t, route.Method, reportPath, worker.Token, nil)))

			missingPath := strings.Replace(reportPath, privateReport.Issue, apitest.SightHidden+"-1999999999", 1)
			if missingPath == reportPath {
				t.Fatalf("%s: the missing issue control still names the seeded report at %s", name, reportPath)
			}
			send := func(path string) *httptest.ResponseRecorder {
				return f.Rig.Serve(otherWorker.Broker.Presenting(t, route.Method, path, otherWorker.Token, nil))
			}
			hidden, missing := send(reportPath), send(missingPath)
			if !testserver.RefusedByTheGate(route, hidden) || hidden.Code != missing.Code || hidden.Body.String() != missing.Body.String() ||
				!apitest.SightSameHeaders(hidden.Header(), apitest.SightCall{}, missing.Header(), apitest.SightCall{}) {
				t.Errorf("%s as a signed worker of %s: private report %d %v %s, missing issue %d %v %s; want identical 404 issue refusals",
					name, apitest.SightSeen, hidden.Code, hidden.Header(), hidden.Body, missing.Code, missing.Header(), missing.Body)
			}
			if fields := apitest.LeakedFields(hidden.Body.String(), reportMarkers, apitest.SightCall{}); len(fields) != 0 {
				t.Errorf("%s discloses private report fields %v to a signed worker of %s: %s", name, fields, apitest.SightSeen, hidden.Body)
			}
		}
		seen := false
		_, needsBearer := f.WalkReadAs[name]
		emptyCalls := f.Calls(route, f.Empty)
		for i, call := range f.Calls(route, f.Hidden) {
			response := f.ServeReadControl(t, route, call)
			if needsBearer {
				seen = seen || response.Code == http.StatusOK
				continue
			}
			held := apitest.HeldMarkers(markers, call, pastSentProject(t, name, call, response))
			switch route.Sight {
			case core.SightOwnForTest, core.SightDeploymentForTest:
				if len(held) > 0 {
					t.Errorf("%s (%s) at %s as %s answered %v of HIDDEN, which no %s row reads", name, route.Sight, call.Target,
						apitest.SightControl, held, route.Sight)
				}
			default:
				if seen || len(held) > 0 {
					seen = true
					continue
				}
				if len(call.Sent) == 0 {
					other := f.Serve(route, call, apitest.SightOutsider)
					seen = response.Code != other.Code || response.Body.String() != other.Body.String()
					continue
				}
				if i < len(emptyCalls) {
					empty := f.Serve(route, emptyCalls[i], apitest.SightControl)
					seen = response.Code != empty.Code || f.AsEmpty(response.Body.String()) != empty.Body.String()
				}
			}
		}
		if matched, witnessed := f.WitnessRunReportRead(t, tour, route); matched {
			reportRows++
			if witnessed {
				reportReads++
			}
		}
		if name == sightWorkflowRow {
			call := apitest.SightCall{Target: f.Path(route, f.Hidden, false), Sent: []string{f.Hidden.Issue}}
			response := f.Serve(route, call, apitest.SightControl)
			apitest.RequireTaken(t, "read HIDDEN's workflow as its approved reader", response, http.StatusOK)
			if f.RunReport.Receipt.Run == "" || !strings.Contains(response.Body.String(), f.RunReport.Receipt.Run) ||
				!strings.Contains(response.Body.String(), sightReportTask) {
				t.Fatalf("the mounted workflow omitted HIDDEN's seeded task or attempt: %s", response.Body)
			}
			workflowReads++
		}
		_, exempt := sightBlindExempt[name]
		if !seen && !exempt && slices.Contains([]core.SightClassForTest{core.SightPathForTest, core.SightFilteredForTest, core.SightOpenOnlyForTest}, route.Sight) {
			blind++
			t.Errorf("%s (%s) is blind: the control read did not answer for HIDDEN", name, route.Sight)
		}
		for _, of := range []apitest.ProjectFixture{f.Seen, waiting, child} {
			for _, call := range f.Calls(route, of) {
				for _, login := range []string{apitest.SightRestricted, apitest.SightOutsider} {
					if route.Sight == core.SightUntilPrivateForTest && login == apitest.SightOutsider {
						continue
					}
					checkLeaks(route, call, login, f.Serve(route, call, login))
				}
			}
		}
	}
	f.HiddenNoLonger(t)
	for _, name := range sightOutsiderSeeded {
		route, mounted := walkedRoutes[name]
		if !mounted {
			t.Errorf("sightOutsiderSeeded names %s, which the server does not mount", name)
			continue
		}
		if !mine[name] {
			continue
		}
		calls := f.Calls(route, f.Hidden)
		if len(calls) == 0 {
			t.Errorf("UNKNOWN: the sight walk has no request for %s", name)
		}
		for _, call := range calls {
			response := f.Serve(route, call, apitest.SightOutsider)
			if response.Code != http.StatusOK || len(apitest.HeldMarkers(markers, call, response.Body.String())) == 0 {
				t.Errorf("UNKNOWN: once HIDDEN is public, %s at %s answers %s %d %.600s, which holds no successful read of HIDDEN: "+
					"the walk could see no leak in the outsider's answer to that request",
					name, call.Target, apitest.SightOutsider, response.Code, response.Body.String())
			}
		}
	}
	for name, here := range reportsHere {
		if _, unwalked := reportPaths[name]; here && unwalked {
			t.Errorf("part %d of %d missed the report row %s dealt to it", part+1, sightWalkParts, name)
		}
	}
	if walked == 0 || walked+hooks != len(dealt[part]) {
		t.Fatalf("part %d of %d walked %d rows and left out %d test hooks, want every one of the %d dealt to it of the %d the server mounts",
			part+1, sightWalkParts, walked, hooks, len(dealt[part]), mounted)
	}
	if workflowReads != workflowRowsHere {
		t.Fatalf("part %d of %d witnessed %d mounted workflow reads, want %d", part+1, sightWalkParts, workflowReads, workflowRowsHere)
	}
	if reportRows != runReportRowsHere || reportReads != runReportRowsHere {
		t.Errorf("part %d of %d met %d run report GET rows and witnessed %d, want each of the %d dealt to it witnessed",
			part+1, sightWalkParts, reportRows, reportReads, runReportRowsHere)
	}
	t.Logf("part %d of %d witnessed %d run report GET rows with a proven worker at HIDDEN and EMPTY and a proven outsider at HIDDEN and a missing issue",
		part+1, sightWalkParts, reportReads)
	t.Logf("part %d of %d walked %d rows, left out %d test hooks of the %d dealt to it; %d blind; %d held by no statement yet, whose answer to a full member may name HIDDEN",
		part+1, sightWalkParts, walked, hooks, len(dealt[part]), blind, len(unheld))
}

func pastSentProject(t *testing.T, name string, call apitest.SightCall, response *httptest.ResponseRecorder) string {
	t.Helper()
	body := response.Body.String()
	if !slices.Contains(sightEchoedProject, name) || response.Code != http.StatusOK {
		return body
	}
	target, err := url.Parse(call.Target)
	if err != nil {
		t.Fatalf("parse %s: %v", call.Target, err)
	}
	fields := apitest.DecodeBody[map[string]any](t, response)
	project := fields["project"]
	if single, held := project.(string); held {
		project = []any{single}
	}
	if fmt.Sprint(project) != fmt.Sprint(target.Query()["project"]) {
		return body
	}
	delete(fields, "project")
	rest, err := json.Marshal(fields)
	if err != nil {
		t.Fatalf("write the rest of %s: %v", body, err)
	}
	return string(rest)
}
