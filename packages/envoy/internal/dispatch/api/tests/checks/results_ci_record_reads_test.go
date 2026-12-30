//go:build testhooks

package checks_test

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/logtest"
)

const (
	ciCheckRunsDependency = "a head's check runs"
	ciRecordDependency    = "Dispatch's CI record of a head"
	ciMapDependency       = "the CI checks map of a head's repository"
	ciHistoryDependency   = "a pull request's history"
)

func ciChecksLogged(t *testing.T, route testserver.CiReadsRoute, handler http.Handler, logged *logtest.Buffer, issue string) (map[string]displaymodel.CheckBlock, []map[string]any, string) {
	t.Helper()
	mark := logged.Len()
	checks := route.Checks(t, handler, issue)
	lines, id := ciReadLog(t, logged, mark, route.Path(issue))
	return checks, lines, id
}

func ciReadLog(t *testing.T, logged *logtest.Buffer, mark int, path string) ([]map[string]any, string) {
	t.Helper()
	lines := logtest.JSONLines(t, logged.String()[mark:])
	for _, line := range lines {
		if id, _ := line["log_id"].(string); line["msg"] == accesslog.Message && line["path"] == path && id != "" {
			return lines, id
		}
	}
	t.Fatalf("the log holds no request line of %s naming a log_id:\n%v", path, lines)
	return nil, ""
}

func requireCICauseOnceFor(t *testing.T, lines []map[string]any, logID string, want causeWant, checks ...string) {
	t.Helper()
	found := causeLines(lines, logID, want)
	if len(found) != 1 {
		t.Errorf("log_id %s has %d causes for %q, %v and error containing %q, want one:\n%v",
			logID, len(found), want.dependency, want.fields, want.errorPart, lines)
		return
	}
	listed, _ := found[0]["checks"].([]any)
	named := make([]string, 0, len(listed))
	for _, check := range listed {
		name, _ := check.(string)
		named = append(named, name)
	}
	slices.Sort(named)
	wanted := slices.Clone(checks)
	slices.Sort(wanted)
	if !slices.Equal(named, wanted) {
		t.Errorf("the cause %q for %v names checks %q, want %q", want.dependency, want.fields, named, wanted)
	}
}

type gitHubCallKinds struct {
	mu      sync.Mutex
	callers []string
}

func (k *gitHubCallKinds) Record(call githubrate.Call) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.callers = append(k.callers, call.Caller)
}

func (k *gitHubCallKinds) Since(n int) []string {
	k.mu.Lock()
	defer k.mu.Unlock()
	return slices.Clone(k.callers[n:])
}

func (k *gitHubCallKinds) Count() int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return len(k.callers)
}

