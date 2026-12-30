package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/logtest"
)

const (
	carryEarlier = "approved-7"
	carryToken   = "contents-token"
	// carryBaseMerges is the worker's answer for a head that adds only merges of the base.
	carryBaseMerges = `"forward_merge_only":true,"base_merges_only":true,"conflict_merges":[]`
	// carryResolved is its answer for a merge of the base that resolved a conflict by hand and
	// only combines both sides.
	carryResolved = `"forward_merge_only":false,"base_merges_only":true,"conflict_merges":["resolution"]`
	// carryOwnCommit is its answer for a head that adds a commit of the pull request's own.
	carryOwnCommit = `"forward_merge_only":false,"base_merges_only":false,"conflict_merges":[]`
)

// carryWorker answers each forward-merge pair with fields, the JSON of an answer less its pair,
// or fails the whole call with err. With late, it answers each pair with that error and the call
// with none, as the worker answers a pair it did not finish by the request's deadline
// (conflicts.LateAnswerPrefix). With answerTo, each answer names that commit as its pair's To in
// place of the head asked. With clock, each call moves clock on by took.
type carryWorker struct {
	mu       sync.Mutex
	fields   string
	err      error
	late     string
	answerTo string
	clock    *clocktest.Fake
	took     time.Duration
	requests []conflicts.ForwardMergeRequest
}

func (w *carryWorker) ForwardMerges(_ context.Context, req conflicts.ForwardMergeRequest) (conflicts.ForwardMergeResponse, error) {
	if w.clock != nil {
		w.clock.Advance(w.took)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.requests = append(w.requests, req)
	res := conflicts.ForwardMergeResponse{}
	for _, pair := range req.Pairs {
		if w.answerTo != "" {
			pair.To = w.answerTo
		}
		var answer conflicts.ForwardMergeAnswer
		switch {
		case w.err != nil:
			answer = conflicts.ForwardMergeAnswer{Pair: pair, Error: w.err.Error()}
		case w.late != "":
			answer = conflicts.ForwardMergeAnswer{Pair: pair, Error: w.late}
		default:
			raw, err := json.Marshal(pair)
			if err == nil {
				err = json.Unmarshal([]byte(`{"pair":`+string(raw)+`,`+w.fields+`}`), &answer)
			}
			if err != nil {
				return res, err
			}
		}
		res.Answers = append(res.Answers, answer)
	}
	return res, w.err
}

func (w *carryWorker) asked() []conflicts.ForwardMergeRequest {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]conflicts.ForwardMergeRequest(nil), w.requests...)
}

func carryTokens(err error) ContentsTokenSource {
	return func(_ context.Context, owner, repo string) (string, time.Time, error) {
		if err != nil {
			return "", time.Time{}, err
		}
		if owner != "acme" || repo != "widgets" {
			return "", time.Time{}, errors.New("a contents token of another repository: " + owner + "/" + repo)
		}
		return carryToken, time.Now().Add(time.Hour), nil
	}
}

func carryReview(id int, login, commit string) map[string]any {
	return map[string]any{"databaseId": id, "state": "APPROVED", "submittedAt": "2026-09-03T12:00:00Z",
		"author": map[string]any{"login": login}, "commit": map[string]any{"oid": commit}}
}

func carryReviewRule(lastPush, codeOwners bool) []any {
	return []any{map[string]any{"ruleset_id": 71, "type": "pull_request", "parameters": map[string]any{
		"required_approving_review_count": 1, "require_last_push_approval": lastPush, "require_code_owner_review": codeOwners}}}
}

