//go:build testhooks

package checks_test

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	linesRepo      = "acme/widgets"
	linesMerge     = "d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0"
	linesLanded    = "d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1"
	linesLater     = "d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2"
	linesUnread    = "d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3"
	linesSideHead  = "d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4"
	linesUnreadToo = "d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8"
)

type linesRig struct {
	*testserver.AfterMergeRig
	record *apitest.CiRecordRig
}

func newLinesRig(t *testing.T, trace *apitest.ListReadStatements) linesRig {
	t.Helper()
	options, github := testserver.AfterMergeGitHubOptions(t, nil)
	options.CiRecord = apitest.NewCIRecordRig(t)
	if trace != nil {
		options.Tracer = trace
	}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, options)
	github.Carry("main", linesMerge, linesLanded, linesLater)
	github.Hold(linesMerge, linesLanded, linesLater)
	github.Fail(linesUnread)
	return linesRig{&testserver.AfterMergeRig{Handler: handler, Database: database, Served: served, Github: github}, options.CiRecord}
}

func (r linesRig) result(t *testing.T, issue, person, check, verdict, commit string, fields map[string]any) string {
	t.Helper()
	body := map[string]any{"role": "", "run_branch": "main", "observed": "What " + check + " showed at " + commit[:8] + "."}
	if verdict == "fail" {
		body["failed"] = 1
	}
	for name, value := range fields {
		body[name] = value
	}
	return apitest.RecordBranchResultAsPerson(t, r.Handler, issue, person, apitest.ResultBody(check, verdict, commit, body)).ID
}

func (r linesRig) retract(t *testing.T, result string) {
	t.Helper()
	response := apitest.DispatchRequest(t, r.Handler, http.MethodPost, "/api/v1/results/"+result+"/retract",
		map[string]any{"reason": "Recorded against the wrong build."}, "alice")
	if response.Code/100 != 2 {
		t.Fatalf("retract %s: status=%d body=%s", result, response.Code, response.Body.String())
	}
}

func (r linesRig) beside(t *testing.T, issue, at string, heads, trees bool, asOf *time.Time) map[string]displaymodel.CheckBlock {
	t.Helper()
	lines := testserver.CheckLinesBesideToday(t, testserver.CheckLinesRead{Handler: r.Handler, Served: r.Served, Issue: issue,
		Login: "alice", At: at, Heads: heads, Trees: trees, AsOf: asOf})
	checks := make(map[string]displaymodel.CheckBlock, len(lines))
	for block, line := range lines {
		checks[block] = line.CheckBlock
	}
	return checks
}

func pastNow() *time.Time {
	now := time.Now().UTC()
	return &now
}

func linesDocument(checks ...[2]string) string {
	var document strings.Builder
	for _, check := range checks {
		document.WriteString(apitest.CheckStatesBlock(check[0], strings.TrimSpace(apitest.CiCheckOrdinary+" "+check[1]), "The server shows "+check[0]+".") + "\n")
	}
	return document.String()
}