// TestEachGitHubCallOfAResultsReadCountsUnderTheResultsKind checks that both routes read stored
// CI without a GitHub request, charge a missing fixed-commit comparison to results, and reuse it.
func TestEachGitHubCallOfAResultsReadCountsUnderTheResultsKind(t *testing.T) {
	t.Parallel()
	for _, route := range testserver.CiReadsRoutes {
		t.Run(route.Name, func(t *testing.T) {
			t.Parallel()
			kinds := &gitHubCallKinds{}
			options, github := testserver.ResultsGitHubCountedOptions(t, map[string]bool{"acme/widgets": true}, nil, "main",
				func(string, string) (int, string) { return http.StatusOK, "behind" })
			options.GithubRate = githubrate.NewCounter()
			options.GithubRate.SetRecorder(kinds.Record)
			options.CiRecord = apitest.NewCIRecordRig(t)
			handler, database, _, _ := testserver.NewRegisteredTestServer(t, options)
			issue := testserver.IssueInRepository(t, handler, "RESCK", "acme/widgets", "The results read's GitHub calls")
			apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
				apitest.CiCheckBlock("c1", apitest.CiCheckKept)+"\n:::check{#k1 when=\"after_merge\"}\nThe branch carries the merge.\n:::\n")
			apitest.WriteHead(t, database, "acme/widgets", 7, apitest.NewHeadCommit, "open", issue.Key)
			apitest.DeliverCIRuns(t, options.CiRecord, "acme/widgets", apitest.NewHeadCommit, []map[string]any{apitest.CompletedRun(71, apitest.CiCheckRun, "success")})

			before, sentBefore := kinds.Count(), len(github.Requests())
			checks := route.Checks(t, handler, issue.Key)
			if ci := checks["c1"].CI; ci == nil || ci.State != model.CIStatePass {
				t.Fatalf("%s: c1's ci is %+v, want the pass Dispatch's record holds", route.Name, ci)
			}
			if sent, counted := len(github.Requests())-sentBefore, kinds.Count()-before; sent != 0 || counted != 0 {
				t.Fatalf("%s: stored heads and CI sent GitHub %d requests and counted %d, want zero of each", route.Name, sent, counted)
			}

			keyless, _, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: database})
			recorded := testserver.RecordStored(t, keyless, issue.Key, "k1", apitest.HeadCommit)
			apitest.WriteKnownMergeOnBase(t, database, "acme/widgets", 8, apitest.NewHeadCommit, issue.Key, "main", apitest.MergeCommit)
			apitest.WriteResultsDefaultBranch(t, database, "acme/widgets", "main")
			apitest.WriteResultsBranchMembership(t, database, "acme/widgets", "main",
				"eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee", []string{apitest.HeadCommit}, nil)
			if _, found, err := delivery.StoredCommitHolds(t.Context(), database.Pool, "acme/widgets", apitest.HeadCommit, apitest.MergeCommit); err != nil || found {
				t.Fatalf("the pair must start unstored: found=%t, err=%v", found, err)
			}
			wantPassAtBasis := func() {
				t.Helper()
				k1 := route.Checks(t, handler, issue.Key)["k1"]
				if len(k1.Results) != 1 || k1.Results[0].ID != recorded.ID || k1.Results[0].CommitStands == nil ||
					k1.Results[0].CommitStands.Answer != model.CommitAtBasis {
					t.Fatalf("%s: fixed comparison did not place k1's pass %s at basis: %+v", route.Name, recorded.ID, k1)
				}
			}
			before, sentBefore = kinds.Count(), len(github.Requests())
			wantPassAtBasis()
			wantPath := "/repos/acme/widgets/compare/" + apitest.HeadCommit + "..." + apitest.MergeCommit
			sent := github.Requests()[sentBefore:]
			compares := 0
			for _, request := range sent {
				switch {
				case request.Method == http.MethodGet && request.Path == wantPath:
					compares++
				case request.Method == http.MethodGet && request.Path == "/repos/acme/widgets/installation":
				case request.Method == http.MethodPost && request.Path == "/app/installations/77/access_tokens":
				default:
					t.Errorf("%s: the comparison sent an unexpected GitHub request: %+v", route.Name, request)
				}
			}
			if compares != 1 {
				t.Fatalf("%s: GitHub took %d fixed comparisons, want one GET %s (all requests: %+v)", route.Name, compares, wantPath, sent)
			}
			callers := kinds.Since(before)
			if len(callers) != len(sent) {
				t.Fatalf("%s: GitHub took %d requests, but the counter saw %d: %q", route.Name, len(sent), len(callers), callers)
			}
			for _, caller := range callers {
				if caller != core.ResultsCaller {
					t.Fatalf("%s: the read's calls to GitHub count under %q; want every one under %q", route.Name, callers, core.ResultsCaller)
				}
			}
			before, sentBefore = kinds.Count(), len(github.Requests())
			wantPassAtBasis()
			if sent, counted := len(github.Requests())-sentBefore, kinds.Count()-before; sent != 0 || counted != 0 {
				t.Fatalf("%s: the second read sent GitHub %d requests and counted %d, want zero of each", route.Name, sent, counted)
			}
		})
	}
}

type failingCIEvidence struct{}

func (failingCIEvidence) Read(context.Context, string, string) (cievents.Head, error) {
	return cievents.Head{}, errors.New("the database did not answer")
}

