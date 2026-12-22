package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The commits these tests name: a merge commit of each pull request and its final head, 40 hex
// each, so every one is a commit a row can hold.
const (
	mergeOfFive  = "5555555555555555555555555555555555555555"
	mergeOfSix   = "6666666666666666666666666666666666666666"
	mergeOfSeven = "7777777777777777777777777777777777777777"
	headOfFive   = "f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5"
	headOfSix    = "f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6"
	headOfSeven  = "f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7"
	headOfNine   = "f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9"
	headOfTen    = "fafafafafafafafafafafafafafafafafafafafa"
)

// mergeTestTime reads an RFC 3339 time a test writes as a literal.
func mergeTestTime(t *testing.T, value string) time.Time {
	t.Helper()
	at, err := time.Parse(time.RFC3339, value)
	if err != nil {
		t.Fatalf("read the time %q: %v", value, err)
	}
	return at
}

// storedMerge is what a row holds of its merge, as a test reads it: the title too, so a test can
// tell that a later write applied at all.
type storedMerge struct {
	title          string
	mergeCommitSHA string
	mergedAt       *time.Time
}

func readMerge(t *testing.T, ctx context.Context, pool *store.Pool, repo string, number int) storedMerge {
	t.Helper()
	var merge storedMerge
	if err := pool.QueryRow(ctx, `
		select title, merge_commit_sha, merged_at from pull_request_heads where repo = $1 and number = $2
	`, repo, number).Scan(&merge.title, &merge.mergeCommitSHA, &merge.mergedAt); err != nil {
		t.Fatalf("read the merge of %s#%d: %v", repo, number, err)
	}
	return merge
}

// numbersOf is the pull request numbers of merged, in its order, which is what a failure names.
func numbersOf(merged []MergedPullRequest) []int {
	numbers := make([]int, len(merged))
	for i, pull := range merged {
		numbers[i] = pull.Number
	}
	return numbers
}

// A merged head keeps the commit GitHub merged it as and the time it merged, and a later write
// of the same pull request that carries neither, such as an edit delivered by a listener of the
// release before this one, keeps both. An open pull request's answer names a test merge commit,
// which is no merge, so its row stores none.
func TestAMergedHeadRowKeepsItsMergeCommitAndItsTime(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	mergedAt := mergeTestTime(t, "2026-03-01T10:00:00Z")
	merged := PullRequestHead{
		Repo: "acme/widgets", Number: 5, HeadSHA: headOfFive, HeadRef: "legion/HEAD-5", BaseRef: "main",
		State: "merged", Title: "HEAD-5 the work", EventAt: &mergedAt,
		MergeCommitSHA: mergeOfFive, MergedAt: &mergedAt,
	}
	if err := UpsertPullRequestHead(ctx, pool, nil, merged); err != nil {
		t.Fatalf("store the merged head: %v", err)
	}
	if got := readMerge(t, ctx, pool, "acme/widgets", 5); got.mergeCommitSHA != mergeOfFive || !sameTime(got.mergedAt, mergedAt) {
		t.Fatalf("#5 after its merge = %+v, want merge commit %s merged at %s", got, mergeOfFive, mergedAt)
	}

	edited := mergeTestTime(t, "2026-03-02T10:00:00Z")
	later := merged
	later.Title, later.EventAt, later.MergeCommitSHA, later.MergedAt = "HEAD-5 the work, renamed", &edited, "", nil
	if err := UpsertPullRequestHead(ctx, pool, nil, later); err != nil {
		t.Fatalf("store the later write: %v", err)
	}
	got := readMerge(t, ctx, pool, "acme/widgets", 5)
	if got.title != later.Title {
		t.Fatalf("#5's title = %q, want %q: the later write did not apply, so it proves nothing about what it keeps", got.title, later.Title)
	}
	if got.mergeCommitSHA != mergeOfFive || !sameTime(got.mergedAt, mergedAt) {
		t.Fatalf("#5 after a write that carries no merge = %+v, want merge commit %s merged at %s kept", got, mergeOfFive, mergedAt)
	}

	open := PullRequestHead{
		Repo: "acme/widgets", Number: 6, HeadSHA: headOfSix, HeadRef: "legion/HEAD-6", BaseRef: "main",
		State: "open", EventAt: &mergedAt, MergeCommitSHA: mergeOfSix,
	}
	if err := UpsertPullRequestHead(ctx, pool, nil, open); err != nil {
		t.Fatalf("store the open head: %v", err)
	}
	if got := readMerge(t, ctx, pool, "acme/widgets", 6); got.mergeCommitSHA != "" || got.mergedAt != nil {
		t.Fatalf("the open #6 = %+v, want no merge commit and no merge time: GitHub's test merge is no merge", got)
	}
}

// pullRequestWebhook is the body GitHub posts for one `pull_request` event of acme/widgets: a
// merged pull request of issue's branch, carrying its merge commit and the time it merged.
func pullRequestWebhook(issue, action string, number int, head, base, mergeCommit, mergedAt, updatedAt string) map[string]any {
	return map[string]any{
		"action":     action,
		"repository": map[string]any{"full_name": "acme/widgets"},
		"pull_request": map[string]any{
			"number": number, "title": issue + " the work", "body": "",
			"html_url": "https://github.com/acme/widgets/pull/" + strconv.Itoa(number),
			"user":     map[string]any{"login": "author"},
			"state":    "closed", "merged": true, "merged_at": mergedAt, "merge_commit_sha": mergeCommit,
			"updated_at": updatedAt,
			"head": map[string]any{
				"sha": head, "ref": "legion/" + issue, "repo": map[string]any{"full_name": "acme/widgets"},
			},
			"base": map[string]any{"ref": base},
		},
	}
}