// linesOpenIssue is an issue whose pull request moved from FormerA to FormerB, and the times
// after its results at each.
func linesOpenIssue(t *testing.T, r linesRig) (string, []*time.Time) {
	t.Helper()
	document := linesDocument([2]string{"never"}, [2]string{"passed"}, [2]string{"failed"}, [2]string{"blocked"}, [2]string{"disputed"},
		[2]string{"elsewhere", `branches="legion/other"`}, [2]string{"carried"}, [2]string{"withdrawn"}, [2]string{"job", `ci_check="go-test"`},
		[2]string{"reworded"}, [2]string{"later", `when="after_merge"`})
	issue := testserver.IssueInRepository(t, r.Handler, apitest.AfterMergeProject, linesRepo, "Work in review").Key
	apitest.UploadDocument(t, r.Handler, "/api/v1/issues/"+issue, "verification.md", document)
	apitest.WriteHeadOf(t, r.Database, linesRepo, 70, issue, apitest.PrEventOf("opened", apitest.FormerA, 0))
	r.result(t, issue, "alice", "passed", "fail", apitest.FormerA, nil)
	r.result(t, issue, "alice", "failed", "pass", apitest.FormerA, nil)
	r.result(t, issue, "alice", "carried", "pass", apitest.FormerA, nil)
	first := pastNow()
	apitest.WriteHeadOf(t, r.Database, linesRepo, 70, issue, apitest.PushOf(apitest.FormerA, apitest.FormerB, 10))
	carry := apitest.DispatchRequest(t, r.Handler, http.MethodPost, "/api/v2/issues/"+issue+"/result-carries", map[string]any{
		"check": "carried", "commit": apitest.FormerB, "carried_from": apitest.FormerA, "reason": apitest.CarryReason}, "alice")
	apitest.RequireTaken(t, "carry the pass", carry, http.StatusCreated)
	r.result(t, issue, "alice", "passed", "pass", apitest.FormerB, nil)
	r.result(t, issue, "bob", "passed", "pass", apitest.FormerB, nil)
	r.result(t, issue, "alice", "failed", "fail", apitest.FormerB, nil)
	r.result(t, issue, "alice", "blocked", "fail", apitest.FormerB, map[string]any{"ran": false})
	r.result(t, issue, "alice", "disputed", "pass", apitest.FormerB, nil)
	r.result(t, issue, "bob", "disputed", "fail", apitest.FormerB, nil)
	r.retract(t, r.result(t, issue, "alice", "withdrawn", "pass", apitest.FormerB, nil))
	r.result(t, issue, "alice", "reworded", "pass", apitest.FormerB, nil)
	r.record.Webhook(linesRepo, apitest.FormerB, "go-test", 501, "completed", "success", "2026-12-20T10:00:00Z")
	second := pastNow()
	apitest.UploadDocument(t, r.Handler, "/api/v1/issues/"+issue, "verification.md",
		strings.Replace(document, "The server shows reworded.", "The server shows other words.", 1))
	testserver.AwaitSettledDocuments(t, r.Database)
	return issue, []*time.Time{first, second, pastNow()}
}