// TestAFailedReadOfTheRecordReadsUnreadInBothRoutes: a read Dispatch could not make is no verdict.
// On a server whose every read of its CI record fails (Deps.CIEvidence), c1, a check CI proves at
// #70's head, reads unread for read_failed in both routes, its detail naming the head and the
// read's error, with no result and a pass that stands unknown, never a pass and never a fail; GitHub
// is asked for no CI in its place. Mutants: a failed read of the record taken for a head with no
// runs (c1 absent; fails); a failed read answered from GitHub (a CI read of GitHub; fails).
func TestAFailedReadOfTheRecordReadsUnreadInBothRoutes(t *testing.T) {
	t.Parallel()
	options, github := testserver.ResultsGitHubCountedOptions(t, map[string]bool{"acme/widgets": true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" })
	options.CiEvidence = failingCIEvidence{}
	logged := &logtest.Buffer{}
	options.Logger = slog.New(slog.NewJSONHandler(logged, nil))
	handler, database, _, served := testserver.NewRegisteredTestServer(t, options)
	testserver.ProbeGitHubOf(t, served, "acme/widgets")
	issue := testserver.IssueInRepository(t, handler, "RESCU", "acme/widgets", "A record that cannot be read")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.CiCheckBlock("c1", apitest.CiCheckKept))
	head := apitest.CiRecordSHA(70)
	apitest.WriteHead(t, database, "acme/widgets", 70, head, "open", issue.Key)
	before := len(github.Requests())
	for _, route := range testserver.CiReadsRoutes {
		checks, lines, logID := ciChecksLogged(t, route, handler, logged, issue.Key)
		c1 := checks["c1"]
		apitest.AssertCI(t, c1, apitest.CiCheckRun, model.CIStateUnread, core.CiCaseReadFailedForTest, apitest.CiUnconcludedLineOf("c1", apitest.CiCheckRun, core.CiCaseReadFailedForTest))
		for _, words := range []string{"Dispatch could not read its CI record of acme/widgets#70 at " + head, "the database did not answer"} {
			if !strings.Contains(c1.CI.Detail, words) {
				t.Fatalf("%s: c1's detail %q does not carry %q", route.Name, c1.CI.Detail, words)
			}
		}
		if len(c1.Results) != 0 || c1.PassStands.Answer != model.PassStandsUnknown {
			t.Fatalf("%s: c1 holds %+v and pass_stands %+v, want no result and pass_stands unknown", route.Name, c1.Results, c1.PassStands)
		}
		requireCICauseOnceFor(t, lines, logID, causeWant{ciRecordDependency, map[string]any{
			"repo": "acme/widgets", "commit": head,
		}, "the database did not answer"}, "c1")
	}
	apitest.RequireNoCIReadOfGitHub(t, github, "the reads of a record that cannot be read")
	if sent := github.Requests()[before:]; len(sent) != 0 {
		t.Errorf("the reads of a record that cannot be read sent GitHub requests: %+v", sent)
	}
}

type gapCIEvidence struct {
	gap cievents.Gap
}

func (e gapCIEvidence) Read(context.Context, string, string) (cievents.Head, error) {
	return cievents.Head{
		Known: true,
		Runs: []cievidence.CheckRun{{
			ID: 411, AppID: 15368, AppSlug: "github-actions", Name: apitest.CiCheckRun, Status: cievidence.RunCompleted,
			Conclusion: cievidence.ConclusionSuccess, CheckSuiteID: 41,
		}},
		Missing: []cievents.Gap{e.gap},
	}, nil
}

func TestStoredCIGapsReadUnreadInBothRoutes(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	head := apitest.CiRecordSHA(70)
	for _, reason := range []string{cievents.GapGone, cievents.GapRepairGaveUp, cievents.GapSuiteRunning} {
		t.Run(reason, func(t *testing.T) {
			options, github := testserver.ResultsGitHubCountedOptions(t, map[string]bool{repo: true}, nil, "main",
				func(string, string) (int, string) { return http.StatusOK, "diverged" })
			options.CiEvidence = gapCIEvidence{gap: cievents.Gap{SuiteID: 41, Reason: reason}}
			logged := &logtest.Buffer{}
			options.Logger = slog.New(slog.NewJSONHandler(logged, nil))
			handler, database, _, _ := testserver.NewRegisteredTestServer(t, options)
			issue := testserver.IssueInRepository(t, handler, "RESGF", repo, "A failed read the record holds")
			apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.CiCheckBlock("c1", apitest.CiCheckKept))
			apitest.WriteHead(t, database, repo, 70, head, "open", issue.Key)
			fields := map[string]any{"repo": repo, "commit": head}
			before := len(github.Requests())
			for _, route := range testserver.CiReadsRoutes {
				checks, lines, logID := ciChecksLogged(t, route, handler, logged, issue.Key)
				apitest.AssertCI(t, checks["c1"], apitest.CiCheckRun, model.CIStateUnread, core.CiCaseReadFailedForTest,
					apitest.CiUnconcludedLineOf("c1", apitest.CiCheckRun, core.CiCaseReadFailedForTest))
				if reason == cievents.GapSuiteRunning {
					if found := causeLines(lines, logID, causeWant{ciCheckRunsDependency, fields, ""}); len(found) != 0 {
						t.Errorf("%s: a running suite wrote the cause lines %v", route.Name, found)
					}
				}
			}
			if sent := github.Requests()[before:]; len(sent) != 0 {
				t.Errorf("the stored CI gap sent GitHub requests: %+v", sent)
			}
		})
	}
}

