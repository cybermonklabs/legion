//go:build testhooks

package checks_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiDelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/verification"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const (
	carryTrunk            = "5555555555555555555555555555555555555555"
	carryStackedHead      = "6666666666666666666666666666666666666666"
	carryResolved         = "7777777777777777777777777777777777777777"
	carryMovedTip         = "8888888888888888888888888888888888888888"
	carryZero             = "0000000000000000000000000000000000000000"
	carryStackedRef       = "legion/base"
	carryContents         = "ghs_carry_contents"
	carryForwardMergeOnly = "forward_merge_only"
	carryBaseMergesOnly   = "base_merges_only"
)

type carryWorker struct {
	mu       sync.Mutex
	requests []conflicts.ForwardMergeRequest
	status   int
}

func serveCarryWorker(t *testing.T, deps *core.Deps, answer func(conflicts.ForwardMergePair) map[string]any) *carryWorker {
	t.Helper()
	worker := &carryWorker{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/forward-merges" {
			t.Errorf("the conflict worker got %s %s; want POST /v1/forward-merges", r.Method, r.URL.Path)
			http.Error(w, "not a forward-merge read", http.StatusNotFound)
			return
		}
		var request conflicts.ForwardMergeRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		worker.mu.Lock()
		worker.requests = append(worker.requests, request)
		status := worker.status
		worker.mu.Unlock()
		if status != 0 {
			http.Error(w, "the worker failed", status)
			return
		}
		answers := []map[string]any{}
		for _, pair := range request.Pairs {
			answers = append(answers, answer(pair))
		}
		if err := json.NewEncoder(w).Encode(map[string]any{"answers": answers}); err != nil {
			t.Error(err)
		}
	}))
	testcleanup.Add(t, server.Close)
	deps.ConflictWorker = conflicts.NewClient(server.URL, server.Client())
	return worker
}

func (w *carryWorker) fail(status int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.status = status
}

func (w *carryWorker) taken() []conflicts.ForwardMergeRequest {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.requests)
}

func (w *carryWorker) requireOneRead(t *testing.T, base string, pairs ...conflicts.ForwardMergePair) {
	t.Helper()
	taken := w.taken()
	if len(taken) != 1 || taken[0].Repo != apitest.SettlementRepo || taken[0].Base != base || taken[0].FetchToken != carryContents ||
		!slices.Equal(taken[0].Pairs, pairs) {
		t.Fatalf("the conflict worker took %+v; want one read of %s against %s with the contents token %s, asking %+v",
			taken, apitest.SettlementRepo, base, carryContents, pairs)
	}
}

func (w *carryWorker) requireNoRead(t *testing.T, why string) {
	t.Helper()
	if taken := w.taken(); len(taken) != 0 {
		t.Fatalf("%s: the conflict worker took %+v; want no read", why, taken)
	}
}

func (r taskVerificationRig) serveContentsToken(t *testing.T) {
	t.Helper()
	r.answerTokenMints(t, false)
}

// refuseContentsToken has the fake GitHub refuse each mint of a token that reads contents with
// 403, as GitHub refuses an App not granted that permission, and answer every other mint as
// serveContentsToken does.
func (r taskVerificationRig) refuseContentsToken(t *testing.T) {
	t.Helper()
	r.answerTokenMints(t, true)
}

func (r taskVerificationRig) answerTokenMints(t *testing.T, refuseContents bool) {
	t.Helper()
	repositoryID, _ := apitest.TestPullIDs(apitest.SettlementRepo, 0)
	r.Github.Answer(http.MethodPost, fmt.Sprintf("/app/installations/%d/access_tokens", apitest.TourInstallation), func(w http.ResponseWriter, request *http.Request) {
		var asked struct {
			RepositoryIDs []int64           `json:"repository_ids"`
			Permissions   map[string]string `json:"permissions"`
		}
		if err := json.NewDecoder(request.Body).Decode(&asked); err != nil {
			t.Error(err)
			http.Error(w, "invalid mint", http.StatusBadRequest)
			return
		}
		expires := time.Now().Add(time.Hour).Format(time.RFC3339)
		if len(asked.RepositoryIDs) == 0 {
			core.WriteJSON(w, http.StatusCreated, map[string]any{"token": "ghs_tour", "expires_at": expires})
			return
		}
		token := "ghs_tour_scoped"
		if asked.Permissions["contents"] == "read" {
			if refuseContents {
				core.WriteJSON(w, http.StatusForbidden, map[string]any{"message": "Resource not accessible by integration"})
				return
			}
			token = carryContents
		}
		core.WriteJSON(w, http.StatusCreated, map[string]any{"token": token, "expires_at": expires, "permissions": asked.Permissions,
			"repository_selection": "selected", "repositories": []map[string]any{{"id": repositoryID, "full_name": apitest.SettlementRepo}}})
	})
}

