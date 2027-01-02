//go:build testhooks

package checks_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	apidelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/verification"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// writerLogs holds the writer's JSON log lines; the publisher may write from more than one
// goroutine.
type writerLogs struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *writerLogs) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *writerLogs) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// apiWriter is the verification writer as cmd/dispatch builds it, over a test server's database:
// it reads through the server's own verification reader, so every mark it serves comes from the
// real triggers, and it posts to a fake GitHub.
type apiWriter struct {
	t      *testing.T
	pool   *store.Pool
	github *mergewindowtest.GitHub
	writer *verification.Writer
	logs   *writerLogs
}

func newAPIWriter(t *testing.T, served *api.ServerForTest, project string) *apiWriter {
	t.Helper()
	deps := api.ServerDepsForTest(served)
	pool := deps.Store.Pool
	github, client := mergewindowtest.NewPublicationGitHub(t)
	logs := &writerLogs{}
	log := slog.New(slog.NewJSONHandler(logs, nil))
	return &apiWriter{t: t, pool: pool, github: github, logs: logs, writer: &verification.Writer{
		AppID:  client.AppID(),
		Reader: apidelivery.NewVerificationReader(*deps),
		Publisher: &mergewindow.CheckPublisher{Pool: pool, GitHub: client, CheckName: checknames.DispatchVerificationCheck,
			Tables: mergewindow.CheckRunTables, Log: log, Clock: clock.Real()},
		Repos: verification.RepoEntries{{Repo: apitest.SettlementRepo, Project: project}},
		Log:   log,
		Clock: clock.Real(),
	}}
}

// pass runs one pass of the writer, as Run does on a wake. Every mark must be served: a kept mark
// means a read failed, and the log says which.
func (w *apiWriter) pass() {
	w.t.Helper()
	lease, err := w.pool.Acquire(w.t.Context())
	if err != nil {
		w.t.Fatal(err)
	}
	defer lease.Release()
	if due := w.writer.PassForTest(w.t.Context(), lease); !due.IsZero() {
		w.t.Fatalf("the writer kept a mark due at %s; its log:\n%s", due, w.logs.String())
	}
}

// run answers the run at head as the fake GitHub holds it now, and the count of writes it took. An
// output-only patch sends no conclusion, so the run keeps the newest conclusion a write sent.
func (w *apiWriter) run(head string) (mergewindowtest.PostedCheckRun, int) {
	var run mergewindowtest.PostedCheckRun
	writes := 0
	for _, posted := range w.github.Posted() {
		if posted.Head != head {
			continue
		}
		writes++
		if posted.Conclusion == "" {
			posted.Conclusion = run.Conclusion
		}
		run = posted
	}
	return run, writes
}

func (w *apiWriter) exec(query string, args ...any) {
	w.t.Helper()
	if _, err := w.pool.Exec(w.t.Context(), query, args...); err != nil {
		w.t.Fatalf("%s: %v", strings.Join(strings.Fields(query), " "), err)
	}
}

// revision is the newest stored revision of repo#number, 0 where none is stored.
func (w *apiWriter) revision(number int) int64 {
	w.t.Helper()
	var revision int64
	if err := w.pool.QueryRow(w.t.Context(), `select coalesce(max(revision), 0) from verification_decisions
		where lower(repo) = $1 and number = $2`, apitest.SettlementRepo, number).Scan(&revision); err != nil {
		w.t.Fatal(err)
	}
	return revision
}

// nodes lists the issue's workflow nodes of the kinds given, each with a digest of its attributes,
// so two reads differ where a write added a node or changed one in place. The workflow store
// writes every node with the same source_event and updates a node's attributes alone, so the
// attributes are what a change moves.
func (w *apiWriter) nodes(issue string, kinds ...string) string {
	w.t.Helper()
	var listed string
	if err := w.pool.QueryRow(w.t.Context(), `select coalesce(string_agg(kind || ' ' || id || ' ' || md5(attributes::text), E'\n' order by kind, id), '')
		from workflow_nodes where attributes->>'issue' = $1 and kind = any($2::text[])`, issue, kinds).Scan(&listed); err != nil {
		w.t.Fatal(err)
	}
	return listed
}