// envelopePayload is the payload the listener's normalizer makes of a GitHub webhook body, as
// the intake decodes it from the envelope it publishes.
func envelopePayload(t *testing.T, body map[string]any) map[string]string {
	t.Helper()
	envelope := contracts.GithubEnvelope(contracts.GithubEnvelopeInput{
		Event: "pull_request", Delivery: "delivery", EventID: "event", TraceID: "trace", Body: body,
	})
	var payload map[string]string
	if err := json.Unmarshal([]byte(envelope.Payload), &payload); err != nil {
		t.Fatalf("decode the envelope's payload: %v", err)
	}
	return payload
}

// The newest merge of an issue is the pull request that merged last, not the one whose newest
// event came last: an edit of a pull request merged earlier moves its event_at past a later
// merge. #6 merges first, #5 after it, and #6 is then edited, so the order by event_at and the
// order by number both answer #6, and only the time of each merge answers #5. Both writers carry
// that time: a head GitHub answered, and the envelope the listener makes of a webhook.
func TestTheNewestMergeIsTheLastToMergeNotTheLastEdited(t *testing.T) {
	t.Parallel()
	first, second, edited := "2026-03-01T10:00:00Z", "2026-03-02T10:00:00Z", "2026-03-03T10:00:00Z"
	check := func(t *testing.T, ctx context.Context, pool *store.Pool, issue string) {
		t.Helper()
		merged, err := NewAttributor().MergeOfIssue(ctx, pool, issue, HeadAnswers{})
		if err != nil {
			t.Fatalf("MergeOfIssue(%s): %v", issue, err)
		}
		if len(merged) != 2 || merged[0].Number != 5 || merged[1].Number != 6 {
			t.Fatalf("MergeOfIssue(%s) = %v, want #5 then #6: #5 merged last", issue, numbersOf(merged))
		}
		if merged[0].MergeCommitSHA != mergeOfFive || merged[0].BaseRef != "release" || merged[0].HeadSHA != headOfFive ||
			!sameTime(merged[0].MergedAt, mergeTestTime(t, second)) {
			t.Fatalf("MergeOfIssue(%s)[0] = %+v, want #5's merge commit, base, final head and time", issue, merged[0])
		}
	}

	t.Run("written as heads", func(t *testing.T) {
		t.Parallel()
		pool, ctx := deliveryTestPool(t)
		issue := seedHeadIssue(t, ctx, pool, 50)
		write := func(number int, head, base, mergeCommit, mergedAt, eventAt string) {
			t.Helper()
			merged, event := mergeTestTime(t, mergedAt), mergeTestTime(t, eventAt)
			if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
				Repo: "acme/widgets", Number: number, HeadSHA: head, HeadRef: "legion/" + issue, BaseRef: base,
				State: "merged", IssueKey: &issue, AttributionSource: "branch", AttributionComplete: true,
				EventAt: &event, MergeCommitSHA: mergeCommit, MergedAt: &merged,
			}); err != nil {
				t.Fatalf("store #%d: %v", number, err)
			}
		}
		write(6, headOfSix, "main", mergeOfSix, first, first)
		write(5, headOfFive, "release", mergeOfFive, second, second)
		write(6, headOfSix, "main", mergeOfSix, first, edited)
		check(t, ctx, pool, issue)
	})

	t.Run("delivered as envelopes", func(t *testing.T) {
		t.Parallel()
		pool, ctx := deliveryTestPool(t)
		issue := seedHeadIssue(t, ctx, pool, 51)
		intake := newIntake(tuningFor(t), nil, pool, nil, newFakeGitHub(t).newTestClient(), nil, nil, NewAttributor())
		deliver := func(number int, body map[string]any) {
			t.Helper()
			payload := envelopePayload(t, body)
			if payload["number"] != strconv.Itoa(number) {
				t.Fatalf("the envelope of #%d names number %q", number, payload["number"])
			}
			if _, err := intake.recordPullRequestHead(ctx, payload, number); err != nil {
				t.Fatalf("record #%d from its envelope: %v", number, err)
			}
		}
		deliver(6, pullRequestWebhook(issue, "closed", 6, headOfSix, "main", mergeOfSix, first, first))
		deliver(5, pullRequestWebhook(issue, "closed", 5, headOfFive, "release", mergeOfFive, second, second))
		deliver(6, pullRequestWebhook(issue, "edited", 6, headOfSix, "main", mergeOfSix, first, edited))
		check(t, ctx, pool, issue)
	})
}