func (r taskVerificationRig) holdTrunk(t *testing.T, commit string) {
	t.Helper()
	if _, err := r.Database.Pool.Exec(t.Context(), `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())
		on conflict (repo) do update set default_branch = 'main', base_sha = excluded.base_sha`, apitest.SettlementRepo, commit); err != nil {
		t.Fatalf("hold main of %s at %s: %v", apitest.SettlementRepo, commit, err)
	}
}

func passEveryTaskAtTheHead(t *testing.T, answer func(conflicts.ForwardMergePair) map[string]any) (taskVerificationRig, *carryWorker) {
	t.Helper()
	r := newTaskVerificationRig(t, ownerTaskPlan(t, apitest.JoinedTask(), reviewTask("review"), acceptTask()))
	r.join(t)
	r.review(t, "review")
	r.accept(t)
	r.holdTrunk(t, carryTrunk)
	r.serveContentsToken(t)
	worker := serveCarryWorker(t, api.ServerDepsForTest(r.Served), answer)
	if decided := r.decided(t); !decided.Pass {
		t.Fatalf("with every task passing at the head: the decision %+v; want a pass", decided)
	}
	worker.requireNoRead(t, "at the head of every report")
	return r, worker
}

func answering(fields map[string]any) func(conflicts.ForwardMergePair) map[string]any {
	return func(pair conflicts.ForwardMergePair) map[string]any {
		answer := map[string]any{"pair": pair}
		for key, value := range fields {
			answer[key] = value
		}
		return answer
	}
}

var movedPair = conflicts.ForwardMergePair{From: taskVerificationHead, To: apitest.NewHeadCommit}

func missingHas(decided verificationAnswer, phrase string) bool {
	return slices.ContainsFunc(decided.Missing, func(m verificationMissing) bool { return strings.Contains(m.Detail, phrase) })
}

// TestTheVerificationDecisionCarriesTheTaskReportsOnlyOnTheWorkersForwardMergeAnswer passes every
// task of #70 at one head and then moves #70's head to a new commit. The decision asks the
// conflict worker once, against main's commit that Dispatch holds and with a contents token of the
// repository, whether only merges of main lead from the reports' commit to the new head. Review's
// attestation and accept's acceptance count there, each naming the earlier commit and the answer,
// only where the worker answers forward_merge_only, or base_merges_only for a merge that resolved
// a conflict (spec R41, R24). An ordinary commit, a refused, failed or malformed answer, and an
// older worker's answer on a merge that is not clean carry nothing, and the missing items name why.
func TestTheVerificationDecisionCarriesTheTaskReportsOnlyOnTheWorkersForwardMergeAnswer(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		answer  func(conflicts.ForwardMergePair) map[string]any
		carried string
		missing string
	}{
		{name: "a clean merge of main", carried: carryForwardMergeOnly,
			answer: answering(map[string]any{"forward_merge_only": true, "base_merges_only": true, "conflict_merges": []string{}})},
		{name: "a merge of main that resolved a conflict", carried: carryBaseMergesOnly,
			answer: answering(map[string]any{"forward_merge_only": false, "base_merges_only": true, "conflict_merges": []string{carryResolved}})},
		{name: "an older worker's clean merge", carried: carryForwardMergeOnly,
			answer: answering(map[string]any{"forward_merge_only": true, "conflict_merges": []string{}})},
		{name: "an ordinary commit", missing: "does not reach " + apitest.NewHeadCommit[:10] + " by merges of main alone",
			answer: answering(map[string]any{"forward_merge_only": false, "base_merges_only": false, "conflict_merges": []string{}})},
		{name: "an older worker's merge that resolved a conflict", missing: "is unread",
			answer: answering(map[string]any{"forward_merge_only": false, "conflict_merges": []string{carryResolved}})},
		{name: "an answer with no conflict merges", missing: "is unread",
			answer: answering(map[string]any{"forward_merge_only": true, "base_merges_only": true})},
		{name: "a failed read of the range", missing: "is unread",
			answer: answering(map[string]any{"forward_merge_only": true, "base_merges_only": true, "conflict_merges": []string{}, "error": "the fetch failed"})},
		{name: "an answer for another range", missing: "is unread",
			answer: func(conflicts.ForwardMergePair) map[string]any {
				return map[string]any{"pair": conflicts.ForwardMergePair{From: carryResolved, To: apitest.NewHeadCommit},
					"forward_merge_only": true, "base_merges_only": true, "conflict_merges": []string{}}
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, worker := passEveryTaskAtTheHead(t, row.answer)
			apitest.WriteHead(t, r.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.NewHeadCommit, "open", r.Issue.Key)
			decided := r.decided(t)
			worker.requireOneRead(t, carryTrunk, movedPair)
			attested, accepted := countedKinds(decided, "attestation"), countedKinds(decided, "acceptance")
			if row.carried == "" {
				if decided.Pass || len(attested) != 0 || len(accepted) != 0 || !missingHas(decided, row.missing) {
					t.Fatalf("at %s: the decision %+v; want a failure that counts no report and a missing item naming %q", apitest.NewHeadCommit, decided, row.missing)
				}
				return
			}
			want := verificationCarried{From: taskVerificationHead, Answer: row.carried}
			carriedAs := func(records []verificationCounted) bool {
				return len(records) == 1 && records[0].Commit == taskVerificationHead && records[0].Carried != nil && *records[0].Carried == want
			}
			if !decided.Pass || decided.Head != apitest.NewHeadCommit || !carriedAs(attested) || !carriedAs(accepted) {
				t.Fatalf("at %s: the decision %+v; want a pass counting review's attestation and accept's acceptance, each carried as %+v", apitest.NewHeadCommit, decided, want)
			}
		})
	}
}

