package delivery

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type parentReads struct {
	mu    sync.Mutex
	reads map[string][]int64
}

func (p *parentReads) add(key string, installation int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.reads == nil {
		p.reads = map[string][]int64{}
	}
	p.reads[key] = append(p.reads[key], installation)
}

func (p *parentReads) of(key string) []int64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]int64(nil), p.reads[key]...)
}

func servePulls(t *testing.T, fake *fakeGitHub, reads *parentReads, pulls map[string]map[string]any) {
	t.Helper()
	repositories := map[string]bool{}
	for key := range pulls {
		repo, _, _ := cutKey(key)
		repositories[repo] = true
	}
	for repo := range repositories {
		fake.handle("GET /repos/"+repo+"/pulls/{number}", func(w http.ResponseWriter, r *http.Request) {
			key := repo + "#" + r.PathValue("number")
			reads.add(key, installationIDFromToken(r))
			payload, served := pulls[key]
			if !served {
				w.WriteHeader(http.StatusNotFound)
				fmt.Fprint(w, `{"message":"Not Found"}`)
				return
			}
			mustEncode(t, w, payload)
		})
	}
}

func cutKey(key string) (string, int, bool) {
	for index := len(key) - 1; index >= 0; index-- {
		if key[index] == '#' {
			number, err := strconv.Atoi(key[index+1:])
			return key[:index], number, err == nil
		}
	}
	return key, 0, false
}

type installationLookups struct {
	mu     sync.Mutex
	counts map[string]int
}

func (l *installationLookups) of(repo string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.counts[repo]
}

func countLookups(t *testing.T, fake *fakeGitHub, repos ...string) *installationLookups {
	t.Helper()
	lookups := &installationLookups{counts: map[string]int{}}
	for _, repo := range repos {
		fake.handle("GET /repos/"+repo+"/installation", func(w http.ResponseWriter, _ *http.Request) {
			lookups.mu.Lock()
			lookups.counts[repo]++
			lookups.mu.Unlock()
			if status := fake.installationAnswer(repo); status != 0 {
				w.WriteHeader(status)
				fmt.Fprintf(w, `{"message":%q}`, http.StatusText(status))
				return
			}
			mustEncode(t, w, map[string]any{"id": fake.installID, "app_slug": "delivery-test", "permissions": fake.permissions})
		})
	}
	return lookups
}

func storeForkKeyedRow(t *testing.T, ctx context.Context, pool *store.Pool, number int, url, state, issue string, checkedAt time.Time) {
	t.Helper()
	merge, mergedAt := "", (*time.Time)(nil)
	if state == "merged" {
		merge, mergedAt = fmt.Sprintf("%040x", 0xa000+number), &checkedAt
	}
	var issueKey *string
	if issue != "" {
		issueKey = &issue
	}
	if _, err := pool.Exec(ctx, `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source,
			title, url, event_at, checked_at, attribution_rule, merge_commit_sha, merged_at)
		values ($1, $2, $3, 'legion/work', 'main', $4, $5, case when $5::text is null then 'none' else 'branch' end,
			'the work', $6, $7, $7, $8, $9, $10)
	`, forkRepo, number, fmt.Sprintf("%040x", number), state, issueKey, url, checkedAt, AttributionRuleVersion, merge, mergedAt); err != nil {
		t.Fatalf("store (%s, %d): %v", forkRepo, number, err)
	}
}

func parentURL(number int) string {
	return fmt.Sprintf("https://github.com/%s/pull/%d", parentRepo, number)
}

func messagesOf(logged []map[string]any, message string) []map[string]any {
	var found []map[string]any
	for _, record := range logged {
		if record["msg"] == message {
			found = append(found, record)
		}
	}
	return found
}