// The rule this build judges by is above the rule every merged row stored before it was judged
// by, so the reconcile's rule arm offers each such row once, and its refresh stores the merge
// commit and the time GitHub answers for it. A row whose pull request GitHub no longer answers
// is stamped at the current rule and keeps no time, and neither row is offered again.
func TestTheReconcileOffersEachMergedRowOnceForItsTime(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 52)
	mergedAt := mergeTestTime(t, "2026-03-01T10:00:00Z")
	stored := mergeTestTime(t, "2026-03-01T09:00:00Z")
	for _, number := range []int{31, 32} {
		if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
			Repo: "acme/widgets", Number: number, HeadSHA: headOfFive, HeadRef: "legion/" + issue, BaseRef: "main",
			State: "merged", EventAt: &stored, CheckedAt: &stored,
		}); err != nil {
			t.Fatalf("store #%d: %v", number, err)
		}
		// The rule the release before this one stamped every row it read with.
		if _, err := pool.Exec(ctx, `
			update pull_request_heads set attribution_rule = 2 where repo = 'acme/widgets' and number = $1
		`, number); err != nil {
			t.Fatalf("make #%d a row of rule 2: %v", number, err)
		}
	}

	offered := func() map[int]bool {
		t.Helper()
		batch, err := ListStalePullRequestHeads(ctx, pool, PullRequestHeadBatch)
		if err != nil {
			t.Fatalf("list the stale heads: %v", err)
		}
		numbers := map[int]bool{}
		for _, head := range batch {
			numbers[head.Number] = true
		}
		return numbers
	}
	if got := offered(); !got[31] || !got[32] {
		t.Fatalf("the reconcile offers %v, want #31 and #32: each is a merged row of rule 2, below this build's %d",
			got, AttributionRuleVersion)
	}

	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/pulls/31", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, map[string]any{
			"number": 31, "title": issue + " the work", "body": "", "html_url": "https://github.com/acme/widgets/pull/31",
			"state": "closed", "merged": true, "merged_at": "2026-03-01T10:00:00Z", "merge_commit_sha": mergeOfFive,
			"updated_at": "2026-03-01T10:00:00Z",
			"head":       map[string]any{"ref": "legion/" + issue, "sha": headOfFive, "repo": map[string]any{"full_name": "acme/widgets"}},
			"base":       map[string]any{"ref": "main"},
		})
	})
	fake.handle("GET /repos/acme/widgets/pulls/32", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		mustEncode(t, w, map[string]any{"message": "Not Found"})
	})
	fake.handle("GET /repos/acme/widgets/pulls/{number}/commits", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{})
	})
	client := fake.newTestClient()
	now := time.Now()
	for number, refused := range map[int]bool{31: false, 32: true} {
		if err := NewAttributor().RefreshPullRequestHead(ctx, pool, client, nil, nil, "acme/widgets", number, now); refused != errors.Is(err, ErrPullRequestNotFound) || !refused && err != nil {
			t.Fatalf("refresh #%d answered %v; want GitHub's 404 returned for #32 alone", number, err)
		}
	}

	if got := readMerge(t, ctx, pool, "acme/widgets", 31); got.mergeCommitSHA != mergeOfFive || !sameTime(got.mergedAt, mergedAt) {
		t.Fatalf("#31 after its refresh = %+v, want merge commit %s merged at %s", got, mergeOfFive, mergedAt)
	}
	if got := readMerge(t, ctx, pool, "acme/widgets", 32); got.mergedAt != nil {
		t.Fatalf("#32, which GitHub answers 404 for, = %+v, want no merge time", got)
	}
	for _, number := range []int{31, 32} {
		if rule := readHead(t, ctx, pool, "acme/widgets", number).attributionRule; rule != AttributionRuleVersion {
			t.Fatalf("#%d's rule = %d, want %d, the rule this build judges by", number, rule, AttributionRuleVersion)
		}
	}
	if got := offered(); got[31] || got[32] {
		t.Fatalf("the reconcile offers %v again, want neither #31 nor #32: each was offered to this rule once", got)
	}
}

// Whether a commit holds a merge is read from GitHub once and kept for good, a no as a yes,
// since two commits never change. GitHub's compare of the commit with the merge commit answers
// it: `behind` is a yes, `diverged` a no. A read that fails tells nothing and is kept nowhere,
// so the next asks again. The answer is kept under the lowercased repository, as branch_commits
// keeps its own, so a caller that spells the repository with capitals reads it too.
func TestACommitHoldsAMergeIsReadOnceAndKeptForGood(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const (
		merge  = "abababababababababababababababababababab"
		before = "c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0"
		after  = "c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1"
		unread = "c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2"
	)
	reads := map[string]*atomic.Int32{after: {}, before: {}, unread: {}}
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/compare/{comparison}", func(w http.ResponseWriter, r *http.Request) {
		switch r.PathValue("comparison") {
		case after + "..." + merge:
			reads[after].Add(1)
			mustEncode(t, w, map[string]any{"status": "behind"})
		case before + "..." + merge:
			reads[before].Add(1)
			mustEncode(t, w, map[string]any{"status": "diverged"})
		case unread + "..." + merge:
			reads[unread].Add(1)
			w.WriteHeader(http.StatusBadGateway)
			mustEncode(t, w, map[string]any{"message": "Server Error"})
		default:
			t.Errorf("an unexpected comparison: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	client := fake.newTestClient()
	branches := &Branches{}
	now := time.Now()

	for _, row := range []struct {
		commit string
		want   HoldAnswer
	}{{after, Holds}, {before, DoesNotHold}, {unread, HoldUnknown}} {
		if got, _ := branches.CommitHolds(ctx, pool, client, "acme/widgets", row.commit, merge, now); got != row.want {
			t.Fatalf("CommitHolds(%s, %s) = %v, want %v", row.commit, merge, got, row.want)
		}
	}
	kept := func(commit string) (holds, found bool) {
		t.Helper()
		err := pool.QueryRow(ctx, `
			select holds from commit_holds where repo = 'acme/widgets' and commit_sha = $1 and merge_sha = $2
		`, commit, merge).Scan(&holds)
		if errors.Is(err, pgx.ErrNoRows) {
			return false, false
		}
		if err != nil {
			t.Fatalf("read the kept answer of %s: %v", commit, err)
		}
		return holds, true
	}
	if holds, found := kept(after); !found || !holds {
		t.Fatalf("the kept answer of %s = %v, %v; want a yes", after, holds, found)
	}
	if holds, found := kept(before); !found || holds {
		t.Fatalf("the kept answer of %s = %v, %v; want a no", before, holds, found)
	}
	if _, found := kept(unread); found {
		t.Fatalf("a read that failed kept an answer for %s, want none", unread)
	}

	later := now.Add(24 * time.Hour)
	if got, _ := branches.CommitHolds(ctx, pool, client, "Acme/Widgets", after, merge, later); got != Holds {
		t.Fatalf("CommitHolds(%s) a day later = %v, want Holds", after, got)
	}
	if got, _ := branches.CommitHolds(ctx, pool, client, "acme/widgets", before, merge, later); got != DoesNotHold {
		t.Fatalf("CommitHolds(%s) a day later = %v, want DoesNotHold", before, got)
	}
	if got, _ := branches.CommitHolds(ctx, pool, client, "acme/widgets", unread, merge, later); got != HoldUnknown {
		t.Fatalf("CommitHolds(%s) again = %v, want HoldUnknown", unread, got)
	}
	for commit, want := range map[string]int32{after: 1, before: 1, unread: 2} {
		if got := reads[commit].Load(); got != want {
			t.Errorf("GitHub was asked about %s %d times, want %d", commit, got, want)
		}
	}
}

func TestAReadOnlyComparisonStoresItsAnswerForTheNextProcess(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const (
		repo   = "acme/widgets"
		commit = "c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1"
		merge  = "abababababababababababababababababababab"
	)
	var compares atomic.Int32
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/compare/"+commit+"..."+merge, func(w http.ResponseWriter, _ *http.Request) {
		compares.Add(1)
		mustEncode(t, w, map[string]any{"status": "behind"})
	})
	for range 2 {
		branches := &Branches{}
		got, err := branches.CommitHolds(ctx, pool, fake.newTestClient(), repo, commit, merge, time.Now())
		if err != nil || got != Holds {
			t.Fatalf("read-only comparison got %v, %v; want Holds", got, err)
		}
	}
	if got := compares.Load(); got != 1 {
		t.Fatalf("read-only callers sent %d comparisons for the same pair, want 1", got)
	}
}