// TestTheVerificationDecisionCarriesNothingWithNoConflictWorker moves #70's head past every task's
// report where Dispatch has no conflict worker: the carry is unread, and the decision fails and
// names it.
func TestTheVerificationDecisionCarriesNothingWithNoConflictWorker(t *testing.T) {
	t.Parallel()
	r, worker := passEveryTaskAtTheHead(t, answering(map[string]any{"forward_merge_only": true, "base_merges_only": true, "conflict_merges": []string{}}))
	api.ServerDepsForTest(r.Served).ConflictWorker = nil
	apitest.WriteHead(t, r.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.NewHeadCommit, "open", r.Issue.Key)
	decided := r.decided(t)
	worker.requireNoRead(t, "with no conflict worker")
	if decided.Pass || !missingHas(decided, "is unread: Dispatch has no conflict worker") {
		t.Fatalf("with no conflict worker: the decision %+v; want a failure naming the unread carry", decided)
	}
	if retry := r.decidedRetry(t); retry != "" {
		t.Fatalf("with no conflict worker: the decision asks for a retry %q; want a failure that a writer stores and posts", retry)
	}
}

func (r taskVerificationRig) decidedRetry(t *testing.T) string {
	t.Helper()
	var head, headRef string
	if err := r.Database.Pool.QueryRow(t.Context(), `select head_sha, head_ref from pull_request_heads where lower(repo) = lower($1) and number = $2`,
		apitest.SettlementRepo, apitest.SettlementPull).Scan(&head, &headRef); err != nil {
		t.Fatalf("read the stored head of #%d: %v", apitest.SettlementPull, err)
	}
	decision, err := verification.Decide(t.Context(), apiDelivery.NewVerificationReader(*api.ServerDepsForTest(r.Served)), r.Issue.Key,
		verification.PR{Repo: apitest.SettlementRepo, Number: apitest.SettlementPull, Head: head, HeadRef: headRef})
	if err != nil {
		t.Fatalf("decide #%d at %s: %v", apitest.SettlementPull, head, err)
	}
	if decision.Retry != "" && decision.Pass {
		t.Fatalf("the decision at %s passes and asks for a retry %q", head, decision.Retry)
	}
	return decision.Retry
}