func linesMergedIssue(t *testing.T, r linesRig) (string, *time.Time) {
	t.Helper()
	const landed, trunk = `when="after_merge"`, `when="default_branch"`
	issue := apitest.IssueOfProject(t, r.Handler, apitest.AfterMergeProject, "Merged work", linesDocument(
		[2]string{"landed", landed}, [2]string{"broke", landed}, [2]string{"unread", landed}, [2]string{"unlanded", landed}, [2]string{"unrun", landed},
		[2]string{"trunk", trunk}, [2]string{"behind", landed}, [2]string{"repaired", landed}, [2]string{"tied", trunk}, [2]string{"tied-unplaced", trunk}, [2]string{"changed", landed},
		[2]string{"live", landed + ` subject="production" program="gateway"`}, [2]string{"stale", landed + ` subject="production" program="gateway"`},
		[2]string{"undeployed", landed + ` subject="production" program="renderer"`}))
	apitest.WriteKnownMergeOnBase(t, r.Database, linesRepo, 71, linesSideHead, issue, "main", linesMerge)
	r.result(t, issue, "alice", "stale", "pass", linesLanded, nil)
	apitest.PostDeploy(t, r.Handler, apitest.DeployBody("gateway", linesLanded), http.StatusCreated)
	r.result(t, issue, "alice", "live", "pass", linesLanded, nil)
	undeployedFail := r.result(t, issue, "bob", "live", "fail", linesLater, nil)
	annotateTestResult(t, r.Handler, r.result(t, issue, "bob", "live", "fail", linesLater, nil), undeployedFail)
	r.result(t, issue, "alice", "undeployed", "pass", linesLanded, nil)
	r.result(t, issue, "alice", "landed", "pass", linesLanded, nil)
	r.result(t, issue, "alice", "broke", "pass", linesLanded, nil)
	r.result(t, issue, "bob", "broke", "fail", linesLater, nil)
	r.result(t, issue, "alice", "unread", "pass", linesUnread, nil)
	r.result(t, issue, "alice", "unlanded", "pass", linesSideHead, nil)
	r.result(t, issue, "alice", "trunk", "pass", linesLater, nil)
	r.result(t, issue, "alice", "behind", "pass", linesLanded, nil)
	for _, stray := range []string{"1", "2", "3", "4", "5"} {
		r.result(t, issue, "bob", "behind", "fail", strings.Repeat(stray, 40), nil)
	}
	broken := r.result(t, issue, "bob", "repaired", "fail", linesLater, nil)
	annotateTestResult(t, r.Handler, r.result(t, issue, "bob", "repaired", "pass", linesLater, nil), broken)
	r.result(t, issue, "bob", "repaired", "fail", strings.Repeat("6", 40), nil)
	r.Github.Fail(linesUnreadToo)
	for check, commits := range map[string][2]string{"tied": {linesLanded, linesLater}, "tied-unplaced": {linesUnread, linesUnreadToo}} {
		apitest.SeedExec(t, r.Database, "record both at one time",
			`update check_results set recorded_at = (select recorded_at from check_results where id = $1) where id = $2`,
			r.result(t, issue, "alice", check, "pass", commits[0], nil), r.result(t, issue, "bob", check, "pass", commits[1], nil))
	}
	r.result(t, issue, "alice", "tied-unplaced", "pass", strings.Repeat("6", 40), nil)
	r.result(t, issue, "alice", "changed", "pass", linesLanded, nil)
	testserver.AwaitSettledDocuments(t, r.Database)
	document := apitest.DispatchRequest(t, r.Handler, http.MethodGet, "/api/v2/issues/"+issue+"/checks?check=changed", nil, "alice")
	apitest.RequireTaken(t, "read the check to reword", document, http.StatusOK)
	artifact := apitest.DecodeBody[struct{ Items []displaymodel.CheckBlock }](t, document).Items[0].ArtifactID
	before := testserver.DocumentMarkdown(t, r.Handler, artifact)
	apitest.UploadDocument(t, r.Handler, "/api/v1/issues/"+issue, "verification.md", strings.Replace(before, "The server shows changed.", "The server shows more.", 1))
	testserver.AwaitSettledDocuments(t, r.Database)
	return issue, pastNow()
}

func TestTheLineOfACheckIsTodaysReadOfIt(t *testing.T) {
	t.Parallel()
	r := newLinesRig(t, nil)
	open, openPast := linesOpenIssue(t, r)
	merged, mergedPast := linesMergedIssue(t, r)
	for _, issue := range []struct {
		key    string
		at     []string
		past   []*time.Time
		stands map[string]string
	}{
		{open, []string{"", apitest.FormerB, apitest.FormerA, linesLanded}, openPast, map[string]string{
			"never": "no", "passed": "yes", "failed": "no", "blocked": "no", "disputed": "unknown pass_and_fail", "elsewhere": "no no_pull_request_on_branches",
			"carried": "yes", "withdrawn": "no", "job": "yes", "reworded": "no", "later": "no no_result",
		}},
		{merged, []string{"", linesLanded, linesLater}, []*time.Time{mergedPast}, map[string]string{
			"landed": "yes", "broke": "no fail", "unread": "unknown not_placed", "unlanded": "no no_result", "unrun": "no no_result", "trunk": "yes",
			"behind": "yes", "repaired": "yes", "tied": "unknown same_recorded_time", "tied-unplaced": "unknown same_recorded_time", "changed": "no no_result",
			"live": "yes", "stale": "unknown no_result_from_deploy", "undeployed": "unknown no_deploy",
		}},
	} {
		for _, heads := range []bool{true, false} {
			for _, at := range issue.at {
				lines := r.beside(t, issue.key, at, heads, heads, nil)
				if at != "" {
					continue
				}
				for check, want := range issue.stands {
					line, held := lines[check]
					got := strings.TrimSpace(line.PassStands.Answer + " " + line.PassStands.Reason)
					if !held || got != want {
						t.Errorf("check %s stands %q (line held: %t), want %q", check, got, held, want)
					}
				}
				if len(lines) != len(issue.stands) {
					t.Errorf("%d lines for %d checks", len(lines), len(issue.stands))
				}
			}
			for _, past := range issue.past {
				r.beside(t, issue.key, "", heads, heads, past)
			}
		}
	}
}