func TestConcurrentReadersShareOneImmutableComparison(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	const (
		repo   = "acme/widgets"
		commit = "c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1"
		merge  = "abababababababababababababababababababab"
	)
	var compares atomic.Int32
	started, duplicate, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/compare/"+commit+"..."+merge, func(w http.ResponseWriter, r *http.Request) {
		switch compares.Add(1) {
		case 1:
			close(started)
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
		case 2:
			close(duplicate)
		}
		mustEncode(t, w, map[string]any{"status": "behind"})
	})
	type read struct {
		answer HoldAnswer
		err    error
	}
	results := make(chan read, 2)
	startRead := func() {
		client := fake.newTestClient()
		go func() {
			branches := &Branches{}
			answer, err := branches.CommitHolds(ctx, pool, client, repo, commit, merge, time.Now())
			results <- read{answer, err}
		}()
	}
	startRead()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("the first comparison did not reach the fake")
	}
	startRead()
	select {
	case <-duplicate:
	case <-time.After(time.Second):
	case <-ctx.Done():
		t.Fatal("comparison did not finish within the test deadline")
	}
	close(release)
	for range 2 {
		select {
		case got := <-results:
			if got.err != nil || got.answer != Holds {
				t.Fatalf("comparison got %v, %v; want Holds", got.answer, got.err)
			}
		case <-ctx.Done():
			t.Fatal("a reader did not receive the comparison result")
		}
	}
	if got := compares.Load(); got != 1 {
		t.Fatalf("overlapping readers sent %d comparisons for the same pair, want 1", got)
	}
}

func TestConcurrentReadersShareTypedComparisonFailures(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		status int
	}{
		{"rate limit", http.StatusTooManyRequests},
		{"repository refusal", http.StatusForbidden},
		{"missing pair", http.StatusNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			const repo = "acme/widgets"
			var sends atomic.Int32
			started, release, duplicate := make(chan struct{}), make(chan struct{}), make(chan struct{})
			fake := newFakeGitHub(t)
			fake.handle("GET /repos/acme/widgets/compare/"+headOfFive+"..."+mergeOfFive, func(w http.ResponseWriter, r *http.Request) {
				switch sends.Add(1) {
				case 1:
					close(started)
					select {
					case <-release:
					case <-r.Context().Done():
						return
					}
					if tc.status == http.StatusTooManyRequests {
						w.Header().Set("Retry-After", "30")
					}
					w.WriteHeader(tc.status)
					mustEncode(t, w, map[string]any{"message": http.StatusText(tc.status)})
					return
				case 2:
					close(duplicate)
				}
				mustEncode(t, w, map[string]any{"status": "behind"})
			})
			type result struct {
				answer HoldAnswer
				err    error
			}
			startRead := func() <-chan result {
				read := make(chan result, 1)
				client := fake.newTestClient()
				go func() {
					answer, err := (&Branches{}).CommitHolds(ctx, pool, client, repo, headOfFive, mergeOfFive, time.Now())
					read <- result{answer, err}
				}()
				return read
			}
			owner := startRead()
			select {
			case <-started:
			case <-ctx.Done():
				t.Fatal("the owner did not send the comparison")
			}
			waiter := startRead()
			select {
			case <-duplicate:
				t.Fatal("a waiter sent a second comparison while the first was pending")
			case <-time.After(time.Second):
			case <-ctx.Done():
				t.Fatal("the readers did not reach the comparison")
			}
			close(release)
			for _, reader := range []<-chan result{owner, waiter} {
				select {
				case got := <-reader:
					if got.answer != HoldUnknown || got.err == nil {
						t.Fatalf("comparison got %v, %v; want unknown with a cause", got.answer, got.err)
					}
					switch tc.status {
					case http.StatusTooManyRequests:
						if limit, ok := githubapp.AsRateLimit(got.err); !ok || limit.Status != tc.status || limit.Wait != 30*time.Second {
							t.Fatalf("comparison error = %v; want a typed rate limit with a 30-second wait", got.err)
						}
					case http.StatusForbidden:
						if !RepositoryUnreadable(got.err) || pairFailure(got.err) {
							t.Fatalf("comparison error = %v; want a repository refusal, not a missing pair", got.err)
						}
					case http.StatusNotFound:
						if !RepositoryUnreadable(got.err) || !pairFailure(got.err) {
							t.Fatalf("comparison error = %v; want both the repository and missing-pair tags", got.err)
						}
					}
				case <-ctx.Done():
					t.Fatal("a reader did not receive the comparison failure")
				}
			}
			if got := sends.Load(); got != 1 {
				t.Fatalf("overlapping readers sent %d comparisons, want 1", got)
			}
			if answer, err := (&Branches{}).CommitHolds(ctx, pool, fake.newTestClient(), repo, headOfFive, mergeOfFive, time.Now()); answer != Holds || err != nil || sends.Load() != 2 {
				t.Fatalf("new reader got %v, %v after %d sends; want success from a fresh comparison", answer, err, sends.Load())
			}
		})
	}
}

