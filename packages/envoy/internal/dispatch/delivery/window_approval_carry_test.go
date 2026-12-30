package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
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
// or fails the whole call with err.
type carryWorker struct {
	mu       sync.Mutex
	fields   string
	err      error
	requests []conflicts.ForwardMergeRequest
}

func (w *carryWorker) ForwardMerges(_ context.Context, req conflicts.ForwardMergeRequest) (conflicts.ForwardMergeResponse, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.requests = append(w.requests, req)
	res := conflicts.ForwardMergeResponse{}
	for _, pair := range req.Pairs {
		var answer conflicts.ForwardMergeAnswer
		if w.err != nil {
			answer = conflicts.ForwardMergeAnswer{Pair: pair, Error: w.err.Error()}
		} else {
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
	for _, row := range []struct {
		name      string
		reviews   []any
		fields    string
		workerErr error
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
			worker := &carryWorker{fields: row.fields, err: row.workerErr}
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