// TestTheWriterPostsTheAcceptanceTasksReportAlone runs the writer over a task plan whose accept task
// accepts the reviewed work of #70, with #71 of the same issue open at another head. After join
// and review, #70's run is a failure that names the acceptance. The architect then takes accept and
// confirms it at the head, and a pass serves what that wrote; the run stays a failure. Accept's
// report alone, which writes no workflow node, turns the run to success, so the report's own mark
// wakes the writer. #71 gets no new write.
func TestTheWriterPostsTheAcceptanceTasksReportAlone(t *testing.T) {
	t.Parallel()
	r := newTaskVerificationRig(t, ownerTaskPlan(t, apitest.JoinedTask(), reviewTask("review"), acceptTask()))
	project, _, _ := strings.Cut(r.Issue.Key, "-")
	w := newAPIWriter(t, r.Served, project)
	apitest.WriteHead(t, r.Database, apitest.SettlementRepo, 71, apitest.NewHeadCommit, "open", r.Issue.Key)
	r.join(t)
	r.review(t, "review")
	w.pass()
	if run, _ := w.run(taskVerificationHead); run.Conclusion != "failure" || !strings.Contains(run.Summary, "missing acceptance") {
		t.Fatalf("after join and review, #70's run is %+v; want a failure that names the missing acceptance", run)
	}
	_, other := w.run(apitest.NewHeadCommit)
	if other == 0 {
		t.Fatalf("#71, open at %s, got no run", apitest.NewHeadCommit)
	}

	owner := r.architect(t, "session-task-architect")
	attempt := testserver.TakeGeneratedRolesTask(t, r.TaskSettlementFixture, apitest.TaskSlotIn(t, r.Workflow(t), "accept"))
	binding := r.ConfirmAt(t, attempt, owner, taskVerificationHead)
	w.pass()
	if run, _ := w.run(taskVerificationHead); run.Conclusion != "failure" {
		t.Fatalf("with accept taken and confirmed and no report, #70's run is %+v; want a failure", run)
	}
	kinds := []string{"step", "plan", "attestation", "pull_request_attestation", "attestation_run"}
	before := w.nodes(r.Issue.Key, kinds...)
	r.ReportFor(t, attempt, binding, owner, report.Facts{Summary: "Accepted the work", Verdict: "pass", Commit: taskVerificationHead})
	if after := w.nodes(r.Issue.Key, kinds...); after != before {
		t.Fatalf("accept's report wrote workflow nodes:\nbefore:\n%s\nafter:\n%s\nwant none, so the report's own mark is read", before, after)
	}
	w.pass()
	if run, _ := w.run(taskVerificationHead); run.Conclusion != "success" {
		t.Fatalf("after accept's report alone, #70's run is %+v; want success", run)
	}
	if _, writes := w.run(apitest.NewHeadCommit); writes != other {
		t.Fatalf("#71 at %s took %d writes after accept's report, %d before; want no new write", apitest.NewHeadCommit, writes, other)
	}
}

// TestALaunchAloneTurnsAPostedSuccessToFailure runs the writer over #70, on no Legion branch, whose
// check passed and whose assignee accepted its head: its run is a success. Then a task launch of the
// issue placed on #70 is written, and nothing else: #70 is now a Legion pull request, so the
// assignee's acceptance no longer counts, and the launch's own mark turns the run to a failure.
func TestALaunchAloneTurnsAPostedSuccessToFailure(t *testing.T) {
	t.Parallel()
	r := newVerificationRig(t, gateCheck)
	w := newAPIWriter(t, r.served, "GATE")
	r.Pass(t, "k1", apitest.HeadCommit)
	recordAssigneeGateAcceptanceOf(t, r, 70, apitest.HeadCommit)
	w.pass()
	if run, _ := w.run(apitest.HeadCommit); run.Conclusion != "success" || !strings.Contains(run.Summary, "not Legion") {
		t.Fatalf("with k1 passed and the assignee's acceptance, #70's run is %+v; want a success for a pull request off Legion", run)
	}
	w.exec(`insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id, placement)
		values ($1, $2, 1, 'work', 'task', 0, 1, 'session-launched', $3, jsonb_build_object('repository', $4::text, 'pull_request', 70))`,
		r.issue, uuid.NewString(), uuid.NewString(), r.repo)
	w.pass()
	if run, _ := w.run(apitest.HeadCommit); run.Conclusion != "failure" || !strings.Contains(run.Summary, r.issue+", Legion)") {
		t.Fatalf("after a launch placed on #70 alone, its run is %+v; want a failure for a Legion pull request", run)
	}
}