// TestGitHubReadinessCarriesAnApprovalAcrossMergesOfTheBase holds the readiness read to the
// rulings recorded at dispatch://INFRA-4843 and dispatch://INFRA-3570: an approval at an earlier
// commit counts at the head where the head adds only merges of the base, a hand-resolved conflict
// included, and the read fails closed where it cannot learn that.
func TestGitHubReadinessCarriesAnApprovalAcrossMergesOfTheBase(t *testing.T) {
	t.Parallel()
	earlierOnly := []any{carryReview(701, "alice", carryEarlier)}
	withCurrent := []any{carryReview(701, "alice", carryEarlier), carryReview(702, "bob", "head-7")}
	noCommit := []any{map[string]any{"databaseId": 701, "state": "APPROVED", "submittedAt": "2026-09-03T12:00:00Z",
		"author": map[string]any{"login": "alice"}, "commit": nil}}
	for _, row := range []struct {
		name      string
		reviews   []any
		fields    string
		workerErr error
		answerTo  string
		tokenErr  error
		noCarry   bool
		lastPush  bool
		approvals int
		current   bool
		asked     bool
	}{
		{name: "a clean merge of the base carries the approval", reviews: earlierOnly, fields: carryBaseMerges,
			approvals: 1, current: true, asked: true},
		{name: "a merge of the base that resolved a conflict carries the approval", reviews: earlierOnly, fields: carryResolved,
			approvals: 1, current: true, asked: true},
		{name: "a commit of the pull request's own carries nothing", reviews: earlierOnly, fields: carryOwnCommit, asked: true},
		{name: "an older worker's clean merge carries the approval", reviews: earlierOnly, fields: `"forward_merge_only":true,"conflict_merges":[]`,
			approvals: 1, current: true, asked: true},
		{name: "an older worker's no carries nothing", reviews: earlierOnly, fields: `"forward_merge_only":false,"conflict_merges":["resolution"]`, asked: true},
		{name: "an answer that holds an error carries nothing", reviews: earlierOnly,
			fields: `"forward_merge_only":false,"base_merges_only":true,"error":"the fetch of the pair's commits failed"`, asked: true},
		{name: "an answer with no conflict_merges list carries nothing", reviews: earlierOnly,
			fields: `"forward_merge_only":true,"base_merges_only":true`, asked: true},
		{name: "an answer for another pair carries nothing", reviews: earlierOnly, fields: carryBaseMerges, answerTo: "head-6", asked: true},
		{name: "an approval whose commit GitHub does not answer asks nothing", reviews: noCommit, fields: carryBaseMerges},
		{name: "a worker that cannot be reached carries nothing", reviews: earlierOnly, workerErr: errors.New("connection refused"), asked: true},
		{name: "a contents token that cannot be minted carries nothing", reviews: earlierOnly, fields: carryBaseMerges,
			tokenErr: errors.New("the broker refused the token")},
		{name: "a reconcile with no worker carries nothing", reviews: earlierOnly, noCarry: true},
		{name: "a rule that wants an approval after the last push carries nothing", reviews: earlierOnly, fields: carryBaseMerges, lastPush: true},
		{name: "an approval at the head and a carried one count both", reviews: withCurrent, fields: carryBaseMerges,
			approvals: 2, current: true, asked: true},
		{name: "an approval at the head beside one not carried is not all current", reviews: withCurrent, fields: carryOwnCommit,
			approvals: 1, asked: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, fake := newReadinessTestReconcile(t)
			worker := &carryWorker{fields: row.fields, err: row.workerErr, answerTo: row.answerTo}
			if !row.noCarry {
				r.WithApprovalCarry(worker, carryTokens(row.tokenErr))
			}
			p := readinessTestPull("MERGEABLE", "base")
			p["latestOpinionatedReviews"].(map[string]any)["nodes"] = row.reviews
			fake.pulls = []map[string]any{p}
			fake.readinessBranchRules = carryReviewRule(row.lastPush, false)
			primeReadiness(t, r)
			got := readGitHubReadinessTest(t, r)
			var wantApprovals, wantCurrent any
			if row.approvals > 0 {
				wantApprovals = float64(row.approvals)
			}
			if row.current {
				wantCurrent = true
			}
			if got["head_approvals"] != wantApprovals || got["all_approvals_current"] != wantCurrent {
				t.Errorf("stored head_approvals %v and all_approvals_current %v, want %v and %v", got["head_approvals"], got["all_approvals_current"], wantApprovals, wantCurrent)
			}
			requests := worker.asked()
			if !row.asked {
				if len(requests) != 0 {
					t.Errorf("the worker was asked %+v, want no question", requests)
				}
				return
			}
			want := conflicts.ForwardMergeRequest{Repo: "acme/widgets", FetchToken: carryToken, Base: "base",
				Pairs: []conflicts.ForwardMergePair{{From: carryEarlier, To: "head-7"}}}
			if len(requests) == 0 {
				t.Fatalf("the worker was asked nothing, want %+v", want)
			}
			for _, req := range requests {
				if !reflect.DeepEqual(req, want) {
					t.Errorf("the worker was asked %+v, want %+v", req, want)
				}
			}
		})
	}
}

