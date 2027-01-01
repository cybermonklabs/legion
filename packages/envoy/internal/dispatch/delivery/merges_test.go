package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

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

func mergeTestTime(t *testing.T, value string) time.Time {
	t.Helper()
	at, err := time.Parse(time.RFC3339, value)
	if err != nil {
		t.Fatalf("read the time %q: %v", value, err)
	}
	return at
}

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

func numbersOf(merged []MergedPullRequest) []int {
	numbers := make([]int, len(merged))
	for i, pull := range merged {
		numbers[i] = pull.Number
	}
	return numbers
}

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

func TestTheNewestMergeIsTheLastToMergeNotTheLastEdited(t *testing.T) {
	t.Parallel()
	first, second, edited := "2026-03-01T10:00:00Z", "2026-03-02T10:00:00Z", "2026-03-03T10:00:00Z"
	check := func(t *testing.T, ctx context.Context, pool *store.Pool, issue string) {
		t.Helper()
		merged, err := NewAttributor().MergeOfIssue(ctx, pool, issue, store.RepositoryWalk{}, HeadAnswers{})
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
	for _, number := range []int{31, 32} {
		if err := NewAttributor().RefreshPullRequestHead(ctx, pool, client, nil, nil, "acme/widgets", number, now); err != nil {
			t.Fatalf("refresh #%d: %v", number, err)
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
		if got, _ := branches.CommitHolds(ctx, pool, client, nil, "acme/widgets", row.commit, merge, now, false); got != row.want {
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
	if got, _ := branches.CommitHolds(ctx, pool, client, nil, "Acme/Widgets", after, merge, later, false); got != Holds {
		t.Fatalf("CommitHolds(%s) a day later = %v, want Holds", after, got)
	}
	if got, _ := branches.CommitHolds(ctx, pool, client, nil, "acme/widgets", before, merge, later, false); got != DoesNotHold {
		t.Fatalf("CommitHolds(%s) a day later = %v, want DoesNotHold", before, got)
	}
	if got, err := branches.CommitHolds(ctx, pool, client, nil, "acme/widgets", unread, merge, later, false); got != HoldUnknown || err == nil {
		t.Fatalf("CommitHolds(%s) again = %v, %v; want HoldUnknown and the read's error", unread, got, err)
	}
	if got, err := branches.CommitHolds(ctx, pool, nil, nil, "acme/widgets", unread, merge, later, false); got != HoldUnknown || !errors.Is(err, githubapp.ErrNoAppKey) {
		t.Fatalf("CommitHolds(%s) with no reader = %v, %v; want HoldUnknown and %v", unread, got, err, githubapp.ErrNoAppKey)
	}
	failed, cancel := context.WithCancel(ctx)
	cancel()
	if got, err := branches.CommitHolds(failed, pool, nil, nil, "acme/widgets", unread, merge, later, false); got != HoldUnknown ||
		!errors.Is(err, context.Canceled) || errors.Is(err, githubapp.ErrNoAppKey) {
		t.Fatalf("CommitHolds(%s) with a failed store read and no reader = %v, %v; want HoldUnknown and the store read's error", unread, got, err)
	}
	for commit, want := range map[string]int32{after: 1, before: 1, unread: 2} {
		if got := reads[commit].Load(); got != want {
			t.Errorf("GitHub was asked about %s %d times, want %d", commit, got, want)
		}
	}
}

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
	// A rename keeps a repository's GitHub id, so a read that crosses names takes a landing stored
	// under the new name by it.
	renamedAt := mergeTestTime(t, "2026-03-06T10:00:00Z")
	if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
		Repo: "acme/widgets-renamed", Number: 11, HeadSHA: headOfFive, HeadRef: branch, BaseRef: "main", State: "merged",
		EventAt: &renamedAt, MergeCommitSHA: mergeOfFive, MergedAt: &renamedAt, PullRepositoryID: 41, PullRequestID: 4111,
	}); err != nil {
		t.Fatalf("store acme/widgets-renamed#11: %v", err)
	}
	// A read that crosses names takes only the landing that carries its id: a landing without an id
	// may be a pull request of a repository that took the old name.
	crossed := store.RepositoryWalk{Source: "acme/widgets", Expected: 41, Crossed: true}
	if byID, err := LandingOf(ctx, pool, crossed, branch, HeadAnswers{}); err != nil || !slices.Equal(numbersOf(byID), []int{11}) {
		t.Fatalf("LandingOf(%s) for a walk %+v = %v, %v; want #11 alone", branch, crossed, numbersOf(byID), err)
	}
	// A read that does not cross names takes each landing under its name, and none under another
	// name, though it carries the id the read expects, as main takes none there.
	for _, walk := range []store.RepositoryWalk{{Source: "acme/widgets", Expected: 41}, {Source: "acme/widgets", Expected: 42}} {
		if byName, err := LandingOf(ctx, pool, walk, branch, HeadAnswers{}); err != nil || !slices.Equal(numbersOf(byName), []int{6, 5, 7}) {
			t.Fatalf("LandingOf(%s) for a walk %+v = %v, %v; want #6, #5, #7", branch, walk, numbersOf(byName), err)
		}
	}

	landed, err := LandingOf(ctx, pool, store.RepositoryWalk{Source: "acme/widgets"}, branch, HeadAnswers{})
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
	write(10, headOfSix, "release", mergeOfSix, "2026-03-01T10:00:00Z", "2026-03-03T10:00:00Z")
	write(9, headOfFive, "main", mergeOfFive, "2026-03-02T10:00:00Z", "2026-03-02T10:00:00Z")

	linked, err := NewAttributor().MergeIn(ctx, pool, issue, "acme/tools", store.RepositoryWalk{}, HeadAnswers{})
	if err != nil {
		t.Fatalf("MergeIn(%s, acme/tools): %v", issue, err)
	}
	if got := numbersOf(linked); len(got) != 2 || got[0] != 9 || got[1] != 10 {
		t.Fatalf("MergeIn(%s, acme/tools) = %v, want #9 then #10: #9 merged last", issue, got)
	}
	if linked[0].MergeCommitSHA != mergeOfFive || linked[0].BaseRef != "main" || linked[0].HeadSHA != headOfFive {
		t.Fatalf("MergeIn(%s, acme/tools)[0] = %+v, want #9's merge commit, base and final head", issue, linked[0])
	}
	own, err := NewAttributor().MergeIn(ctx, pool, issue, "acme/widgets", store.RepositoryWalk{}, HeadAnswers{})
	if err != nil || len(own) != 0 {
		t.Fatalf("MergeIn(%s, acme/widgets) = %v, %v; want none: it is the issue's own repository", issue, numbersOf(own), err)
	}
}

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

	heads, err := NewAttributor().HeadsAttributedTo(ctx, pool, issue, HeadAnswers{}, nil, nil)
	if err != nil {
		t.Fatalf("HeadsAttributedTo(%s): %v", issue, err)
	}
	if len(heads) != 5 {
		t.Fatalf("HeadsAttributedTo(%s) = %+v, want the five pull requests stored for it", issue, heads)
	}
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
		pulls, err := NewAttributor().MergeOfIssue(ctx, q, issue, store.RepositoryWalk{}, HeadAnswers{})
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
	pull, found, err := MergedPullRequestOf(ctx, pool, "Acme/Widgets", 5, store.RepositoryWalk{}, HeadAnswers{})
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
		if pull, found, err := MergedPullRequestOf(ctx, pool, none.repo, none.number, store.RepositoryWalk{}, HeadAnswers{}); err != nil || found {
			t.Fatalf("MergedPullRequestOf(%s, %d) = %+v, %v, %v; want no merged pull request", none.repo, none.number, pull, found, err)
		}
	}
}