// TestACorrectedRunAloneRevisesThePublishedDecision runs the writer over #70, a Legion pull request
// under a plan of steps whose task a needs step 1 of task c to attest it. c's attestation, of no
// pull request, passes at #70's head, and #71's pull-request attestation of the same step passes at
// attempts 1 and 2: the run is a success. Then attempt 1 of #71's attestation is corrected to a
// failure. That correction writes its run's node alone, as attempt 2 holds the attestation, and it
// revokes c's attestation of #70, so the writer stores a new decision, a failure, and the run's
// summary names its revision.
func TestACorrectedRunAloneRevisesThePublishedDecision(t *testing.T) {
	t.Parallel()
	r := newVerificationRig(t, gateCheck)
	w := newAPIWriter(t, r.served, "GATE")
	daemon := apitest.DaemonSessionOf("GATE")
	w.exec(`insert into design_gate_publications(issue, published_at, open, open_present) values ($1, now(), true, true)`, r.issue)
	r.Pass(t, "k1", apitest.HeadCommit)
	apitest.PutPlanRecordOK(t, r.handler, r.issue, uuid.NewString(), map[string]any{
		"actor": daemon, "generation": 1, "source": "default",
		"tasks": []map[string]any{
			{"id": "a", "steps": []string{"implementer", "acceptance:owner"}, "needs": []string{}, "attesters": []map[string]any{{"task": "c", "place": 1}}},
			{"id": "c", "steps": []string{"tester"}, "needs": []string{"a"}, "attesters": []map[string]any{}},
		},
	})
	implemented := recordGateDaemonRun(t, r, 70, 1, "implementer", workflowstore.ResultPassed, apitest.HeadCommit, apitest.At(14))
	passOwnerAcceptance(t, r, apitest.HeadCommit)
	own := apitest.AttestationBody(daemon, implemented, "pass")
	own["source_head"] = apitest.HeadCommit
	apitest.RequireAttestationResponse(t, putAttestationAt(t, r.handler, "/api/v2", r.issue, "1/a/c/1", own))
	apitest.WriteHead(t, api.ServerDepsForTest(r.served).Store, r.repo, 71, apitest.NewHeadCommit, "open", r.issue)
	firstStep := uuid.NewString()
	attest71 := func(attempt int, step, verdict string) {
		t.Helper()
		body := apitest.AttestationBody(daemon, step, verdict)
		body["attempt"] = attempt
		apitest.RequireAttestationResponse(t, apitest.NamedAttestation(t, r.handler, "/api/v2", r.issue, r.repo+"/71", body))
	}
	attest71(1, firstStep, "pass")
	attest71(2, uuid.NewString(), "pass")
	w.pass()
	passed := w.revision(70)
	if run, _ := w.run(apitest.HeadCommit); run.Conclusion != "success" || passed == 0 ||
		!strings.Contains(run.Summary, "decision "+strconv.FormatInt(passed, 10)+":") {
		t.Fatalf("with c's attestation of #70 standing, #70's run is %+v at stored revision %d; want a success naming that decision", run, passed)
	}

	held := []string{"step", "plan", "attestation", "pull_request_attestation"}
	before := w.nodes(r.issue, held...)
	runsBefore := w.nodes(r.issue, "attestation_run")
	attest71(1, firstStep, "fail")
	if after := w.nodes(r.issue, held...); after != before {
		t.Fatalf("the correction of attempt 1 wrote other nodes than its run's:\nbefore:\n%s\nafter:\n%s", before, after)
	}
	if w.nodes(r.issue, "attestation_run") == runsBefore {
		t.Fatal("the correction of attempt 1 wrote no node of its run")
	}
	w.pass()
	revised := w.revision(70)
	run, _ := w.run(apitest.HeadCommit)
	if revised <= passed || run.Conclusion != "failure" || !strings.Contains(run.Summary, "decision "+strconv.FormatInt(revised, 10)+":") ||
		!strings.Contains(run.Summary, "--revision "+strconv.FormatInt(revised, 10)) || !strings.Contains(run.Summary, "missing attestation") {
		t.Fatalf("after the correction, #70's run is %+v at stored revision %d (was %d); want a failure that names the new decision and its missing attestation",
			run, revised, passed)
	}
}

