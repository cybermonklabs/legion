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
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
)

var sightEchoedProject = []string{"GET /api/v1/near-copy-checks", "GET /api/v1/related-checks", "GET /api/v2/related-check-stats"}

var sightBlindExempt = map[string]string{
	"GET /api/v1":               "the list of the server's routes, no project's row",
	"GET /api/v2":               "the list of the server's routes, no project's row",
	"GET /api/v1/access/person": "a person's member kind, no project's row, read by the service accounts DISPATCH_ACCESS_ACCOUNTS names alone: every person, the control viewer among them, is refused 403 ACCESS_ACCOUNT_REQUIRED before anything is read",
	"GET /api/v2/access/person": "a person's member kind, no project's row, read by the service accounts DISPATCH_ACCESS_ACCOUNTS names alone: every person, the control viewer among them, is refused 403 ACCESS_ACCOUNT_REQUIRED before anything is read",
	"GET /api/v2/access/projects/{key}/repositories":           "a listed reader's alone: every person, the control viewer among them, is refused 403 PROJECT_REPOSITORY_READER_REQUIRED before anything is read",
	"GET /api/v2/agents/{session_id}/unsubscribe-requests":     "the session itself alone reads it: every person and every other session is refused 403 SESSION_SCOPE before anything is read",
	"GET /api/v1/asks/{id}/rewrites/stream":                    "it says something only while a model rewords a question; TestARunningRewriteStreamIsRefusedToACallerWhoCannotReadTheAsk shows that a hidden question's stream answers as a missing one then",
	"GET /api/v2/asks/{id}/rewrites/stream":                    "it says something only while a model rewords a question; TestARunningRewriteStreamIsRefusedToACallerWhoCannotReadTheAsk shows that a hidden question's stream answers as a missing one then",
	"GET /api/v2/block-schema":                                 "the kinds of block a document may hold, no project's row",
	"GET /api/v2/ci-reconcile-passes":                          "what each pass over GitHub's CI counted, over all repositories: numbers and no project's row",
	"GET /api/v1/ci-reconcile/passes":                          "what each pass over GitHub's CI counted, over all repositories: numbers and no project's row",
	"GET /api/v1/ci-verification":                              "it repeats the commit that the call names; TestCIVerificationAuthorizesBeforeReadingCI holds a hidden issue as a missing one, with a naming token as its control",
	"GET /api/v2/ci-verification":                              "it repeats the commit that the call names; TestCIVerificationAuthorizesBeforeReadingCI holds a hidden issue as a missing one, with a naming token as its control",
	"GET /api/v1/covered-repositories":                         "a service caller's alone: every person, the control viewer among them, is refused 403 SERVICE_CALLER_REQUIRED before anything is read",
	"GET /api/v2/covered-repositories":                         "a service caller's alone: every person, the control viewer among them, is refused 403 SERVICE_CALLER_REQUIRED before anything is read",
	"GET /api/v1/credential-grants":                            "the secrets broker's own list for the name that Dispatch asks with, relayed as it comes; TestListCredentialGrantsResolvesApproverMeToCallerCanonicalLogin holds that name to the caller's",
	"GET /api/v2/credential-grants":                            "the secrets broker's own list for the name that Dispatch asks with, relayed as it comes; TestListCredentialGrantsResolvesApproverMeToCallerCanonicalLogin holds that name to the caller's",
	"GET /api/v1/credential-requests":                          "the secrets broker's own list for the name that Dispatch asks with, relayed as it comes; TestListCredentialPendingResolvesApproverMeToCallerCanonicalLogin holds that name to the caller's",
	"GET /api/v2/credential-requests":                          "the secrets broker's own list for the name that Dispatch asks with, relayed as it comes; TestListCredentialPendingResolvesApproverMeToCallerCanonicalLogin holds that name to the caller's",
	"GET /api/v1/credentials/capabilities":                     "the server's own setup, the same for every caller: no project's row",
	"GET /api/v2/dashboard-builds":                             "the builds of the page that the server hands out, no project's row",
	"GET /api/v1/dashboard/builds":                             "the builds of the page that the server hands out, no project's row",
	"GET /api/v2/definitions/{id}/stream":                      "it says something only while a model looks up a word of the caller's own; its definitions stand in /me/definitions, which this walk reads",
	"GET /api/v1/github/app-installation/{owner}/{repo}":       "the GitHub App's installation on a repository, no project's row",
	"GET /api/v2/going-actions":                                "the tools of the command bar, no project's row",
	"GET /api/v1/going/capability":                             "the server's own setup, the same for every caller: no project's row",
	"GET /api/v1/going/catalogue":                              "the tools of the command bar, no project's row",
	"GET /api/v1/issues/{key}/legion":                          "the state that the project's daemon gives the issue, which the walk's daemon gives none; TestTheLegionReadOfASeenIssueNamesNoHiddenIssue holds it",
	"GET /api/v2/issues/{key}/runs/{run}/launches/{number}":    "whether a launch may go on, without a text; the walk reads it as HIDDEN's proven worker and as a proven outsider (WitnessRunReportRead)",
	"GET /api/v2/lens-kinds":                                   "the kinds of lens, no project's row",
	"GET /api/v2/limit-set":                                    "the server's own setup, the same for every caller: no project's row",
	"GET /api/v1/limits":                                       "the server's own setup, the same for every caller: no project's row",
	"GET /api/v1/machine-logins":                               "the caller's own sign-ins and devices, no project's row",
	"GET /api/v2/machine-logins":                               "the caller's own sign-ins and devices, no project's row",
	"GET /api/v1/me/agent-tokens":                              "the caller's own tokens alone, which name a project by its key",
	"GET /api/v2/me/agent-tokens":                              "the caller's own tokens alone, which name a project by its key",
	"GET /api/v1/me/asks/waiting-count":                        "the number of entries of the caller's Inbox, which this walk reads; TestTheCountReadsAgreeWithTheInbox holds the two together",
	"GET /api/v2/me/asks/waiting-count":                        "the number of entries of the caller's Inbox, which this walk reads; TestTheCountReadsAgreeWithTheInbox holds the two together",
	"GET /api/v1/me/documents/{id}/read":                       "the caller's own mark, a version number and a time: no text and no id beyond the document the call names",
	"GET /api/v1/me/github-account":                            "the caller's own GitHub account, no project's row",
	"GET /api/v2/me/github-account":                            "the caller's own GitHub account, no project's row",
	"GET /api/v2/me/invocations/{id}":                          "whether the caller's own earlier call ran and with what status, no project's row",
	"GET /api/v1/me/push":                                      "whether the caller's own browser takes pushes, no project's row",
	"GET /api/v2/me/push":                                      "whether the caller's own browser takes pushes, no project's row",
	"GET /api/v2/me/signins":                                   "the caller's own sign-ins and devices, no project's row",
	"GET /api/v2/members":                                      "an administrator's alone: every other person, the control viewer among them, is refused 403 ADMIN_REQUIRED before anything is read, and a member is a person, no project's row",
	"GET /api/v2/merge-bot/groups":                             "the merge bot's queue of pull requests; TestAGroupNamesAPullRequestsIssueOnlyToACallerWhoSeesItsProject withholds the issue of a private project there",
	"GET /api/v2/merge-bot/journal":                            "the merge bot's journal of the units it landed: numbers, commits and times of pull requests and why GitHub refused one, no issue and no title",
	"GET /api/v2/merge-bot/shadow":                             "the merge bot's shadow queue of pull requests; TestTheShadowReportNamesAPullRequestsIssueOnlyToACallerWhoSeesItsProject withholds the issue of a private project there",
	"GET /api/v2/merge-bot/staging":                            "the merge bot's stagings of pull requests; TestMergeBotStagingRouteRedactsAMemberOfAnUnseenProject withholds the issue, the failed test and the comment of a private project there",
	"GET /api/v2/merge-bot/tree-checks":                        "the merge bot's tested-tree checks: numbers, heads and queue positions of pull requests, no issue and no title",
	"GET /api/v2/merge-window/labels":                          "the merge window's writes of its held label: numbers and heads of pull requests, no issue and no title",
	"GET /api/v2/openapi":                                      "the description of the server's routes, no project's row",
	"GET /api/v1/projects/{key}/asks/waiting-count":            "a number of the one project that the call names; TestTheCountReadsAgreeWithTheInbox holds it to the Inbox, which this walk reads",
	"GET /api/v2/projects/{key}/asks/waiting-count":            "a number of the one project that the call names; TestTheCountReadsAgreeWithTheInbox holds it to the Inbox, which this walk reads",
	"GET /api/v2/projects/{key}/exclusion-roster":              "read by the one service DISPATCH_EXCLUSION_ROSTER_READERS names for the project: the control viewer is refused 403 SERVICE_CALLER_REQUIRED; TestProjectExclusionRosterAdmitsOnlyTheProjectReader reads it as that service while the project is private",
	"GET /api/v1/projects/{key}/membership":                    "the secrets broker's answer, read by the service accounts DISPATCH_ACCESS_ACCOUNTS names alone: every person, the control viewer among them, is refused 403 ACCESS_ACCOUNT_REQUIRED before anything is read; TestTheAccessAnswersAdmitOnlyTheAccessAccounts holds it",
	"GET /api/v2/projects/{key}/membership":                    "the secrets broker's answer, read by the service accounts DISPATCH_ACCESS_ACCOUNTS names alone: every person, the control viewer among them, is refused 403 ACCESS_ACCOUNT_REQUIRED before anything is read; TestTheAccessAnswersAdmitOnlyTheAccessAccounts holds it",
	"GET /api/v2/projects/{key}/outside-task-grants":           "the path project's own proven daemon's alone: every person, the control viewer among them, is refused 403 RUN_REPORT_FORBIDDEN before anything is read (gateRunReport); TestOutsideTaskRosterReturnsOnlyTheExecutingProjectGrants uses that daemon as the control and holds a grant withheld from it once the grant's source project is private",
	"GET /api/v1/projects/{key}/privacy-state":                 "the control viewer is not a listed store; TestThePrivacyStateAnswersOnlyListedStores uses a listed store as the control",
	"GET /api/v2/projects/{key}/privacy-state":                 "the control viewer is not a listed store; TestThePrivacyStateAnswersOnlyListedStores uses a listed store as the control",
	"GET /api/v2/reference-row-count":                          "the number of rows of /reference-rows, which this walk reads; TestReferencedByRouteAnswersEachSurfacesPages holds the two together",
	"GET /api/v2/related-check-stats":                          "how often the search for near work ran for the one project that the call names, in numbers",
	"GET /api/v1/related-checks":                               "how often the search for near work ran for the one project that the call names, in numbers",
	"GET /api/v2/repositories/{owner}/{repo}/app-installation": "the GitHub App's installation on a repository, no project's row",
	"GET /api/v2/repositories/{owner}/{repo}/forward-merge":    "a repository's forward-merge state, read from GitHub, no project's row",
	"GET /api/v1/request-keys/{key}/received":                  "how many bytes of the caller's own upload have arrived, no project's row",
	"GET /api/v2/request-keys/{key}/received":                  "how many bytes of the caller's own upload have arrived, no project's row",
	"GET /api/v1/schema/blocks":                                "the kinds of block a document may hold, no project's row",
	"GET /api/v2/search-coverage":                              "the number of searchable items of every project: whoever may not read every project is refused 404 before anything is read",
	"GET /api/v1/search/coverage":                              "the number of searchable items of every project: whoever may not read every project is refused 404 before anything is read",
	"GET /api/v1/server-processes":                             "the processes that serve Dispatch, no project's row",
	"GET /api/v2/server-processes":                             "the processes that serve Dispatch, no project's row",
	"GET /api/v2/settings/credential-broker":                   "the server's own setup, the same for every caller: no project's row",
	"GET /api/v1/settings/delivery":                            "the server's own setup, the same for every caller: no project's row",
	"GET /api/v2/settings/delivery":                            "the server's own setup, the same for every caller: no project's row",
	"GET /api/v2/settings/text-model":                          "the server's own setup, the same for every caller: no project's row",
	"GET /api/v1/signins":                                      "the caller's own sign-ins and devices, no project's row",
	"GET /api/v2/source-maps/{file}":                           "a source map of the page that the server hands out, no project's row",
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

// TestTheMountedServerHoldsAHiddenViewerOnEveryRowPart1 to Part12 walk every row that the server
// mounts but its test hooks. The data holds HIDDEN, a project that was public, was used by its
// member and by the outsider, and then turned private, with a word of its own planted in every
// text; and SEEN, a public project whose things touch hidden ones. Then:
//
//   - every GET row is read at HIDDEN's rows and at visible ones as the readers who do not see
//     HIDDEN: the outsider and the restricted member, who are not on its list; the member's agent
//     for SEEN, their agent whose token lists no project and their personal token; the shared
//     token, which has no person; and the outsider's agent whose token names HIDDEN, although its
//     person does not see it. No answer holds a planted word, an id or a key of HIDDEN beyond what
//     the call itself sent, none is an error where the member gets an answer, and none differs from
//     the answer at names that nobody holds;
//   - a GET row proves this only where the member gets a planted word or a planted id from it.
//     Every other row stands in sightBlindExempt with its reason: it reads no row of a project, or
//     the test named there covers it. sightKinds names the kinds of hidden entry that a list gives
//     the member, so a kind that the data no longer reaches fails too, sightShownAt names for every
//     planted word a row that shows it to the member, and sightUnreadOptions each option of a row
//     that no call reads;
//   - where a row's class or its caller rule refuses the outsider or the restricted member, the
//     refusal is the one of a row that nobody holds;
//   - writes on visible things that touch hidden ones go out as the member first and then as the
//     others, and are held in the same way. Here too the member's answer has to show a planted word
//     or id, or sightWriteReasons says what it holds instead; a step that the member cannot take
//     stands in sightRefusedSteps, and a write that no step sends in sightUnsentWrites. Writes on
//     HIDDEN itself are refused, an agent's too whose token names HIDDEN while its person does not
//     see it. A direct message to an agent of HIDDEN is taken as one to an id that nobody holds is,
//     and its sender sees no answer.
//
// Reads go out with the headers of the web app, which bring a second copy of every text as a tree.
// Writes on visible things go out as the member, the outsider, the restricted member and the agent
// for SEEN; the personal token, the agent without a list and the shared token write nothing there
// yet.
//
// A service account is answered as in production, where the server lists accounts: one that is on
// no list gets the same 401 from every row, and sightListedRoutes says what one on a list gets of
// HIDDEN from the rows that its list opens. A server without any such list answers every account
// like the shared token, whose lines are on the list of leaks.
//
// What may show is of three sorts, and sight_passes_test.go holds the last two:
//
//   - three things that are no leak: the id of a session that works on HIDDEN and follows something
//     visible, an address of HIDDEN that somebody typed into a visible text, and the words that a
//     reader searched for, in their own answers alone. What the outsider wrote in HIDDEN while it
//     was public is HIDDEN's;
//   - a key that the reader has already, on the rows that sightEchoes names: the issue's key or the
//     document's address that this very request held, in the words of its refusal, and the project,
//     topic or agent that stands in the reader's own token, session, mark or question. What an
//     earlier request of the same reader held passes nothing;
//   - what is decided: testdata/sight_decided.tsv names a kind, a route and a field in each line,
//     and sightDecisions what each kind lets through and where that was decided. Only a value of
//     the kind passes, so a title, a text or an issue's key in the same field is a leak. A field
//     that nobody has decided does not go there. The kinds open and counted are for what an answer
//     as a whole tells, below: it holds no word and no id. Open is what a team still repairs, so each
//     part prints it as OPEN and counts it.
//
// A 429 or a 5xx is no answer, and near the time limit of the test binary the server's own checks
// give up: the part stops there. Whatever ends a part early, it fails as NOT COMPLETE with the number
// of its rows that it walked, names each row and write that it did NOT REACH, and prints what it
// found as SEEN and not as LEAK; a part that walked them all prints WALKED.
//
// What is open today stands in testdata/sight_known_leaks.tsv, one line for each route, field and
// reader. A field in brackets is what the answer as a whole tells: (status 400) where the member
// gets a 2xx, (tells) total where total differs from the answer at names that nobody holds. A field
// that begins with (after the writes), (on HIDDEN) or (kept from before) is found by a step of the
// writes, which run in a part of their own, so each line belongs to one part and that part alone
// says GONE.
//
// The walk has two forms. In the ordinary one a leak without a line fails, and a line without its
// leak is printed as GONE and fails nothing, as is a decided field or an echo that lets nothing
// through any more. What a table or a step says of a row that the server no longer mounts is printed
// as UNMOUNTED, unless that row alone showed the member a planted word: then the walk fails. With
// DISPATCH_SIGHT_WALK=strict in the environment every leak fails, the known ones too, and so does
// a decided field or an echo that the part asked for in vain, and whatever is UNMOUNTED. Both print
// DECIDED for each decided field, with the number of readers that it let through.
//
// The route list deals the rows to sightWalkParts parts, the longest by a table. All writes of one
// route run in one part, and so do the reads of the caller's own rows and the writes that make
// them, so that the part knows whether a known leak is gone; the searches have a part of their own,
// and the parts with many writes take fewer rows (sightTurns). Reads go out three at a time: the
// database gives the server four connections, and a handler that holds one may wait for a second.
func TestTheMountedServerHoldsAHiddenViewerOnEveryRowPart1(t *testing.T) { holdSightWalkPart(t) }

func TestTheMountedServerHoldsAHiddenViewerOnEveryRowPart2(t *testing.T) { holdSightWalkPart(t) }

func TestTheMountedServerHoldsAHiddenViewerOnEveryRowPart3(t *testing.T) { holdSightWalkPart(t) }

func TestTheMountedServerHoldsAHiddenViewerOnEveryRowPart4(t *testing.T) { holdSightWalkPart(t) }

func TestTheMountedServerHoldsAHiddenViewerOnEveryRowPart5(t *testing.T) { holdSightWalkPart(t) }

func TestTheMountedServerHoldsAHiddenViewerOnEveryRowPart6(t *testing.T) { holdSightWalkPart(t) }

func TestTheMountedServerHoldsAHiddenViewerOnEveryRowPart7(t *testing.T) { holdSightWalkPart(t) }

func TestTheMountedServerHoldsAHiddenViewerOnEveryRowPart8(t *testing.T) { holdSightWalkPart(t) }

func TestTheMountedServerHoldsAHiddenViewerOnEveryRowPart9(t *testing.T) { holdSightWalkPart(t) }

func TestTheMountedServerHoldsAHiddenViewerOnEveryRowPart10(t *testing.T) { holdSightWalkPart(t) }

func TestTheMountedServerHoldsAHiddenViewerOnEveryRowPart11(t *testing.T) { holdSightWalkPart(t) }

func TestTheMountedServerHoldsAHiddenViewerOnEveryRowPart12(t *testing.T) { holdSightWalkPart(t) }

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
		TestTheMountedServerHoldsAHiddenViewerOnEveryRowPart9,
		TestTheMountedServerHoldsAHiddenViewerOnEveryRowPart10,
		TestTheMountedServerHoldsAHiddenViewerOnEveryRowPart11,
		TestTheMountedServerHoldsAHiddenViewerOnEveryRowPart12,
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
// row its server lists to the parts (sightWalkDeal), walks the rows dealt to its part in the order
// the server lists them, and holds them to the deal: the server lists every row it mounts, the deal
// deals each row to exactly one part and leaves no part empty (dealProblems), a row that has a part
// of its own is in it, and each part holds its rows in the server's order and both versions of a
// row (sightDealShape), each report row is a listed row, the server lists the three run report GET
// rows and the workflow row, and the part walks or leaves out as a test hook every row dealt to it,
// walks each report row dealt to it, witnesses each run report GET row dealt to it and reads
// HIDDEN's workflow where that row is dealt to it.
func holdSightWalkPart(t *testing.T) {
	t.Parallel()
	part := testPartOf(t, sightWalkParts, sightWalkTests())
	tour := testserver.NewRouteTourServing(t, apptest.RegisterModules)
	w := &sightWalk{t: t, tour: tour, routes: map[string]core.ApiRouteForTest{}, told: map[string]*httptest.ResponseRecorder{}, heard: map[string]bool{}}
	t.Cleanup(func() { w.end(part) })
	var seenChild, reportIssue, hiddenResult string
	var seenHub apitest.ProjectFixture
	f := testserver.SightFixtureOn(t, sightTourRig(tour), func(f *testserver.SightFixture) {
		seenHub, w.routed = plantSight(t, tour, f)
		seedHiddenReads(t, tour, f)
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
	f.WalkMarkers = append(f.WalkMarkers, privateReport.ID, privateReport.HandoffID, privateReportText)
	f.Empty = seedEmptyProject(t, f.Rig)
	if searched := apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, "/api/v2/search-results?q=Hidden+work", nil, apitest.SightControl); searched.Code != http.StatusOK {
		t.Fatalf("search HIDDEN's work as %s: %d %s", apitest.SightControl, searched.Code, searched.Body.String())
	}
	testserver.AwaitBackgroundWrites(t, f.Rig.Served)
	embedSightMeaning(t, tour)
	if w.routed.visible.Key == "" || w.routed.above.Key == "" || w.routed.below.Key == "" || w.routed.waiting.Key == "" {
		t.Fatalf("seed the issues that a visible write reaches: %+v, want all four", w.routed)
	}
	openSightWindow(tour)
	w.f, w.judge = f, newSightJudge(t, f)
	w.admit()
	w.listSessions()
	logRowSecurity(t, tour)
	routes := testserver.ServedRoutes(f.Rig.Served)
	mounted := len(api.ServerRouteIndexForTest(f.Rig.Served)) + len(api.ServerRouteIndexV2ForTest(f.Rig.Served))
	names := make([]string, len(routes))
	for at, route := range routes {
		names[at] = sightRouteName(route)
		w.routes[names[at]] = route
	}
	mine := map[string]bool{}
	w.mine = mine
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
	w.dealt = dealt[part]
	for _, name := range w.dealt {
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
	for _, table := range []map[string]string{sightBlindExempt, sightKinds, sightWriteReasons, sightUnsentWrites} {
		for _, name := range slices.Sorted(maps.Keys(table)) {
			if _, held := w.routes[name]; !held {
				w.judge.unmounted("sightBlindExempt, sightKinds, sightWriteReasons or sightUnsentWrites names " + name)
			}
		}
	}
	for name, route := range w.routes {
		_, listed := sightListedRoutes[name]
		if opens := core.CallerKindFactsOfForTest(route.Caller.Kind).Services != core.ServiceListNoneForTest; opens != listed {
			t.Errorf("a list of service accounts opens %s: %t, and sightListedRoutes names it: %t", name, opens, listed)
		}
	}
	for name := range sightListedRoutes {
		if _, held := w.routes[name]; !held {
			w.judge.unmounted("sightListedRoutes names " + name)
		}
	}
	for word, home := range sightShownAt {
		if after, route, late := strings.Cut(home, ": "); late {
			home = route
			if in, err := strconv.Atoi(strings.TrimPrefix(after, "after the writes of part ")); err != nil || in < 1 || in > sightWalkParts {
				t.Errorf("sightShownAt places %q %s, want after the writes of a part from 1 to %d", word, after, sightWalkParts)
			}
		}
		if _, held := w.routes[home]; !held {
			t.Errorf("sightShownAt names %s for %q, which the server does not mount", home, word)
		}
	}
	for form := range sightHeavyRows {
		if !slices.ContainsFunc(names, func(name string) bool { return sightVersionless(name) == form }) {
			w.judge.unmounted("sightHeavyRows names " + form)
		}
	}
	for name, in := range sightWriteParts {
		if _, held := w.routes[name]; !held {
			w.judge.unmounted("sightWriteParts names " + name)
		}
		if in < 1 || in > sightWalkParts {
			t.Errorf("sightWriteParts names %s in part %d, want a part from 1 to %d", name, in, sightWalkParts)
		}
	}
	walked, hooks, reportReads, reportRows, workflowReads := 0, 0, 0, 0, 0
	waiting := f.Seen
	waiting.Issue = f.SeenWaiting
	child := f.Seen
	child.Issue = seenChild
	w.visible = append([]apitest.ProjectFixture{f.Seen, waiting, child, seenHub}, f.SeenMore...)
	for _, route := range routes {
		name := sightRouteName(route)
		if !mine[name] {
			continue
		}
		w.walked, w.last = walked+hooks, name
		if strings.Contains(route.Pattern, "~test") || strings.Contains(route.Pattern, "/_test") {
			hooks++
			continue
		}
		walked++
		w.accounts(route)
		w.refusals(route)
		if route.Method == http.MethodGet || answersEveryBrowserItsRule(route) || sightWalkWant(route, apitest.SightRestricted, true) || sightWalkWant(route, apitest.SightOutsider, true) {
			visits.Add(route)
		}
		if route.Method != http.MethodGet {
			continue
		}
		w.reads(route)
		switch strings.TrimPrefix(sightVersionless(name), "GET /api/v1") {
		case "/agents/{session_id}/stream/history":
			w.histories(route)
		case "/projects/{key}/legion/board":
			w.telemetry(route)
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
	}
	w.walked, w.last = walked+hooks, "its writes"
	w.walkWrites(part, seenHub)
	w.sound("its last requests")
	w.ended = true
	w.judge.words(part, mine)
	w.judge.passed(w.routes, mine)
	w.judge.report(w.routes)
	w.everyoneHeard()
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
	t.Logf("part %d of %d walked %d rows and left out %d test hooks", part+1, sightWalkParts, walked, hooks)
}

func logRowSecurity(t *testing.T, tour *testserver.RouteTour) {
	t.Helper()
	var held, tables int
	var role string
	var bypasses bool
	if err := tour.Database.Pool.QueryRow(t.Context(), `select count(*) filter (where c.relrowsecurity), count(*), current_user::text,
			(select r.rolsuper or r.rolbypassrls from pg_catalog.pg_roles r where r.rolname = current_user)
		from pg_catalog.pg_class c where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p')`).Scan(&held, &tables, &role, &bypasses); err != nil {
		t.Fatalf("read the row security of the database: %v", err)
	}
	t.Logf("row security: %d of %d tables have it, and the server's pool runs as %s, which bypasses it: %t", held, tables, role, bypasses)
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
