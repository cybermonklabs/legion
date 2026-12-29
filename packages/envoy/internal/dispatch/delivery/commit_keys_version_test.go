package delivery

import (
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/attributiontext"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/githubtest"
)

func trailersAt(keys map[int]string) func(i int) string {
	return func(i int) string {
		if key, ok := keys[i]; ok {
			return "Do step " + strconv.Itoa(i+1) + "\n\nDispatch: " + key
		}
		return "step " + strconv.Itoa(i+1)
	}
}

func linkedComparison(t *testing.T, h *servedHistory) func(http.ResponseWriter, *http.Request, string, int) bool {
	return func(w http.ResponseWriter, r *http.Request, what string, page int) bool {
		if what != "compare" {
			return false
		}
		size, err := strconv.Atoi(r.URL.Query().Get("per_page"))
		if err != nil || size < 1 {
			refuseRequest(t, w, "the comparison asked per_page=%q", r.URL.Query().Get("per_page"))
			return true
		}
		compared := h.comparison()
		from := min((page-1)*size, len(compared))
		to := min(from+size, len(compared))
		if to < len(compared) {
			githubtest.LinkNextPage(w, r, page+1)
		}
		mustEncode(t, w, map[string]any{"status": "ahead", "total_commits": len(compared), "commits": commitsJSON(compared[from:to])})
		return true
	}
}

func (k storedHistoryKeys) filedUnder(version int, head string, trailers []string) bool {
	return k.head != nil && *k.head == head && k.base != nil && *k.base == "main" && k.version != nil &&
		*k.version == version && slices.Equal(k.trailers, trailers)
}

func (r *wholeHistoryRig) payload(t *testing.T) pullRequestPayload {
	t.Helper()
	var payload pullRequestPayload
	if err := json.Unmarshal(mustMarshal(t, r.h.pullJSON(false)), &payload); err != nil {
		t.Fatalf("decode #%d: %v", r.h.number, err)
	}
	return payload
}

func (r *wholeHistoryRig) refresh(t *testing.T) historyCallCounts {
	t.Helper()
	before := r.calls.counts()
	if err := NewAttributor().RefreshPullRequestHead(r.ctx, r.pool, r.client, events.NewBroker(), nil, gadgetsRepo, r.h.number, time.Now()); err != nil {
		t.Fatalf("refresh #%d: %v", r.h.number, err)
	}
	got := r.calls.counts()
	return historyCallCounts{pull: got.pull - before.pull, first: got.first - before.first, list: got.list - before.list,
		compare: got.compare - before.compare, commitPulls: got.commitPulls - before.commitPulls}
}

func (r *wholeHistoryRig) fileKeysUnderParserVersion(t *testing.T, head PullRequestHead, messages []string) {
	t.Helper()
	head.commitKeys = &headCommitKeys{head: head.HeadSHA, base: "main", commitKeys: commitKeys{keys: attributiontext.Keys(messages...), trailerKeys: commitTrailerKeys(messages)}}
	if err := UpsertPullRequestHead(r.ctx, r.pool, nil, head); err != nil {
		t.Fatalf("store #%d's head row: %v", r.h.number, err)
	}
	if _, err := r.pool.Exec(r.ctx, `update pull_request_heads set commit_keys_version = $3 where repo = $1 and number = $2`,
		gadgetsRepo, r.h.number, attributiontext.Version); err != nil {
		t.Fatalf("file #%d's keys under the parser's version: %v", r.h.number, err)
	}
}