// Each check has a result that one rule alone keeps: no standing names it, and no other rule picks it.
// The commit of landed-late reached its branch after the store learned that it was not there, and a
// result that replaces another is placed by what GitHub says now.
func TestALineKeepsTheResultsThatThePageShowsBesideItsStanding(t *testing.T) {
	t.Parallel()
	r := newLinesRig(t, nil)
	issue := testserver.IssueInRepository(t, r.Handler, apitest.AfterMergeProject, linesRepo, "Two merged pull requests").Key
	words := func(retracted, olderWords string) {
		document := linesDocument([2]string{"uncounted"}, [2]string{"older-head"}, [2]string{"landed-late", `when="default_branch"`})
		document += apitest.CheckStatesBlock("retracted", apitest.CiCheckOrdinary, retracted) + "\n"
		document += apitest.CheckStatesBlock("older-words", apitest.CiCheckOrdinary, olderWords) + "\n"
		apitest.UploadDocument(t, r.Handler, "/api/v1/issues/"+issue, "verification.md", document)
		testserver.AwaitSettledDocuments(t, r.Database)
	}
	olderHead := strings.Repeat("d5", 20)
	words("The server showed it.", "The server shows it.")
	apitest.WriteKnownMergeOnBase(t, r.Database, linesRepo, 72, olderHead, issue, "main", strings.Repeat("d6", 20))
	apitest.WriteKnownMergeOnBase(t, r.Database, linesRepo, 73, linesSideHead, issue, "main", linesMerge)
	apitest.SeedExec(t, r.Database, "merge one a day before the other", `update pull_request_heads set merged_at = merged_at - interval '1 day' where number = 72`)
	want := map[string][]string{}
	record := func(check, commit string) string {
		id := r.result(t, issue, "alice", check, "pass", commit, nil)
		want[check] = append([]string{id}, want[check]...)
		return id
	}
	record("retracted", apitest.FormerA)
	record("older-words", apitest.FormerA)
	words("The server shows it.", "The server showed it.")
	record("older-words", apitest.FormerA)
	words("The server shows it.", "The server shows it.")
	r.retract(t, record("retracted", apitest.FormerA))
	record("older-head", olderHead)
	record("older-head", linesSideHead)
	record("uncounted", apitest.FormerA)
	r.retract(t, record("uncounted", apitest.FormerB))
	apitest.SeedExec(t, r.Database, "a result for an absent CI job that no evidence verifies",
		`update check_results set ci_absent = true, commit_repo = $1 where id = $2::uuid`, linesRepo, record("uncounted", apitest.FormerA))
	landedLate := strings.Repeat("d7", 20)
	broken := r.result(t, issue, "bob", "landed-late", "fail", landedLate, nil)
	r.beside(t, issue, "", false, false, nil)
	r.Github.Carry("main", landedLate)
	repaired := r.result(t, issue, "bob", "landed-late", "pass", landedLate, nil)
	annotateTestResult(t, r.Handler, repaired, broken)
	want["landed-late"] = []string{r.result(t, issue, "bob", "landed-late", "pass", linesLanded, nil), repaired, broken}
	for _, heads := range []bool{true, false} {
		lines := r.beside(t, issue, "", heads, false, nil)
		for check, ids := range want {
			var kept []string
			for _, result := range lines[check].Results {
				kept = append(kept, result.ID)
			}
			if !slices.Equal(kept, ids) {
				t.Errorf("the line of %s (heads %t) keeps %v, want %v", check, heads, kept, ids)
			}
		}
	}
}