func TestAnExpiredCommitComparisonAttemptCannotPublish(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	pair := commitHoldPair{"acme/widgets", headOfFive, mergeOfFive}
	attempt, claimed, err := pair.claim(ctx, pool)
	if err != nil || !claimed {
		t.Fatalf("claim for the departing owner = %t, %v", claimed, err)
	}

	// The first owner leaves without publishing. Shorten its lease on the database
	// clock so a reader can take over in this test without a production wait.
	var expiry time.Time
	err = pool.QueryRow(ctx, `
		update commit_hold_attempts set expires_at = clock_timestamp() + interval '1 second'
		where attempt = $1 returning expires_at
	`, attempt).Scan(&expiry)
	if err != nil {
		t.Fatalf("shorten the departed owner's lease: %v", err)
	}
	var sends atomic.Int32
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/compare/"+headOfFive+"..."+mergeOfFive, func(w http.ResponseWriter, r *http.Request) {
		sends.Add(1)
		var expired bool
		if err := pool.QueryRow(r.Context(), `select clock_timestamp() >= $1`, expiry).Scan(&expired); err != nil || !expired {
			t.Errorf("replacement sent before the old lease expired: expired=%t, error=%v", expired, err)
		}
		// Try to publish a stale yes while the new owner is still reading GitHub.
		if err := pair.publish(r.Context(), pool, attempt, true, time.Now(), nil); !errors.Is(err, errCommitHoldLeaseLost) {
			t.Errorf("stale attempt published: %v", err)
		}
		mustEncode(t, w, map[string]any{"status": "diverged"})
	})
	branches := &Branches{}
	if answer, err := branches.CommitHolds(ctx, pool, fake.newTestClient(), pair.repo, pair.commit, pair.merge, time.Now()); answer != DoesNotHold || err != nil {
		t.Fatalf("replacement got %v, %v; want its own no verdict", answer, err)
	}
	if answer, err := (&Branches{}).CommitHolds(ctx, pool, fake.newTestClient(), pair.repo, pair.commit, pair.merge, time.Now()); answer != DoesNotHold || err != nil || sends.Load() != 1 {
		t.Fatalf("fresh reader got %v, %v after %d sends; want the stored no after one comparison", answer, err, sends.Load())
	}
}

func TestCommitComparisonWaitRespectsTheGitHubDeadline(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	pair := commitHoldPair{"acme/widgets", headOfFive, mergeOfFive}
	if _, claimed, err := pair.claim(ctx, pool); err != nil || !claimed {
		t.Fatalf("claim for the pending owner = %t, %v", claimed, err)
	}

	cause := errors.New("the request's GitHub work ended")
	githubDeadline, stop := context.WithTimeoutCause(ctx, 100*time.Millisecond, cause)
	defer stop()
	fake := newFakeGitHub(t)
	var sends atomic.Int32
	fake.handle("GET /repos/acme/widgets/compare/"+headOfFive+"..."+mergeOfFive, func(w http.ResponseWriter, _ *http.Request) {
		sends.Add(1)
		mustEncode(t, w, map[string]any{"status": "behind"})
	})
	answer, err := (&Branches{}).CommitHolds(WithGitHubDeadline(ctx, githubDeadline), pool, fake.newTestClient(), pair.repo, pair.commit, pair.merge, time.Now())
	if answer != HoldUnknown || !errors.Is(err, cause) || ctx.Err() != nil || sends.Load() != 0 {
		t.Fatalf("waiter got %v, %v after %d comparisons (outer context %v); want its GitHub deadline, without sending", answer, err, sends.Load(), ctx.Err())
	}
}