// A merge is followed through a joiner of its own repository as the read's walk takes the joiner
// (store.RepositoryWalk). A walk that does not cross names follows every joiner under the merge's
// name, as main does, even one that carries another id, and none under another name (review round 9,
// finding 3). A walk that crosses names follows only a joiner that carries the
// repository's id: a rename keeps the id, so a joiner stored under the new name counts, and one
// without an id does not. The landed merge carries the id its own row holds.
func TestAMergeIsFollowedThroughAJoinerOfItsOwnRepositoryByItsGitHubID(t *testing.T) {
	t.Parallel()
	const (
		base           = "legion/HEAD-70"
		own, other     = int64(41), int64(42)
		headOfSeventy  = "a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7"
		mergeOfSeventy = "b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7"
		mergeOfJoiner  = "c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8"
	)
	stays := store.RepositoryWalk{}
	crosses := store.RepositoryWalk{Source: "acme/widgets", Expected: own, Crossed: true}
	for _, tc := range []struct {
		name         string
		repo         string
		repositoryID int64
		walk         store.RepositoryWalk
		wantThrough  bool
	}{
		{name: "a pull request of the repository that took the old name, in a read that does not cross names", repo: "acme/widgets", repositoryID: other, walk: stays, wantThrough: true},
		{name: "a pull request of the repository that took the old name, in a read that crosses names", repo: "acme/widgets", repositoryID: other, walk: crosses},
		{name: "a joiner stored under the new name, in a read that does not cross names", repo: "acme/widgets-renamed", repositoryID: own, walk: stays},
		{name: "a joiner stored under the new name, in a read that crosses names", repo: "acme/widgets-renamed", repositoryID: own, walk: crosses, wantThrough: true},
		{name: "a joiner under the old name that carries no id, in a read that does not cross names", repo: "acme/widgets", walk: stays, wantThrough: true},
		{name: "a joiner under the old name that carries no id, in a read that crosses names", repo: "acme/widgets", walk: crosses},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			mergedAt := mergeTestTime(t, "2026-03-01T10:00:00Z")
			joinedAt := mergeTestTime(t, "2026-03-02T10:00:00Z")
			joiner := PullRequestHead{
				Repo: tc.repo, Number: 80, HeadSHA: mergeOfSeventy, HeadRef: "merge-queue/80", BaseRef: base, State: "merged",
				EventAt: &joinedAt, MergeCommitSHA: mergeOfJoiner, MergedAt: &joinedAt,
			}
			if tc.repositoryID > 0 {
				joiner.PullRepositoryID, joiner.PullRequestID = tc.repositoryID, tc.repositoryID*100+80
			}
			for _, row := range []PullRequestHead{{
				Repo: "acme/widgets", Number: 70, HeadSHA: headOfSeventy, HeadRef: "legion/HEAD-7", BaseRef: base, State: "merged",
				EventAt: &mergedAt, MergeCommitSHA: mergeOfSeventy, MergedAt: &mergedAt, PullRepositoryID: own, PullRequestID: own*100 + 70,
			}, joiner} {
				if err := UpsertPullRequestHead(ctx, pool, nil, row); err != nil {
					t.Fatalf("store %s#%d: %v", row.Repo, row.Number, err)
				}
			}
			pull, found, err := MergedPullRequestOf(ctx, pool, "acme/widgets", 70, tc.walk, HeadAnswers{})
			if err != nil || !found {
				t.Fatalf("MergedPullRequestOf(acme/widgets, 70) = %+v, %t, %v; want acme/widgets#70", pull, found, err)
			}
			if pull.MergedThrough != tc.wantThrough {
				t.Errorf("acme/widgets#70 merged through %s#80 = %t, want %t", tc.repo, pull.MergedThrough, tc.wantThrough)
			}
			wantRepo, wantCommit, wantID := "acme/widgets", mergeOfSeventy, own
			if tc.wantThrough {
				wantRepo, wantCommit, wantID = tc.repo, mergeOfJoiner, tc.repositoryID
			}
			if landed, known := pull.LandedMerge(); !known || landed.Repo != wantRepo || landed.MergeCommitSHA != wantCommit || landed.RepositoryID != wantID {
				t.Errorf("acme/widgets#70 landed at %s#%d's merge %s with the repository id %d (known %t), want %s's merge %s with the id %d",
					landed.Repo, landed.Number, landed.MergeCommitSHA, landed.RepositoryID, known, wantRepo, wantCommit, wantID)
			}
			if wantOther := tc.wantThrough && tc.repo != "acme/widgets"; pull.OtherName != wantOther {
				t.Errorf("acme/widgets#70 read with %s#80 under another name = %t, want %t", tc.repo, pull.OtherName, wantOther)
			}
		})
	}
}