func (r *wholeHistoryRig) seedListCredit(t *testing.T, listKeys bool) {
	t.Helper()
	payload := r.payload(t)
	listed := messagesOfCommits(r.h.listed())
	facts := payloadFacts(gadgetsRepo, payload)
	digest := readInputsDigest(attributionInputsFrom(facts))
	read := time.Now().Add(-time.Hour)
	head := PullRequestHead{
		Repo: gadgetsRepo, Number: r.h.number, HeadSHA: r.h.headSHA(), HeadRef: "topic", BaseRef: "main", State: "merged",
		IssueKey: &r.issues.bystander, AttributionSource: string(sourceCommitMessage), AttributionComplete: true,
		Title: r.h.title, URL: r.h.url(), EventAt: payload.UpdatedAt, CheckedAt: &read, MergedAt: payload.MergedAt,
		MergeCommitSHA: *payload.MergeCommitSHA, readInputs: &digest,
		PullRepositoryID: payload.Base.Repo.ID, PullRequestID: payload.ID,
	}
	if listKeys {
		r.fileKeysUnderParserVersion(t, head, listed)
	} else if err := UpsertPullRequestHead(r.ctx, r.pool, nil, head); err != nil {
		t.Fatalf("store #%d's head row: %v", r.h.number, err)
	}
	facts.CommitMessages = listed
	inputs := attributionInputsFrom(facts)
	headRepo := gadgetsRepo
	inputs.HeadRepo = &headRepo
	merged := firstSourceMerged
	if err := UpsertPullRequest(r.ctx, r.pool, DeliveryPullRequest{
		Repo: gadgetsRepo, Number: r.h.number, Title: r.h.title, URL: r.h.url(), Author: "octocat",
		CreatedAt: &merged, MergedAt: &merged, IssueKey: &r.issues.bystander, Sessions: sessionTrailers(listed), Attribution: &inputs,
	}); err != nil {
		t.Fatalf("store #%d's delivery row from the list: %v", r.h.number, err)
	}
	if err := ForgetAttributionInputs(r.ctx, r.pool, gadgetsRepo, r.h.number); err != nil {
		t.Fatalf("forget #%d's inputs: %v", r.h.number, err)
	}
}

func (r *wholeHistoryRig) backfillReadsTheWholeHistory(t *testing.T) {
	t.Helper()
	before := r.calls.counts()
	if err := NewReconcile(r.pool, r.client, events.NewBroker(), NewAttributor()).reconcileAttributionInputs(r.ctx); err != nil {
		t.Fatalf("read the attribution inputs: %v", err)
	}
	got := r.calls.counts()
	if pull, list, compare := got.pull-before.pull, got.list-before.list, got.compare-before.compare; pull != 1 || list != 3 || compare != 2 {
		t.Errorf("the backfill read the pull request %d times, %d list pages and %d comparison pages; want 1, 3 and 2: no stored keys answer a merged head", pull, list, compare)
	}
	if delivery := deliveryReadOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number); !slices.Equal(delivery.trailers, r.wholeTrailers(true)) || !slices.Contains(delivery.sessions, "ses-older-step") {
		t.Errorf("the backfill stored #%d's commit trailers %v and sessions %v; want the whole history's %v, own first, and commit 20's session",
			r.h.number, delivery.trailers, delivery.sessions, r.wholeTrailers(true))
	}
	if _, err := NewAttributor().AttributePullRequests(r.ctx, r.pool, events.NewBroker(), AttributionResolveBatch); err != nil {
		t.Fatalf("attribute the stored rows: %v", err)
	}
	r.wantBothRows(t, "after the backfill", r.issues.own)
}