// TestTheVerificationDecisionReadsNoCarryAgainstABaseDispatchCannotRead moves #70's head past every
// task's report where Dispatch holds no base to read the carry against. Each case fails, names the
// unread base, and asks the worker nothing: no commit of main, the all-zero commit that a push
// deleting main writes through the window's push record, a base branch for which Dispatch holds no
// pull request, no kept push and no base commit on #70's own row, one that only a fork's pull
// request has, one that two proven pull requests have, a base branch whose newest push Dispatch kept
// is not the stored head of its pull request, a base commit on #70's row that an earlier head or
// event supplied, and a kept push of the base branch with no commit, with and without a pull request
// of that branch. Where the kept push holds no commit, or two events of one second named different
// base branches of #70, the base is unread until GitHub is read again, so the decision also asks a
// writer to store and post nothing for now; no other case does.
func TestTheVerificationDecisionReadsNoCarryAgainstABaseDispatchCannotRead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		setup func(t *testing.T, r taskVerificationRig)
		retry bool
	}{
		{name: "no commit of main", setup: func(t *testing.T, r taskVerificationRig) {
			r.exec(t, `update merge_window_repositories set base_sha = '' where repo = $1`, apitest.SettlementRepo)
		}},
		{name: "a push that deletes main", setup: func(t *testing.T, r taskVerificationRig) {
			payload, err := json.Marshal(map[string]string{"kind": "push", "repo": apitest.SettlementRepo, "ref": "refs/heads/main",
				"before": carryTrunk, "after": carryZero})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := delivery.RecordWindowEnvelope(t.Context(), r.Database.Pool, []string{apitest.SettlementRepo}, string(payload)); err != nil {
				t.Fatalf("record the push that deletes main: %v", err)
			}
			var stored string
			if err := r.Database.Pool.QueryRow(t.Context(), `select base_sha from merge_window_repositories where repo = $1`, apitest.SettlementRepo).Scan(&stored); err != nil || stored != carryZero {
				t.Fatalf("after the push that deletes main, main is at %q (%v); want the all-zero commit", stored, err)
			}
		}},
		{name: "a base branch with no pull request, no kept push and no base commit on the row", setup: func(t *testing.T, r taskVerificationRig) {
			r.onStackedBase(t)
		}},
		{name: "a base branch that only a fork's pull request has", setup: func(t *testing.T, r taskVerificationRig) {
			r.onStackedBase(t)
			r.stackedPull(t, 73, "someone/widgets")
		}},
		{name: "a base branch that two proven pull requests have", setup: func(t *testing.T, r taskVerificationRig) {
			r.onStackedBase(t)
			r.stackedPull(t, 72, apitest.SettlementRepo)
			r.stackedPull(t, 74, apitest.SettlementRepo)
		}},
		{name: "a base branch pushed past its pull request's stored head", setup: func(t *testing.T, r taskVerificationRig) {
			r.onStackedBase(t)
			r.stackedPull(t, 72, apitest.SettlementRepo)
			r.exec(t, `insert into workflow_task_readiness_base_tips (repo, base_ref, sha, observed_at) values ($1, $2, $3, now())`,
				apitest.SettlementRepo, carryStackedRef, carryMovedTip)
		}},
		{name: "a kept push of the base branch with no commit", retry: true, setup: func(t *testing.T, r taskVerificationRig) {
			r.onStackedBase(t)
			r.stackedPull(t, 72, apitest.SettlementRepo)
			r.exec(t, `insert into workflow_task_readiness_base_tips (repo, base_ref, sha, observed_at) values ($1, $2, null, now())`,
				apitest.SettlementRepo, carryStackedRef)
		}},
		{name: "a kept push with no commit of a base branch with no pull request", retry: true, setup: func(t *testing.T, r taskVerificationRig) {
			r.onStackedBase(t)
			r.holdRowBase(t, carryResolved)
			r.exec(t, `insert into workflow_task_readiness_base_tips (repo, base_ref, sha, observed_at) values ($1, $2, null, now())`,
				apitest.SettlementRepo, carryStackedRef)
		}},
		{name: "a base commit on the row that an earlier head supplied", setup: func(t *testing.T, r taskVerificationRig) {
			r.onStackedBase(t)
			r.holdRowBase(t, carryResolved)
			r.exec(t, `update pull_request_heads set base_sha_head = $3 where repo = $1 and number = $2`,
				apitest.SettlementRepo, apitest.SettlementPull, taskVerificationHead)
		}},
		{name: "two events of one second that named different base branches", retry: true, setup: func(t *testing.T, r taskVerificationRig) {
			r.exec(t, `update pull_request_heads set base_sha_unordered = true where repo = $1 and number = $2`,
				apitest.SettlementRepo, apitest.SettlementPull)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, worker := passEveryTaskAtTheHead(t, answering(map[string]any{"forward_merge_only": true, "base_merges_only": true, "conflict_merges": []string{}}))
			apitest.WriteHead(t, r.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.NewHeadCommit, "open", r.Issue.Key)
			row.setup(t, r)
			decided := r.decided(t)
			worker.requireNoRead(t, row.name)
			if decided.Pass || len(countedKinds(decided, "acceptance")) != 0 || !missingHas(decided, "is unread: the base ") {
				t.Fatalf("%s: the decision %+v; want a failure that counts no acceptance and names the unread base", row.name, decided)
			}
			if retry := r.decidedRetry(t); (retry != "") != row.retry {
				t.Fatalf("%s: the decision asks for a retry %q; want a retry %t", row.name, retry, row.retry)
			}
		})
	}
}

func (r taskVerificationRig) holdRowBase(t *testing.T, sha string) {
	t.Helper()
	r.exec(t, `update pull_request_heads
		set base_sha = $3, base_sha_head = head_sha, base_sha_ref = base_ref, base_sha_event_at = event_at, base_sha_unordered = false
		where repo = $1 and number = $2`, apitest.SettlementRepo, apitest.SettlementPull, sha)
}

