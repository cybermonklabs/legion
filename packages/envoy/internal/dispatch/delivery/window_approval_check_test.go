package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/cievidence"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cievents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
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

func approvalCheckRun(id int64, conclusion string) map[string]any {
	return namedCheckRun(windowTestApprovalCheck.Name, id, conclusion)
}

func namedCheckRun(name string, id int64, conclusion string) map[string]any {
	if conclusion == "" {
		return map[string]any{"name": name, "databaseId": id, "status": "IN_PROGRESS", "conclusion": nil, "completedAt": nil}
	}
	return map[string]any{"name": name, "databaseId": id, "status": "COMPLETED", "conclusion": strings.ToUpper(conclusion),
		"completedAt": windowTestApprovalCompleted.Format(time.RFC3339)}
}

func windowApprovalCheckNodes(query, field string, nodes []any) []any {
	filter := windowTestQueryFilter(query, field+"(")
	return slices.DeleteFunc(slices.Clone(nodes), func(node any) bool {
		record, _ := node.(map[string]any)
		if record == nil || record["filterIgnored"] == true {
			return false
		}
		if field == "checkSuites" {
			app, _ := record["app"].(map[string]any)
			return filter.app && app["databaseId"] != filter.appID || filter.named && record["suiteName"] != filter.name
		}
		return filter.named && record["name"] != filter.name
	})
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
		raws = append(raws, cievents.Raw{Stream: ciStreamOf(message.Topic), Subject: message.Topic, Data: data, StreamEpoch: windowLaneEpoch, StreamSeq: after + 1 + uint64(i),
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

// The trusted App's run of the approval check held Unresolved reads unread, never the pass a read
// stored: after a complete pass stored run 801's success at #8's head, the App's delivery of 801 as
// a failure leaves the record two completed states of the run that differ (cievidence.CompareRun),
// so the window reads the approval check as unread and does not admit #8; once a read of the run
// settles it as a success, the stored success counts again. #8's only approval is the check, so
// no read of the window comes between. Mutant: the run's last stored conclusion read as the
// approval, the unread rule of windowApprovalCheck removed (#8 admitted on the success; fails).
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
	pull["commits"] = approvalCheckAnswer("head-8", approvalCheckSuite(check.AppID, "head-8", approvalCheckRun(801, "success")))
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