// TestOpenEraKeysDecideNoMergedHead: #N's refresh while it is open reads GitHub's comparison of main
// and its head, 350 commits whose first trailer names early, credits early and files those keys at
// its head and main under the parser's version. main then takes the branch's first 50 commits from
// a stacked pull request, and #N merges at the same head: its whole history is the 300 commits
// left, whose first trailer names own (pullRequest300). The merged intake, the backfill over rows a
// results write left crediting the 250-commit list's bystander, and the merged head's refresh each
// read the whole history, credit own and file its keys under the whole-read version: keys filed
// while the pull request was open answer no merged head.
func TestOpenEraKeysDecideNoMergedHead(t *testing.T) {
	t.Parallel()
	for _, step := range []string{"the merged intake", "the backfill", "the merged head's refresh"} {
		t.Run(step, func(t *testing.T) {
			t.Parallel()
			r := newWholeHistoryRig(t, 8612, true)
			early := seedGadgetsIssue(t, r.ctx, r.pool, 50)
			whole := r.h.history
			r.h.merged, r.h.base, r.h.fail = false, "main", linkedComparison(t, r.h)
			r.h.history = append(historyOfLength(0x5ac, 50, trailersAt(map[int]string{9: early})), whole...)
			r.refresh(t)
			openTrailers := []string{early, r.issues.own, r.issues.bystander}
			if head := headReadOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number); head.issue != early || !head.complete {
				t.Fatalf("the open refresh credits #%d to %q, complete %t; want %s, its comparison's first trailer", r.h.number, head.issue, head.complete, early)
			}
			if keys := historyKeysOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number); !keys.filedUnder(attributiontext.Version, r.h.headSHA(), openTrailers) {
				t.Errorf("the open refresh filed #%d's keys %v; want %v at its head and main under the parser's version %d", r.h.number, keys, openTrailers, attributiontext.Version)
			}

			r.h.history, r.h.merged, r.h.base, r.h.fail = whole, true, wholeHistoryBase, nil
			r.h.setUpdated("2026-11-28T13:30:00Z")
			switch step {
			case "the merged intake":
				r.closed(t, "merge")
				r.wantBothRows(t, "after the merge", r.issues.own)
			case "the backfill":
				r.seedListCredit(t, false)
				r.backfillReadsTheWholeHistory(t)
			case "the merged head's refresh":
				if got := r.refresh(t); got != (historyCallCounts{pull: 1, list: 3, compare: 2}) {
					t.Errorf("the merged head's refresh made %+v; want the pull request, the list's 3 pages and the comparison's 2", got)
				}
				if head := headReadOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number); head.issue != r.issues.own || !head.complete || !head.read {
					t.Errorf("the merged head's refresh credits #%d to %q, complete %t, read %t; want %s, complete and read", r.h.number, head.issue, head.complete, head.read, r.issues.own)
				}
			}
			if keys := historyKeysOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number); !keys.filedAt(r.h.headSHA(), r.wholeTrailers(true)) {
				t.Errorf("after %s #%d's stored keys are %v; want the whole history's %v under the whole-read version", step, r.h.number, keys, r.wholeTrailers(true))
			}
			r.wantResultsAnswers(t, "after "+step)
		})
	}
}

// TestTheBackfillTakesNoCutListKeys: #N, merged with 300 commits, stands as the release before this
// one left it: its head row credited to bystander from GitHub's 250-commit list, that list's keys
// at its head and main under the parser's version, and its delivery row read from the same list,
// whose inputs a later change left stale. The backfill itself meets those keys: it reads the whole
// history, stores own's trailer first with commit 20's session, and the walk credits both rows to
// own.
func TestTheBackfillTakesNoCutListKeys(t *testing.T) {
	t.Parallel()
	r := newWholeHistoryRig(t, 8613, true)
	r.seedListCredit(t, true)
	r.backfillReadsTheWholeHistory(t)
	if keys := historyKeysOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number); !keys.filedAt(r.h.headSHA(), r.wholeTrailers(true)) {
		t.Errorf("after the backfill #%d's stored keys are %v; want the whole history's %v under the whole-read version", r.h.number, keys, r.wholeTrailers(true))
	}
	r.wantResultsAnswers(t, "after the backfill")
}