func TestTheParentRowsStoredUnderTheForkMoveToTheirOwnRepository(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	moved, duplicateFork, duplicateParent := seedHeadIssue(t, ctx, pool, 3), seedHeadIssue(t, ctx, pool, 1), seedHeadIssue(t, ctx, pool, 3)
	readAt := time.Date(2026, 12, 10, 5, 0, 0, 0, time.UTC)

	storeForkKeyedRow(t, ctx, pool, 22415, parentURL(22415), "open", moved, readAt)
	if _, err := pool.Exec(ctx, `
		insert into pull_request_former_heads (repo, number, head_sha, event_at) values ($1, 22415, $2, $3);
	`, forkRepo, fmt.Sprintf("%040x", 0xf000), readAt); err != nil {
		t.Fatalf("store the former head of (%s, 22415): %v", forkRepo, err)
	}
	if _, err := pool.Exec(ctx, `
		insert into pull_request_texts (repo, number, head_sha, head_ref, head_repo, base_ref, title, body)
		values ($1, 22415, $2, 'legion/work', $1, 'main', 'the work', '')
	`, forkRepo, fmt.Sprintf("%040x", 22415)); err != nil {
		t.Fatalf("store the texts of (%s, 22415): %v", forkRepo, err)
	}
	storeForkKeyedRow(t, ctx, pool, 9, parentURL(9), "merged", moved, readAt)
	storeForkKeyedRow(t, ctx, pool, 5, "https://github.com/acme/widgets/pull/5", "open", moved, readAt)
	storeForkKeyedRow(t, ctx, pool, 6, "", "open", moved, readAt)
	storeForkKeyedRow(t, ctx, pool, 7, "https://github.com/ACME/Widgets/pull/7", "open", moved, readAt)
	storeForkKeyedRow(t, ctx, pool, 8, "https://github.com/acme/renamed/pull/8", "open", moved, readAt)
	storeForkKeyedRow(t, ctx, pool, 10, parentURL(10), "open", duplicateFork, readAt)
	if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
		Repo: parentRepo, Number: 10, HeadSHA: fmt.Sprintf("%040x", 10), HeadRef: "legion/work", BaseRef: "main", State: "open",
		IssueKey: &duplicateParent, AttributionSource: string(sourceBranch), AttributionComplete: true, Title: "the work",
		URL: parentURL(10), EventAt: &readAt, CheckedAt: &readAt,
	}); err != nil {
		t.Fatalf("store (%s, 10): %v", parentRepo, err)
	}
	storeForkKeyedRow(t, ctx, pool, 12, "https://github.com/elsewhere/widgets/pull/12", "open", moved, readAt)

	fake := newFakeGitHub(t)
	fake.answerInstallation(parentRepo, http.StatusNotFound)
	fake.answerInstallation("elsewhere/widgets", http.StatusNotFound)
	lookups := countLookups(t, fake, parentRepo, "acme/renamed", "elsewhere/widgets")
	serveForkOf(t, fake, forkRepo, parentRepo)
	reads := &parentReads{}
	headOf := func(number int) string { return fmt.Sprintf("%040x", number) }
	merged := parentPullJSON(9, "the work", "legion/work", headOf(9), "closed")
	merged["merged_at"], merged["merge_commit_sha"] = "2026-12-04T00:00:00Z", fmt.Sprintf("%040x", 0xa009)
	transferred := parentPullJSON(12, "the work", "legion/work", headOf(12), "open")
	transferred["id"] = testPullRequestID("elsewhere/widgets", 12)
	transferred["head"].(map[string]any)["repo"] = repositoryJSON("elsewhere/widgets", testRepositoryID("elsewhere/widgets"))
	transferred["base"].(map[string]any)["repo"] = repositoryJSON("elsewhere/widgets", testRepositoryID("elsewhere/widgets"))
	renamed := parentPullJSON(8, "the work", "legion/work", headOf(8), "open")
	renamed["id"] = testPullRequestID(forkRepo, 8)
	renamed["head"].(map[string]any)["repo"] = repositoryJSON("acme/renamed", testRepositoryID(forkRepo))
	renamed["base"].(map[string]any)["repo"] = repositoryJSON("acme/renamed", testRepositoryID(forkRepo))
	servePulls(t, fake, reads, map[string]map[string]any{
		parentRepo + "#22415":  parentPullJSON(22415, "the work", "legion/work", headOf(22415), "open"),
		parentRepo + "#9":      merged,
		parentRepo + "#10":     parentPullJSON(10, "the work", "legion/work", headOf(10), "open"),
		parentRepo + "#11":     parentPullJSON(11, "the work", "legion/work", headOf(11), "open"),
		"elsewhere/widgets#12": transferred,
		"acme/renamed#8":       renamed,
	})

	var buffer lockedBuffer
	reconcile := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor())
	reconcile.log = slog.New(slog.NewJSONHandler(&buffer, nil))
	count, _, err := reconcile.moveParentPullRequests(ctx)
	if err != nil || count != 3 {
		t.Fatalf("the first move answered %d, %v; want 3 and no error", count, err)
	}
	for _, number := range []int{22415, 9, 10} {
		if got := reads.of(fmt.Sprintf("%s#%d", parentRepo, number)); len(got) != 1 || got[0] != 1 {
			t.Errorf("the guard read %s#%d with installations %v, want once with the fork's, 1", parentRepo, number, got)
		}
	}
	if got := reads.of("acme/renamed#8"); len(got) != 0 {
		t.Errorf("the move read acme/renamed#8 %d times, want none for an installed repository without a matching parent row", len(got))
	}

	row, held := readParentRow(t, ctx, pool, parentRepo, 22415)
	if !held || row.readViaText() != forkRepo || creditedTo(row.issueKey) != moved || row.checkedAt == nil || !row.checkedAt.Equal(readAt) {
		t.Fatalf("(%s, 22415) = %+v (held %v), want read_via %s, %s, read at %s", parentRepo, row, held, forkRepo, moved, readAt)
	}
	var formers, texts int
	if err := pool.QueryRow(ctx, `
		select (select count(*) from pull_request_former_heads where repo = $1 and number = 22415),
			(select count(*) from pull_request_texts where repo = $1 and number = 22415)
	`, parentRepo).Scan(&formers, &texts); err != nil || formers != 1 || texts != 1 {
		t.Fatalf("(%s, 22415) holds %d former heads and %d texts (%v), want one of each", parentRepo, formers, texts, err)
	}
	if row, held := readParentRow(t, ctx, pool, parentRepo, 9); !held || row.state != "merged" || row.readViaText() != forkRepo {
		t.Fatalf("(%s, 9) = %+v (held %v), want merged, read via %s", parentRepo, row, held, forkRepo)
	}
	for number, url := range map[int]string{
		5: "https://github.com/acme/widgets/pull/5", 6: "", 7: "https://github.com/ACME/Widgets/pull/7",
		8: "https://github.com/acme/renamed/pull/8", 12: "https://github.com/elsewhere/widgets/pull/12",
	} {
		row, held := readParentRow(t, ctx, pool, forkRepo, number)
		if !held || row.url != url || row.state != "open" || row.checkedAt == nil || !row.checkedAt.Equal(readAt) ||
			row.readVia != nil || creditedTo(row.issueKey) != moved {
			t.Errorf("(%s, %d) = %+v (held %v), want it as stored: url %q, open, read at %s, no read_via, %s", forkRepo, number, row, held, url, readAt, moved)
		}
	}
	if _, held := readParentRow(t, ctx, pool, forkRepo, 10); held {
		t.Fatalf("(%s, 10) is still stored beside (%s, 10)", forkRepo, parentRepo)
	}
	if row, held := readParentRow(t, ctx, pool, parentRepo, 10); !held || row.readViaText() != forkRepo || creditedTo(row.issueKey) != duplicateParent {
		t.Fatalf("(%s, 10) = %+v (held %v), want read via %s, %s", parentRepo, row, held, forkRepo, duplicateParent)
	}
	for _, issue := range []string{duplicateFork, duplicateParent} {
		if found := attributionEvents(t, ctx, pool, issue); len(found) != 1 || found[0].Payload.Number != 10 {
			t.Errorf("%s carries %+v, want the one move of #10 the drop appended", issue, found)
		}
	}
	for repo, want := range map[string]int{parentRepo: 1, "acme/renamed": 1, "elsewhere/widgets": 1} {
		if got := lookups.of(repo); got != want {
			t.Errorf("the first move looked up the installation of %s %d times, want %d", repo, got, want)
		}
	}
	refused := messagesOf(loggedRecords(&buffer), "dispatch delivery: a row names another repository that is no parent of it")
	if len(refused) != 1 || refused[0]["number"] != float64(12) || refused[0]["url_repo"] != "elsewhere/widgets" {
		t.Fatalf("the refusals logged = %v, want only row 12", refused)
	}

	storeForkKeyedRow(t, ctx, pool, 11, parentURL(11), "open", moved, readAt)
	count, _, err = reconcile.moveParentPullRequests(ctx)
	if err != nil || count != 1 {
		t.Fatalf("the second move answered %d, %v; want 1 and no error", count, err)
	}
	if row, held := readParentRow(t, ctx, pool, parentRepo, 11); !held || row.readViaText() != forkRepo {
		t.Fatalf("(%s, 11) = %+v (held %v), want read via %s", parentRepo, row, held, forkRepo)
	}
	for repo, want := range map[string]int{parentRepo: 2, "acme/renamed": 1, "elsewhere/widgets": 1} {
		if got := lookups.of(repo); got != want {
			t.Errorf("after the second move the installation of %s was looked up %d times, want %d", repo, got, want)
		}
	}
	if got := reads.of("elsewhere/widgets#12"); len(got) != 1 {
		t.Errorf("row 12's pull request was read %d times, want once: the refusal settled its owe", len(got))
	}
}

func TestAMergedUpstreamPullRequestIsReadOnTheTimerAndCloses(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 3)
	const (
		head      = "2241500000000000000000000000000000000001"
		movedHead = "1912600000000000000000000000000000000002"
		was19126  = "1912600000000000000000000000000000000001"
		merge     = "2241500000000000000000000000000000000003"
	)
	readAgo := time.Now().Add(-2 * time.Hour)
	updated := time.Date(2026, 12, 10, 5, 13, 17, 0, time.UTC)
	for number, sha := range map[int]string{22415: head, 19126: was19126} {
		if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
			Repo: parentRepo, Number: number, HeadSHA: sha, HeadRef: "legion/" + issue, BaseRef: "main", State: "open",
			IssueKey: &issue, AttributionSource: string(sourceBranch), AttributionComplete: true, Title: "the work",
			URL: parentURL(number), ReadVia: forkRepo, EventAt: &updated, CheckedAt: &readAgo,
		}); err != nil {
			t.Fatalf("store (%s, %d): %v", parentRepo, number, err)
		}
	}
	if _, err := pool.Exec(ctx, `update pull_request_heads set ci_read_sha = $3 where repo = $1 and number = $2`, parentRepo, 19126, was19126); err != nil {
		t.Fatalf("seed the CI read of (%s, 19126): %v", parentRepo, err)
	}
	fake := newFakeGitHub(t)
	fake.answerInstallation(parentRepo, http.StatusNotFound)
	reads := &parentReads{}
	mergedPull := parentPullJSON(22415, "the work", "legion/"+issue, head, "closed")
	mergedPull["merged"], mergedPull["merged_at"], mergedPull["merge_commit_sha"] = true, "2026-12-14T00:00:00Z", merge
	mergedPull["updated_at"] = "2026-12-14T00:00:00Z"
	movedPull := parentPullJSON(19126, "the work", "legion/"+issue, movedHead, "open")
	movedPull["updated_at"] = "2026-12-14T02:16:04Z"
	servePulls(t, fake, reads, map[string]map[string]any{parentRepo + "#22415": mergedPull, parentRepo + "#19126": movedPull})

	var buffer lockedBuffer
	reconcile := NewReconcile(pool, fake.newTestClient(), nil, NewAttributor())
	reconcile.log = slog.New(slog.NewJSONHandler(&buffer, nil))
	passBefore := time.Now().Truncate(time.Microsecond)
	reconcile.runOnce(ctx)
	passAfter := time.Now()

	closed, held := readParentRow(t, ctx, pool, parentRepo, 22415)
	if !held || closed.state != "merged" || closed.mergeCommit != merge || closed.mergedAt == nil || creditedTo(closed.issueKey) != issue ||
		closed.readViaText() != forkRepo || closed.checkedAt == nil || closed.checkedAt.Before(passBefore) || closed.checkedAt.After(passAfter) {
		t.Fatalf("(%s, 22415) = %+v (held %v), want merged as %s, %s, read via %s, read at the pass's moment, between %s and %s",
			parentRepo, closed, held, merge, issue, forkRepo, passBefore, passAfter)
	}
	var onBranch bool
	if err := pool.QueryRow(ctx, `select on_branch from branch_commits where repo = $1 and branch = 'main' and sha = $2`,
		parentRepo, merge).Scan(&onBranch); err != nil || !onBranch {
		t.Fatalf("the merge commit on %s's main = %v, %v; want on the branch", parentRepo, onBranch, err)
	}
	var ciRead *string
	if err := pool.QueryRow(ctx, `select head_sha, ci_read_sha from pull_request_heads where repo = $1 and number = 19126`,
		parentRepo).Scan(new(string), &ciRead); err != nil {
		t.Fatal(err)
	}
	if moved, _ := readParentRow(t, ctx, pool, parentRepo, 19126); moved.headSHA != movedHead || ciRead != nil {
		t.Fatalf("(%s, 19126) is at %s with ci_read_sha %v, want the moved head %s and no read stamp", parentRepo, moved.headSHA, ciRead, movedHead)
	}
	for _, number := range []int{22415, 19126} {
		if got := reads.of(fmt.Sprintf("%s#%d", parentRepo, number)); len(got) != 1 || got[0] != 1 {
			t.Errorf("%s#%d was read with installations %v, want once with the fork's, 1", parentRepo, number, got)
		}
	}
	lines := messagesOf(loggedRecords(&buffer), "dispatch delivery: parent pull requests pass")
	if len(lines) != 1 {
		t.Fatalf("the pass logged %d parent pull requests lines, want one", len(lines))
	}
	for field, want := range map[string]float64{"moved": 0, "due": 2, "read": 2, "changed": 2, "closed": 1, "unreadable": 0, "failed": 0} {
		if got := lines[0][field]; got != want {
			t.Errorf("the line's %s = %v, want %v: %v", field, got, want, lines[0])
		}
	}
}

