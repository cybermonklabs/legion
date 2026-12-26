package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var windowTestApprovalCheck = mergewindow.ApprovalCheck{Name: "legion-approval", AppID: 4242}

var windowTestApprovalCompleted = time.Date(2026, 1, 1, 0, 30, 0, 0, time.UTC)

func approvalCheckAnswer(commit string, suites ...any) map[string]any {
	return map[string]any{"nodes": []any{map[string]any{"commit": map[string]any{"oid": commit,
		"checkSuites": map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": suites}}}}}
}

const windowTestSuiteName = "Approvals"

func approvalCheckSuite(app int64, commit string, runs ...any) map[string]any {
	return map[string]any{"suiteName": windowTestSuiteName, "app": map[string]any{"databaseId": app}, "commit": map[string]any{"oid": commit},
		"checkRuns": map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": runs}}
}

func approvalCheckSuiteIgnoringTheFilter(app int64, commit string, runs ...any) map[string]any {
	suite := approvalCheckSuite(app, commit, runs...)
	suite["filterIgnored"] = true
	return suite
}

func approvalCheckRun(id int64, conclusion string) map[string]any {
	return namedCheckRun(windowTestApprovalCheck.Name, id, conclusion)
}

func runIgnoringTheFilter(run map[string]any) map[string]any {
	run["filterIgnored"] = true
	return run
}

func namedCheckRun(name string, id int64, conclusion string) map[string]any {
	if conclusion == "" {
		return map[string]any{"name": name, "databaseId": id, "status": "IN_PROGRESS", "conclusion": nil, "completedAt": nil}
	}
	return map[string]any{"name": name, "databaseId": id, "status": "COMPLETED", "conclusion": strings.ToUpper(conclusion),
		"completedAt": windowTestApprovalCompleted.Format(time.RFC3339)}
}

func windowApprovalCheckAnswered(query string, check map[string]any) map[string]any {
	suiteFilter, runFilter := windowTestQueryFilter(query, "checkSuites("), windowTestQueryFilter(query, "checkRuns(")
	nodes := []any{}
	for _, node := range check["nodes"].([]any) {
		commit := node.(map[string]any)["commit"].(map[string]any)
		suites := commit["checkSuites"].(map[string]any)
		kept := []any{}
		for _, s := range suites["nodes"].([]any) {
			suite := s.(map[string]any)
			app := suite["app"].(map[string]any)["databaseId"]
			if suite["filterIgnored"] != true && (suiteFilter.app && app != suiteFilter.appID || suiteFilter.named && suite["suiteName"] != suiteFilter.name) {
				continue
			}
			runs := suite["checkRuns"].(map[string]any)
			answeredRuns := []any{}
			for _, r := range runs["nodes"].([]any) {
				run := maps.Clone(r.(map[string]any))
				if run["filterIgnored"] != true && runFilter.named && run["name"] != runFilter.name {
					continue
				}
				delete(run, "filterIgnored")
				answeredRuns = append(answeredRuns, run)
			}
			answered := maps.Clone(suite)
			delete(answered, "suiteName")
			delete(answered, "filterIgnored")
			answered["checkRuns"] = map[string]any{"pageInfo": runs["pageInfo"], "nodes": answeredRuns}
			kept = append(kept, answered)
		}
		nodes = append(nodes, map[string]any{"commit": map[string]any{"oid": commit["oid"],
			"checkSuites": map[string]any{"pageInfo": suites["pageInfo"], "nodes": kept}}})
	}
	return map[string]any{"nodes": nodes}
}

type windowTestFilter struct {
	appID int64
	app   bool
	name  string
	named bool
}

var (
	windowTestAppIDArgument = regexp.MustCompile(`appId:(\d+)`)
	windowTestNameArgument  = regexp.MustCompile(`checkName:("(?:[^"\\]|\\.)*")`)
)

func windowTestQueryFilter(query, field string) windowTestFilter {
	var f windowTestFilter
	_, arguments, found := strings.Cut(query, field)
	if !found {
		return f
	}
	arguments, _, _ = strings.Cut(arguments, ")")
	if m := windowTestAppIDArgument.FindStringSubmatch(arguments); m != nil {
		id, err := strconv.ParseInt(m[1], 10, 64)
		f.appID, f.app = id, err == nil
	}
	if m := windowTestNameArgument.FindStringSubmatch(arguments); m != nil {
		f.named = json.Unmarshal([]byte(m[1]), &f.name) == nil
	}
	return f
}

func newApprovalCheckReconcile(t *testing.T) (*WindowReconcile, *windowTestGitHub) {
	t.Helper()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	configureWindowApprovalCheck(t, r, fake)
	return r, fake
}

func configureWindowApprovalCheck(t *testing.T, r *WindowReconcile, fake *windowTestGitHub) {
	t.Helper()
	r.WithApprovalCheck(windowTestApprovalCheck)
	cieventstest.ActivateLongAgo(t, r.pool)
	fake.app.handle("GET /repos/acme/widgets/rules/branches/main", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{
			map[string]any{"type": "required_status_checks", "parameters": map[string]any{"required_status_checks": []any{
				map[string]any{"context": "ci-ok"}, map[string]any{"context": windowTestApprovalCheck.Name}}}},
			map[string]any{"type": "code_scanning", "parameters": map[string]any{"code_scanning_tools": []any{map[string]any{"tool": "CodeQL"}}}},
		})
	})
}

func approvalCheckPull(t *testing.T, r *WindowReconcile, number int) (mergewindow.Snapshot, mergewindow.PullRequest) {
	t.Helper()
	s, err := windowAttributor().WithApprovalCheck(windowTestApprovalCheck).LoadWindowSnapshot(t.Context(), r.pool, "acme/widgets", time.Now())
	if err != nil {
		t.Fatalf("load the window's snapshot: %v", err)
	}
	for _, p := range s.PullRequests {
		if p.Number == number {
			return s, p
		}
	}
	t.Fatalf("the snapshot holds no #%d: %+v", number, s.PullRequests)
	return s, mergewindow.PullRequest{}
}

func requireApprovalCheck(t *testing.T, step string, r *WindowReconcile, number int, want *mergewindow.ApprovalCheckRun, readiness mergewindow.Readiness) {
	t.Helper()
	s, p := approvalCheckPull(t, r, number)
	got := p.ApprovalCheck
	same := got == nil && want == nil || got != nil && want != nil && got.Head == want.Head && got.AppID == want.AppID &&
		got.ID == want.ID && got.Conclusion == want.Conclusion && got.CompletedAt.Equal(want.CompletedAt)
	if !same {
		t.Fatalf("%s: #%d's approval check = %+v, want %+v", step, number, got, want)
	}
	ready := mergewindow.Ready(p, s.RequiredChecks, s.ApprovalCheck)
	if ready.Ready != readiness.Ready || ready.Basis != readiness.Basis || ready.Reason != readiness.Reason ||
		ready.Unread != readiness.Unread || !ready.Since.Equal(readiness.Since) {
		t.Fatalf("%s: #%d is %+v in check mode, want %+v", step, number, ready, readiness)
	}
}

var approvalCheckWindow = CIWindow{Repos: []string{"acme/widgets"}, ApprovalCheck: windowTestApprovalCheck}

func approvalRecord(generation uint64, run int64, conclusion string) cievents.Head {
	held := cievidence.CheckRun{ID: run, Name: windowTestApprovalCheck.Name, AppID: windowTestApprovalCheck.AppID, CheckSuiteID: 3,
		Status: cievidence.RunInProgress}
	if conclusion != "" {
		held.Status, held.Conclusion = cievidence.RunCompleted, cievidence.Conclusion(conclusion)
	}
	record := windowGreenRecord
	record.Generation, record.Runs = generation, append(slices.Clone(windowGreenRecord.Runs), held)
	return record
}

func recordApprovalView(t *testing.T, ctx context.Context, pool *store.Pool, number int, head string, run int64, conclusion string) {
	t.Helper()
	record := &windowTestCI{head: approvalRecord(uint64(run), run, conclusion), present: true}
	if err := approvalCheckWindow.RecordHead(ctx, pool, record, "acme/widgets", head); err != nil {
		t.Fatalf("record the window's view of #%d at %s with run %d: %v", number, head, run, err)
	}
}

const windowLaneEpoch = 1

const windowLaneFloor = 100000

func windowLanePosition(t *testing.T, ctx context.Context, pool *store.Pool) uint64 {
	t.Helper()
	var seq int64
	if err := pool.QueryRow(ctx, `select greatest(coalesce(max(stream_seq), 0), $1::bigint) from ci_check_runs`, windowLaneFloor).Scan(&seq); err != nil {
		t.Fatalf("read the CI record's newest position: %v", err)
	}
	return uint64(seq)
}

func applyWindowLane(t *testing.T, ctx context.Context, pool *store.Pool, window CIWindow, repo, head string, after uint64, messages ...contracts.Envelope) {
	t.Helper()
	raws := make([]cievents.Raw, 0, len(messages))
	for i, message := range messages {
		data, err := json.Marshal(message)
		if err != nil {
			t.Fatal(err)
		}
		raws = append(raws, cievents.Raw{Subject: message.Topic, Data: data, StreamEpoch: windowLaneEpoch, StreamSeq: after + 1 + uint64(i),
			PublishedAt: time.Now().UTC()})
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	results, err := cievents.ApplyBatch(ctx, tx, cievents.Default(), raws)
	if err != nil {
		t.Fatalf("apply the batch: %v", err)
	}
	var applied []cievents.Applied
	for i, result := range results {
		if result.Err != nil || result.Parked != "" || result.Refused != "" {
			t.Fatalf("the record did not apply message %d (%s): parked %q, refused %q: %v", i, messages[i].PayloadSummary, result.Parked,
				result.Refused, result.Err)
		}
		applied = append(applied, result.Applied...)
	}
	if err := cievents.MarkOwed(ctx, tx, applied); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := window.RecordHead(ctx, pool, cievents.StoreReader{Queryer: pool}, repo, head); err != nil {
		t.Fatalf("record the window's view of %s at %s: %v", repo, head, err)
	}
}

func answerCommittedRecord(t *testing.T, ctx context.Context, r *WindowReconcile, head string) {
	t.Helper()
	record, err := cievents.StoreReader{Queryer: r.pool}.Read(ctx, "acme/widgets", head)
	if err != nil {
		t.Fatalf("read the CI record of %s: %v", head, err)
	}
	r.ci.(*windowTestCI).set(record, true, nil)
}

func deliverApprovalRun(t *testing.T, r *WindowReconcile, number int, head string, run, app int64, conclusion string) {
	t.Helper()
	ctx := t.Context()
	after := windowLanePosition(t, ctx, r.pool)
	var messages []contracts.Envelope
	delivery := func() string { return fmt.Sprintf("delivery-%d", after+1+uint64(len(messages))) }
	for _, lane := range []windowLaneRun{
		{name: "ci-ok", id: int64(number)*1000 + 1, app: 15368, conclusion: "success"},
		{name: "CodeQL", id: int64(number)*1000 + 2, app: 15368, conclusion: "success"},
		{name: windowTestApprovalCheck.Name, id: run, app: app, conclusion: conclusion},
	} {
		lane.repo, lane.sha, lane.status = "acme/widgets", head, "completed"
		if lane.conclusion == "" {
			lane.status = "in_progress"
		}
		messages = append(messages, windowLaneEnvelope(t, lane, delivery()))
		suite, slug, suiteConclusion := lane.id+100000, "github-actions", "success"
		if lane.app != 15368 {
			slug, suiteConclusion = fmt.Sprintf("app-%d", lane.app), lane.conclusion
		}
		messages = append(messages, ciEnvelope(contracts.GithubCheckSuite, delivery(), fmt.Sprintf(`{"action":"completed","check_suite":{"id":%d,`+
			`"head_sha":%q,"head_branch":"feature-%d","status":"completed","conclusion":%q,"latest_check_runs_count":1,`+
			`"created_at":"2026-01-01T00:05:00Z","updated_at":"2026-01-01T00:20:00Z","app":{"id":%d,"slug":%q},"pull_requests":[{"number":%d}]},`+
			`"repository":{"id":%d,"full_name":"acme/widgets"}}`, suite, head, number, suiteConclusion, lane.app, slug, number, windowLaneRepoIDs["acme/widgets"])))
		if lane.app != 15368 {
			continue
		}
		messages = append(messages, ciEnvelope(contracts.GithubWorkflowRun, delivery(), fmt.Sprintf(`{"action":"completed","workflow_run":{"id":%d,`+
			`"run_attempt":1,"check_suite_id":%d,"head_sha":%q,"path":".github/workflows/%s.yaml","event":"pull_request",`+
			`"head_branch":"feature-%d","status":"completed","conclusion":"success","run_started_at":"2026-01-01T00:10:00Z",`+
			`"updated_at":"2026-01-01T00:20:00Z"},"repository":{"id":%d,"full_name":"acme/widgets","default_branch":"main"}}`,
			lane.id+900000, suite, head, strings.ToLower(lane.name), number, windowLaneRepoIDs["acme/widgets"])))
	}
	applyWindowLane(t, ctx, r.pool, approvalCheckWindow, "acme/widgets", head, after, messages...)
	answerCommittedRecord(t, ctx, r, head)
}

func settleApprovalRun(t *testing.T, r *WindowReconcile, head string, run, app int64, conclusion string) {
	t.Helper()
	ctx := t.Context()
	after := windowLanePosition(t, ctx, r.pool)
	delivered := windowLaneEnvelope(t, windowLaneRun{repo: "acme/widgets", sha: head, name: windowTestApprovalCheck.Name, id: run, app: app,
		status: "completed", conclusion: conclusion}, "the run object")
	var body struct {
		CheckRun json.RawMessage `json:"check_run"`
	}
	if err := json.Unmarshal([]byte(delivered.Payload), &body); err != nil {
		t.Fatal(err)
	}
	answer := contracts.GithubCIRepairEnvelope(contracts.RepairInput{
		Kind: contracts.GithubCheckRun, Repo: "acme/widgets", ObjectID: run, Need: "1", HeadSHA: head, Reason: contracts.RepairOverdue,
		Boundary: after, BoundaryEpoch: windowLaneEpoch, ReadAt: time.Now().UTC(), Status: 200, Phase: contracts.RepairPhaseObject,
		Body: body.CheckRun,
	})
	applyWindowLane(t, ctx, r.pool, approvalCheckWindow, "acme/widgets", head, after, answer)
	answerCommittedRecord(t, ctx, r, head)
}

func TestWindowReadsTheApprovalCheckOfTheTrustedApp(t *testing.T) {
	t.Parallel()
	check := windowTestApprovalCheck
	noRun := mergewindow.Readiness{Reason: fmt.Sprintf("no run of the approval check %s by App %d at head-7", check.Name, check.AppID)}

	t.Run("the selection", func(t *testing.T) {
		t.Parallel()
		if got := NewWindowReconcile(nil, nil, nil, []string{"acme/widgets"}, nil).selection; got != windowPullSelection {
			t.Errorf("the selection with no approval check = %s, want windowPullSelection", got)
		}
		if got := NewWindowReconcile(nil, nil, nil, []string{"acme/widgets"}, nil).WithApprovalCheck(mergewindow.ApprovalCheck{}).selection; got != windowPullSelection {
			t.Errorf("the selection with an empty approval check = %s, want windowPullSelection", got)
		}
		odd := mergewindow.ApprovalCheck{Name: `legion "approval" \ check`, AppID: check.AppID}
		selection := NewWindowReconcile(nil, nil, nil, []string{"acme/widgets"}, nil).WithApprovalCheck(odd).selection
		if runs := windowTestQueryFilter(selection, "checkRuns("); !runs.named || runs.name != odd.Name {
			t.Errorf("the runs' filter of the selection with %q names %q, want that name as a GraphQL string: %s", odd.Name, runs.name, selection)
		}
	})

	for _, row := range []struct {
		name      string
		suite     map[string]any
		want      *mergewindow.ApprovalCheckRun
		readiness mergewindow.Readiness
	}{
		{
			name:  "the trusted App's success at the head counts",
			suite: approvalCheckSuite(check.AppID, "head-7", approvalCheckRun(701, "success"), namedCheckRun("lint", 799, "success")),
			want:  &mergewindow.ApprovalCheckRun{Head: "head-7", AppID: check.AppID, ID: 701, Conclusion: "success", CompletedAt: windowTestApprovalCompleted},
			readiness: mergewindow.Readiness{Ready: true, Basis: "approval check legion-approval passed at head-7",
				Since: windowTestApprovalCompleted},
		},
		{
			name:      "a run of another name the filter left in counts for nothing",
			suite:     approvalCheckSuite(check.AppID, "head-7", runIgnoringTheFilter(namedCheckRun(checknames.MergeWindowCheck, 799, "success"))),
			readiness: noRun,
		},
		{
			name:      "a run of another App the filter left in counts for nothing",
			suite:     approvalCheckSuiteIgnoringTheFilter(9999, "head-7", approvalCheckRun(702, "success")),
			readiness: noRun,
		},
		{
			name:      "a run at an older head counts for nothing",
			suite:     approvalCheckSuite(check.AppID, "head-6", approvalCheckRun(703, "success")),
			readiness: noRun,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, fake := newApprovalCheckReconcile(t)
			pull := windowTestPull(7, "main")
			pull["approvalCheck"] = approvalCheckAnswer("head-7", row.suite)
			fake.mu.Lock()
			fake.pulls = []map[string]any{pull}
			fake.mu.Unlock()
			if err := r.Pass(t.Context()); err != nil {
				t.Fatalf("Pass: %v", err)
			}
			requireApprovalCheck(t, "after the pass", r, 7, row.want, row.readiness)
		})
	}

	t.Run("a pull request whose only approval is the check", func(t *testing.T) {
		t.Parallel()
		r, fake := newApprovalCheckReconcile(t)
		ctx := t.Context()
		seedWindowHead(t, ctx, r.pool, "acme/widgets", 8, "main")
		recordWindowPayload(t, ctx, r.pool, map[string]any{"kind": "pr", "action": "opened", "number": "8", "head_sha": "head-8", "base_ref": "main", "draft": "false"})
		deliverApprovalRun(t, r, 8, "head-8", 801, check.AppID, "success")
		pull := windowTestPull(8, "main")
		pull["latestOpinionatedReviews"] = map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{}}
		pull["approvalCheck"] = approvalCheckAnswer("head-8", approvalCheckSuite(check.AppID, "head-8", approvalCheckRun(801, "success")))
		fake.mu.Lock()
		fake.pulls, fake.direct[8] = nil, pull
		fake.mu.Unlock()
		if err := r.Pass(ctx); err != nil {
			t.Fatalf("Pass: %v", err)
		}
		requireApprovalCheck(t, "after the pass", r, 8,
			&mergewindow.ApprovalCheckRun{Head: "head-8", AppID: check.AppID, ID: 801, Conclusion: "success", CompletedAt: windowTestApprovalCompleted},
			mergewindow.Readiness{Ready: true, Basis: "approval check legion-approval passed at head-8", Since: windowTestApprovalCompleted})
	})

	answer := func(run map[string]any) map[string]any {
		pull := windowTestPull(7, "main")
		pull["approvalCheck"] = approvalCheckAnswer("head-7", approvalCheckSuite(check.AppID, "head-7", run))
		return pull
	}
	passed := &mergewindow.ApprovalCheckRun{Head: "head-7", AppID: check.AppID, ID: 701, Conclusion: "success", CompletedAt: windowTestApprovalCompleted}
	ready := mergewindow.Readiness{Ready: true, Basis: "approval check legion-approval passed at head-7", Since: windowTestApprovalCompleted}
	unread := mergewindow.Readiness{Unread: "the approval check of #7 at head-7"}
	directReadsOf := func(fake *windowTestGitHub) int {
		fake.mu.Lock()
		defer fake.mu.Unlock()
		return fake.directReads
	}

	t.Run("a run of another App the head's checks named before the first read", func(t *testing.T) {
		t.Parallel()
		r, fake := newApprovalCheckReconcile(t)
		ctx := t.Context()
		deliverApprovalRun(t, r, 7, "head-7", 702, 9999, "success")
		fake.mu.Lock()
		fake.pulls = []map[string]any{answer(approvalCheckRun(701, "success"))}
		fake.mu.Unlock()
		if err := r.Pass(ctx); err != nil {
			t.Fatalf("Pass: %v", err)
		}
		requireApprovalCheck(t, "after the pass", r, 7, passed, ready)
	})

	t.Run("a settlement asks one direct read of each new run", func(t *testing.T) {
		t.Parallel()
		r, fake := newApprovalCheckReconcile(t)
		ctx := t.Context()
		fake.mu.Lock()
		fake.pulls = []map[string]any{answer(approvalCheckRun(701, ""))}
		fake.mu.Unlock()
		if err := r.Pass(ctx); err != nil {
			t.Fatalf("Pass: %v", err)
		}
		requireApprovalCheck(t, "while run 701 is in progress", r, 7, &mergewindow.ApprovalCheckRun{Head: "head-7", AppID: check.AppID, ID: 701},
			mergewindow.Readiness{Reason: "the approval check legion-approval is still running at head-7"})

		done := answer(approvalCheckRun(701, "success"))
		fake.mu.Lock()
		fake.pulls, fake.direct[7] = []map[string]any{done}, done
		fake.mu.Unlock()
		record := func(run, app int64) int {
			t.Helper()
			before := directReadsOf(fake)
			deliverApprovalRun(t, r, 7, "head-7", run, app, "success")
			return before
		}
		refresh := func(step string, before, reads int) {
			t.Helper()
			if err := r.Refresh(ctx); err != nil {
				t.Fatalf("%s: Refresh: %v", step, err)
			}
			if got := directReadsOf(fake) - before; got != reads {
				t.Fatalf("%s: the refresh read #7 directly %d times, want %d", step, got, reads)
			}
		}
		before := record(701, check.AppID)
		requireApprovalCheck(t, "after run 701's delivery, before the read", r, 7, nil, unread)
		refresh("run 701 is delivered completed", before, 1)
		requireApprovalCheck(t, "after run 701's delivery", r, 7, passed, ready)
		refresh("run 701 is delivered again", record(701, check.AppID), 0)
		refresh("run 702, another App's, is delivered", record(702, 9999), 1)
		requireApprovalCheck(t, "after run 702's delivery", r, 7, passed, ready)
		refresh("run 702 is delivered again", record(702, 9999), 0)
	})

	t.Run("the completion of a run two reads stored running asks a read", func(t *testing.T) {
		t.Parallel()
		r, fake := newApprovalCheckReconcile(t)
		ctx := t.Context()
		ci := r.ci.(*windowTestCI)
		ci.set(approvalRecord(2, 701, ""), true, nil)
		fake.mu.Lock()
		fake.pulls = []map[string]any{answer(approvalCheckRun(701, ""))}
		fake.mu.Unlock()
		running := &mergewindow.ApprovalCheckRun{Head: "head-7", AppID: check.AppID, ID: 701}
		stillRunning := mergewindow.Readiness{Reason: "the approval check legion-approval is still running at head-7"}
		for _, step := range []string{"the first pass", "the second pass"} {
			if err := r.Pass(ctx); err != nil {
				t.Fatalf("%s: Pass: %v", step, err)
			}
			requireApprovalCheck(t, "after "+step, r, 7, running, stillRunning)
		}

		done := answer(approvalCheckRun(701, "success"))
		fake.mu.Lock()
		fake.pulls, fake.direct[7] = []map[string]any{done}, done
		fake.mu.Unlock()
		before := directReadsOf(fake)
		deliverApprovalRun(t, r, 7, "head-7", 701, check.AppID, "success")
		if err := r.Refresh(ctx); err != nil {
			t.Fatalf("Refresh: %v", err)
		}
		if got := directReadsOf(fake) - before; got != 1 {
			t.Fatalf("the refresh after run 701's completion read #7 directly %d times, want once", got)
		}
		requireApprovalCheck(t, "after run 701's completion", r, 7, passed, ready)
	})

	t.Run("another App's newer run of the check's name hides the trusted App's change until the next complete pass", func(t *testing.T) {
		t.Parallel()
		r, fake := newApprovalCheckReconcile(t)
		ctx := t.Context()
		succeeded := answer(approvalCheckRun(701, "success"))
		fake.mu.Lock()
		fake.pulls, fake.direct[7] = []map[string]any{succeeded}, succeeded
		fake.mu.Unlock()
		if err := r.Pass(ctx); err != nil {
			t.Fatalf("Pass: %v", err)
		}
		requireApprovalCheck(t, "after the read of run 701", r, 7, passed, ready)

		before := directReadsOf(fake)
		deliverApprovalRun(t, r, 7, "head-7", 705, 9999, "success")
		if err := r.Refresh(ctx); err != nil {
			t.Fatalf("the refresh after run 705's delivery: %v", err)
		}
		if got := directReadsOf(fake) - before; got != 1 {
			t.Fatalf("the refresh after run 705's delivery read #7 directly %d times, want once", got)
		}
		requireApprovalCheck(t, "after the read of run 705", r, 7, passed, ready)

		deliverApprovalRun(t, r, 7, "head-7", 701, check.AppID, "failure")
		failed := answer(approvalCheckRun(701, "failure"))
		fake.mu.Lock()
		fake.pulls, fake.direct[7] = []map[string]any{failed}, failed
		fake.mu.Unlock()
		before = directReadsOf(fake)
		if err := r.Refresh(ctx); err != nil {
			t.Fatalf("the refresh after run 701's change: %v", err)
		}
		if got := directReadsOf(fake) - before; got != 0 {
			t.Fatalf("the refresh after run 701's change read #7 directly %d times, want none", got)
		}
		requireApprovalCheck(t, "after run 701's change, before the complete pass", r, 7, passed, ready)

		if err := r.Pass(ctx); err != nil {
			t.Fatalf("the next complete pass: %v", err)
		}
		requireApprovalCheck(t, "after the next complete pass", r, 7,
			&mergewindow.ApprovalCheckRun{Head: "head-7", AppID: check.AppID, ID: 701, Conclusion: "failure", CompletedAt: windowTestApprovalCompleted},
			mergewindow.Readiness{Reason: "the approval check legion-approval concluded failure at head-7"})
	})

	t.Run("where the check is the only approval, another App's newer run hides the trusted App's change until the next complete pass", func(t *testing.T) {
		t.Parallel()
		r, fake := newApprovalCheckReconcile(t)
		ctx := t.Context()
		seedWindowHead(t, ctx, r.pool, "acme/widgets", 8, "main")
		recordWindowPayload(t, ctx, r.pool, map[string]any{"kind": "pr", "action": "opened", "number": "8", "head_sha": "head-8", "base_ref": "main", "draft": "false"})
		deliverApprovalRun(t, r, 8, "head-8", 801, check.AppID, "success")
		only := func(conclusion string) map[string]any {
			pull := windowTestPull(8, "main")
			pull["latestOpinionatedReviews"] = map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{}}
			pull["approvalCheck"] = approvalCheckAnswer("head-8", approvalCheckSuite(check.AppID, "head-8", approvalCheckRun(801, conclusion)))
			return pull
		}
		passed8 := &mergewindow.ApprovalCheckRun{Head: "head-8", AppID: check.AppID, ID: 801, Conclusion: "success", CompletedAt: windowTestApprovalCompleted}
		ready8 := mergewindow.Readiness{Ready: true, Basis: "approval check legion-approval passed at head-8", Since: windowTestApprovalCompleted}
		fake.mu.Lock()
		fake.pulls, fake.direct[8] = nil, only("success")
		fake.mu.Unlock()
		if err := r.Pass(ctx); err != nil {
			t.Fatalf("Pass: %v", err)
		}
		requireApprovalCheck(t, "after the read of run 801", r, 8, passed8, ready8)

		before := directReadsOf(fake)
		deliverApprovalRun(t, r, 8, "head-8", 805, 9999, "success")
		if err := r.Refresh(ctx); err != nil {
			t.Fatalf("the refresh after run 805's delivery: %v", err)
		}
		if got := directReadsOf(fake) - before; got != 1 {
			t.Fatalf("the refresh after run 805's delivery read #8 directly %d times, want once", got)
		}
		requireApprovalCheck(t, "after the read of run 805", r, 8, passed8, ready8)

		deliverApprovalRun(t, r, 8, "head-8", 801, check.AppID, "failure")
		fake.mu.Lock()
		fake.direct[8] = only("failure")
		fake.mu.Unlock()
		before = directReadsOf(fake)
		if err := r.Refresh(ctx); err != nil {
			t.Fatalf("the refresh after run 801's change: %v", err)
		}
		if got := directReadsOf(fake) - before; got != 0 {
			t.Fatalf("the refresh after run 801's change read #8 directly %d times, want none", got)
		}
		requireApprovalCheck(t, "after run 801's change, before the complete pass", r, 8, passed8, ready8)

		before = directReadsOf(fake)
		if err := r.Pass(ctx); err != nil {
			t.Fatalf("the next complete pass: %v", err)
		}
		if got := directReadsOf(fake) - before; got != 1 {
			t.Fatalf("the next complete pass read #8 directly %d times, want once", got)
		}
		requireApprovalCheck(t, "after the next complete pass", r, 8,
			&mergewindow.ApprovalCheckRun{Head: "head-8", AppID: check.AppID, ID: 801, Conclusion: "failure", CompletedAt: windowTestApprovalCompleted},
			mergewindow.Readiness{Reason: "the approval check legion-approval concluded failure at head-8"})
	})

	t.Run("a newer run of the trusted App at the same head", func(t *testing.T) {
		t.Parallel()
		r, fake := newApprovalCheckReconcile(t)
		ctx := t.Context()
		fake.mu.Lock()
		fake.pulls = []map[string]any{answer(approvalCheckRun(701, "success"))}
		fake.mu.Unlock()
		if err := r.Pass(ctx); err != nil {
			t.Fatalf("Pass: %v", err)
		}
		requireApprovalCheck(t, "after the read of run 701", r, 7, passed, ready)

		failed := answer(approvalCheckRun(702, "failure"))
		deliverApprovalRun(t, r, 7, "head-7", 702, check.AppID, "failure")
		requireApprovalCheck(t, "after run 702's delivery, before any read", r, 7, nil, unread)

		fake.mu.Lock()
		fake.pulls, fake.direct[7], fake.directRefused = []map[string]any{failed}, failed, true
		fake.mu.Unlock()
		before := directReadsOf(fake)
		if err := r.Refresh(ctx); err == nil {
			t.Fatal("a refresh whose direct read GitHub refused returned no error")
		}
		if got := directReadsOf(fake) - before; got != 1 {
			t.Fatalf("the refresh read #7 directly %d times, want once", got)
		}
		requireApprovalCheck(t, "after the refused refresh", r, 7, nil, unread)
		var asked *time.Time
		if err := r.pool.QueryRow(ctx, `select approval_check_asked_at from pull_request_window_facts where repo = 'acme/widgets' and number = 7`).Scan(&asked); err != nil {
			t.Fatal(err)
		}
		if asked != nil {
			t.Fatalf("the refused refresh left the ask of #7 due, asked at %s: want it ended", asked)
		}
		before = directReadsOf(fake)
		if err := r.Refresh(ctx); err != nil {
			t.Fatalf("the second refresh: %v", err)
		}
		if got := directReadsOf(fake) - before; got != 0 {
			t.Fatalf("the second refresh read #7 directly %d times, want none: the complete pass reads it", got)
		}
		requireApprovalCheck(t, "after the second refresh", r, 7, nil, unread)

		fake.mu.Lock()
		fake.directRefused = false
		fake.mu.Unlock()
		if err := r.Pass(ctx); err != nil {
			t.Fatalf("Pass: %v", err)
		}
		requireApprovalCheck(t, "after the read of run 702", r, 7,
			&mergewindow.ApprovalCheckRun{Head: "head-7", AppID: check.AppID, ID: 702, Conclusion: "failure", CompletedAt: windowTestApprovalCompleted},
			mergewindow.Readiness{Reason: "the approval check legion-approval concluded failure at head-7"})
	})

	t.Run("the trusted App's run changes its conclusion at the same head", func(t *testing.T) {
		t.Parallel()
		r, fake := newApprovalCheckReconcile(t)
		ctx := t.Context()
		seedWindowHead(t, ctx, r.pool, "acme/widgets", 8, "main")
		recordWindowPayload(t, ctx, r.pool, map[string]any{"kind": "pr", "action": "opened", "number": "8", "head_sha": "head-8", "base_ref": "main", "draft": "false"})
		deliverApprovalRun(t, r, 8, "head-8", 801, check.AppID, "success")
		answer := func(conclusion string) map[string]any {
			pull := windowTestPull(8, "main")
			pull["latestOpinionatedReviews"] = map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{}}
			pull["approvalCheck"] = approvalCheckAnswer("head-8", approvalCheckSuite(check.AppID, "head-8", approvalCheckRun(801, conclusion)))
			return pull
		}
		fake.mu.Lock()
		fake.pulls, fake.direct[8] = nil, answer("success")
		fake.mu.Unlock()
		if err := r.Pass(ctx); err != nil {
			t.Fatalf("Pass: %v", err)
		}
		requireApprovalCheck(t, "after the read of run 801's success", r, 8,
			&mergewindow.ApprovalCheckRun{Head: "head-8", AppID: check.AppID, ID: 801, Conclusion: "success", CompletedAt: windowTestApprovalCompleted},
			mergewindow.Readiness{Ready: true, Basis: "approval check legion-approval passed at head-8", Since: windowTestApprovalCompleted})

		fake.mu.Lock()
		fake.direct[8] = answer("failure")
		fake.mu.Unlock()
		deliverApprovalRun(t, r, 8, "head-8", 801, check.AppID, "failure")
		settleApprovalRun(t, r, "head-8", 801, check.AppID, "failure")
		snapshot, p := approvalCheckPull(t, r, 8)
		if ready := mergewindow.Ready(p, snapshot.RequiredChecks, snapshot.ApprovalCheck); ready.Ready {
			t.Fatalf("after the read of run 801 settled its failure, before any read of the window: #8 is %+v, ready on the success its run no longer holds", ready)
		}
		if err := r.Refresh(ctx); err != nil {
			t.Fatalf("Refresh: %v", err)
		}
		if err := r.Pass(ctx); err != nil {
			t.Fatalf("Pass: %v", err)
		}
		requireApprovalCheck(t, "after the complete pass", r, 8,
			&mergewindow.ApprovalCheckRun{Head: "head-8", AppID: check.AppID, ID: 801, Conclusion: "failure", CompletedAt: windowTestApprovalCompleted},
			mergewindow.Readiness{Reason: "the approval check legion-approval concluded failure at head-8"})
	})

	t.Run("review mode reads none of it", func(t *testing.T) {
		t.Parallel()
		r, fake := newApprovalCheckReconcile(t)
		ctx := t.Context()
		pull := windowTestPull(7, "main")
		pull["approvalCheck"] = approvalCheckAnswer("head-7", approvalCheckSuite(check.AppID, "head-7", approvalCheckRun(701, "success")))
		fake.mu.Lock()
		fake.pulls = []map[string]any{pull}
		fake.mu.Unlock()
		if err := r.Pass(ctx); err != nil {
			t.Fatalf("Pass: %v", err)
		}
		if _, err := r.pool.Exec(ctx, `update merge_window_repositories set required_checks = '{CodeQL,ci-ok}' where repo = 'acme/widgets'`); err != nil {
			t.Fatal(err)
		}
		if _, err := r.pool.Exec(ctx, `update pull_request_window_facts set unread = array_append(unread, $1) where repo = 'acme/widgets' and number = 7`,
			mergewindow.UnreadApprovalCheck); err != nil {
			t.Fatal(err)
		}
		without, err := windowAttributor().LoadWindowSnapshot(ctx, r.pool, "acme/widgets", windowSnapshotNow(t, ctx, r.pool))
		if err != nil {
			t.Fatal(err)
		}
		with, err := windowAttributor().WithApprovalCheck(check).LoadWindowSnapshot(ctx, r.pool, "acme/widgets", windowSnapshotNow(t, ctx, r.pool))
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(with.PullRequests, without.PullRequests) || len(with.PullRequests) != 1 {
			t.Fatalf("review mode with an approval check holds %+v, want what it holds with none, %+v", with.PullRequests, without.PullRequests)
		}
		requireVerdicts(t, "review mode with an approval check", windowVerdictsBy(t, ctx, r.pool, windowAttributor().WithApprovalCheck(check)),
			windowVerdictsBy(t, ctx, r.pool, windowAttributor()))
	})
}