// TestAResultsReadLogsTheCIHeadsItRead: c1, a check CI proves, is read at three open heads: #70 at
// H1, whose record is whole; #71 at H2, whose record holds a passing run of a suite that never
// completed, a gap; and #72 at H3, which the record holds no row of. Each route's request line names
// ci_heads_whole=1, ci_heads_not_whole=1, ci_heads_unknown=1 and ci_heads_failed=0
// (accesslog.NoteCIHeads). On a server whose every read of the record fails, the line of a read of
// one head names ci_heads_failed=1 and 0 for the rest. Mutants: readCIRecordAt not calling
// accesslog.NoteCIHeads (no such field on the line; fails); a head with a gap counted whole, or a
// head with no row counted not whole (fails).
func TestAResultsReadLogsTheCIHeadsItRead(t *testing.T) {
	// Not parallel: it swaps the default logger (captureLog, logtest.SetDefault).
	logged := apitest.CaptureLog(t)
	lineOf := func(t *testing.T, handler http.Handler, route testserver.CiReadsRoute, issue string) []string {
		t.Helper()
		before := len(apitest.AccessLines(t, logged))
		if response := apitest.DispatchRequest(t, handler, http.MethodGet, route.Path(issue), nil, "alice"); response.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s", route.Name, response.Code, response.Body.String())
		}
		return strings.Fields(apitest.RequestLineSince(t, logged, before, http.MethodGet, route.Pattern))
	}
	wantFields := func(t *testing.T, route testserver.CiReadsRoute, fields []string, want ...string) {
		t.Helper()
		for _, field := range want {
			if !slices.Contains(fields, field) {
				t.Errorf("%s: the request line names no %s: %s", route.Name, field, strings.Join(fields, " "))
			}
		}
	}

	t.Run("a whole head, a head with a gap and a head with no row", func(t *testing.T) {
		handler, database, rig, _ := testserver.ResultsGitHubCI(t)
		issue := testserver.IssueInRepository(t, handler, "RESCH", "acme/widgets", "The CI heads a read logs")
		apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.CiCheckBlock("c1", apitest.CiCheckKept))
		h1, h2, h3 := apitest.CiRecordSHA(70), apitest.CiRecordSHA(71), apitest.CiRecordSHA(72)
		apitest.WriteHead(t, database, "acme/widgets", 70, h1, "open", issue.Key)
		apitest.WriteHead(t, database, "acme/widgets", 71, h2, "open", issue.Key)
		apitest.WriteHead(t, database, "acme/widgets", 72, h3, "open", issue.Key)
		apitest.DeliverCIRuns(t, rig, "acme/widgets", h1, []map[string]any{apitest.CompletedRun(701, apitest.CiCheckRun, "success")})
		deliverCIRunsAlone(t, rig, "acme/widgets", h2, []map[string]any{apitest.CompletedRun(711, apitest.CiCheckRun, "success")})
		for _, route := range testserver.CiReadsRoutes {
			wantFields(t, route, lineOf(t, handler, route, issue.Key),
				"ci_heads_whole=1", "ci_heads_not_whole=1", "ci_heads_unknown=1", "ci_heads_failed=0")
		}
	})

	t.Run("a head whose record read fails", func(t *testing.T) {
		options, _ := testserver.ResultsGitHubCountedOptions(t, map[string]bool{"acme/widgets": true}, nil, "main",
			func(string, string) (int, string) { return http.StatusOK, "diverged" })
		options.CiEvidence = failingCIEvidence{}
		handler, database, _, _ := testserver.NewRegisteredTestServer(t, options)
		issue := testserver.IssueInRepository(t, handler, "RESCF", "acme/widgets", "A failed read of the record")
		apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.CiCheckBlock("c1", apitest.CiCheckKept))
		apitest.WriteHead(t, database, "acme/widgets", 70, apitest.CiRecordSHA(70), "open", issue.Key)
		for _, route := range testserver.CiReadsRoutes {
			wantFields(t, route, lineOf(t, handler, route, issue.Key),
				"ci_heads_whole=0", "ci_heads_not_whole=0", "ci_heads_unknown=0", "ci_heads_failed=1")
		}
	})
}