// TestAnOpenRefreshCreditsItsFreshComparison: #N is open with 550 commits, and the release before
// this one filed the keys of the comparison it read, the first 500 commits, whose first trailer
// names own, at #N's head and main under the parser's version. main then takes the branch's first
// 50 commits, so the comparison starts after own's commit and its first trailer names bystander. The
// refresh asks GitHub what the release before asks, the pull request, the list's 3 pages and the
// comparison's 5, credits bystander from that comparison and files its keys as that release does:
// an open head takes no stored keys over its fresh read.
func TestAnOpenRefreshCreditsItsFreshComparison(t *testing.T) {
	t.Parallel()
	r := newWholeHistoryRig(t, 8614, true)
	history := historyOfLength(r.h.number, 550, trailersAt(map[int]string{9: r.issues.own, 59: r.issues.bystander}))
	r.h.merged, r.h.base, r.h.history, r.h.fail = false, "main", history, linkedComparison(t, r.h)
	payload := r.payload(t)
	digest := readInputsDigest(attributionInputsFrom(payloadFacts(gadgetsRepo, payload)))
	read := time.Now().Add(-time.Hour)
	r.fileKeysUnderParserVersion(t, PullRequestHead{
		Repo: gadgetsRepo, Number: r.h.number, HeadSHA: r.h.headSHA(), HeadRef: "topic", BaseRef: "main", State: "open",
		IssueKey: &r.issues.own, AttributionSource: string(sourceCommitMessage), AttributionComplete: true,
		Title: r.h.title, URL: r.h.url(), EventAt: payload.UpdatedAt, CheckedAt: &read, readInputs: &digest,
	}, messagesOfCommits(history[:500]))

	r.h.history = history[50:]
	if got := r.refresh(t); got != (historyCallCounts{pull: 1, list: 3, compare: 5}) {
		t.Errorf("the refresh made %+v; want the pull request, the list's 3 pages and the comparison's 5", got)
	}
	if head := headReadOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number); head.issue != r.issues.bystander || !head.complete || !head.read {
		t.Errorf("the refresh credits #%d to %q, complete %t, read %t; want %s, its fresh comparison's first trailer, complete and read",
			r.h.number, head.issue, head.complete, head.read, r.issues.bystander)
	}
	if keys := historyKeysOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number); !keys.filedUnder(attributiontext.Version, r.h.headSHA(), []string{r.issues.bystander}) {
		t.Errorf("the refresh filed #%d's keys %v; want [%s] at its head and main under the parser's version %d", r.h.number, keys, r.issues.bystander, attributiontext.Version)
	}
}

// TestAnOpenRefreshFilesKeysAsMainDoes: #N is open with 550 commits. Its refresh asks GitHub for the
// pull request, the list's 3 pages and the comparison's 5, credits own from the 500 commits that
// comparison holds, and files their keys at #N's head and main under the parser's version beside
// the digest of its other inputs, as the release before this one does. A `labeled` event of the same
// head and base then asks GitHub nothing, as there.
func TestAnOpenRefreshFilesKeysAsMainDoes(t *testing.T) {
	t.Parallel()
	r := newWholeHistoryRig(t, 8615, true)
	r.h.merged, r.h.base, r.h.fail = false, "main", linkedComparison(t, r.h)
	r.h.history = historyOfLength(r.h.number, 550, trailersAt(map[int]string{9: r.issues.own}))
	if got := r.refresh(t); got != (historyCallCounts{pull: 1, list: 3, compare: 5}) {
		t.Errorf("the refresh made %+v; want the pull request, the list's 3 pages and the comparison's 5", got)
	}
	head := headReadOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number)
	if inputs := head.digest != nil && *head.digest != standsForNoInputs; head.issue != r.issues.own || !head.complete || !head.read || !inputs {
		t.Errorf("the refresh credits #%d to %q, complete %t, read %t, with the digest of its inputs %t; want %s, complete, read and that digest",
			r.h.number, head.issue, head.complete, head.read, inputs, r.issues.own)
	}
	if keys := historyKeysOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number); !keys.filedUnder(attributiontext.Version, r.h.headSHA(), []string{r.issues.own}) {
		t.Errorf("the refresh filed #%d's keys %v; want [%s] at its head and main under the parser's version %d", r.h.number, keys, r.issues.own, attributiontext.Version)
	}

	before := r.calls.counts()
	r.labeled(t, "label", "2026-11-28T13:30:00Z")
	if got := r.calls.counts(); got != before {
		t.Errorf("the label after the refresh made calls up to %s, from %+v; want none", r.calls, before)
	}
	if head := headReadOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number); head.issue != r.issues.own || !head.complete || !head.read {
		t.Errorf("after the label #%d is credited to %q, complete %t, read %t; want %s, complete and read", r.h.number, head.issue, head.complete, head.read, r.issues.own)
	}
}