// TestASameHeadChangeOfTheForkFactIsPublishedAgain runs the writer over #70 on the part branch that
// p1 names, at one head throughout. From a branch of the repository p1 applies, and it passed: the
// run is a success. A window fact that reads #70's head from a fork makes w1 apply in its place,
// and w1 has no result: a new write turns the run to a failure. The merge bot's claim that reads
// the head from the repository, which the fork rule takes before any window fact, turns it back to
// success. A window fact that changes while the claim holds the answer posts nothing new.
func TestASameHeadChangeOfTheForkFactIsPublishedAgain(t *testing.T) {
	t.Parallel()
	const partBranch = "legion/GATE-1-p1"
	r := newVerificationRig(t, ":::check{#p1 surface=\"cli\" run=\"go test ./...\" branches=\""+partBranch+"\"}\nThe part passes.\n:::\n\n"+
		":::check{#w1 surface=\"cli\" run=\"go test ./...\"}\nThe whole issue passes.\n:::\n")
	w := newAPIWriter(t, r.served, "GATE")
	r.Head(t, 70, partBranch, apitest.HeadCommit, nil)
	w.exec(`insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now()) on conflict do nothing`, r.repo, apitest.NewHeadCommit)
	r.Pass(t, "p1", apitest.HeadCommit)
	recordAssigneeGateAcceptanceOf(t, r, 70, apitest.HeadCommit)
	w.pass()
	requireRun := func(when, conclusion, names string) int {
		t.Helper()
		run, writes := w.run(apitest.HeadCommit)
		if run.Conclusion != conclusion || names != "" && !strings.Contains(run.Summary, names) {
			t.Fatalf("%s, #70's run is %+v after %d writes; want %s naming %q", when, run, writes, conclusion, names)
		}
		return writes
	}
	inRepo := requireRun("from a branch of the repository", "success", "passes")

	w.exec(`insert into pull_request_window_facts (repo, number, head_sha, cross_repository, event_at) values ($1, 70, $2, true, now())`,
		r.repo, apitest.HeadCommit)
	w.pass()
	if fork := requireRun("once a window fact reads the head from a fork", "failure", "missing check: w1 "); fork <= inRepo {
		t.Fatalf("the fork fact took %d writes, %d before; want a new write", fork, inRepo)
	}

	w.exec(`insert into merge_bot_pull_request_claims (repo, number, head_sha, body_issue_key, head_in_repo) values ($1, 70, $2, $3, true)`,
		r.repo, apitest.HeadCommit, r.issue)
	w.pass()
	claimed := requireRun("once the merge bot's claim reads the head from the repository", "success", "passes")

	w.exec(`update pull_request_window_facts set cross_repository = false where repo = $1 and number = 70`, r.repo)
	w.pass()
	if same := requireRun("after a window fact that the claim overrides", "success", "passes"); same != claimed {
		t.Fatalf("a window fact that left the answer as it was took %d writes, %d before; want no new write", same, claimed)
	}
}

// TestThePublishedDecisionAtAMergeOfMainCountsNoManualPassWithoutARecord runs the writer over #70
// whose manual check k1 passed at C and whose assignee accepted C: C's run is a success. #70's head
// then moves to M, which stands for a two-parent merge of main into C's branch, and the assignee
// accepts M. No result of k1 is recorded at M, and no reader of the decision asks git whether a
// manual pass carries, so M's run is a failure that names k1.
func TestThePublishedDecisionAtAMergeOfMainCountsNoManualPassWithoutARecord(t *testing.T) {
	t.Parallel()
	r := newVerificationRig(t, gateCheck)
	w := newAPIWriter(t, r.served, "GATE")
	r.Pass(t, "k1", apitest.HeadCommit)
	recordAssigneeGateAcceptanceOf(t, r, 70, apitest.HeadCommit)
	w.pass()
	if run, _ := w.run(apitest.HeadCommit); run.Conclusion != "success" {
		t.Fatalf("at C, #70's run is %+v; want success", run)
	}
	r.push(t, 70, "legion/work", apitest.HeadCommit, apitest.NewHeadCommit)
	recordAssigneeGateAcceptanceOf(t, r, 70, apitest.NewHeadCommit)
	w.pass()
	run, _ := w.run(apitest.NewHeadCommit)
	if run.Conclusion != "failure" || !strings.Contains(run.Summary, "missing check: k1 ") {
		t.Fatalf("at M, with k1 recorded at C alone, #70's run is %+v; want a failure that names k1", run)
	}
}