// TestTheVerificationDecisionCarriesOnABaseBranchWithNoPullRequest moves #70, whose base is a branch
// that no open pull request has as its head branch, past every task's report. The decision reads
// the carry against the commit that Dispatch holds for that branch (spec R41): the branch's kept
// push, as for main, also beside an older base commit on #70's own row, or, where no push is kept,
// that row's base commit, read at its current head, base branch and event. It counts the reports the
// worker's answer carries.
func TestTheVerificationDecisionCarriesOnABaseBranchWithNoPullRequest(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, tip, rowBase, base string
	}{
		{name: "a kept push of the branch", tip: carryMovedTip, base: carryMovedTip},
		{name: "the base commit on the row", rowBase: carryResolved, base: carryResolved},
		{name: "a kept push and a base commit on the row that agree", tip: carryMovedTip, rowBase: carryMovedTip, base: carryMovedTip},
		{name: "a kept push beside an older base commit on the row", tip: carryMovedTip, rowBase: carryResolved, base: carryMovedTip},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, worker := passEveryTaskAtTheHead(t, cleanMerge)
			apitest.WriteHead(t, r.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.NewHeadCommit, "open", r.Issue.Key)
			r.onStackedBase(t)
			if row.tip != "" {
				r.exec(t, `insert into workflow_task_readiness_base_tips (repo, base_ref, sha, observed_at) values ($1, $2, $3, now())`,
					apitest.SettlementRepo, carryStackedRef, row.tip)
			}
			if row.rowBase != "" {
				r.holdRowBase(t, row.rowBase)
			}
			decided := r.decided(t)
			worker.requireOneRead(t, row.base, movedPair)
			if accepted := countedKinds(decided, "acceptance"); !decided.Pass || len(accepted) != 1 || accepted[0].Carried == nil ||
				*accepted[0].Carried != (verificationCarried{From: taskVerificationHead, Answer: carryForwardMergeOnly}) {
				t.Fatalf("%s: the decision %+v; want a pass that counts accept's acceptance carried from %s", row.name, decided, taskVerificationHead)
			}
		})
	}
}

// TestTheVerificationDecisionCarriesOnAStackedBaseFromItsStoredHead moves #70, whose base is the
// head branch of #72, past every task's report. The decision reads the carry against #72's stored
// head, whose head repository Dispatch has proven, beside a fork's pull request #73 of the same
// branch name, and counts the reports the worker's answer carries.
func TestTheVerificationDecisionCarriesOnAStackedBaseFromItsStoredHead(t *testing.T) {
	t.Parallel()
	r, worker := passEveryTaskAtTheHead(t, answering(map[string]any{"forward_merge_only": true, "base_merges_only": true, "conflict_merges": []string{}}))
	apitest.WriteHead(t, r.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.NewHeadCommit, "open", r.Issue.Key)
	r.onStackedBase(t)
	r.stackedPull(t, 72, apitest.SettlementRepo)
	r.stackedPull(t, 73, "someone/widgets")
	decided := r.decided(t)
	worker.requireOneRead(t, carryStackedHead, movedPair)
	if accepted := countedKinds(decided, "acceptance"); !decided.Pass || len(accepted) != 1 || accepted[0].Carried == nil ||
		*accepted[0].Carried != (verificationCarried{From: taskVerificationHead, Answer: carryForwardMergeOnly}) {
		t.Fatalf("on the stacked base %s: the decision %+v; want a pass that counts accept's acceptance carried from %s", carryStackedRef, decided, taskVerificationHead)
	}
}