func TestAnUnresolvedApprovalCheckRunReadsUnread(t *testing.T) {
	t.Parallel()
	check := windowTestApprovalCheck
	r, fake := newApprovalCheckReconcile(t)
	ctx := t.Context()
	seedWindowHead(t, ctx, r.pool, "acme/widgets", 8, "main")
	recordWindowPayload(t, ctx, r.pool, map[string]any{"kind": "pr", "action": "opened", "number": "8", "head_sha": "head-8", "base_ref": "main", "draft": "false"})
	deliverApprovalRun(t, r, 8, "head-8", 801, check.AppID, "success")
	pull := windowTestPull(8, "main")
	pull["latestOpinionatedReviews"] = map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{}}
	pull["approvalCheck"] = approvalCheckAnswer("head-8", approvalCheckSuite(check.AppID, "head-8", approvalCheckRun(801, "success")))
	fake.mu.Lock()
	fake.pulls, fake.direct[8] = nil, pull
	fake.mu.Unlock()
	if err := r.Pass(ctx); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	stored := &mergewindow.ApprovalCheckRun{Head: "head-8", AppID: check.AppID, ID: 801, Conclusion: "success", CompletedAt: windowTestApprovalCompleted}
	ready := mergewindow.Readiness{Ready: true, Basis: "approval check legion-approval passed at head-8", Since: windowTestApprovalCompleted}
	requireApprovalCheck(t, "after the read of run 801's success", r, 8, stored, ready)

	deliverApprovalRun(t, r, 8, "head-8", 801, check.AppID, "failure")
	requireApprovalCheck(t, "after run 801's failure, unresolved", r, 8, nil, mergewindow.Readiness{Unread: "the approval check of #8 at head-8"})

	settleApprovalRun(t, r, "head-8", 801, check.AppID, "success")
	requireApprovalCheck(t, "after a read settled run 801 as a success", r, 8, stored, ready)
}