// Each of these checks is decided by a result that is neither its newest nor at a commit that it is
// judged at: a pass that nobody could place, a person's result of a check that a CI job proves now,
// and the result that stands for the CI job at the other head.
func TestALineIsDecidedByResultsAtOtherCommits(t *testing.T) {
	t.Parallel()
	handler, database, github, served := resultsGitHubCheckRunsServed(t)
	r := linesRig{AfterMergeRig: &testserver.AfterMergeRig{Handler: handler, Database: database, Served: served}}
	issue := testserver.IssueInRepository(t, handler, "LINED", linesRepo, "Two heads").Key
	const byJob = `ci_check="` + apitest.CiCheckRun + `"`
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", linesDocument([2]string{"unplaced"}, [2]string{"by-hand", byJob}, [2]string{"absent", byJob}))
	apitest.WriteHead(t, database, linesRepo, 74, apitest.FormerA, "open", issue)
	apitest.WriteHead(t, database, linesRepo, 75, apitest.FormerB, "open", issue)
	// The listener's record of the older head holds its suite and not the job's run, which GitHub lists.
	job, other := apitest.CompletedRun(741, apitest.CiCheckRun, "success"), apitest.CompletedRun(742, "lint", "success")
	other["check_suite"] = job["check_suite"]
	github.Set(apitest.FormerA, other)
	github.Deliver(t, 74, apitest.FormerA)
	github.Set(apitest.FormerA, job, other)
	testserver.AwaitSettledDocuments(t, database)

	apitest.SeedExec(t, database, "name a repository that Dispatch cannot see", `update check_results set commit_repo = 'acme/hidden' where id = $1::uuid`,
		r.result(t, issue, "alice", "unplaced", "pass", linesLater, nil))
	r.result(t, issue, "alice", "unplaced", "fail", apitest.FormerA, nil)
	r.result(t, issue, "alice", "unplaced", "fail", apitest.FormerB, nil)
	read := apitest.ReadResults(t, handler, issue)
	for _, row := range []struct {
		check, commit string
		absent        bool
	}{{"by-hand", linesLater, false}, {"by-hand", apitest.FormerB, true}, {"absent", apitest.FormerA, true}, {"absent", apitest.FormerB, true}} {
		check := apitest.CheckOf(t, read, row.check)
		apitest.SeedExec(t, database, "store a result of a check that a CI job proves", `
			insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id,
				check_version, check_sha256, role, commit_sha, verdict, actor, negative_control, ci_absent, commit_repo)
			values ($1, $1, $2, $3, $4, $5, '', $6, 'pass', '{"kind":"user","id":"alice"}', 'The broken build failed.', $7, $8)
		`, issue, check.ArtifactID, row.check, check.Version, check.SHA256, row.commit, row.absent, linesRepo)
	}
	for _, at := range []string{"", apitest.FormerB} {
		lines := r.beside(t, issue, at, true, false, nil)
		if at == "" && lines["unplaced"].PassStands.Answer != model.PassStandsUnknown {
			t.Errorf("unplaced stands %+v, want unknown", lines["unplaced"].PassStands)
		}
		if lines["by-hand"].CI != nil || lines["absent"].CI == nil {
			t.Errorf("at %q the CI of by-hand is %+v and of absent %+v, want one of absent alone", at, lines["by-hand"].CI, lines["absent"].CI)
		}
	}
}

func TestALineKeepsThePassOfACheckWhoseBranchesAloneChanged(t *testing.T) {
	t.Parallel()
	r := newLinesRig(t, nil)
	issue := testserver.IssueInRepository(t, r.Handler, apitest.AfterMergeProject, linesRepo, "A check of one branch").Key
	document := linesDocument([2]string{"rebranched", `branches="legion/work"`})
	apitest.UploadDocument(t, r.Handler, "/api/v1/issues/"+issue, "verification.md", document)
	apitest.WriteHeadOf(t, r.Database, linesRepo, 72, issue, apitest.PrEventOf("opened", apitest.FormerB, 0))
	r.result(t, issue, "alice", "rebranched", "pass", apitest.FormerB, nil)
	apitest.UploadDocument(t, r.Handler, "/api/v1/issues/"+issue, "verification.md",
		strings.Replace(document, `branches="legion/work"`, `branches="legion/work legion/next"`, 1))
	testserver.AwaitSettledDocuments(t, r.Database)
	lines := r.beside(t, issue, "", true, false, nil)
	if stands := lines["rebranched"].PassStands; stands.Answer != model.PassStandsYes {
		t.Errorf("rebranched stands %+v, want yes", stands)
	}
}