// TestAMergeOfTheBaseKeepsANativeTaskReady follows the carry to the task workflow: with code
// owners required, a native task's pull request whose head adds only a merge of the base to its
// approved commit stays ready, and one whose head adds a commit of its own does not.
func TestAMergeOfTheBaseKeepsANativeTaskReady(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, fields, want string
	}{
		{"a merge of the base", carryBaseMerges, "YES"},
		{"a merge of the base that resolved a conflict", carryResolved, "YES"},
		{"a commit of its own", carryOwnCommit, "UNKNOWN"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, fake := seedTaskReadinessPulls(t, []taskReadinessPushPull{{number: 7, task: "work", digit: "a", baseRef: "main", baseTip: "base"}})
			worker := &carryWorker{fields: row.fields}
			r.WithApprovalCarry(worker, carryTokens(nil))
			head := strings.Repeat("a", 40)
			p := readinessTestPull("MERGEABLE", "base")
			p["headRefOid"] = head
			p["reviewRequests"] = map[string]any{"totalCount": 0}
			p["potentialMergeCommit"].(map[string]any)["parents"] = map[string]any{"nodes": []any{map[string]any{"oid": "base"}, map[string]any{"oid": head}}}
			p["latestOpinionatedReviews"].(map[string]any)["nodes"] = []any{carryReview(701, "alice", carryEarlier)}
			fake.pulls = []map[string]any{p}
			fake.readinessBranchRules = carryReviewRule(false, true)
			if err := r.sweepGitHubReadiness(t.Context()); err != nil {
				t.Fatal(err)
			}
			if got := readTaskReadinessPushPull(t, r, 7).GitHubReadiness; got.State != row.want || got.Head != head {
				t.Fatalf("task readiness %+v, want %s at %s (stored %v)", got, row.want, head, readGitHubReadinessTest(t, r))
			}
			if len(worker.asked()) == 0 {
				t.Errorf("the worker was asked nothing")
			}
		})
	}
}

// carryWorkers answers each repository's questions with that repository's worker.
type carryWorkers map[string]*carryWorker

func (w carryWorkers) ForwardMerges(ctx context.Context, req conflicts.ForwardMergeRequest) (conflicts.ForwardMergeResponse, error) {
	return w[req.Repo].ForwardMerges(ctx, req)
}

// carryPull is readinessTestPull's pull request as number, whose one approval is alice's at
// carryEarlier.
func carryPull(number int) map[string]any {
	p := readinessTestPull("MERGEABLE", "base")
	p["number"], p["headRefOid"], p["headRefName"] = number, fmt.Sprintf("head-%d", number), fmt.Sprintf("branch-%d", number)
	p["potentialMergeCommit"] = carryMerge(number, "base")
	p["latestOpinionatedReviews"].(map[string]any)["nodes"] = []any{carryReview(700+number, "alice", carryEarlier)}
	return p
}

// carryMerge is GitHub's test merge of pull request number's head into base.
func carryMerge(number int, base string) map[string]any {
	return map[string]any{"oid": fmt.Sprintf("merge-%d", number), "statusCheckRollup": nil,
		"parents": map[string]any{"nodes": []any{map[string]any{"oid": base}, map[string]any{"oid": fmt.Sprintf("head-%d", number)}}}}
}

// carryReadiness is the GitHub readiness the reconcile stored for acme/widgets#number.
func carryReadiness(t *testing.T, r *WindowReconcile, number int) map[string]any {
	t.Helper()
	var raw []byte
	if err := r.pool.QueryRow(t.Context(), `select to_jsonb(f)->'github_readiness' from pull_request_window_facts f
		where repo = 'acme/widgets' and number = $1`, number).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if len(raw) == 0 || json.Unmarshal(raw, &got) != nil || got == nil {
		t.Fatalf("the reconcile stored no GitHub readiness for #%d: %s", number, raw)
	}
	return got
}

// carryUnread is the cause the reconcile's unread log last gave for the carry of repo#number, or
// "" where it gave none.
func carryUnread(t *testing.T, logs *logtest.Buffer, repo string, number int) string {
	t.Helper()
	cause := ""
	for _, line := range logtest.JSONLines(t, logs.Lines("dispatch: merge window reconcile: a pull request's facts are left unread")) {
		unread, _ := line["unread"].(map[string]any)
		if c, ok := unread[approvalCarryFact].(string); ok && line["repo"] == repo && line["number"] == float64(number) {
			cause = c
		}
	}
	return cause
}

// carriedHeads lists the head of each question the worker was asked, in order.
func carriedHeads(worker *carryWorker) []string {
	var heads []string
	for _, req := range worker.asked() {
		for _, pair := range req.Pairs {
			heads = append(heads, pair.To)
		}
	}
	return heads
}