func TestTheWriterRequiresAManualResultAtARealMergeOfMain(t *testing.T) {
	// Not parallel: it turns off DISPATCH_FORWARD_MERGE_MANUAL_RESULTS.
	t.Setenv("DISPATCH_FORWARD_MERGE_MANUAL_RESULTS", "off")
	r := newVerificationRig(t, gateCheck)
	w := newAPIWriter(t, r.served, "GATE")
	origin := mergewindowtest.NewOrigin(t)
	work := origin.Clone(t)
	parent, merge := verificationMergeOfMain(t, origin, work)
	r.push(t, 70, "feature", apitest.HeadCommit, parent)
	r.Pass(t, "k1", parent)
	recordAssigneeGateAcceptanceOf(t, r, 70, parent)
	w.pass()
	if run, _ := w.run(parent); run.Conclusion != "success" {
		t.Fatalf("at the first parent, #70's run is %+v; want success", run)
	}
	r.push(t, 70, "feature", parent, merge)
	recordAssigneeGateAcceptanceOf(t, r, 70, merge)
	w.pass()
	if run, _ := w.run(merge); run.Conclusion != "failure" || !strings.Contains(run.Summary, "missing check: k1 ") {
		t.Fatalf("at the merge, with k1 recorded at %s alone, #70's run is %+v; want a failure that names k1", parent, run)
	}
	r.Pass(t, "k1", merge)
	verificationCheckStates(t, r)()
	w.pass()
	if run, _ := w.run(merge); run.Conclusion != "success" {
		t.Fatalf("at the merge, after recording k1 at %s, #70's run is %+v; want success", merge, run)
	}
	answer := readVerification(t, r.handler, "alice", r.repo, 70)
	if answer.Revision <= 0 || answer.Head != merge || !answer.Pass || answer.LegionPR || len(answer.Missing) != 0 ||
		len(answer.Counted) != 2 || answer.Counted[0].Kind != "check" ||
		answer.Counted[0].ID != "k1" || answer.Counted[0].Commit != merge || answer.Counted[0].Carried != nil {
		t.Fatalf("stored decision at the merge = %+v; want success with the manual result counted at %s", answer, merge)
	}
}

func TestAPassThenAMergeOfMainThenACommitEachPostTheirOwnHeadsRun(t *testing.T) {
	// Not parallel: it turns off DISPATCH_FORWARD_MERGE_MANUAL_RESULTS.
	t.Setenv("DISPATCH_FORWARD_MERGE_MANUAL_RESULTS", "off")
	r := newVerificationRig(t, gateCheck)
	w := newAPIWriter(t, r.served, "GATE")
	origin := mergewindowtest.NewOrigin(t)
	work := origin.Clone(t)
	parent, merge := verificationMergeOfMain(t, origin, work)
	next := origin.Commit(t, work, merge, "change after the merge", map[string]string{"feature.txt": "a further change\n"})

	type write struct{ head, method, conclusion string }
	var want []write
	for _, step := range []struct {
		before, head, conclusion string
	}{
		{apitest.HeadCommit, parent, "success"},
		{parent, merge, "failure"},
		{merge, next, "failure"},
	} {
		r.push(t, 70, "feature", step.before, step.head)
		recordAssigneeGateAcceptanceOf(t, r, 70, step.head)
		if step.head == parent {
			r.Pass(t, "k1", parent)
		}
		w.pass()
		want = append(want, write{step.head, http.MethodPost, step.conclusion})
		posted := w.github.Posted()
		got := make([]write, 0, len(posted))
		for _, run := range posted {
			got = append(got, write{run.Head, run.Method, run.Conclusion})
		}
		if !slices.Equal(got, want) {
			t.Fatalf("GitHub writes after moving to %s = %+v; want %+v", step.head, got, want)
		}
		if step.conclusion == "failure" && !strings.Contains(posted[len(posted)-1].Summary, "missing check: k1 ") {
			t.Fatalf("the run at %s has summary %q; want it to name the missing check k1", step.head, posted[len(posted)-1].Summary)
		}
	}
}