func TestResultsComparisonCapChargesRealSendsAcrossClients(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var sends atomic.Int32
	ctx = githubrate.WithCaller(ctx, "results")
	ctx = githubapp.WithRequestObserver(ctx, func(githubapp.RequestAnswer) { sends.Add(1) })
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/compare/{comparison}", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, map[string]any{"status": "behind"})
	})
	first := fake.newTestClient(githubapp.WithLimits(ratelimit.New(pool)))
	second := fake.newTestClient(githubapp.WithLimits(ratelimit.New(pool)))
	const (
		repo  = "acme/widgets"
		merge = "abababababababababababababababababababab"
	)
	branches := &Branches{}
	for i := 1; i <= 61; i++ {
		client := first
		if i%2 == 0 {
			client = second
		}
		answer, err := branches.CommitHolds(ctx, pool, client, repo, fmt.Sprintf("%040x", i), merge, time.Now())
		if err != nil {
			if answer != HoldUnknown || !errors.Is(err, githubapp.ErrComparisonBudgetExhausted) {
				t.Fatalf("comparison %d got %v, %v; want the exhausted-budget cause", i, answer, err)
			}
			if got := sends.Load(); got != 60 {
				t.Fatalf("exhausted after %d actual HTTP sends, want 60", got)
			}
			cold := fake.newTestClient(githubapp.WithLimits(ratelimit.New(pool)))
			answer, err = branches.CommitHolds(ctx, pool, cold, repo, fmt.Sprintf("%040x", 62), merge, time.Now())
			if sends.Load() != 60 || answer != HoldUnknown || !errors.Is(err, githubapp.ErrComparisonBudgetExhausted) {
				t.Fatalf("after exhaustion, cold client returned %v, %v with %d total HTTP sends", answer, err, sends.Load())
			}
			answer, err = branches.CommitHolds(ctx, pool, cold, repo, fmt.Sprintf("%040x", 1), merge, time.Now())
			if sends.Load() != 60 || answer != Holds || err != nil {
				t.Fatalf("after exhaustion, stored comparison returned %v, %v with %d total HTTP sends", answer, err, sends.Load())
			}
			return
		}
		if answer != Holds {
			t.Fatalf("comparison %d got %v, want Holds", i, answer)
		}
	}
	t.Fatalf("sent %d HTTP requests without exhausting the 60-send comparison share", sends.Load())
}

func TestAnIncompleteComparisonResponseCannotBecomeAStoredNo(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const (
		repo   = "acme/widgets"
		commit = "c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1"
		merge  = "abababababababababababababababababababab"
	)
	var sent atomic.Int32
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/compare/"+commit+"..."+merge, func(w http.ResponseWriter, _ *http.Request) {
		if sent.Add(1) == 1 {
			mustEncode(t, w, map[string]any{})
			return
		}
		mustEncode(t, w, map[string]any{"status": "behind"})
	})
	client := fake.newTestClient()
	branches := &Branches{}
	if answer, err := branches.CommitHolds(ctx, pool, client, repo, commit, merge, time.Now()); answer != HoldUnknown || err == nil {
		t.Fatalf("incomplete comparison = %v, %v; want unknown with a cause", answer, err)
	}
	if answer, err := branches.CommitHolds(ctx, pool, client, repo, commit, merge, time.Now()); answer != Holds || err != nil {
		t.Fatalf("valid comparison after incomplete response = %v, %v; want holds", answer, err)
	}
	if sent.Load() != 2 {
		t.Fatalf("sent %d comparisons, want one incomplete and one valid", sent.Load())
	}
}

// The landing of a branch on the base it merged into is a merged pull request whose head is
// that branch: LandingOf lists each, newest merge first, with its merge commit and final head,
// whatever spelling of the repository its row carries. A pull request still open from that
// branch, one merged from another branch and one of another repository are none of it.
func TestTheLandingOfABranchIsItsNewestMergedPullRequestWhoseFinalHeadHoldsTheMerge(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const branch = "legion/ACME-0"
	write := func(repo string, number int, head, headRef, state, mergeCommit, mergedAt, eventAt string) {
		t.Helper()
		event := mergeTestTime(t, eventAt)
		row := PullRequestHead{
			Repo: repo, Number: number, HeadSHA: head, HeadRef: headRef, BaseRef: "main", State: state,
			EventAt: &event, MergeCommitSHA: mergeCommit,
		}
		if mergedAt != "" {
			merged := mergeTestTime(t, mergedAt)
			row.MergedAt = &merged
		}
		if err := UpsertPullRequestHead(ctx, pool, nil, row); err != nil {
			t.Fatalf("store %s#%d: %v", repo, number, err)
		}
	}
	write("Acme/Widgets", 7, headOfSeven, branch, "merged", mergeOfSeven, "2026-03-01T10:00:00Z", "2026-03-01T10:00:00Z")
	write("acme/widgets", 6, headOfSix, branch, "merged", mergeOfSix, "2026-03-03T10:00:00Z", "2026-03-03T10:00:00Z")
	write("acme/widgets", 5, headOfFive, branch, "merged", mergeOfFive, "2026-03-02T10:00:00Z", "2026-03-04T10:00:00Z")
	write("acme/widgets", 8, headOfFive, branch, "open", "", "", "2026-03-05T10:00:00Z")
	write("acme/widgets", 9, headOfFive, "legion/ACME-9", "merged", mergeOfFive, "2026-03-05T10:00:00Z", "2026-03-05T10:00:00Z")
	write("acme/tools", 10, headOfFive, branch, "merged", mergeOfFive, "2026-03-05T10:00:00Z", "2026-03-05T10:00:00Z")

	landed, err := LandingOf(ctx, pool, "acme/widgets", branch, HeadAnswers{})
	if err != nil {
		t.Fatalf("LandingOf(%s): %v", branch, err)
	}
	if got := numbersOf(landed); len(got) != 3 || got[0] != 6 || got[1] != 5 || got[2] != 7 {
		t.Fatalf("LandingOf(%s) = %v, want #6, #5, #7: the order each merged", branch, got)
	}
	for i, want := range []struct{ merge, head string }{{mergeOfSix, headOfSix}, {mergeOfFive, headOfFive}, {mergeOfSeven, headOfSeven}} {
		if landed[i].MergeCommitSHA != want.merge || landed[i].HeadSHA != want.head || landed[i].BaseRef != "main" {
			t.Fatalf("LandingOf(%s)[%d] = %+v, want merge commit %s, final head %s, base main", branch, i, landed[i], want.merge, want.head)
		}
	}
}