func TestALineLearnsThePullRequestThatGitHubAloneKnows(t *testing.T) {
	t.Parallel()
	standIn := testserver.NewReadThroughStandIn(t, linesRepo)
	handler, database, served := standIn.Process(t, nil)
	r := linesRig{AfterMergeRig: &testserver.AfterMergeRig{Handler: handler, Database: database, Served: served}}
	issue := testserver.IssueInRepository(t, handler, "LINEG", linesRepo, "An unheard pull request").Key
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", linesDocument([2]string{"unheard"}))
	pass := testserver.RecordStored(t, handler, issue, "unheard", apitest.HeadCommit)
	testserver.ForgetCommitPullReads(t, served)
	standIn.Fake.Answers(apitest.OpenPullAt(76, issue))
	for _, readOnly := range []bool{true, false} {
		lines, err := checkkit.Of(served.Server).ReadCheckLines(t.Context(), checkkit.CheckLinesAsk{Issue: issue, Reader: model.Viewer{All: true}, ReadOnly: readOnly, Heads: true})
		if err != nil || len(lines) != 1 {
			t.Fatalf("%d lines (%v), want 1", len(lines), err)
		}
		if stands := lines[0].PassStands; stands.Answer != model.PassStandsYes || len(stands.Subjects) != 1 || !slices.Equal(stands.Subjects[0].Results, []string{pass.ID}) {
			t.Errorf("unheard stands %+v (read only: %t), want yes by %s at the head that GitHub names", stands, readOnly, pass.ID)
		}
	}
	r.beside(t, issue, "", true, false, nil)
}

func TestCheckLinesShareWhatGitHubAnsweredWithTheOtherReadsOfARequest(t *testing.T) {
	t.Parallel()
	r := newLinesRig(t, nil)
	linesOpenIssue(t, r)
	issue, _ := linesMergedIssue(t, r)
	facts := checkkit.NewGitHubFacts()
	if _, err := checkkit.Of(r.Served.Server).ReadCheckLines(checkkit.WithGitHubFacts(t.Context(), facts), checkkit.CheckLinesAsk{Issue: issue, Reader: model.Viewer{All: true}}); err != nil {
		t.Fatal(err)
	}
	if len(facts.Defaults)+len(facts.HoldAnswers)+len(facts.Commits) == 0 {
		t.Error("the read of the lines kept no answer of GitHub for the other reads of its request")
	}
}

func TestCheckLinesRefuseACommitThatTheyCannotJudgeAt(t *testing.T) {
	t.Parallel()
	r := newLinesRig(t, nil)
	issue := testserver.IssueInRepository(t, r.Handler, apitest.AfterMergeProject, linesRepo, "No Verification").Key
	read := func(ask checkkit.CheckLinesAsk) ([]checkkit.CheckLine, error) {
		ask.Issue, ask.Reader = issue, model.Viewer{All: true}
		return checkkit.Of(r.Served.Server).ReadCheckLines(t.Context(), ask)
	}
	if lines, err := read(checkkit.CheckLinesAsk{At: linesLanded}); err != nil || lines == nil || len(lines) != 0 {
		t.Errorf("an issue with no Verification answers %v (%v), want an empty list", lines, err)
	}
	cut := asof.CutAt(time.Now())
	for _, refusal := range []struct {
		ask  checkkit.CheckLinesAsk
		code apicode.Code
	}{
		{checkkit.CheckLinesAsk{At: linesLanded[:12]}, apicode.InvalidQuery},
		{checkkit.CheckLinesAsk{At: linesLanded, AsOf: &cut}, apicode.AsOfNotServed},
	} {
		lines, err := read(refusal.ask)
		var refused *apicode.Refused
		if !errors.As(err, &refused) || refused.Code != refusal.code {
			t.Errorf("at %s as of %v answers %v (%v), want it refused as %v", refusal.ask.At, refusal.ask.AsOf, lines, err, refusal.code)
		}
	}
}