func verificationMergeOfMain(t *testing.T, origin *mergewindowtest.Origin, work string) (parent, merge string) {
	t.Helper()
	parent = origin.SHA("p11")
	base := origin.Commit(t, work, origin.SHA("main"), "advance main", map[string]string{"base.txt": "a main-branch change\n"})
	origin.Git(t, work, "push", "--quiet", "origin", base+":refs/heads/main")
	origin.Git(t, work, "checkout", "--quiet", "--detach", parent)
	origin.Git(t, work, "merge", "--quiet", "--no-ff", "--no-edit", "origin/main")
	merge = origin.Git(t, work, "rev-parse", "HEAD")
	origin.Push(t, work, merge)
	if parents := origin.Git(t, work, "rev-list", "--parents", "-n", "1", merge); parents != merge+" "+parent+" "+base {
		t.Fatalf("merge ancestry = %s; want the pull request head %s merged with main at %s", parents, parent, base)
	}
	return parent, merge
}

func TestARequiredCheckResultArrivingAtTheHeadTurnsTheRunToSuccess(t *testing.T) {
	t.Parallel()
	r := newVerificationRig(t, gateCheck)
	w := newAPIWriter(t, r.served, "GATE")
	settle := verificationCheckStates(t, r)
	recordAssigneeGateAcceptanceOf(t, r, 70, apitest.HeadCommit)
	settle()
	w.pass()
	before := w.revision(70)
	if run, _ := w.run(apitest.HeadCommit); before == 0 || run.Conclusion != "failure" || !strings.Contains(run.Summary, "missing check: k1 ") {
		t.Fatalf("with #70 accepted and no result at its head, revision %d and run %+v; want a stored failure naming k1", before, run)
	}
	r.Pass(t, "k1", apitest.HeadCommit)
	settle()
	tag, err := w.pool.Exec(t.Context(), `delete from verification_owed where issue_key = $1`, r.issue)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("plant a lost verification wake for %s: removed %d marks (%v); want 1", r.issue, tag.RowsAffected(), err)
	}
	w.pass()
	after := w.revision(70)
	if run, _ := w.run(apitest.HeadCommit); after <= before || run.Conclusion != "success" {
		t.Fatalf("after recording k1 at #70's head, revision %d (was %d) and run %+v; want a new revision and success", after, before, run)
	}
}

func verificationCheckStates(t *testing.T, r gateRig) func() {
	t.Helper()
	database := api.ServerDepsForTest(r.served).Store
	callers, err := database.Pool.Leases()
	if err != nil {
		t.Fatal(err)
	}
	rig := &testserver.CheckStatesRig{Database: database, Served: r.served, Callers: callers}
	rig.Settler = rig.NewSettler(t, "check states")
	return func() {
		t.Helper()
		testserver.SettleOwed(t, rig)
	}
}

// postedRunLine is the writer's log line of one post.
type postedRunLine struct {
	Msg        string `json:"msg"`
	Repository string `json:"repository"`
	PR         int    `json:"pr"`
	Head       string `json:"head"`
	CheckRunID int64  `json:"check_run_id"`
	Conclusion string `json:"conclusion"`
	Revision   int64  `json:"revision"`
}

// TestTheWriterLogsThePostedRunsIdAndConclusion runs the writer over #70, whose check passed and
// whose assignee accepted its head, and reads its one log line of the post: the repository, the
// pull request, the head, the id GitHub gave the run, its conclusion and the stored revision.
func TestTheWriterLogsThePostedRunsIdAndConclusion(t *testing.T) {
	t.Parallel()
	r := newVerificationRig(t, gateCheck)
	w := newAPIWriter(t, r.served, "GATE")
	r.Pass(t, "k1", apitest.HeadCommit)
	recordAssigneeGateAcceptanceOf(t, r, 70, apitest.HeadCommit)
	w.pass()
	posted := w.github.Posted()
	if len(posted) != 1 {
		t.Fatalf("the writer posted %+v; want one run", posted)
	}
	var lines []postedRunLine
	for line := range strings.Lines(w.logs.String()) {
		var parsed postedRunLine
		if json.Unmarshal([]byte(line), &parsed) == nil && parsed.Msg == "dispatch: verification: posted the check run" {
			lines = append(lines, parsed)
		}
	}
	want := postedRunLine{Msg: "dispatch: verification: posted the check run", Repository: r.repo, PR: 70, Head: apitest.HeadCommit,
		CheckRunID: posted[0].ID, Conclusion: "success", Revision: w.revision(70)}
	if len(lines) != 1 || lines[0] != want {
		t.Fatalf("the writer logged %s; want exactly %+v", fmt.Sprint(lines), want)
	}
}