// An issue's merge in a repository it links a pull request of is the newest of the merged pull
// requests it links there: MergeIn lists them, newest merge first, with each one's base. Asked of
// the issue's own repository, which no link of it can name, it answers nothing.
func TestTheLinkedMergeIsTheNewestLinkedPullRequestsMerge(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 53)
	for _, url := range []string{"https://github.com/acme/tools/pull/9", "https://github.com/acme/tools/pull/10"} {
		if _, err := pool.Exec(ctx, `
			insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'github')
		`, issue, url); err != nil {
			t.Fatalf("link %s to %s: %v", issue, url, err)
		}
	}
	write := func(number int, head, base, mergeCommit, mergedAt, eventAt string) {
		t.Helper()
		merged, event := mergeTestTime(t, mergedAt), mergeTestTime(t, eventAt)
		if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
			Repo: "acme/tools", Number: number, HeadSHA: head, HeadRef: "legion/" + issue, BaseRef: base,
			State: "merged", EventAt: &event, MergeCommitSHA: mergeCommit, MergedAt: &merged,
		}); err != nil {
			t.Fatalf("store acme/tools#%d: %v", number, err)
		}
	}
	// #10 merged first and was edited last, so the order by event_at and the order by number
	// both answer #10.
	write(10, headOfSix, "release", mergeOfSix, "2026-03-01T10:00:00Z", "2026-03-03T10:00:00Z")
	write(9, headOfFive, "main", mergeOfFive, "2026-03-02T10:00:00Z", "2026-03-02T10:00:00Z")

	linked, err := NewAttributor().MergeIn(ctx, pool, issue, "acme/tools", HeadAnswers{})
	if err != nil {
		t.Fatalf("MergeIn(%s, acme/tools): %v", issue, err)
	}
	if got := numbersOf(linked); len(got) != 2 || got[0] != 9 || got[1] != 10 {
		t.Fatalf("MergeIn(%s, acme/tools) = %v, want #9 then #10: #9 merged last", issue, got)
	}
	if linked[0].MergeCommitSHA != mergeOfFive || linked[0].BaseRef != "main" || linked[0].HeadSHA != headOfFive {
		t.Fatalf("MergeIn(%s, acme/tools)[0] = %+v, want #9's merge commit, base and final head", issue, linked[0])
	}
	own, err := NewAttributor().MergeIn(ctx, pool, issue, "acme/widgets", HeadAnswers{})
	if err != nil || len(own) != 0 {
		t.Fatalf("MergeIn(%s, acme/widgets) = %v, %v; want none: it is the issue's own repository", issue, numbersOf(own), err)
	}
}

// The merged pull request that merged last holds the lowest MergeRank among an issue's heads
// (HeadsAttributedTo), by NewestMergeFirst, across every repository, and so within each
// repository too, its name compared without case. The issue holds acme/widgets#5, which merged
// last there; acme/widgets#6, which merged before it, with the higher number; Acme/Widgets#7, the
// same repository spelled with capitals, which merged between them; acme/tools#9, which merged
// after all three; and acme/tools#10, which is open. The lowest rank of the merged heads names #9
// in the issue, and #5 and #9 in their repositories: never #6 or #7, which an order by number or
// a repository compared with its case would name.
func TestTheMergeRankNamesTheNewestMergeInTheIssueAndInEachRepository(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 54)
	write := func(repo string, number int, head, state, mergedAt string) {
		t.Helper()
		row := PullRequestHead{
			Repo: repo, Number: number, HeadSHA: head, HeadRef: "legion/" + issue, BaseRef: "main",
			State: state, IssueKey: &issue, AttributionSource: "branch", AttributionComplete: true,
		}
		if mergedAt != "" {
			merged := mergeTestTime(t, mergedAt)
			row.EventAt, row.MergedAt = &merged, &merged
		}
		if err := UpsertPullRequestHead(ctx, pool, nil, row); err != nil {
			t.Fatalf("store %s#%d: %v", repo, number, err)
		}
	}
	write("acme/widgets", 6, headOfSix, "merged", "2026-03-01T10:00:00Z")
	write("Acme/Widgets", 7, headOfSeven, "merged", "2026-03-02T10:00:00Z")
	write("acme/widgets", 5, headOfFive, "merged", "2026-03-03T10:00:00Z")
	write("acme/tools", 9, headOfNine, "merged", "2026-03-04T10:00:00Z")
	write("acme/tools", 10, headOfTen, "open", "")

	heads, err := NewAttributor().HeadsAttributedTo(ctx, pool, issue, HeadAnswers{})
	if err != nil {
		t.Fatalf("HeadsAttributedTo(%s): %v", issue, err)
	}
	if len(heads) != 5 {
		t.Fatalf("HeadsAttributedTo(%s) = %+v, want the five pull requests stored for it", issue, heads)
	}
	// newest names the merged head of the lowest MergeRank of each group: "" for the whole issue,
	// and each repository under its lower-cased name.
	newest, rank := map[string]string{}, map[string]int{}
	for _, head := range heads {
		if head.Open {
			continue
		}
		name := head.Repo + "#" + strconv.Itoa(head.Number)
		for _, group := range []string{"", strings.ToLower(head.Repo)} {
			if held, ranked := rank[group]; !ranked || head.MergeRank < held {
				rank[group], newest[group] = head.MergeRank, name
			}
		}
	}
	if newest[""] != "acme/tools#9" {
		t.Errorf("the lowest MergeRank of the issue's merged heads names %s, want acme/tools#9: it merged last of the issue's pull requests", newest[""])
	}
	if len(newest) != 3 || newest["acme/widgets"] != "acme/widgets#5" || newest["acme/tools"] != "acme/tools#9" {
		t.Errorf("the lowest MergeRank in each repository names %v, want acme/widgets#5 and acme/tools#9: each merged last in its repository", newest)
	}
}