// TestTheVerificationDecisionReadsTheStackedBaseAgainWhenItsPullRequestCloses moves #70, whose base
// is the head branch of #72, past every task's report, and the decision carries the reports from
// #72's stored head. Where #72 closes, the close alone marks #70's issue owed to the verification
// writer, and the decision reads #70's base again: no open pull request has that head branch, and
// Dispatch holds no push of it nor a base commit of #70, so the base is unread, the decision fails
// and asks the worker nothing. Where #72 opens again, the reopen marks #70's issue again, and the
// decision carries the reports from #72's stored head again (spec R41).
func TestTheVerificationDecisionReadsTheStackedBaseAgainWhenItsPullRequestCloses(t *testing.T) {
	t.Parallel()
	r, worker := passEveryTaskAtTheHead(t, cleanMerge)
	apitest.WriteHead(t, r.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.NewHeadCommit, "open", r.Issue.Key)
	r.onStackedBase(t)
	r.stackedPull(t, 72, apitest.SettlementRepo)
	carried := verificationCarried{From: taskVerificationHead, Answer: carryForwardMergeOnly}
	carries := func(decided verificationAnswer) bool {
		accepted := countedKinds(decided, "acceptance")
		return decided.Pass && len(accepted) == 1 && accepted[0].Carried != nil && *accepted[0].Carried == carried
	}
	if decided := r.decided(t); !carries(decided) {
		t.Fatalf("with #72 open: the decision %+v; want a pass that counts accept's acceptance carried from %s", decided, taskVerificationHead)
	}
	worker.requireOneRead(t, carryStackedHead, movedPair)
	for _, step := range []struct {
		state string
		pass  bool
		reads int
	}{
		{state: "closed", reads: 1},
		{state: "open", pass: true, reads: 2},
	} {
		r.exec(t, `delete from verification_owed`)
		r.exec(t, `update pull_request_heads set state = $3 where repo = $1 and number = $2`, apitest.SettlementRepo, 72, step.state)
		var owed int
		if err := r.Database.Pool.QueryRow(t.Context(), `select count(*) from verification_owed where issue_key = $1`, r.Issue.Key).Scan(&owed); err != nil || owed != 1 {
			t.Fatalf("with #72 %s: %d marks of %s owed (%v); want the one that #72's state change makes", step.state, owed, r.Issue.Key, err)
		}
		decided := r.decided(t)
		if step.pass && !carries(decided) {
			t.Fatalf("with #72 %s: the decision %+v; want a pass that counts accept's acceptance carried from %s", step.state, decided, taskVerificationHead)
		}
		if !step.pass && (decided.Pass || len(countedKinds(decided, "acceptance")) != 0 || !missingHas(decided, "is unread: the base ")) {
			t.Fatalf("with #72 %s: the decision %+v; want a failure that counts no acceptance and names the unread base", step.state, decided)
		}
		if taken := worker.taken(); len(taken) != step.reads || taken[len(taken)-1].Base != carryStackedHead {
			t.Fatalf("with #72 %s: the conflict worker took %+v; want %d reads, the last against %s", step.state, taken, step.reads, carryStackedHead)
		}
	}
}