// TestACarryThatFailsOrAnswersLateAsksNoMore holds a sweep to its stop: after the conflict
// worker fails a carry question, or answers it late with HTTP 200 and an answer that starts with
// conflicts.LateAnswerPrefix, the sweep asks the worker nothing more for the repository. The later
// pull request counts the approvals at its head alone, and the unread log names the stop as
// github_readiness_approval_carry for both pull requests.
func TestACarryThatFailsOrAnswersLateAsksNoMore(t *testing.T) {
	t.Parallel()
	late := conflicts.LateAnswerPrefix + "pair by 2026-09-03T12:01:40Z, 5s before the request's deadline 2026-09-03T12:01:45Z"
	for _, row := range []struct {
		name   string
		worker *carryWorker
		cause  string
	}{
		{"a worker that fails", &carryWorker{err: errors.New("connection refused")},
			"the conflict worker's forward-merge answer: connection refused"},
		{"a worker that answers late", &carryWorker{fields: carryBaseMerges, late: late},
			"the conflict worker answered late: " + late},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, fake := newReadinessTestReconcile(t)
			logs := &logtest.Buffer{}
			r.logger = slog.New(slog.NewJSONHandler(logs, nil))
			r.WithApprovalCarry(row.worker, carryTokens(nil))
			fake.pulls = []map[string]any{carryPull(7), carryPull(8)}
			fake.readinessBranchRules = carryReviewRule(false, false)
			primeReadiness(t, r)
			if got := carriedHeads(row.worker); !slices.Equal(got, []string{"head-7"}) {
				t.Errorf("the worker was asked about heads %v, want only #7's head-7", got)
			}
			cause := "the pass asks no more carry questions for acme/widgets: " + row.cause
			for _, number := range []int{7, 8} {
				if got := carryUnread(t, logs, "acme/widgets", number); got != cause {
					t.Errorf("the unread log gave #%d's %s as %q, want %q", number, approvalCarryFact, got, cause)
				}
				if got := carryReadiness(t, r, number); got["head_approvals"] != nil || got["all_approvals_current"] != nil {
					t.Errorf("#%d stored head_approvals %v and all_approvals_current %v, want neither", number, got["head_approvals"], got["all_approvals_current"])
				}
			}
		})
	}
}

// TestTheCarryQuestionsOfAPassShareOneBudget holds a sweep's carry questions to
// approvalCarryPassBudget. A worker that takes just under half the budget for each question is
// asked about two pull requests: the second question waits only for what the budget has left, so
// it ends in time, and the third pull request is not asked about, counts the approvals at its
// head alone, and the unread log says that the budget is spent.
func TestTheCarryQuestionsOfAPassShareOneBudget(t *testing.T) {
	t.Parallel()
	r, fake := newReadinessTestReconcile(t)
	logs := &logtest.Buffer{}
	r.logger = slog.New(slog.NewJSONHandler(logs, nil))
	took := approvalCarryPassBudget/2 - time.Second
	if took >= approvalCarryReadTimeout {
		t.Fatalf("a question that takes %s would end at its own %s timeout, not the budget", took, approvalCarryReadTimeout)
	}
	worker := &carryWorker{fields: carryBaseMerges, clock: r.clock.(*clocktest.Fake), took: took}
	r.WithApprovalCarry(worker, carryTokens(nil))
	fake.pulls = []map[string]any{carryPull(7), carryPull(8), carryPull(9)}
	fake.readinessBranchRules = carryReviewRule(false, false)
	primeReadiness(t, r)
	if got := carriedHeads(worker); !slices.Equal(got, []string{"head-7", "head-8"}) {
		t.Errorf("the worker was asked about heads %v, want head-7 and head-8 alone", got)
	}
	for number, want := range map[int]any{7: float64(1), 8: float64(1), 9: nil} {
		if got := carryReadiness(t, r, number)["head_approvals"]; got != want {
			t.Errorf("#%d stored head_approvals %v, want %v", number, got, want)
		}
	}
	want := fmt.Sprintf("the pass asks no more carry questions for acme/widgets: the pass spent its %s for questions to the conflict worker", approvalCarryPassBudget)
	if got := carryUnread(t, logs, "acme/widgets", 9); got != want {
		t.Errorf("the unread log gave #9's %s as %q, want %q", approvalCarryFact, got, want)
	}
}