// A read's walk takes each joiner by one condition that does not change during the walk
// (store.RepositoryWalk). A walk that crosses names follows only joiners that carry the id it
// expects: a joiner without an id under the old name may be a pull request of the repository that
// took the name, so it lands no merge. A walk that does not cross names follows every joiner under
// its name, as main does, with an id or without one (review round 9, finding 3). The landed merge
// carries the id its own row holds.
func TestAJoinerWithoutAGitHubIDDoesNotBridgeTwoRepositories(t *testing.T) {
	t.Parallel()
	const (
		base       = "main"
		own, other = int64(41), int64(42)
	)
	crosses := store.RepositoryWalk{Source: "acme/widgets", Expected: own, Crossed: true}
	for _, tc := range []struct {
		name       string
		source     string
		walk       store.RepositoryWalk
		rows       []PullRequestHead
		wantNumber int
		wantID     int64
		wantOther  bool
	}{{
		name:   "a read that crosses names, through a joiner without an id to one of another id",
		source: "acme/widgets-renamed",
		walk:   crosses,
		rows: []PullRequestHead{
			{Repo: "acme/widgets-renamed", Number: 70, PullRepositoryID: own},
			{Repo: "acme/widgets", Number: 80, PullRepositoryID: own},
			{Repo: "acme/widgets", Number: 90},
			{Repo: "acme/widgets", Number: 100, PullRepositoryID: other},
		},
		wantNumber: 80, wantID: own, wantOther: true,
	}, {
		name:   "a read that does not cross names, through a joiner without an id to one of another id",
		source: "acme/widgets",
		rows: []PullRequestHead{
			{Repo: "acme/widgets", Number: 70, PullRepositoryID: own},
			{Repo: "acme/widgets", Number: 90},
			{Repo: "acme/widgets", Number: 100, PullRepositoryID: other},
		},
		wantNumber: 100, wantID: other,
	}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			head := strings.Repeat("a", 40)
			for k, row := range tc.rows {
				at := mergeTestTime(t, fmt.Sprintf("2026-03-0%dT10:00:00Z", k+1))
				row.HeadSHA, row.HeadRef, row.BaseRef, row.State = head, fmt.Sprintf("work/%d", row.Number), base, "merged"
				row.MergeCommitSHA, row.EventAt, row.MergedAt = fmt.Sprintf("%040d", row.Number), &at, &at
				if row.PullRepositoryID > 0 {
					row.PullRequestID = row.PullRepositoryID*1000 + int64(row.Number)
				}
				if err := UpsertPullRequestHead(ctx, pool, nil, row); err != nil {
					t.Fatalf("store %s#%d: %v", row.Repo, row.Number, err)
				}
				head = row.MergeCommitSHA
			}
			pull, found, err := MergedPullRequestOf(ctx, pool, tc.source, 70, tc.walk, HeadAnswers{})
			if err != nil {
				t.Fatalf("MergedPullRequestOf(%s, 70): %v", tc.source, err)
			}
			if !found {
				t.Fatalf("MergedPullRequestOf(%s, 70) found no merge for a walk %+v; want %s#70", tc.source, tc.walk, tc.source)
			}
			wantMerge := fmt.Sprintf("%040d", tc.wantNumber)
			wantThrough := tc.wantNumber != 70
			if landed, known := pull.LandedMerge(); pull.MergedThrough != wantThrough || !known || landed.Number != tc.wantNumber || landed.MergeCommitSHA != wantMerge || landed.RepositoryID != tc.wantID {
				t.Errorf("%s#70 merged through %t, landed at %s#%d's merge %s with the repository id %d (known %t); want merged through %t, #%d's merge with the id %d",
					tc.source, pull.MergedThrough, landed.Repo, landed.Number, landed.MergeCommitSHA, landed.RepositoryID, known, wantThrough, tc.wantNumber, tc.wantID)
			}
			if pull.OtherName != tc.wantOther {
				t.Errorf("%s#70 or a pull request it merged through is under another name than the walk's = %t, want %t", tc.source, pull.OtherName, tc.wantOther)
			}
		})
	}
}