func (r taskVerificationRig) exec(t *testing.T, statement string, args ...any) {
	t.Helper()
	if _, err := r.Database.Pool.Exec(t.Context(), statement, args...); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

func (r taskVerificationRig) onStackedBase(t *testing.T) {
	t.Helper()
	apitest.WriteHeadOnBase(t, r.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.NewHeadCommit, "open", r.Issue.Key, carryStackedRef)
}

func (r taskVerificationRig) stackedPull(t *testing.T, number int, headRepository string) {
	t.Helper()
	apitest.WriteHeadOnBase(t, r.Database, apitest.SettlementRepo, number, carryStackedHead, "open", "", "main")
	apitest.VerifyFixturePullRepository(t, r.Database, apitest.SettlementRepo, number)
	r.exec(t, `update pull_request_heads set head_ref = $3, verified_head_repository = $4 where repo = $1 and number = $2`,
		apitest.SettlementRepo, number, carryStackedRef, headRepository)
}

var cleanMerge = answering(map[string]any{"forward_merge_only": true, "base_merges_only": true, "conflict_merges": []string{}})

// TestTheVerificationDecisionNamesEachReportPastADeliveryReportThatDoesNotReachTheHead passes every
// task of #70 at one head and moves #70's head by an ordinary commit. Join's report does not reach
// the new head, and neither do review's and accept's, which share its range. The decision still
// judges every report, so it names each missing item (spec R25): join's report, review's, and
// accept's, with why none reaches the head. The merge gate stops at join's report: it answers that
// item alone and makes no read past it, as before.
func TestTheVerificationDecisionNamesEachReportPastADeliveryReportThatDoesNotReachTheHead(t *testing.T) {
	t.Parallel()
	r, worker := passEveryTaskAtTheHead(t, answering(map[string]any{"forward_merge_only": false, "base_merges_only": false, "conflict_merges": []string{}}))
	apitest.WriteHead(t, r.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.NewHeadCommit, "open", r.Issue.Key)
	decided := r.decided(t)
	worker.requireOneRead(t, carryTrunk, movedPair)
	noReach := "does not reach " + apitest.NewHeadCommit[:10] + " by merges of main alone"
	named := func(kind string, phrases ...string) bool {
		return slices.ContainsFunc(decided.Missing, func(m verificationMissing) bool {
			for _, phrase := range phrases {
				if !strings.Contains(m.Detail, phrase) {
					return false
				}
			}
			return m.Kind == kind
		})
	}
	if decided.Pass || len(countedKinds(decided, "attestation")) != 0 || len(countedKinds(decided, "acceptance")) != 0 ||
		!named("attestation", "task_delivery_head: task join, needed at "+apitest.NewHeadCommit[:10], noReach) ||
		!named("attestation", "task review, needed at "+apitest.NewHeadCommit[:10], noReach) ||
		!named("acceptance", "an acceptance task the merge gate needs has no standing pass", "task accept: ", noReach) {
		t.Fatalf("at %s: the decision %+v; want join's, review's and accept's reports each named missing, with %q", apitest.NewHeadCommit, decided, noReach)
	}
	gated, err := r.gatedAt(t, apitest.NewHeadCommit, carryTrunk)
	if err != nil || !gated.Read || !slices.Equal(gated.Failing, []string{"task_delivery_head"}) {
		t.Fatalf("the merge gate at %s answers %+v, %v; want it failing on join's report alone", apitest.NewHeadCommit, gated, err)
	}
	if taken := worker.taken(); len(taken) != 2 || !slices.Equal(taken[1].Pairs, []conflicts.ForwardMergePair{movedPair}) {
		t.Fatalf("the conflict worker took %+v; want the decision's read, then the gate's one read of join's range alone", taken)
	}
}

// TestTheVerificationDecisionCarriesNoCheckingTasksPass passes every task of #70 at one head under a
// plan whose quality task, neither a testing nor a review task, attests join, and then moves #70's
// head by a clean merge of main. Review's attestation and accept's acceptance count there, carried.
// The merge gate carries quality's report as well, but the decision counts no check's pass from
// another commit: it names quality's report missing (spec R41, R25 (1)).
func TestTheVerificationDecisionCarriesNoCheckingTasksPass(t *testing.T) {
	t.Parallel()
	r := newTaskVerificationRig(t, func(f testserver.TaskSettlementFixture) {
		f.SetPlan(t, apitest.JoinedTask(), reviewTask("review"), qualityTask(), acceptTask())
	})
	r.join(t)
	r.review(t, "review")
	r.accept(t)
	attempt := testserver.TakeGeneratedRolesTask(t, r.TaskSettlementFixture, apitest.TaskSlotIn(t, r.Workflow(t), "quality"))
	checker := r.Worker(t, "session-quality")
	checked := r.ReportFor(t, attempt, r.ConfirmAt(t, attempt, checker, taskVerificationHead), checker,
		report.Facts{Summary: "Checked the work", Verdict: "pass", Commit: taskVerificationHead})
	r.holdTrunk(t, carryTrunk)
	r.serveContentsToken(t)
	worker := serveCarryWorker(t, api.ServerDepsForTest(r.Served), cleanMerge)
	if decided := r.decided(t); !decided.Pass || !slices.ContainsFunc(countedKinds(decided, "check"), func(record verificationCounted) bool {
		return record.ID == checked.ID
	}) {
		t.Fatalf("at the head: the decision %+v; want a pass that counts quality's report %s as a check", decided, checked.ID)
	}
	apitest.WriteHead(t, r.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.NewHeadCommit, "open", r.Issue.Key)
	decided := r.decided(t)
	worker.requireOneRead(t, carryTrunk, movedPair)
	want := verificationMissing{Kind: "check", Detail: "task quality (quality): report " + checked.ID + " passed at " + taskVerificationHead[:10] +
		", and a check's pass counts at " + apitest.NewHeadCommit[:10] + " only through a result recorded there"}
	if decided.Pass || len(countedKinds(decided, "attestation")) != 1 || len(countedKinds(decided, "acceptance")) != 1 ||
		slices.ContainsFunc(countedKinds(decided, "check"), func(record verificationCounted) bool { return record.ID == checked.ID }) ||
		!slices.Contains(decided.Missing, want) {
		t.Fatalf("at %s: the decision %+v; want review's attestation and accept's acceptance counted, carried, and quality's report missing as %+v",
			apitest.NewHeadCommit, decided, want)
	}
}

// TestTheVerificationDecisionCarriesNoAcceptanceThatNamesNoPullRequest decides #70 where accept's
// report and its launch, confirmed as the daemon confirms an acceptance today, name no pull request.
// At the head the decision counts it, as accept's attempt took join's work. After a clean merge of
// main moves #70's head, review's attestation still counts, carried, and accept's acceptance does
// not: only an acceptance that names the pull request carries to a later head (spec R24 (3)).
func TestTheVerificationDecisionCarriesNoAcceptanceThatNamesNoPullRequest(t *testing.T) {
	t.Parallel()
	r := newTaskVerificationRig(t, ownerTaskPlan(t, apitest.JoinedTask(), reviewTask("review"), acceptTask()))
	r.join(t)
	r.review(t, "review")
	_, receipt := r.acceptAsTheDaemonLaunchesIt(t)
	r.holdTrunk(t, carryTrunk)
	r.serveContentsToken(t)
	worker := serveCarryWorker(t, api.ServerDepsForTest(r.Served), cleanMerge)
	if decided := r.decided(t); !decided.Pass || len(countedKinds(decided, "acceptance")) != 1 {
		t.Fatalf("at the head: the decision %+v; want a pass that counts accept's report", decided)
	}
	apitest.WriteHead(t, r.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.NewHeadCommit, "open", r.Issue.Key)
	decided := r.decided(t)
	worker.requireOneRead(t, carryTrunk, movedPair)
	want := refusedAcceptance("accept", receipt.ID, "names no pull request, so it counts at "+taskVerificationHead[:10]+
		" alone and does not carry to "+apitest.NewHeadCommit[:10])
	if decided.Pass || len(countedKinds(decided, "attestation")) != 1 || len(countedKinds(decided, "acceptance")) != 0 ||
		!slices.Contains(decided.Missing, want) {
		t.Fatalf("at %s: the decision %+v; want review's attestation counted, no acceptance counted, and %+v missing",
			apitest.NewHeadCommit, decided, want)
	}
}

// TestTheVerificationDecisionReadsAFailedWorkerOrTokenReadAsAnUnreadCarry moves #70's head past
// every task's report where the conflict worker answers HTTP 500, or where GitHub refuses the
// contents token that the worker's read takes. The carry is unread, no decision read fails, the
// decision fails and names why, and with no token the worker is asked nothing. Both reads failed
// for now, so the decision asks a writer to store and post nothing and to decide again later (spec
// R27).
func TestTheVerificationDecisionReadsAFailedWorkerOrTokenReadAsAnUnreadCarry(t *testing.T) {
	t.Parallel()
	t.Run("the conflict worker answers 500", func(t *testing.T) {
		t.Parallel()
		r, worker := passEveryTaskAtTheHead(t, cleanMerge)
		worker.fail(http.StatusInternalServerError)
		apitest.WriteHead(t, r.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.NewHeadCommit, "open", r.Issue.Key)
		decided := r.decided(t)
		worker.requireOneRead(t, carryTrunk, movedPair)
		if decided.Pass || len(countedKinds(decided, "acceptance")) != 0 || !missingHas(decided, "is unread: the conflict worker did not answer") {
			t.Fatalf("with a worker that answers 500: the decision %+v; want a failure that counts no acceptance and names the unread carry", decided)
		}
		if retry := r.decidedRetry(t); !strings.Contains(retry, "the conflict worker did not answer") {
			t.Fatalf("with a worker that answers 500: the decision asks for the retry %q; want one that names the worker's failed call", retry)
		}
	})
	t.Run("GitHub refuses the contents token", func(t *testing.T) {
		t.Parallel()
		r, worker := passEveryTaskAtTheHead(t, cleanMerge)
		r.refuseContentsToken(t)
		apitest.WriteHead(t, r.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.NewHeadCommit, "open", r.Issue.Key)
		decided := r.decided(t)
		worker.requireNoRead(t, "with no contents token")
		if decided.Pass || len(countedKinds(decided, "acceptance")) != 0 ||
			!missingHas(decided, "is unread: Dispatch holds no contents token of "+apitest.SettlementRepo) {
			t.Fatalf("with no contents token: the decision %+v; want a failure that counts no acceptance and names the unread carry", decided)
		}
		if retry := r.decidedRetry(t); !strings.Contains(retry, "Dispatch holds no contents token of "+apitest.SettlementRepo) {
			t.Fatalf("with no contents token: the decision asks for the retry %q; want one that names the token", retry)
		}
	})
}

// TestTheVerificationDecisionReadsTheCarryAgainstMainsNewestKeptPush moves #70's head past every
// task's report where Dispatch kept a push of main. A push observed after the window last read main
// is main's commit for the carry, as the readiness reader takes it; an older one is not, and the
// window's base_sha stands.
func TestTheVerificationDecisionReadsTheCarryAgainstMainsNewestKeptPush(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, observed, base string
	}{
		{name: "a push after the window's read", observed: "read_at + interval '1 second'", base: carryMovedTip},
		{name: "a push before the window's read", observed: "read_at - interval '1 second'", base: carryTrunk},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, worker := passEveryTaskAtTheHead(t, cleanMerge)
			apitest.WriteHead(t, r.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.NewHeadCommit, "open", r.Issue.Key)
			r.exec(t, `insert into workflow_task_readiness_base_tips (repo, base_ref, sha, observed_at)
				select repo, 'main', $2, `+row.observed+` from merge_window_repositories where repo = $1`, apitest.SettlementRepo, carryMovedTip)
			decided := r.decided(t)
			worker.requireOneRead(t, row.base, movedPair)
			if !decided.Pass {
				t.Fatalf("%s: the decision %+v; want a pass on the worker's clean merge", row.name, decided)
			}
		})
	}
}