func TestTheTimerReadsNoClosedAndNoFreshParentRow(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 3)
	now := time.Now()
	updated := time.Date(2026, 12, 10, 5, 13, 17, 0, time.UTC)
	for _, row := range []struct {
		number  int
		state   string
		readVia string
		readAgo time.Duration
	}{
		{9, "merged", forkRepo, 2 * time.Hour},
		{10, "closed", forkRepo, 2 * time.Hour},
		{11, "open", forkRepo, 59 * time.Minute},
		{12, "open", "", 2 * time.Hour},
		{13, "open", forkRepo, 61 * time.Minute},
	} {
		repo, url := parentRepo, parentURL(row.number)
		if row.readVia == "" {
			repo, url = forkRepo, fmt.Sprintf("https://github.com/%s/pull/%d", forkRepo, row.number)
		}
		readAt := now.Add(-row.readAgo)
		head := PullRequestHead{
			Repo: repo, Number: row.number, HeadSHA: fmt.Sprintf("%040x", row.number), HeadRef: "legion/" + issue, BaseRef: "main",
			State: row.state, IssueKey: &issue, AttributionSource: string(sourceBranch), AttributionComplete: true, Title: "the work",
			URL: url, ReadVia: row.readVia, EventAt: &updated, CheckedAt: &readAt,
		}
		if row.state == "merged" {
			head.MergeCommitSHA, head.MergedAt = fmt.Sprintf("%040x", 0xa000+row.number), &updated
		}
		if err := UpsertPullRequestHead(ctx, pool, nil, withReadInputs(head)); err != nil {
			t.Fatalf("store (%s, %d): %v", repo, row.number, err)
		}
	}
	fake := newFakeGitHub(t)
	fake.answerInstallation(parentRepo, http.StatusNotFound)
	reads := &parentReads{}
	pulls := map[string]map[string]any{}
	for number := 9; number <= 13; number++ {
		pulls[fmt.Sprintf("%s#%d", parentRepo, number)] = parentPullJSON(number, "the work", "legion/"+issue, fmt.Sprintf("%040x", number), "open")
		own := parentPullJSON(number, "the work", "legion/"+issue, fmt.Sprintf("%040x", number), "open")
		own["id"], own["base"].(map[string]any)["repo"] = testPullRequestID(forkRepo, number), repositoryJSON(forkRepo, testRepositoryID(forkRepo))
		pulls[fmt.Sprintf("%s#%d", forkRepo, number)] = own
	}
	servePulls(t, fake, reads, pulls)

	NewReconcile(pool, fake.newTestClient(), nil, NewAttributor()).runOnce(ctx)

	for number := 9; number <= 12; number++ {
		for _, repo := range []string{parentRepo, forkRepo} {
			if got := reads.of(fmt.Sprintf("%s#%d", repo, number)); len(got) != 0 {
				t.Errorf("the pass read %s#%d %d times, want none", repo, number, len(got))
			}
		}
	}
	if got := reads.of(parentRepo + "#13"); len(got) != 1 {
		t.Fatalf("the pass read %s#13 %d times, want once: the control, read 61 minutes ago", parentRepo, len(got))
	}
}

func TestAMoveThatFindsItsRowReplacedCountsNoMove(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 3)
	storeForkKeyedRow(t, ctx, pool, 15, parentURL(15), "open", issue, time.Now().Add(-48*time.Hour))
	fake := newFakeGitHub(t)
	fake.answerInstallation(parentRepo, http.StatusNotFound)
	serveForkOf(t, fake, forkRepo, parentRepo)
	var replaced atomic.Bool
	fake.handle("GET /repos/upstream/widgets/pulls/15", func(w http.ResponseWriter, _ *http.Request) {
		if _, err := pool.Exec(ctx, `update pull_request_heads set url = $3 where repo = $1 and number = $2`,
			forkRepo, 15, fmt.Sprintf("https://github.com/%s/pull/15", forkRepo)); err != nil {
			t.Errorf("replace (%s, 15) during its guard read: %v", forkRepo, err)
		} else {
			replaced.Store(true)
		}
		mustEncode(t, w, parentPullJSON(15, "the work", "legion/work", fmt.Sprintf("%040x", 15), "open"))
	})
	var buffer lockedBuffer
	reconcile := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor())
	reconcile.log = slog.New(slog.NewJSONHandler(&buffer, nil))

	moved, _, err := reconcile.moveParentPullRequests(ctx)
	if !replaced.Load() {
		t.Fatalf("control: the guard read of %s#15 never ran, so nothing replaced the row", parentRepo)
	}
	if err != nil || moved != 0 {
		t.Fatalf("the move answered %d, %v; want 0 and no error: the row was replaced during its guard read", moved, err)
	}
	if lines := messagesOf(loggedRecords(&buffer), "dispatch delivery: a parent's pull request moved to its own repository"); len(lines) != 0 {
		t.Fatalf("the move logged %v, want no move", lines)
	}
	if _, held := readParentRow(t, ctx, pool, parentRepo, 15); held {
		t.Fatalf("(%s, 15) moved to %s, though its url names its own repository", forkRepo, parentRepo)
	}
}