// The exact-row read a results read makes of a row it has just refreshed (MergedPullRequestOf) takes
// the row itself as the read's walk takes every row (store.WalkTakes), as LandingOf does. A refresh
// can store a pull request of the repository that took the old name at the name and number of a row
// the read took, with that repository's id or with none: a read that crosses names reads no merge
// there. A read that does not cross names reads no merge under another name. A walk with no source
// takes the row as it is stored.
func TestAnExactRowReadTakesTheRowAsTheReadsWalkTakesEveryRow(t *testing.T) {
	t.Parallel()
	const own, other = int64(41), int64(42)
	crosses := store.RepositoryWalk{Source: "acme/widgets", Expected: own, Crossed: true}
	stays := store.RepositoryWalk{Source: "acme/widgets", Expected: own}
	for _, tc := range []struct {
		name      string
		repo      string
		id        int64
		walk      store.RepositoryWalk
		wantFound bool
	}{
		{name: "a read that crosses names, a row without an id", repo: "acme/widgets", walk: crosses},
		{name: "a read that crosses names, a row of another id", repo: "acme/widgets", id: other, walk: crosses},
		{name: "a read that crosses names, a row of the id under the new name", repo: "acme/widgets-renamed", id: own, walk: crosses, wantFound: true},
		{name: "a read that does not cross names, a row of the id under the new name", repo: "acme/widgets-renamed", id: own, walk: stays},
		{name: "a read that does not cross names, a row without an id under its name", repo: "acme/widgets", walk: stays, wantFound: true},
		{name: "a walk with no source, a row without an id", repo: "acme/widgets", wantFound: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			at := mergeTestTime(t, "2026-03-01T10:00:00Z")
			row := PullRequestHead{
				Repo: tc.repo, Number: 70, HeadSHA: strings.Repeat("a", 40), HeadRef: "work/70", BaseRef: "main", State: "merged",
				MergeCommitSHA: fmt.Sprintf("%040d", 70), EventAt: &at, MergedAt: &at, PullRepositoryID: tc.id,
			}
			if tc.id > 0 {
				row.PullRequestID = tc.id*1000 + 70
			}
			if err := UpsertPullRequestHead(ctx, pool, nil, row); err != nil {
				t.Fatalf("store %s#70: %v", tc.repo, err)
			}
			pull, found, err := MergedPullRequestOf(ctx, pool, tc.repo, 70, tc.walk, HeadAnswers{})
			if err != nil || found != tc.wantFound {
				t.Fatalf("MergedPullRequestOf(%s, 70) for a walk %+v = %+v, found %t, %v; want found %t", tc.repo, tc.walk, pull, found, err, tc.wantFound)
			}
			if found && (pull.Repo != tc.repo || pull.RepositoryID != tc.id) {
				t.Errorf("MergedPullRequestOf(%s, 70) read %s with the id %d; want %s with the id %d", tc.repo, pull.Repo, pull.RepositoryID, tc.repo, tc.id)
			}
		})
	}
}