// TestAGapReadsUnreadAtTheNamesItTouchesAlone: at #7's head Dispatch's record holds a passing
// go-test run of GitHub Actions suite 41, whole, and a passing lint run of suite 42, whose suite
// never completed: a gap of suite 42. In both routes c2 (ci_check lint) reads unread for
// read_failed, its detail naming the gap (Dispatch's CI record does not hold every fact of the runs
// named lint, as check suite 42 has not completed), with no result, while c1 (ci_check go-test),
// whose name only the whole suite holds, passes from its run. Mutants: a gap read head-wide, every
// name of the head unread (c1 fails to pass; fails); the gap left out of the selection (c2 passes
// from lint's run; fails).
func TestAGapReadsUnreadAtTheNamesItTouchesAlone(t *testing.T) {
	t.Parallel()
	handler, database, rig, github := testserver.ResultsGitHubCI(t)
	issue := testserver.IssueInRepository(t, handler, "RESGP", "acme/widgets", "A gap of one name")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		apitest.CiCheckBlock("c1", apitest.CiCheckKept)+"\n"+apitest.CiCheckBlock("c2", `negative_control="`+apitest.CiCheckNegativeControl+`" ci_check="lint"`))
	apitest.WriteHead(t, database, "acme/widgets", 7, apitest.HeadCommit, "open", issue.Key)
	suite := func(run map[string]any, id int64) map[string]any {
		run["check_suite"] = map[string]any{"id": id}
		return run
	}
	apitest.DeliverCIRuns(t, rig, "acme/widgets", apitest.HeadCommit, []map[string]any{suite(apitest.CompletedRun(411, apitest.CiCheckRun, "success"), 41)})
	deliverCIRunsAlone(t, rig, "acme/widgets", apitest.HeadCommit, []map[string]any{suite(apitest.CompletedRun(421, "lint", "success"), 42)})
	for _, route := range testserver.CiReadsRoutes {
		checks := route.Checks(t, handler, issue.Key)
		c1, c2 := checks["c1"], checks["c2"]
		apitest.AssertCI(t, c1, apitest.CiCheckRun, model.CIStatePass, "success", apitest.CiVerdictLineOf("c1", apitest.CiCheckRun, "pass", apitest.HeadCommit))
		if len(c1.Results) != 1 || c1.Results[0].ID != "ci-run:411" {
			t.Fatalf("%s: c1 holds %+v, want the one result derived from go-test's run 411", route.Name, c1.Results)
		}
		apitest.AssertCI(t, c2, "lint", model.CIStateUnread, core.CiCaseReadFailedForTest, apitest.CiUnconcludedLineOf("c2", "lint", core.CiCaseReadFailedForTest))
		for _, words := range []string{"does not hold every fact of the runs named lint", "check suite 42 has not completed"} {
			if !strings.Contains(c2.CI.Detail, words) {
				t.Fatalf("%s: c2's detail %q does not name the gap (%q)", route.Name, c2.CI.Detail, words)
			}
		}
		if len(c2.Results) != 0 || c2.PassStands.Answer == model.PassStandsYes {
			t.Fatalf("%s: c2 holds %+v and pass_stands %+v, want no result and no pass", route.Name, c2.Results, c2.PassStands)
		}
	}
	apitest.RequireNoCIReadOfGitHub(t, github, "the reads of a head with a gap")
}