func TestAFailedMoveDoesNotFailTheReconcilePass(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 65)
	storeForkKeyedRow(t, ctx, pool, 95, parentURL(95), "open", issue, time.Now().Add(-48*time.Hour))
	for _, statement := range []string{
		`create function refuse_the_move_of_95() returns trigger language plpgsql as $$
			begin raise exception 'the move of #95 is refused'; end $$`,
		`create trigger refuse_the_move_of_95 before update of repo on pull_request_heads
			for each row when (old.number = 95) execute function refuse_the_move_of_95()`,
	} {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatalf("make the move of #95 fail: %v", err)
		}
	}
	fake := newFakeGitHub(t)
	fake.answerInstallation(parentRepo, http.StatusNotFound)
	serveForkOf(t, fake, forkRepo, parentRepo)
	servePulls(t, fake, &parentReads{}, map[string]map[string]any{
		parentRepo + "#95": parentPullJSON(95, "the work", "legion/work", fmt.Sprintf("%040x", 95), "open"),
	})
	var buffer lockedBuffer
	reconcile := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor())
	reconcile.log = slog.New(slog.NewJSONHandler(&buffer, nil))

	attemptCtx, attempt := githubreads.Begin(ctx, githubreads.DeliveryReconcile)
	if err := reconcile.ReadParentPullRequests(attemptCtx, time.Now()); err != nil {
		t.Fatalf("the pass answered %v; want no error: one row's move failed, which is the row's failure, not the pass's", err)
	}
	if _, failed, cause := attempt.Outcome(); !failed || !strings.Contains(cause, fmt.Sprintf("move %s#95", forkRepo)) {
		t.Errorf("the pass's attempt holds failed %v, cause %q; want the move of %s#95 noted as its failure", failed, cause, forkRepo)
	}
	refused := messagesOf(loggedRecords(&buffer), "dispatch delivery: move a parent's pull request to its own repository")
	if len(refused) != 1 || refused[0]["number"] != float64(95) || refused[0]["level"] != "WARN" {
		t.Fatalf("the move's failures logged = %v, want one WARN line naming row 95", refused)
	}
	if _, held := readParentRow(t, ctx, pool, forkRepo, 95); !held {
		t.Errorf("(%s, 95), whose move failed, is gone", forkRepo)
	}
}

func TestTheMoveWaitsWhileAProcessOfAnotherBuildLives(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	forkIssue, parentIssue := seedHeadIssue(t, ctx, pool, 63), seedHeadIssue(t, ctx, pool, 64)
	readAt := time.Now().Add(-48 * time.Hour)
	storeForkKeyedRow(t, ctx, pool, 94, parentURL(94), "open", forkIssue, readAt)
	if _, err := pool.Exec(ctx, `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source,
			title, url, event_at, checked_at, attribution_rule)
		values ($1, 94, $2, 'legion/work', 'main', 'open', $3, 'branch', 'the work', $4, $5, $5, $6)
	`, parentRepo, fmt.Sprintf("%040x", 94), parentIssue, parentURL(94), readAt, AttributionRuleVersion); err != nil {
		t.Fatalf("store (%s, 94): %v", parentRepo, err)
	}
	const thisBuild, olderBuild = "1111111111111111111111111111111111111111", "2222222222222222222222222222222222222222"
	registerLiveProcess(t, ctx, pool, thisBuild)
	leaves := registerLiveProcess(t, ctx, pool, olderBuild)
	fake := newFakeGitHub(t)
	fake.answerInstallation(parentRepo, http.StatusNotFound)
	serveForkOf(t, fake, forkRepo, parentRepo)
	reads := &parentReads{}
	servePulls(t, fake, reads, map[string]map[string]any{
		parentRepo + "#94": parentPullJSON(94, "the work", "legion/work", fmt.Sprintf("%040x", 94), "open"),
	})
	if _, err := pool.Exec(ctx, `delete from check_states_owed`); err != nil {
		t.Fatalf("clear the marks: %v", err)
	}
	reconcile := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor()).ServesBuild(thisBuild)

	moved, _, err := reconcile.moveParentPullRequests(ctx)
	if err != nil || moved != 0 {
		t.Fatalf("the move answered %d, %v while a process of %s lives; want 0 and no error", moved, err, olderBuild)
	}
	if row, held := readParentRow(t, ctx, pool, forkRepo, 94); !held || row.readVia != nil {
		t.Fatalf("(%s, 94) = %+v (held %v), want it under the fork while the older build lives", forkRepo, row, held)
	}
	if got := reads.of(fmt.Sprintf("%s#94", parentRepo)); len(got) != 0 {
		t.Errorf("the move read %s#94 %d times while the older build lives, want none", parentRepo, len(got))
	}

	leaves()
	moved, _, err = reconcile.moveParentPullRequests(ctx)
	if err != nil || moved != 1 {
		t.Fatalf("control: the move answered %d, %v once only this build lives; want 1 and no error", moved, err)
	}
	if _, held := readParentRow(t, ctx, pool, forkRepo, 94); held {
		t.Fatalf("(%s, 94) is still stored under the fork after the move", forkRepo)
	}
	if row, held := readParentRow(t, ctx, pool, parentRepo, 94); !held || row.readViaText() != forkRepo {
		t.Fatalf("(%s, 94) = %+v (held %v), want read via %s", parentRepo, row, held, forkRepo)
	}
	for _, issue := range []string{forkIssue, parentIssue} {
		var count int
		if err := pool.QueryRow(ctx, `select count(*) from check_states_owed where issue_key = $1`, issue).Scan(&count); err != nil {
			t.Fatalf("count the marks of %s: %v", issue, err)
		}
		if count == 0 {
			t.Errorf("the move marked %s 0 times, want at least once", issue)
		}
	}
}

func TestAnUnstampedBuildMovesOnlyBesideUnstampedProcesses(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		fleet     []string
		wantMoved int
	}{
		{name: "every process unstamped", fleet: []string{"", ""}, wantMoved: 1},
		{name: "a stamped process beside an unstamped one", fleet: []string{"", "3333333333333333333333333333333333333333"}, wantMoved: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			issue := seedHeadIssue(t, ctx, pool, 66)
			storeForkKeyedRow(t, ctx, pool, 96, parentURL(96), "open", issue, time.Now().Add(-48*time.Hour))
			for _, commit := range tc.fleet {
				registerLiveProcess(t, ctx, pool, commit)
			}
			fake := newFakeGitHub(t)
			fake.answerInstallation(parentRepo, http.StatusNotFound)
			serveForkOf(t, fake, forkRepo, parentRepo)
			servePulls(t, fake, &parentReads{}, map[string]map[string]any{
				parentRepo + "#96": parentPullJSON(96, "the work", "legion/work", fmt.Sprintf("%040x", 96), "open"),
			})
			reconcile := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor()).ServesBuild("")

			moved, _, err := reconcile.moveParentPullRequests(ctx)
			if err != nil || moved != tc.wantMoved {
				t.Fatalf("the move of an unstamped build beside the commits %q answered %d, %v; want %d and no error", tc.fleet, moved, err, tc.wantMoved)
			}
			_, underFork := readParentRow(t, ctx, pool, forkRepo, 96)
			if wantUnderFork := tc.wantMoved == 0; underFork != wantUnderFork {
				t.Errorf("(%s, 96) is under the fork: %v, want %v", forkRepo, underFork, wantUnderFork)
			}
		})
	}
}

func TestAMergedParentRowLeftUnreadIsReadAgain(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 67)
	const sha = "9696969696969696969696969696969696969601"
	merged := parentPullJSON(96, "Tidy the popup", "fix", sha, "closed")
	merged["merged"], merged["merged_at"], merged["merge_commit_sha"] = true, "2026-12-11T09:00:00Z", "9696969696969696969696969696969696969602"
	fake := newFakeGitHub(t)
	fake.answerInstallation(parentRepo, http.StatusNotFound)
	serveForkOf(t, fake, forkRepo, parentRepo)
	fake.handle("GET /repos/acme/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{merged})
	})
	var healthy atomic.Bool
	fake.handle("GET /repos/upstream/widgets/pulls/96/commits", func(w http.ResponseWriter, _ *http.Request) {
		if !healthy.Load() {
			w.WriteHeader(http.StatusBadGateway)
			fmt.Fprint(w, `{"message":"Server Error"}`)
			return
		}
		mustEncode(t, w, []any{map[string]any{"commit": map[string]any{"message": "fix: the popup\n\nDispatch: " + issue}}})
	})
	reads := &parentReads{}
	servePulls(t, fake, reads, map[string]map[string]any{parentRepo + "#96": merged})

	if _, _, err := NewAttributor().ReadThroughCommitPulls(ctx, pool, fake.newTestClient(), nil, forkRepo, sha, time.Now()); err != nil {
		t.Fatalf("read through the fork's commit: %v", err)
	}
	row, held := readParentRow(t, ctx, pool, parentRepo, 96)
	if !held || row.state != "merged" || row.readViaText() != forkRepo || row.complete || row.checkedAt != nil {
		t.Fatalf("premise: the read-through stored (%s, 96) = %+v (held %v); want merged, read via %s, incomplete and unread", parentRepo, row, held, forkRepo)
	}

	healthy.Store(true)
	reconcile := NewReconcile(pool, fake.newTestClient(), nil, NewAttributor())
	reconcile.runOnce(ctx)
	row, _ = readParentRow(t, ctx, pool, parentRepo, 96)
	if got := reads.of(parentRepo + "#96"); len(got) != 1 || got[0] != 1 {
		t.Errorf("one pass read %s#96 with the installations %v, want once with the fork's, 1", parentRepo, got)
	}
	if creditedTo(row.issueKey) != issue || !row.complete || row.checkedAt == nil {
		t.Fatalf("after a reconcile pass (%s, 96) credits %q, complete %v, read at %v; want %s from its commit trailer, complete and read",
			parentRepo, creditedTo(row.issueKey), row.complete, row.checkedAt, issue)
	}
	reconcile.runOnce(ctx)
	if got := reads.of(parentRepo + "#96"); len(got) != 1 {
		t.Errorf("a second pass read %s#96 again (%d reads in all), want none: the first read stamped it", parentRepo, len(got))
	}
}