// The attributed walk (store.AttributedPullRequestMergeTargetJoin) does not cross names, as on main:
// it follows only joiners under the attributed pull request's name that carry its repository id and
// a pull request id of their own. Whether its last pull request merged through one more is asked by
// the condition every walk takes rows by (store.RepositoryWalk): every joiner under the name counts,
// with or without an id, as on main, so the last merge is not the delivered one.
func TestTheAttributedWalkDoesNotCrossNames(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		joinedAs   string
		lastID     int64
		wantLanded bool
	}{
		{name: "the joiners are stored under the new name", joinedAs: "acme/widgets-renamed"},
		{name: "every row is stored under the attributed pull request's name", joinedAs: deliveryRepo},
		{name: "the last joiner carries another repository's id", joinedAs: deliveryRepo, lastID: 4242},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			issue := seedHeadIssue(t, ctx, pool, 61)
			head := strings.Repeat("a", 40)
			for k, number := range []int{70, 80, 90} {
				row := attributedHeadRow(number, &issue, sourceTitleBody)
				at := mergeTestTime(t, fmt.Sprintf("2026-03-0%dT10:00:00Z", k+1))
				row.State, row.HeadSHA, row.MergeCommitSHA, row.EventAt, row.MergedAt = "merged", head, fmt.Sprintf("%040d", number), &at, &at
				if number != 70 {
					row.Repo = tc.joinedAs
				}
				if number == 90 {
					row.PullRepositoryID, row.PullRequestID = tc.lastID, tc.lastID*100+90
				}
				if err := UpsertPullRequestHead(ctx, pool, nil, row); err != nil {
					t.Fatalf("store %s#%d: %v", row.Repo, number, err)
				}
				head = row.MergeCommitSHA
			}
			if _, err := pool.Exec(ctx, `update pull_request_heads set issue_key = $1, attribution_complete = true
				where number in (70, 80)`, issue); err != nil {
				t.Fatalf("credit #70 and #80 to %s: %v", issue, err)
			}
			var landed int
			var merge string
			err := pool.QueryRow(ctx, `select landed.number, landed.merge_commit_sha from pull_request_heads h
				`+store.AttributedPullRequestMergeTargetJoin+`
				where h.repo = $1 and h.number = 70`, deliveryRepo).Scan(&landed, &merge)
			switch {
			case tc.wantLanded && (err != nil || landed != 80 || merge != fmt.Sprintf("%040d", 80)):
				t.Errorf("the attributed walk from #70 landed at #%d's merge %s, %v; want #80's: #90 carries another repository's id", landed, merge, err)
			case !tc.wantLanded && !errors.Is(err, pgx.ErrNoRows):
				t.Errorf("the attributed walk from #70 landed at #%d's merge %s, %v; want no delivered merge", landed, merge, err)
			}
		})
	}
}