// Two merged pull requests of one number and one merge time in two repositories are ordered by
// repository (NewestMergeFirst) in the reads that take rows in scan order: NewestPullRequestHead
// and MergeOfIssue. acme/z#70 is written first, so a sequential scan meets it first, and at the
// lower head commit, so the index on (issue_key, head_sha) does too. Each read runs as planned and
// again with index scans off; without the repository key the scan order decides and a read
// answers acme/z#70, and with the key every plan answers acme/a#70.
func TestTheNewestMergeReadsBreakATieByRepository(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 318)
	merged := mergeTestTime(t, "2026-03-01T10:00:00Z")
	for _, row := range []PullRequestHead{
		{Repo: "acme/z", Number: 70, HeadSHA: headOfFive},
		{Repo: "acme/a", Number: 70, HeadSHA: headOfTen},
	} {
		row.HeadRef, row.BaseRef, row.State = "part", "main", "merged"
		row.IssueKey, row.AttributionSource, row.AttributionComplete = &issue, "branch", true
		row.EventAt, row.MergedAt = &merged, &merged
		if err := UpsertPullRequestHead(ctx, pool, nil, row); err != nil {
			t.Fatalf("store %s#%d: %v", row.Repo, row.Number, err)
		}
	}
	read := func(plan string, q store.Queryer) {
		t.Helper()
		newest, found, err := NewestPullRequestHead(ctx, q, issue, HeadAnswers{})
		if err != nil || !found || newest != (NewestHead{Repo: "acme/a", Number: 70, HeadSHA: headOfTen}) {
			t.Errorf("%s: NewestPullRequestHead(%s) = %+v, %t, %v; want acme/a#70 at %s", plan, issue, newest, found, err, headOfTen)
		}
		pulls, err := NewAttributor().MergeOfIssue(ctx, q, issue, HeadAnswers{})
		if err != nil || len(pulls) != 2 || pulls[0].Repo != "acme/a" || pulls[1].Repo != "acme/z" {
			t.Errorf("%s: MergeOfIssue(%s) = %+v, %v; want acme/a#70 then acme/z#70", plan, issue, pulls, err)
		}
	}
	read("as planned", pool)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `set local enable_indexscan = off; set local enable_bitmapscan = off; set local enable_indexonlyscan = off`); err != nil {
		t.Fatalf("turn index scans off: %v", err)
	}
	read("sequential scan", tx)
}

// One merged pull request is read by its repository, compared without case, and its number, with
// what MergeOfIssue reads of each: the read a results read makes of a row it has just refreshed,
// to learn the merge commit and the time the refresh stored. An open pull request, a number with
// no row and a pull request of another repository are none.
func TestAMergedPullRequestIsReadByItsRepositoryAndNumber(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	mergedAt := mergeTestTime(t, "2026-03-01T10:00:00Z")
	for _, row := range []PullRequestHead{
		{Repo: "acme/widgets", Number: 5, HeadSHA: headOfFive, HeadRef: "legion/HEAD-5", BaseRef: "release", State: "merged",
			EventAt: &mergedAt, MergeCommitSHA: mergeOfFive, MergedAt: &mergedAt},
		{Repo: "acme/widgets", Number: 6, HeadSHA: headOfSix, HeadRef: "legion/HEAD-6", BaseRef: "main", State: "open",
			EventAt: &mergedAt},
		{Repo: "acme/tools", Number: 7, HeadSHA: headOfSeven, HeadRef: "legion/HEAD-7", BaseRef: "main", State: "merged",
			EventAt: &mergedAt, MergeCommitSHA: mergeOfSeven, MergedAt: &mergedAt},
	} {
		if err := UpsertPullRequestHead(ctx, pool, nil, row); err != nil {
			t.Fatalf("store %s#%d: %v", row.Repo, row.Number, err)
		}
	}
	pull, found, err := MergedPullRequestOf(ctx, pool, "Acme/Widgets", 5, HeadAnswers{})
	if err != nil || !found {
		t.Fatalf("MergedPullRequestOf(Acme/Widgets, 5) = %+v, %v, %v; want acme/widgets#5", pull, found, err)
	}
	if pull.Repo != "acme/widgets" || pull.Number != 5 || pull.BaseRef != "release" || pull.HeadSHA != headOfFive ||
		pull.MergeCommitSHA != mergeOfFive || !sameTime(pull.MergedAt, mergedAt) || pull.AttributionRule != AttributionRuleVersion {
		t.Fatalf("MergedPullRequestOf(Acme/Widgets, 5) = %+v, want #5's base, final head, merge commit, time and rule", pull)
	}
	for _, none := range []struct {
		repo   string
		number int
	}{{"acme/widgets", 6}, {"acme/widgets", 7}, {"acme/tools", 5}} {
		if pull, found, err := MergedPullRequestOf(ctx, pool, none.repo, none.number, HeadAnswers{}); err != nil || found {
			t.Fatalf("MergedPullRequestOf(%s, %d) = %+v, %v, %v; want no merged pull request", none.repo, none.number, pull, found, err)
		}
	}
}