var ciApprovalCheck = mergewindow.ApprovalCheck{Name: "Legion verification", AppID: 5341240}

// TestTheApprovalChecksOwnRunIsNoCIEvidence: c1's ci_check is Legion verification, and the CI
// checks map of acme/widgets gives that name App 5341240 (apps), so a run of that App is the one
// the selection reads for it. At #7's head Dispatch's record holds a Legion verification success of
// App 5341240, whole. On a server whose Dispatch checks name that App's run as the approval check
// (testServerOptions.dispatchChecks), both routes read c1 absent, no result and no pass, its detail
// ending "a run Dispatch writes proves no check."; on a server that names none, the same record
// passes c1 from that run, so the absence is the list's alone. Mutant: SelectionInput keeping the
// runs Dispatch writes (c1 passes on the first server; fails).
func TestTheApprovalChecksOwnRunIsNoCIEvidence(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		dispatch cievents.DispatchChecks
		written  bool
	}{
		{"the approval check named as Dispatch's", cievents.DispatchChecks{Approval: ciApprovalCheck}, true},
		{"no check named as Dispatch's", cievents.DispatchChecks{}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			options, github := testserver.ResultsGitHubCountedOptions(t, map[string]bool{"acme/widgets": true}, nil, "main",
				func(string, string) (int, string) { return http.StatusOK, "diverged" })
			options.CiRecord, options.DispatchChecks = apitest.NewCIRecordRig(t), row.dispatch
			handler, database, _, served := testserver.NewRegisteredTestServer(t, options)
			testserver.ProbeGitHubOf(t, served, "acme/widgets")
			issue := testserver.IssueInRepository(t, handler, "RESAP", "acme/widgets", "The approval check's own run")
			apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
				apitest.CiCheckBlock("c1", `negative_control="`+apitest.CiCheckNegativeControl+`" ci_check="`+ciApprovalCheck.Name+`"`))
			apitest.StoreCIChecksMap(t, database, "acme/widgets", apitest.CiMapCommit, nil, map[string]int64{ciApprovalCheck.Name: ciApprovalCheck.AppID}, nil)
			apitest.WriteHead(t, database, "acme/widgets", 7, apitest.HeadCommit, "open", issue.Key)
			run := apitest.CompletedRun(81, ciApprovalCheck.Name, "success")
			run["app"] = map[string]any{"id": ciApprovalCheck.AppID, "slug": "legion-verification"}
			apitest.DeliverCIRuns(t, options.CiRecord, "acme/widgets", apitest.HeadCommit, []map[string]any{run})
			for _, route := range testserver.CiReadsRoutes {
				c1 := route.Checks(t, handler, issue.Key)["c1"]
				if !row.written {
					if c1.CI == nil || c1.CI.State != model.CIStatePass || len(c1.Results) != 1 || c1.Results[0].ID != "ci-run:81" {
						t.Fatalf("%s: c1 reads ci %+v with results %+v, want the pass of App %d's run 81",
							route.Name, c1.CI, c1.Results, ciApprovalCheck.AppID)
					}
					continue
				}
				apitest.AssertCI(t, c1, ciApprovalCheck.Name, model.CIStateNoResult, core.CiCaseAbsentForTest, apitest.CiUnconcludedLineOf("c1", ciApprovalCheck.Name, core.CiCaseAbsentForTest))
				if !strings.HasSuffix(c1.CI.Detail, "a run Dispatch writes proves no check.") {
					t.Fatalf("%s: c1's detail %q does not end saying a run Dispatch writes proves no check", route.Name, c1.CI.Detail)
				}
				if len(c1.Results) != 0 || c1.PassStands.Answer == model.PassStandsYes {
					t.Fatalf("%s: c1 holds %+v and pass_stands %+v, want no result and no pass", route.Name, c1.Results, c1.PassStands)
				}
			}
			apitest.RequireNoCIReadOfGitHub(t, github, "the reads of the approval check's own run")
		})
	}
}