func TestARateLimitOnTheMovesLookupEndsTheStep(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 69)
	const otherParent = "upstream/gadgets"
	readAt := time.Now().Add(-48 * time.Hour)
	storeForkKeyedRow(t, ctx, pool, 98, parentURL(98), "open", issue, readAt)
	storeForkKeyedRow(t, ctx, pool, 99, fmt.Sprintf("https://github.com/%s/pull/99", otherParent), "open", issue, readAt)
	fake := newFakeGitHub(t)
	var lookups atomic.Int32
	for _, repo := range []string{parentRepo, otherParent} {
		fake.handle("GET /repos/"+repo+"/installation", func(w http.ResponseWriter, _ *http.Request) {
			lookups.Add(1)
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10))
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"API rate limit exceeded"}`))
		})
	}
	reconcile := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor())

	err := reconcile.ReadParentPullRequests(ctx, time.Now())
	if _, limited := githubapp.AsRateLimit(err); !limited {
		t.Fatalf("the step answered %v; want the rate limit of the move's installation lookup", err)
	}
	if got := lookups.Load(); got != 1 {
		t.Errorf("the move looked up %d installations, want 1: it ends at the limit", got)
	}
	for _, number := range []int{98, 99} {
		if row, held := readParentRow(t, ctx, pool, forkRepo, number); !held || row.readVia != nil {
			t.Errorf("(%s, %d) = %+v (held %v), want it as stored", forkRepo, number, row, held)
		}
	}
}

func TestTheMoveTakesASuspendedParentAsNotInstalled(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 68)
	storeForkKeyedRow(t, ctx, pool, 97, parentURL(97), "open", issue, time.Now().Add(-48*time.Hour))
	fake := newFakeGitHub(t)
	fake.suspendInstallation(parentRepo)
	serveForkOf(t, fake, forkRepo, parentRepo)
	servePulls(t, fake, &parentReads{}, map[string]map[string]any{
		parentRepo + "#97": parentPullJSON(97, "the work", "legion/work", fmt.Sprintf("%040x", 97), "open"),
	})

	moved, _, err := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor()).moveParentPullRequests(ctx)
	if err != nil || moved != 1 {
		t.Fatalf("the move answered %d, %v; want 1 and no error: a suspended installation is no installation events reach", moved, err)
	}
	if row, held := readParentRow(t, ctx, pool, parentRepo, 97); !held || row.readViaText() != forkRepo {
		t.Fatalf("(%s, 97) = %+v (held %v), want it moved, read via %s", parentRepo, row, held, forkRepo)
	}
}

func registerLiveProcess(t *testing.T, ctx context.Context, pool *store.Pool, commit string) func() {
	t.Helper()
	registration, err := processes.Register(ctx, pool, processes.Instance{Commit: commit, SigningKeys: []string{"k-delivery-test"}}, nil)
	if err != nil {
		t.Fatalf("register a process serving %s: %v", commit, err)
	}
	leave := sync.OnceFunc(func() {
		if err := registration.Deregister(context.WithoutCancel(ctx)); err != nil {
			t.Errorf("deregister the process serving %s: %v", commit, err)
		}
	})
	t.Cleanup(leave)
	return leave
}

func TestAMoveOntoAStoredParentRowMarksTheSurvivingRowsIssue(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		credited bool
		answered bool
	}{
		{name: "credited survivor", credited: true},
		{name: "uncredited survivor"},
		{name: "answered fork mark on a guarded move", answered: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			forkIssue := seedHeadIssue(t, ctx, pool, 61)
			var parentIssue *string
			source := string(sourceNone)
			if tc.credited {
				issue := seedHeadIssue(t, ctx, pool, 62)
				parentIssue, source = &issue, string(sourceBranch)
			}
			readAt := time.Now().Add(-48 * time.Hour)
			storeForkKeyedRow(t, ctx, pool, 93, parentURL(93), "open", forkIssue, readAt)
			var before int64
			if err := pool.QueryRow(ctx, `
				insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source,
					title, url, event_at, checked_at, attribution_rule, unread_marks)
				values ($1, 93, $2, 'legion/work', 'main', 'open', $3, $4, 'the work', $5, $6, $6, $7,
					nextval('pull_request_unread_marks'))
				returning unread_marks
			`, parentRepo, fmt.Sprintf("%040x", 93), parentIssue, source, parentURL(93), readAt, AttributionRuleVersion).Scan(&before); err != nil {
				t.Fatalf("store (%s, 93): %v", parentRepo, err)
			}
			attributor := NewAttributor()
			if marked, err := attributor.LeaveClosedHeadsUnread(ctx, pool, forkRepo, "legion/work", strings.Repeat("0", 40), ""); err != nil || marked != 1 {
				t.Fatalf("a push marked %d fork rows, error %v, want one", marked, err)
			}
			var forkMark int64
			if err := pool.QueryRow(ctx, `select unread_marks from pull_request_heads where repo = $1 and number = 93`,
				forkRepo).Scan(&forkMark); err != nil || forkMark <= before {
				t.Fatalf("pending fork mark %d, error %v, want higher than parent mark %d", forkMark, err, before)
			}
			if tc.answered {
				if err := MarkPullRequestHeadChecked(ctx, pool, forkRepo, 93, forkMark, readAt); err != nil {
					t.Fatal(err)
				}
				row, held := readParentRow(t, ctx, pool, forkRepo, 93)
				if !held || row.checkedAt == nil {
					t.Fatalf("fork before the move = %+v (held %t), want the higher mark already answered", row, held)
				}
			}
			if _, err := pool.Exec(ctx, `delete from check_states_owed`); err != nil {
				t.Fatalf("clear the marks: %v", err)
			}
			reconcile := NewReconcile(pool, nil, events.NewBroker(), attributor)
			if moved, err := reconcile.moveParentRow(ctx, parentRowCandidate{repo: forkRepo, number: 93, urlRepo: parentRepo}, false, pullRequestPayload{}); err != nil || !moved {
				t.Fatalf("move (%s, 93) onto (%s, 93) = %v, %v; want a move", forkRepo, parentRepo, moved, err)
			}
			marks := func(issue string) int {
				t.Helper()
				var count int
				if err := pool.QueryRow(ctx, `select count(*) from check_states_owed where issue_key = $1`, issue).Scan(&count); err != nil {
					t.Fatalf("count the marks of %s: %v", issue, err)
				}
				return count
			}
			if got := marks(forkIssue); got == 0 {
				t.Fatalf("control: the move marked %s, the dropped row's issue, 0 times; want at least once", forkIssue)
			}
			if parentIssue != nil {
				if got := marks(*parentIssue); got == 0 {
					t.Errorf("the move onto (%s, 93) marked %s, the issue the surviving row holds, 0 times; want at least once", parentRepo, *parentIssue)
				}
			}
			var after int64
			var checkedAt *time.Time
			if err := pool.QueryRow(ctx, `select unread_marks, checked_at from pull_request_heads where repo = $1 and number = 93`,
				parentRepo).Scan(&after, &checkedAt); err != nil {
				t.Fatal(err)
			}
			if after != forkMark || checkedAt != nil {
				t.Errorf("the surviving parent row has mark %d and checked_at %v, want the guarded move to transfer fork mark %d and leave the row unread",
					after, checkedAt, forkMark)
			}
		})
	}
}

func TestAMoveOntoAnUncreditedParentRowRecordsTheLostAttribution(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const number = 193
	issue := seedHeadIssue(t, ctx, pool, number)
	seedProjectRepositoryID(t, ctx, pool, deliveryProject, forkRepo, 0)

	readAt := time.Now().Add(-48 * time.Hour)
	url, sha := parentURL(number), fmt.Sprintf("%040x", number)
	storeForkKeyedRow(t, ctx, pool, number, url, "open", issue, readAt)
	stampLegacyAttributionRule(t, ctx, pool, forkRepo, number)
	if row := readHead(t, ctx, pool, forkRepo, number); creditedTo(row.IssueKey) != issue || row.attributionRule != 0 {
		t.Fatalf("the fork row credits %q under rule %d, want %s under rule 0", creditedTo(row.IssueKey), row.attributionRule, issue)
	}
	if err := UpsertPullRequestHead(ctx, pool, nil, withTestHeadIDs(PullRequestHead{
		Repo: parentRepo, Number: number, HeadSHA: sha, HeadRef: "legion/work", BaseRef: "main", State: "open",
		HeadRepo: forkRepo, HeadRepoID: testRepositoryID(forkRepo), HeldRepositoryID: testRepositoryID(forkRepo),
		AttributionSource: string(sourceNone), AttributionComplete: true, Title: "the work",
		URL: url, EventAt: &readAt, CheckedAt: &readAt,
	})); err != nil {
		t.Fatalf("store the uncredited parent row of %s#%d: %v", parentRepo, number, err)
	}
	if before := attributionEvents(t, ctx, pool, issue); len(before) != 0 {
		t.Fatalf("%s's timeline has %d attribution events before the move, want none", issue, len(before))
	}

	fake := newFakeGitHub(t)
	fake.answerInstallation(parentRepo, http.StatusNotFound)
	serveForkOf(t, fake, forkRepo, parentRepo)
	servePulls(t, fake, &parentReads{}, map[string]map[string]any{
		fmt.Sprintf("%s#%d", parentRepo, number): parentPullJSON(number, "the work", "legion/work", sha, "open"),
	})
	reconcile := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor())
	if moved, _, err := reconcile.moveParentPullRequests(ctx); err != nil || moved != 1 {
		t.Fatalf("the parent move answered %d, %v; want one move and no error", moved, err)
	}
	if _, held := readParentRow(t, ctx, pool, forkRepo, number); held {
		t.Fatalf("the credited row %s#%d still exists after the move", forkRepo, number)
	}
	if row, held := readParentRow(t, ctx, pool, parentRepo, number); !held || row.issueKey != nil {
		t.Fatalf("the surviving %s#%d row is present %t and credits %q, want it present and uncredited",
			parentRepo, number, held, creditedTo(row.issueKey))
	}

	history := attributionEvents(t, ctx, pool, issue)
	if len(history) != 1 {
		t.Fatalf("%s's timeline has %d attribution events after the move, want one loss of credit for %s#%d",
			issue, len(history), parentRepo, number)
	}
	loss := history[0].Payload
	reason := "the head row stored as " + forkRepo + " was dropped for the one stored as " + parentRepo
	if loss.Repo != parentRepo || loss.Number != number || loss.URL != url || creditedTo(loss.From) != issue ||
		loss.To != nil || loss.Source != string(sourceNone) || loss.Reason != reason {
		t.Fatalf("the attribution event on %s has payload %+v, want %s#%d at %s from %s to nobody, source none, because %q",
			issue, loss, parentRepo, number, url, issue, reason)
	}
}

func TestAParentMoveKeepsTheOriginalPullRequestsForkIdentity(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		survivor  bool
		unknownID bool
	}{
		{name: "without a parent survivor"},
		{name: "with a parent survivor", survivor: true},
		// Only the fork's row holds the original's id; the replacement's head must not land on the
		// survivor (Gemini r19 finding 3).
		{name: "with a parent survivor that holds no pull request id", survivor: true, unknownID: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			const number = 194
			issue := seedHeadIssue(t, ctx, pool, 3)
			seedProjectRepositoryID(t, ctx, pool, deliveryProject, forkRepo, 11)
			now := time.Now()
			readAt := now.Add(-48 * time.Hour)
			repos := []string{forkRepo}
			if tc.survivor {
				repos = append(repos, parentRepo)
			}
			for _, repo := range repos {
				if _, err := pool.Exec(ctx, `
					insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key,
						attribution_source, title, url, event_at, checked_at, attribution_rule, merge_commit_sha, merged_at,
						head_repo, head_repo_id, held_repository_id, pull_repository_id, pull_request_id)
					values ($1, $2, $3, 'legion/HEAD-3', 'main', 'merged', $4, 'branch', 'The original work', $5,
						$6, $6, $7, $8, $6, $9, 11, 11, 111, 101)
				`, repo, number, fmt.Sprintf("%040x", number), issue, parentURL(number), readAt,
					AttributionRuleVersion, fmt.Sprintf("%040x", 0xa000+number), forkRepo); err != nil {
					t.Fatalf("store the original pull request under %s#%d: %v", repo, number, err)
				}
			}
			if tc.unknownID {
				if _, err := pool.Exec(ctx, `update pull_request_heads set pull_request_id = null where repo = $1 and number = $2`, parentRepo, number); err != nil {
					t.Fatal(err)
				}
			}

			fake := newFakeGitHub(t)
			fake.answerInstallation(parentRepo, http.StatusNotFound)
			serveForkOf(t, fake, forkRepo, parentRepo)
			replacement := parentPullJSON(number, "Different work", "legion/other-work", fmt.Sprintf("%040x", number+1), "open")
			replacement["id"] = 202
			replacement["updated_at"] = now.Format(time.RFC3339)
			replacement["head"].(map[string]any)["repo"] = repositoryJSON(forkRepo, 22)
			replacement["base"].(map[string]any)["repo"] = repositoryJSON(parentRepo, 222)
			key := fmt.Sprintf("%s#%d", parentRepo, number)
			reads := &parentReads{}
			servePulls(t, fake, reads, map[string]map[string]any{key: replacement})

			reconcile := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor())
			if err := reconcile.ReadParentPullRequests(ctx, now); err != nil {
				t.Fatalf("move the retained row of %s: %v", key, err)
			}
			if got := len(reads.of(key)); got != 1 {
				t.Fatalf("read %s %d times, want one move guard read", key, got)
			}
			if _, held := readParentRow(t, ctx, pool, forkRepo, number); held {
				t.Fatalf("%s#%d is still stored under the fork after the move", forkRepo, number)
			}

			var pullID, headRepoID, refusedID int64
			var credit string
			if err := pool.QueryRow(ctx, `
				select coalesce(pull_request_id, 0), coalesce(head_repo_id, 0), coalesce(issue_key, ''), coalesce(head_repository_refused_id, 0)
				from pull_request_heads where repo = $1 and number = $2
			`, parentRepo, number).Scan(&pullID, &headRepoID, &credit, &refusedID); err != nil {
				t.Fatalf("read the parent row of %s after the move: %v", key, err)
			}
			wantPullID := int64(101)
			if tc.unknownID {
				wantPullID = 0
			}
			if pullID != wantPullID {
				t.Errorf("%s pull_request_id = %d, want %d", key, pullID, wantPullID)
			}
			if credit != "HEAD-3" {
				t.Errorf("%s issue_key = %q, want HEAD-3", key, credit)
			}
			if headRepoID != 11 || refusedID != 0 {
				t.Errorf("%s head_repo_id = %d and head_repository_refused_id = %d, want 11 (the original pull request's fork) and none", key, headRepoID, refusedID)
			}
		})
	}
}

func TestAMoveKeepsAForkRenameThatLandsDuringItsGuard(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const (
		number      = 195
		renamedFork = "acme/widgets-renamed"
	)
	issue := seedHeadIssue(t, ctx, pool, 3)
	seedProjectRepositoryID(t, ctx, pool, deliveryProject, forkRepo, 4242)
	renamedAt := time.Now().UTC().Truncate(time.Microsecond)
	readAt := renamedAt.Add(-time.Hour)
	sha := fmt.Sprintf("%040x", number)
	storeForkKeyedRow(t, ctx, pool, number, parentURL(number), "open", issue, readAt)
	survivor := PullRequestHead{
		Repo: parentRepo, Number: number, HeadSHA: sha, HeadRef: "legion/" + issue, BaseRef: "main", State: "open",
		IssueKey: &issue, AttributionSource: string(sourceBranch), AttributionComplete: true, Title: "the work",
		URL: parentURL(number), EventAt: &readAt, CheckedAt: &readAt, HeadRepo: forkRepo, HeadRepoID: 4242,
		HeldRepositoryID: 4242, PullRepositoryID: testRepositoryID(parentRepo), PullRequestID: testPullRequestID(parentRepo, number),
	}
	if err := UpsertPullRequestHead(ctx, pool, nil, survivor); err != nil {
		t.Fatalf("store the parent survivor: %v", err)
	}

	fake := newFakeGitHub(t)
	fake.answerInstallation(parentRepo, http.StatusNotFound)
	pull := parentPullJSON(number, survivor.Title, survivor.HeadRef, sha, "open")
	pull["updated_at"] = readAt.Format(time.RFC3339Nano)
	pull["head"].(map[string]any)["repo"] = repositoryJSON(forkRepo, 4242)
	key := fmt.Sprintf("%s#%d", parentRepo, number)
	servePulls(t, fake, &parentReads{}, map[string]map[string]any{key: pull})
	var renameLanded atomic.Bool
	fake.handle("GET /repos/"+forkRepo, func(w http.ResponseWriter, _ *http.Request) {
		renamed := survivor
		renamed.HeadRepo, renamed.EventAt, renamed.CheckedAt = renamedFork, &renamedAt, &renamedAt
		renamed.FromEvent = true
		if written, err := upsertPullRequestHead(ctx, pool, nil, renamed); err != nil || !written.applied {
			t.Errorf("write the rename of %s during its move guard: applied %t, %v", key, written.applied, err)
		} else {
			var name string
			if err := pool.QueryRow(ctx, `select coalesce(head_repo, '') from pull_request_heads where repo = $1 and number = $2`,
				parentRepo, number).Scan(&name); err != nil || name != renamedFork {
				t.Errorf("head_repo before the move of %s = %q (%v), want %q", key, name, err, renamedFork)
			} else {
				renameLanded.Store(true)
			}
		}
		mustEncode(t, w, map[string]any{
			"full_name": forkRepo, "id": 4242, "fork": true, "parent": repositoryJSON(parentRepo, testRepositoryID(parentRepo)),
		})
	})

	reconcile := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor())
	moved, _, err := reconcile.moveParentPullRequests(ctx)
	if !renameLanded.Load() {
		t.Fatalf("the rename of %s did not land during its move guard", key)
	}
	if err != nil || moved != 1 {
		t.Fatalf("the parent move answered %d, %v; want 1 and no error", moved, err)
	}
	if _, held := readParentRow(t, ctx, pool, forkRepo, number); held {
		t.Fatalf("%s#%d is still stored under the fork after the move", forkRepo, number)
	}
	row, held := readParentRow(t, ctx, pool, parentRepo, number)
	if !held {
		t.Fatalf("the move did not leave a parent row for %s", key)
	}
	if row.headRepoID == nil || *row.headRepoID != 4242 || creditedTo(row.issueKey) != "HEAD-3" ||
		row.checkedAt == nil || !row.checkedAt.Equal(renamedAt) {
		t.Errorf("%s did not keep fork ID 4242, credit HEAD-3 and checked_at %s after the move: %+v", key, renamedAt, row)
	}
	if got := row.readViaText(); got != forkRepo {
		t.Errorf("%s read_via = %q, want %q for the uninstalled parent", key, got, forkRepo)
	}
	if got := row.headRepoText(); got != renamedFork {
		t.Errorf("%s head_repo = %q, want %q", key, got, renamedFork)
	}
}

func TestAStoredParentMoveKeepsANewerUncreditedHead(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const (
		number  = 196
		headSHA = "2222222222222222222222222222222222222222"
		headRef = "legion/reworked"
	)
	issue := seedHeadIssue(t, ctx, pool, 3)
	seedProjectRepositoryID(t, ctx, pool, deliveryProject, forkRepo, 4242)
	checkedAt := time.Now().UTC().Truncate(time.Microsecond)
	olderAt := checkedAt.Add(-time.Hour)
	url := parentURL(number)
	storeForkKeyedRow(t, ctx, pool, number, url, "open", issue, olderAt)
	if _, err := pool.Exec(ctx, `
		update pull_request_heads set head_ref = 'legion/old-work', attribution_source = 'commit_message',
			held_repository_id = 4242, pull_repository_id = 111, pull_request_id = 19601
		where repo = $1 and number = $2
	`, forkRepo, number); err != nil {
		t.Fatalf("store the old fork-keyed head's identity: %v", err)
	}
	if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
		Repo: parentRepo, Number: number, HeadSHA: headSHA, HeadRef: headRef, BaseRef: "main", State: "open",
		AttributionSource: string(sourceNone), AttributionComplete: true, Title: "Reworked",
		URL: url, EventAt: &checkedAt, CheckedAt: &checkedAt, HeadRepo: forkRepo, HeadRepoID: 4242,
		HeldRepositoryID: 4242, PullRepositoryID: 111, PullRequestID: 19601,
	}); err != nil {
		t.Fatalf("store the newer uncredited parent head: %v", err)
	}
	deleteForkMoveDebt(t, ctx, pool, 1)

	client, sent := recordedClient(t, newFakeGitHub(t))
	reconcile := NewReconcile(pool, client, events.NewBroker(), NewAttributor())
	if moved, _, err := reconcile.moveParentPullRequests(ctx); err != nil || moved != 1 {
		t.Fatalf("the stored parent move answered %d, %v; want one move and no error", moved, err)
	}
	if got := sent(); len(got) != 0 {
		t.Errorf("the stored parent move sent GitHub requests %q, want none", got)
	}
	if _, held := readParentRow(t, ctx, pool, forkRepo, number); held {
		t.Fatalf("%s#%d is still stored under the fork after the move", forkRepo, number)
	}
	row := readHead(t, ctx, pool, parentRepo, number)
	if row.HeadSHA != headSHA || row.HeadRef != headRef || row.CheckedAt == nil || !row.CheckedAt.Equal(checkedAt) {
		t.Errorf("%s#%d head = %s at %q, checked_at = %v; want %s at %q, checked_at = %s",
			parentRepo, number, row.HeadSHA, row.HeadRef, row.CheckedAt, headSHA, headRef, checkedAt)
	}
	if row.IssueKey != nil || row.AttributionSource != "none" {
		t.Errorf("%s#%d credits %q from %q, want no credit and source none",
			parentRepo, number, creditedTo(row.IssueKey), row.AttributionSource)
	}
}

func TestAMoveThatFailsLeavesTheNextRowToMove(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 3)
	readAt := time.Now().Add(-48 * time.Hour)
	for _, number := range []int{16, 17} {
		storeForkKeyedRow(t, ctx, pool, number, parentURL(number), "open", issue, readAt)
	}
	for _, statement := range []string{
		`create function refuse_the_move_of_16() returns trigger language plpgsql as $$
			begin raise exception 'the move of #16 is refused'; end $$`,
		`create trigger refuse_the_move_of_16 before update of repo on pull_request_heads
			for each row when (old.number = 16) execute function refuse_the_move_of_16()`,
	} {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatalf("make the move of #16 fail: %v", err)
		}
	}
	fake := newFakeGitHub(t)
	fake.answerInstallation(parentRepo, http.StatusNotFound)
	serveForkOf(t, fake, forkRepo, parentRepo)
	servePulls(t, fake, &parentReads{}, map[string]map[string]any{
		parentRepo + "#16": parentPullJSON(16, "the work", "legion/work", fmt.Sprintf("%040x", 16), "open"),
		parentRepo + "#17": parentPullJSON(17, "the work", "legion/work", fmt.Sprintf("%040x", 17), "open"),
	})
	var buffer lockedBuffer
	reconcile := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor())
	reconcile.log = slog.New(slog.NewJSONHandler(&buffer, nil))

	moved, _, err := reconcile.moveParentPullRequests(ctx)
	if moved != 1 || err != nil {
		t.Fatalf("the move answered %d, %v; want 1 and no error: one row's move failing is the row's failure", moved, err)
	}
	failed := messagesOf(loggedRecords(&buffer), "dispatch delivery: move a parent's pull request to its own repository")
	if len(failed) != 1 || failed[0]["number"] != float64(16) {
		t.Fatalf("the move's failures logged = %v, want one naming row 16", failed)
	}
	if row, held := readParentRow(t, ctx, pool, parentRepo, 17); !held || row.readViaText() != forkRepo {
		t.Fatalf("(%s, 17) = %+v (held %v), want it moved, read via %s", parentRepo, row, held, forkRepo)
	}
	if _, held := readParentRow(t, ctx, pool, forkRepo, 16); !held {
		t.Fatalf("(%s, 16), whose move failed, is gone", forkRepo)
	}
}

func TestTheMoveLeavesARowOfASiblingFork(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 3)
	const sibling = "sibling/widgets"
	storeForkKeyedRow(t, ctx, pool, 14, "https://github.com/"+sibling+"/pull/14", "open", issue, time.Now().Add(-48*time.Hour))
	fake := newFakeGitHub(t)
	fake.answerInstallation(sibling, http.StatusNotFound)
	serveForkOf(t, fake, forkRepo, parentRepo)
	pull := parentPullJSON(14, "the work", "legion/work", fmt.Sprintf("%040x", 14), "open")
	pull["html_url"] = "https://github.com/" + sibling + "/pull/14"
	pull["id"], pull["base"].(map[string]any)["repo"] = testPullRequestID(sibling, 14), repositoryJSON(sibling, testRepositoryID(sibling))
	reads := &parentReads{}
	servePulls(t, fake, reads, map[string]map[string]any{sibling + "#14": pull})
	var buffer lockedBuffer
	reconcile := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor())
	reconcile.log = slog.New(slog.NewJSONHandler(&buffer, nil))

	moved, _, err := reconcile.moveParentPullRequests(ctx)
	if got := reads.of(sibling + "#14"); len(got) != 1 {
		t.Fatalf("control: the guard read %s#14 %d times, want once", sibling, len(got))
	}
	if err != nil || moved != 0 {
		t.Fatalf("the move answered %d, %v; want 0 and no error: %s is no parent of %s", moved, err, sibling, forkRepo)
	}
	if _, held := readParentRow(t, ctx, pool, sibling, 14); held {
		t.Fatalf("(%s, 14) moved to %s", forkRepo, sibling)
	}
	if row, held := readParentRow(t, ctx, pool, forkRepo, 14); !held || row.readVia != nil {
		t.Fatalf("(%s, 14) = %+v (held %v), want it as stored", forkRepo, row, held)
	}
	refused := messagesOf(loggedRecords(&buffer), "dispatch delivery: a row names another repository that is no parent of it")
	if len(refused) != 1 || refused[0]["number"] != float64(14) || refused[0]["url_repo"] != sibling {
		t.Fatalf("the refusals logged = %v, want one, of row 14", refused)
	}
}

// A link can mark a row while its read fails. The failed read's stamp must not end that mark: the
// next pass reads the row, an hour before its timer would.
func TestAParentRowWhoseReadFailsIsReadAgainInAnHour(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 3)
	now := time.Now().UTC().Truncate(time.Microsecond)
	headOf := func(number int) string { return fmt.Sprintf("%040x", number) }
	storeParentRow(t, ctx, pool, 31, headOf(31), issue, now.Add(-2*time.Hour))
	storeParentRow(t, ctx, pool, 32, headOf(32), issue, now.Add(-2*time.Hour))
	storeParentRow(t, ctx, pool, 33, headOf(33), issue, now.Add(-90*time.Minute))
	storeParentRow(t, ctx, pool, 34, headOf(34), issue, now.Add(-2*time.Hour))
	storeParentRow(t, ctx, pool, 35, headOf(35), issue, now.Add(-2*time.Hour))
	fake := newFakeGitHub(t)
	reads := &parentReads{}
	var linked sync.Once
	fake.handle("GET /repos/upstream/widgets/pulls/{number}", func(w http.ResponseWriter, r *http.Request) {
		number, _ := strconv.Atoi(r.PathValue("number"))
		reads.add(fmt.Sprintf("%s#%d", parentRepo, number), installationIDFromToken(r))
		switch number {
		case 31, 34:
			if number == 34 {
				linked.Do(func() {
					if err := NewAttributor().LeaveLinkedHeadsUnread(ctx, pool, []string{"https://github.com/" + parentRepo + "/pull/34"}); err != nil {
						t.Errorf("mark #34 during its read: %v", err)
					}
				})
			}
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprint(w, `{"message":"Server Error"}`)
		case 32:
			mustEncode(t, w, parentPullJSON(32, "the work", "fix", headOf(32), "open"))
		case 35:
			pull := parentPullJSON(number, "the work", "legion/"+issue, headOf(number), "open")
			delete(pull["head"].(map[string]any), "repo")
			pull["updated_at"] = now
			mustEncode(t, w, pull)
		default:
			mustEncode(t, w, parentPullJSON(number, "the work", "legion/"+issue, headOf(number), "open"))
		}
	})
	fake.handle("GET /repos/upstream/widgets/pulls/32/commits", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		fmt.Fprint(w, `{"message":"Service Unavailable"}`)
	})
	reconcile := NewReconcile(pool, fake.newTestClient(), nil, NewAttributor())
	readCounts := func() [5]int {
		var counts [5]int
		for index, number := range []int{31, 32, 33, 34, 35} {
			counts[index] = len(reads.of(fmt.Sprintf("%s#%d", parentRepo, number)))
		}
		return counts
	}

	for _, pass := range []struct {
		name  string
		at    time.Time
		reads [5]int
	}{
		{"the first pass", now, [5]int{1, 1, 1, 1, 1}},
		{"a pass 5 minutes on", now.Add(5 * time.Minute), [5]int{1, 1, 1, 2, 1}},
		{"a pass 61 minutes on", now.Add(61 * time.Minute), [5]int{2, 2, 2, 2, 2}},
	} {
		if err := reconcile.ReadParentPullRequests(ctx, pass.at); err != nil {
			t.Fatalf("%s: read the parent pull requests: %v", pass.name, err)
		}
		if got := readCounts(); got != pass.reads {
			t.Fatalf("after %s #31 through #35 were read %v times, want %v", pass.name, got, pass.reads)
		}
		if pass.at != now {
			continue
		}
		for _, number := range []int{31, 32, 35} {
			if row, _ := readParentRow(t, ctx, pool, parentRepo, number); row.checkedAt == nil || !row.checkedAt.Equal(now) {
				t.Fatalf("after the first pass (%s, %d) is read at %v, want the pass's moment %s", parentRepo, number, row.checkedAt, now)
			}
		}
		stale, err := ListStalePullRequestHeads(ctx, pool, 100)
		if err != nil {
			t.Fatalf("list the stale heads: %v", err)
		}
		for _, head := range stale {
			if head.Repo == parentRepo && head.Number == 32 {
				t.Fatalf("the head pass is offered (%s, 32), whose read the step stamped", parentRepo)
			}
		}
	}
}