// TestACarryAnswerHoldsAtItsBaseAlone holds the kept answers to the base tip they were asked
// against: a second sweep at the same base asks the worker nothing, and a sweep after the base
// moves asks again, against the new tip, and counts the new answer.
func TestACarryAnswerHoldsAtItsBaseAlone(t *testing.T) {
	t.Parallel()
	r, fake := newReadinessTestReconcile(t)
	worker := &carryWorker{fields: carryBaseMerges}
	r.WithApprovalCarry(worker, carryTokens(nil))
	p := carryPull(7)
	fake.pulls = []map[string]any{p}
	fake.readinessBranchRules = carryReviewRule(false, false)
	primeReadiness(t, r)
	sweep := func() {
		t.Helper()
		if err := r.sweepGitHubReadiness(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	sweep()
	fake.mu.Lock()
	p["baseRef"] = map[string]any{"target": map[string]any{"oid": "base-2"}}
	p["potentialMergeCommit"] = carryMerge(7, "base-2")
	fake.mu.Unlock()
	sweep()
	var bases []string
	for _, req := range worker.asked() {
		bases = append(bases, req.Base)
	}
	if !slices.Equal(bases, []string{"base", "base-2"}) {
		t.Errorf("the worker was asked against bases %v, want base once and base-2 once", bases)
	}
	if got := carryReadiness(t, r, 7); got["base"] != "base-2" || got["head_approvals"] != float64(1) {
		t.Errorf("stored base %v and head_approvals %v, want base-2 and 1", got["base"], got["head_approvals"])
	}
}

// TestACarryStopForOneRepositoryLeavesAnother holds a pass's stop to the repository whose
// question failed. In one pass (one windowPassCost, as the readiness repair shares across its
// repositories), a worker that fails for acme/widgets is asked nothing more for it, but is still
// asked for acme/gadgets, whose approval carries, and the unread log names acme/widgets in the
// cause it gives for acme/widgets alone.
func TestACarryStopForOneRepositoryLeavesAnother(t *testing.T) {
	t.Parallel()
	failing, answering := &carryWorker{err: errors.New("connection refused")}, &carryWorker{fields: carryBaseMerges}
	logs := &logtest.Buffer{}
	r := (&WindowReconcile{clock: clocktest.New(windowTestStart), logger: slog.New(slog.NewJSONHandler(logs, nil))}).
		WithApprovalCarry(carryWorkers{"acme/widgets": failing, "acme/gadgets": answering},
			func(context.Context, string, string) (string, time.Time, error) {
				return carryToken, windowTestStart.Add(time.Hour), nil
			})
	pull := func(number int) windowGitHubPull {
		t.Helper()
		raw, err := json.Marshal(map[string]any{"number": number, "headRefOid": fmt.Sprintf("head-%d", number),
			"latestOpinionatedReviews": map[string]any{"nodes": []any{carryReview(700+number, "alice", carryEarlier)}}})
		var p windowGitHubPull
		if err == nil {
			err = json.Unmarshal(raw, &p)
		}
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	o := &mergewindow.GitHubReadiness{Review: "APPROVED", Base: "base", Rules: &mergewindow.GitHubReadinessRules{}}
	widgets := windowRepo{full: "acme/widgets", owner: "acme", name: "widgets"}
	gadgets := windowRepo{full: "acme/gadgets", owner: "acme", name: "gadgets"}
	var cost windowPassCost
	carries := func(repo windowRepo, number int) bool {
		carried := r.carriedApprovals(t.Context(), repo, pull(number), o, &cost)
		return carried != nil && carried(carryEarlier)
	}
	widgets7, widgets8, gadgets7 := carries(widgets, 7), carries(widgets, 8), carries(gadgets, 7)
	if widgets7 || widgets8 {
		t.Error("acme/widgets carried an approval its worker failed to answer")
	}
	if !gadgets7 {
		t.Error("acme/gadgets carried no approval after acme/widgets' worker failed")
	}
	if got := carriedHeads(failing); !slices.Equal(got, []string{"head-7"}) {
		t.Errorf("acme/widgets' worker was asked about heads %v, want only #7's head-7", got)
	}
	if got := carriedHeads(answering); !slices.Equal(got, []string{"head-7"}) {
		t.Errorf("acme/gadgets' worker was asked about heads %v, want #7's head-7", got)
	}
	r.logUnread(&cost)
	want := "the pass asks no more carry questions for acme/widgets: the conflict worker's forward-merge answer: connection refused"
	for _, number := range []int{7, 8} {
		if got := carryUnread(t, logs, "acme/widgets", number); got != want {
			t.Errorf("the unread log gave acme/widgets#%d's %s as %q, want %q", number, approvalCarryFact, got, want)
		}
	}
	if got := carryUnread(t, logs, "acme/gadgets", 7); got != "" {
		t.Errorf("the unread log gave acme/gadgets#7's %s as %q, want none", approvalCarryFact, got)
	}
}
