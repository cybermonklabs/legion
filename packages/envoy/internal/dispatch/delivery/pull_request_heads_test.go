package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// recordPullRequestHead records payload as the listener's envelope, with GitHub's ids where the
// payload names none (withTestIDs).
func (in *Intake) recordPullRequestHead(ctx context.Context, payload map[string]string, number int) ([]string, error) {
	return in.pullRequestWriter().recordPullRequestHead(ctx, withTestIDs(payload, payload["repo"], number), number)
}

func seedHeadIssue(t *testing.T, ctx context.Context, pool *store.Pool, number int) string {
	t.Helper()
	key := fmt.Sprintf("HEAD-%d", number)
	seedDeliveryProject(t, ctx, pool)
	if _, err := pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, status, created_by, rank)
		values ($1, $2, $3, $1, 'todo', '{"kind":"system","id":"test"}'::jsonb, $1)
		on conflict do nothing
	`, key, deliveryProject, headIssueBand+number); err != nil {
		t.Fatalf("seed issue %s: %v", key, err)
	}
	return key
}

const gadgetsRepo = "acme/gadgets"

func seedGadgetsIssue(t *testing.T, ctx context.Context, pool *store.Pool, number int) string {
	t.Helper()
	key := fmt.Sprintf("GDGT-%d", number)
	seedProjectRepository(t, ctx, pool, "GDGT", "Gadgets", gadgetsRepo)
	if _, err := pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, status, created_by, rank)
		values ($1, 'GDGT', $2, $1, 'todo', '{"kind":"system","id":"test"}'::jsonb, $1)
		on conflict do nothing
	`, key, number); err != nil {
		t.Fatalf("seed issue %s: %v", key, err)
	}
	return key
}

type readHeadRow struct {
	PullRequestHead
	attributionRule int
}

func stampLegacyAttributionRule(t *testing.T, ctx context.Context, pool *store.Pool, repo string, number int) {
	t.Helper()
	if _, err := pool.Exec(ctx, `
		update pull_request_heads set attribution_rule = 0 where repo = $1 and number = $2
	`, repo, number); err != nil {
		t.Fatalf("make %s#%d a row of the rule before this one: %v", repo, number, err)
	}
}

func readHead(t *testing.T, ctx context.Context, pool *store.Pool, repo string, number int) readHeadRow {
	t.Helper()
	var head readHeadRow
	if err := pool.QueryRow(ctx, `
		select repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source,
			checked_at, attribution_rule
		from pull_request_heads where repo = $1 and number = $2
	`, repo, number).Scan(&head.Repo, &head.Number, &head.HeadSHA, &head.HeadRef, &head.BaseRef,
		&head.State, &head.IssueKey, &head.AttributionSource, &head.CheckedAt,
		&head.attributionRule); err != nil {
		t.Fatalf("read the head of %s#%d: %v", repo, number, err)
	}
	return head
}

func TestTheReconcileReadsAnOpenRowOnlyWhileItIsUnread(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedHeadIssue(t, ctx, pool, 1)

	const (
		headWas = "1111111111111111111111111111111111111111"
		headNow = "2222222222222222222222222222222222222222"
		pushed  = "4545454545454545454545454545454545454545"
	)
	fake := newFakeGitHub(t)
	var reads [2]atomic.Int32
	for index, pull := range []struct {
		number  int
		sha     string
		updated string
	}{{42, headNow, "2026-02-01T00:00:00Z"}, {43, pushed, "2026-02-01T01:00:00Z"}} {
		fake.handle(fmt.Sprintf("GET /repos/acme/widgets/pulls/%d", pull.number), func(w http.ResponseWriter, _ *http.Request) {
			reads[index].Add(1)
			mustEncode(t, w, map[string]any{
				"number": pull.number, "title": "HEAD-1 the work", "body": "",
				"html_url": fmt.Sprintf("https://github.com/acme/widgets/pull/%d", pull.number),
				"state":    "open", "merged": false, "updated_at": pull.updated,
				"head": map[string]any{
					"ref": "legion/HEAD-1", "sha": pull.sha,
					"repo": map[string]any{"full_name": "acme/widgets"},
				},
				"base": map[string]any{"ref": "main"},
			})
		})
	}
	var commitReads atomic.Int32
	fake.handle("GET /repos/acme/widgets/pulls/{number}/commits", func(w http.ResponseWriter, _ *http.Request) {
		commitReads.Add(1)
		mustEncode(t, w, []any{})
	})
	now := time.Now()
	reconcile := NewReconcile(pool, fake.newTestClient(), nil, NewAttributor())
	pass := func(after string) {
		t.Helper()
		if err := reconcile.reconcilePullRequestHeads(ctx, now); err != nil {
			t.Fatalf("reconcile the pull request heads %s: %v", after, err)
		}
	}
	readsOf := func() (int32, int32) { return reads[0].Load(), reads[1].Load() }

	if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
		Repo: "acme/widgets", Number: 42, HeadSHA: headWas, HeadRef: "legion/HEAD-1", BaseRef: "main", State: "open",
	}); err != nil {
		t.Fatalf("store the unread head: %v", err)
	}
	readLongAgo := now.Add(-time.Hour)
	updatedThen := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
		Repo: "acme/widgets", Number: 43, HeadSHA: headNow, HeadRef: "legion/HEAD-1", BaseRef: "main", State: "open",
		EventAt: &updatedThen, CheckedAt: &readLongAgo,
	}); err != nil {
		t.Fatalf("store the head read an hour ago: %v", err)
	}
	batch, err := ListStalePullRequestHeads(ctx, pool, PullRequestHeadBatch)
	if err != nil {
		t.Fatalf("list the unread heads: %v", err)
	}
	if len(batch) != 1 || batch[0].Number != 42 {
		t.Fatalf("the batch = %+v, want #42 alone: #43 was read and nothing has touched it since", batch)
	}

	pass("at first")
	if first, second := readsOf(); first != 1 || second != 0 {
		t.Fatalf("the first pass read #42 %d times and #43 %d times, want #42 once and #43 not at all", first, second)
	}
	head := readHead(t, ctx, pool, "acme/widgets", 42)
	if head.HeadSHA != headNow || head.State != "open" {
		t.Fatalf("the read head = %+v, want the new head still open", head)
	}
	if head.IssueKey == nil || *head.IssueKey != "HEAD-1" || head.AttributionSource != "branch" {
		t.Fatalf("the read head's attribution = %v from %q, want HEAD-1 from its head branch", head.IssueKey, head.AttributionSource)
	}
	if head.CheckedAt == nil {
		t.Fatalf("the read head's checked_at = nil, want the pass's read")
	}
	if reads := commitReads.Load(); reads != 0 {
		t.Fatalf("the read paged the commit messages %d times, want none: its head branch already attributes it", reads)
	}

	pass("a second time")
	pass("a third time")
	if first, second := readsOf(); first != 1 || second != 0 {
		t.Fatalf("after three passes #42 was read %d times and #43 %d times, want 1 and 0: a read row is not read again while nothing touches it", first, second)
	}

	pushedAt := time.Date(2026, 2, 1, 1, 0, 0, 0, time.UTC)
	if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
		Repo: "acme/widgets", Number: 43, HeadSHA: pushed, HeadRef: "legion/HEAD-1", BaseRef: "main", State: "open",
		AttributionSource: string(sourceNone), EventAt: &pushedAt, FromEvent: true,
	}); err != nil {
		t.Fatalf("write the push's incomplete envelope: %v", err)
	}
	if unread := readHead(t, ctx, pool, "acme/widgets", 43); unread.CheckedAt != nil {
		t.Fatalf("#43's checked_at after the incomplete write = %v, want none", unread.CheckedAt)
	}
	pass("after the push")
	pass("after the push, again")
	if first, second := readsOf(); first != 1 || second != 1 {
		t.Fatalf("after the push #42 was read %d times and #43 %d times, want 1 and 1: the write that left #43 unread buys it one read", first, second)
	}
	if again, err := ListStalePullRequestHeads(ctx, pool, PullRequestHeadBatch); err != nil || len(again) != 0 {
		t.Fatalf("the batch after the passes = %+v, %v; want nothing", again, err)
	}
}

func TestALinkChangeLeavesThePullRequestsRowUnreadForOneRead(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 77)
	const head = "7777777777777777777777777777777777777777"
	url := func(number int) string { return fmt.Sprintf("https://github.com/acme/widgets/pull/%d", number) }

	fake := newFakeGitHub(t)
	var reads atomic.Int32
	fake.handle("GET /repos/acme/widgets/pulls/{number}", func(w http.ResponseWriter, r *http.Request) {
		reads.Add(1)
		number, _ := strconv.Atoi(r.PathValue("number"))
		payload := map[string]any{
			"number": number, "title": "the work", "body": "", "html_url": url(number),
			"state": "open", "merged": false, "updated_at": "2026-02-01T00:00:00Z",
			"head": map[string]any{"ref": "topic", "sha": head, "repo": map[string]any{"full_name": "acme/widgets"}},
			"base": map[string]any{"ref": "main"},
		}
		if number == 78 {
			payload["state"], payload["merged"], payload["merged_at"] = "closed", true, "2026-02-01T00:00:00Z"
			payload["merge_commit_sha"] = "7878787878787878787878787878787878787878"
		}
		mustEncode(t, w, payload)
	})
	fake.handle("GET /repos/acme/widgets/pulls/{number}/commits", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{})
	})

	now := time.Now()
	read := now.Add(-time.Hour)
	eventAt := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	for number, state := range map[int]string{77: "open", 78: "merged", 79: "closed", 80: "open"} {
		if err := UpsertPullRequestHead(ctx, pool, nil, withReadInputs(PullRequestHead{
			Repo: "acme/widgets", Number: number, HeadSHA: head, HeadRef: "topic", BaseRef: "main", State: state,
			AttributionSource: string(sourceNone), AttributionComplete: true, Title: "the work",
			URL: url(number), EventAt: &eventAt, CheckedAt: &read,
		})); err != nil {
			t.Fatalf("store the %s row #%d: %v", state, number, err)
		}
	}
	if _, err := pool.Exec(ctx, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'github')`, issue, url(77)); err != nil {
		t.Fatalf("link %s to #77: %v", issue, err)
	}

	if err := NewAttributor().LeaveLinkedHeadsUnread(ctx, pool, []string{
		"https://GitHub.com/ACME/widgets/pull/77", url(78), url(79),
		"https://example.com/acme/widgets/pull/80", url(80) + "/files",
	}); err != nil {
		t.Fatalf("leave the linked heads unread: %v", err)
	}
	for number, unread := range map[int]bool{77: true, 78: true, 79: false, 80: false} {
		if row := readHead(t, ctx, pool, "acme/widgets", number); (row.CheckedAt == nil) != unread {
			t.Errorf("#%d's checked_at after the write = %v, want unread %v", number, row.CheckedAt, unread)
		}
	}

	reconcile := NewReconcile(pool, fake.newTestClient(), nil, NewAttributor())
	for range 2 {
		if err := reconcile.reconcilePullRequestHeads(ctx, now); err != nil {
			t.Fatalf("reconcile the pull request heads: %v", err)
		}
	}
	if got := reads.Load(); got != 2 {
		t.Fatalf("two passes read %d pull requests, want 2: #77 and #78 once each", got)
	}
	linked := readHead(t, ctx, pool, "acme/widgets", 77)
	if linked.IssueKey == nil || *linked.IssueKey != issue || linked.AttributionSource != string(sourceExternalLink) {
		t.Fatalf("#77 after the pass is credited to %s from %q, want %s from its external link",
			creditedTo(linked.IssueKey), linked.AttributionSource, issue)
	}
	held, err := NewAttributor().HeadAttributedTo(ctx, pool, issue, head)
	if err != nil || !held {
		t.Fatalf("HeadAttributedTo(%s) = %v, %v; want true: the link reached the row", issue, held, err)
	}
}

func TestReadThroughCommitPullsStoresEveryPullRequestNamedForACommit(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedHeadIssue(t, ctx, pool, 2)
	seedHeadIssue(t, ctx, pool, 1)

	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{
			map[string]any{
				"number": 7, "title": "HEAD-2 the work", "body": "", "html_url": "https://github.com/acme/widgets/pull/7",
				"state": "open", "merged": false, "updated_at": "2026-02-01T00:00:00Z",
				"head": map[string]any{
					"ref": "legion/HEAD-2", "sha": "5555555555555555555555555555555555555555",
					"repo": map[string]any{"full_name": "acme/widgets"},
				},
				"base": map[string]any{"ref": "main"},
			},
			map[string]any{
				"number": 8, "title": "An unrelated change", "body": "", "html_url": "https://github.com/acme/widgets/pull/8",
				"state": "closed", "merged_at": "2026-02-02T00:00:00Z", "updated_at": "2026-02-02T00:00:00Z",
				"head": map[string]any{
					"ref": "fix", "sha": "5555555555555555555555555555555555555555",
					"repo": map[string]any{"full_name": "acme/widgets"},
				},
				"base": map[string]any{"ref": "main"},
			},
		})
	})
	fake.handle("GET /repos/acme/widgets/pulls/8/commits", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{map[string]any{"commit": map[string]any{"message": "fix: a typo"}}})
	})
	written, _, err := NewAttributor().ReadThroughCommitPulls(ctx, pool, fake.newTestClient(), nil, "acme/widgets",
		"5555555555555555555555555555555555555555", time.Now())
	if err != nil {
		t.Fatalf("read through the commit's pull requests: %v", err)
	}
	if written != 2 {
		t.Fatalf("the read-through wrote %d rows, want 2", written)
	}
	open := readHead(t, ctx, pool, "acme/widgets", 7)
	if open.State != "open" || open.IssueKey == nil || *open.IssueKey != "HEAD-2" {
		t.Fatalf("#7 = %+v, want an open row attributed to HEAD-2", open)
	}
	merged := readHead(t, ctx, pool, "acme/widgets", 8)
	if merged.State != "merged" || merged.IssueKey != nil {
		t.Fatalf("#8 = %+v, want a merged row attributed to nobody", merged)
	}
	attributed, err := NewAttributor().HeadAttributedTo(ctx, pool, "HEAD-2", "5555555555555555555555555555555555555555")
	if err != nil || !attributed {
		t.Fatalf("HeadAttributedTo(HEAD-2) = %v, %v; want true", attributed, err)
	}
	other, err := NewAttributor().HeadAttributedTo(ctx, pool, "HEAD-1", "5555555555555555555555555555555555555555")
	if err != nil || other {
		t.Fatalf("HeadAttributedTo(HEAD-1) = %v, %v; want false", other, err)
	}
}

func TestCommitReadThroughLeavesAnUnverifiedForkUnread(t *testing.T) {
	t.Parallel()
	rig := newWriterRig(t, true)
	pull := rig.serve(writerPull{number: 9, headRepo: forkRepo, headRef: "legion/" + rig.issue, title: "Fix the popup"})
	if err := rig.readThrough(pull); err != nil {
		t.Fatal(err)
	}
	rig.check("the fork has no ID", pull, writerWant{headRepo: forkRepo, unread: true})

	pull.headID = writerForkID
	pull = rig.serve(pull)
	if err := rig.readThrough(pull); err != nil {
		t.Fatal(err)
	}
	rig.check("the fork has a verified ID", pull, writerWant{issue: rig.issue, headRepo: forkRepo, headRepoID: writerForkID})
}

func TestAnOvertakenCommitReadThroughMarksTheRowUnread(t *testing.T) {
	t.Parallel()
	rig := newWriterRig(t, true)
	pull := rig.serve(writerPull{number: 10, headRepo: forkRepo, headID: writerForkID, headRef: "work", title: "Fix the popup"})
	seedProjectRepositoryID(t, rig.ctx, rig.pool, deliveryProject, forkRepo, writerForkID)
	rig.seed(pull, writerSeed{headRepo: forkRepo, headRepoID: writerForkID, pullRepoID: testRepositoryID(parentRepo)})
	rig.fake.handle(fmt.Sprintf("GET /repos/%s/pulls/%d/commits", parentRepo, pull.number), func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "the commits could not be read", http.StatusInternalServerError)
	})

	now := time.Now()
	pulls, err := NewAttributor().ReadCommitPulls(rig.ctx, rig.pool, rig.client, nil, forkRepo, pull.sha(), now)
	if err != nil || !pulls.AtHead || len(pulls.Heads) != 1 {
		t.Fatalf("read through the fork: got %+v, %v, want one parent head", pulls, err)
	}
	head := pulls.Heads[0]
	if head.Repo != pull.repo || head.identity == nil || head.identity.judge != nil || head.attributionCheck != nil || head.AttributionComplete {
		t.Fatalf("read-through of %s: complete %t, identity %v, attribution check %v; want incomplete with identity and no attribution check",
			pull.key(), head.AttributionComplete, head.identity, head.attributionCheck)
	}
	if _, err := rig.pool.Exec(rig.ctx, `update pull_request_heads set issue_key = $3, attribution_source = 'branch' where repo = $1 and number = $2`,
		pull.repo, pull.number, rig.issue); err != nil {
		t.Fatal(err)
	}
	written, err := upsertPullRequestHead(rig.ctx, rig.pool, events.NewBroker(), head)
	if err != nil || !written.applied || !written.overtaken {
		t.Fatalf("store the incomplete read: applied %t, overtaken %t, error %v; want an applied overtaken write", written.applied, written.overtaken, err)
	}
	var mark int64
	if err := rig.pool.QueryRow(rig.ctx, `select unread_marks from pull_request_heads where repo = $1 and number = $2`,
		pull.repo, pull.number).Scan(&mark); err != nil {
		t.Fatal(err)
	}
	if mark <= head.unreadMarks {
		t.Errorf("the overtaken write recorded mark %d, want a new mark after %d", mark, head.unreadMarks)
	}
	if err := MarkPullRequestHeadChecked(rig.ctx, rig.pool, pull.repo, pull.number, head.unreadMarks, now.Add(time.Minute)); err != nil {
		t.Fatalf("stamp a read begun before the overtaken write: %v", err)
	}
	if row := rig.row(pull.repo, pull.number); !row.found || row.read || row.issue != rig.issue {
		t.Errorf("after the earlier read tried to stamp the row: %+v; want it unread and credited to %s", row, rig.issue)
	}
}

func TestHeadStoredAtFindsARowWrittenUnderGitHubsOwnSpelling(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const sha = "cccccccccccccccccccccccccccccccccccccccc"
	if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
		Repo: "Acme/Widgets", Number: 41, HeadSHA: sha, HeadRef: "legion/x", BaseRef: "main",
		State: "open", AttributionSource: string(sourceNone),
		Title: "HEAD-41 the work", URL: "https://github.com/Acme/Widgets/pull/41",
	}); err != nil {
		t.Fatalf("store a head row under GitHub's spelling of the repository: %v", err)
	}

	stored, _, err := HeadStoredAt(ctx, pool, "acme/widgets", sha, "", HeadAnswers{})
	if err != nil || !stored {
		t.Fatalf("HeadStoredAt(acme/widgets) = %v, %v; want true: the row is that repository's, spelt as GitHub spells it",
			stored, err)
	}
	elsewhere, _, err := HeadStoredAt(ctx, pool, "acme/gadgets", sha, "", HeadAnswers{})
	if err != nil || elsewhere {
		t.Fatalf("HeadStoredAt(acme/gadgets) = %v, %v; want false: another repository's commit is not this one's",
			elsewhere, err)
	}
}

func TestALinkNamesAPullRequestOnlyOfARepositoryGitHubCanName(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 80)
	if _, err := pool.Exec(ctx, `delete from issue_external_links where issue_key = $1`, issue); err != nil {
		t.Fatalf("drop the links of %s: %v", issue, err)
	}
	for _, url := range []string{
		"https://github.com/../linkcheck/pull/1",
		"https://github.com/./linkcheck/pull/2",
		"https://github.com/linkcheck/../pull/3",
		"https://github.com/linkcheck/./pull/4",
		"https://github.com/link.check/tools/pull/5",
		"https://github.com/link_check/tools/pull/6",
		"https://github.com/link%2Fcheck/tools/pull/7",
		"https://github.com/linkcheck/to%2E%2E/pull/8",
		"https://github.com/linkcheck/tools.js/pull/9",
		"https://github.com/linkcheck/.github/pull/10",
		"https://github.com/linkcheck/tools/pull/11",
		"https://github.com/mona-cat_octo/tools/pull/12",
		"https://github.com/-linkcheck/tools/pull/13",
	} {
		if _, err := pool.Exec(ctx, `
			insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')
		`, issue, url); err != nil {
			t.Fatalf("link %s to %s: %v", issue, url, err)
		}
	}

	pulls, err := NewAttributor().LinkedPullRequests(ctx, pool, issue)
	if err != nil {
		t.Fatalf("read the pull requests %s links: %v", issue, err)
	}
	named := map[string]bool{}
	for _, pull := range pulls {
		named[fmt.Sprintf("%s#%d", pull.Repo, pull.Number)] = true
	}
	want := map[string]bool{
		"link_check/tools#6": true, "linkcheck/tools.js#9": true, "linkcheck/.github#10": true,
		"linkcheck/tools#11": true, "mona-cat_octo/tools#12": true,
	}
	if !maps.Equal(named, want) {
		t.Fatalf("the links of %s name the pull requests %v, want %v alone", issue, named, want)
	}
}

func TestLinkedHeadReadAcceptsSchemeAndHostCaseOnly(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const sha = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	cases := []struct {
		name, url string
		number    int
		want      bool
	}{
		{"lowercase", "https://github.com/linkcase/repo/pull/101", 101, true},
		{"capital host", "https://GitHub.com/LinkCase/Repo/pull/102", 102, true},
		{"capital scheme", "HTTPS://github.com/LinkCase/Repo/pull/103", 103, true},
		{"mixed scheme and host", "HtTpS://GiThUb.CoM/LinkCase/Repo/pull/104", 104, true},
		{"path case", "https://github.com/linkcase/repo/PULL/105", 105, false},
		{"lookalike host", "https://github.com.evil.example/linkcase/repo/pull/106", 106, false},
		{"wrong scheme", "http://github.com/linkcase/repo/pull/107", 107, false},
		{"port", "https://github.com:443/linkcase/repo/pull/108", 108, false},
		{"extra path", "https://github.com/linkcase/repo/pull/109/files", 109, false},
		{"query", "https://github.com/linkcase/repo/pull/110?x=1", 110, false},
		{"dot repository", "https://github.com/linkcase/../pull/111", 111, false},
		{"leading zero", "https://github.com/linkcase/repo/pull/0112", 112, false},
	}
	a := NewAttributor()
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			issue := seedHeadIssue(t, ctx, pool, 200+i)
			if _, err := pool.Exec(ctx, `delete from issue_external_links where issue_key = $1`, issue); err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(ctx, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`, issue, tc.url); err != nil {
				t.Fatal(err)
			}
			if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
				Repo: "LinkCase/Repo", Number: tc.number, HeadSHA: sha, HeadRef: "work", BaseRef: "main",
				State: "open", AttributionSource: string(sourceNone),
				URL: fmt.Sprintf("https://github.com/LinkCase/Repo/pull/%d", tc.number),
			}); err != nil {
				t.Fatal(err)
			}
			pulls, err := a.LinkedPullRequests(ctx, pool, issue)
			if err != nil {
				t.Fatal(err)
			}
			if tc.want {
				if len(pulls) != 1 || pulls[0] != (LinkedPullRequest{Repo: "linkcase/repo", Number: tc.number}) {
					t.Errorf("LinkedPullRequests(%q) = %+v, want linkcase/repo#%d", tc.url, pulls, tc.number)
				}
			} else if len(pulls) != 0 {
				t.Errorf("LinkedPullRequests(%q) = %+v, want none", tc.url, pulls)
			}
			heads, err := a.HeadsAttributedTo(ctx, pool, issue, HeadAnswers{}, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			if tc.want {
				if len(heads) != 1 || heads[0].Repo != "LinkCase/Repo" || heads[0].Number != tc.number || heads[0].HeadSHA != sha {
					t.Errorf("HeadsAttributedTo(%q) = %+v, want LinkCase/Repo#%d at %s", tc.url, heads, tc.number, sha)
				}
			} else if len(heads) != 0 {
				t.Errorf("HeadsAttributedTo(%q) = %+v, want none", tc.url, heads)
			}
			found, err := a.HeadAttributedTo(ctx, pool, issue, sha)
			if err != nil || found != tc.want {
				t.Errorf("HeadAttributedTo(%q) = %v, %v; want %v", tc.url, found, err, tc.want)
			}
		})
	}
}

func TestHeadsAttributedToKeepsSameNumberAndCommitInDifferentRepositories(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 319)
	const sha = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const number = 719
	if _, err := pool.Exec(ctx, `delete from issue_external_links where issue_key = $1`, issue); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`,
		issue, "https://github.com/acme/gadgets/pull/719"); err != nil {
		t.Fatal(err)
	}
	for _, head := range []PullRequestHead{
		{Repo: "acme/widgets", Number: number, HeadSHA: sha, HeadRef: "whole", BaseRef: "main", State: "open", IssueKey: &issue, AttributionSource: "title", AttributionComplete: true},
		{Repo: "acme/gadgets", Number: number, HeadSHA: sha, HeadRef: "part", BaseRef: "main", State: "open", AttributionSource: string(sourceNone)},
	} {
		head.URL = fmt.Sprintf("https://github.com/%s/pull/%d", head.Repo, head.Number)
		if err := UpsertPullRequestHead(ctx, pool, nil, head); err != nil {
			t.Fatal(err)
		}
	}
	assertHeads := func() {
		t.Helper()
		heads, err := NewAttributor().HeadsAttributedTo(ctx, pool, issue, HeadAnswers{}, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		got := make(map[string]string)
		for _, head := range heads {
			got[head.Repo] = head.LinkedRepo
		}
		want := map[string]string{"acme/widgets": "", "acme/gadgets": "acme/gadgets"}
		if len(heads) != 2 || !maps.Equal(got, want) {
			t.Fatalf("heads = %+v; want both repositories, with only gadgets marked linked", heads)
		}
		if heads[0].Repo != "acme/gadgets" || heads[1].Repo != "acme/widgets" {
			t.Fatalf("heads = %+v; want tied repositories in ascending order", heads)
		}
	}
	assertHeads()
	if _, err := pool.Exec(ctx, `update pull_request_heads set issue_key = $1 where repo = 'acme/gadgets' and number = $2`, issue, number); err != nil {
		t.Fatal(err)
	}
	assertHeads()
	for i := range 48 {
		repo := fmt.Sprintf("acme/repo%02d", i)
		url := fmt.Sprintf("https://github.com/%s/pull/%d", repo, number)
		if _, err := pool.Exec(ctx, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`, issue, url); err != nil {
			t.Fatal(err)
		}
		if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
			Repo: repo, Number: number, HeadSHA: sha, HeadRef: "part", BaseRef: "main", State: "open",
			AttributionSource: string(sourceNone), URL: url,
		}); err != nil {
			t.Fatal(err)
		}
		otherNumber := 800 + i
		if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
			Repo: "acme/widgets", Number: otherNumber, HeadSHA: sha, HeadRef: "whole", BaseRef: "main", State: "open",
			IssueKey: &issue, AttributionSource: "title", AttributionComplete: true,
			URL: fmt.Sprintf("https://github.com/acme/widgets/pull/%d", otherNumber),
		}); err != nil {
			t.Fatal(err)
		}
	}
	heads, err := NewAttributor().HeadsAttributedTo(ctx, pool, issue, HeadAnswers{}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(heads) != 98 {
		t.Fatalf("got %d heads, want 98", len(heads))
	}
	var previous string
	for _, head := range heads {
		if head.Number != number {
			continue
		}
		if previous >= head.Repo {
			t.Fatalf("tied heads out of repository order: %s, %s", previous, head.Repo)
		}
		previous = head.Repo
	}
}

func TestNewestPullRequestHeadTakesTheOpenOneElseTheMergedOne(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 90)
	other := seedHeadIssue(t, ctx, pool, 91)
	none := seedHeadIssue(t, ctx, pool, 92)
	writeHead := func(number int, sha, state, issueKey string) {
		t.Helper()
		attributed := issueKey
		if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
			Repo: "acme/widgets", Number: number, HeadSHA: sha, HeadRef: "legion/work", BaseRef: "main",
			State: state, IssueKey: &attributed, AttributionSource: "title", AttributionComplete: true,
			Title: issueKey + " the work", URL: fmt.Sprintf("https://github.com/acme/widgets/pull/%d", number),
		}); err != nil {
			t.Fatalf("store #%d: %v", number, err)
		}
	}
	newest := func(issueKey string) (NewestHead, bool) {
		t.Helper()
		head, found, err := NewestPullRequestHead(ctx, pool, issueKey, HeadAnswers{})
		if err != nil {
			t.Fatalf("NewestPullRequestHead(%s): %v", issueKey, err)
		}
		return head, found
	}

	if head, found := newest(none); found {
		t.Fatalf("NewestPullRequestHead(%s) = %+v, want no head: the issue holds no pull request", none, head)
	}

	const (
		olderMerged = "9010000000000000000000000000000000000000"
		newerMerged = "9020000000000000000000000000000000000000"
		olderOpen   = "9030000000000000000000000000000000000000"
		newerOpen   = "9040000000000000000000000000000000000000"
		closed      = "9050000000000000000000000000000000000000"
		othersOpen  = "9060000000000000000000000000000000000000"
	)
	writeHead(905, olderMerged, "merged", issue)
	writeHead(909, newerMerged, "merged", issue)
	writeHead(912, closed, "closed", issue)
	writeHead(920, othersOpen, "open", other)
	if head, found := newest(issue); !found || head != (NewestHead{Repo: "acme/widgets", HeadRepo: "acme/widgets", Number: 909, HeadSHA: newerMerged}) {
		t.Fatalf("NewestPullRequestHead(%s) with no open pull request = %+v, %v; want the merged #909 at %s",
			issue, head, found, newerMerged)
	}

	writeHead(903, olderOpen, "open", issue)
	writeHead(907, newerOpen, "open", issue)
	if head, found := newest(issue); !found || head != (NewestHead{Repo: "acme/widgets", HeadRepo: "acme/widgets", Number: 907, HeadSHA: newerOpen}) {
		t.Fatalf("NewestPullRequestHead(%s) = %+v, %v; want the open #907 at %s over the merged #909 and the closed #912",
			issue, head, found, newerOpen)
	}
	if head, found := newest(other); !found || head.Number != 920 {
		t.Fatalf("NewestPullRequestHead(%s) = %+v, %v; want its own open #920", other, head, found)
	}
}

func TestAPullRequestNamingAnIssueOfAnotherRepositoryAttributesNobody(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedHeadIssue(t, ctx, pool, 3)

	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/other/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{map[string]any{
			"number": 11, "title": "HEAD-3 the work", "body": "", "html_url": "https://github.com/acme/other/pull/11",
			"state": "open", "merged": false, "updated_at": "2026-02-01T00:00:00Z",
			"head": map[string]any{
				"ref": "legion/HEAD-3", "sha": "7777777777777777777777777777777777777777",
				"repo": map[string]any{"full_name": "acme/other"},
			},
			"base": map[string]any{"ref": "main"},
		}})
	})
	fake.handle("GET /repos/acme/other/pulls/11/commits", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{map[string]any{"commit": map[string]any{"message": "work"}}})
	})
	if _, _, err := NewAttributor().ReadThroughCommitPulls(ctx, pool, fake.newTestClient(), nil, "acme/other",
		"7777777777777777777777777777777777777777", time.Now()); err != nil {
		t.Fatalf("read through the commit's pull requests: %v", err)
	}
	head := readHead(t, ctx, pool, "acme/other", 11)
	if head.IssueKey != nil || head.AttributionSource != "none" {
		t.Fatalf("#11 = %+v, want a row attributed to nobody: HEAD-3 resolves to acme/widgets", head)
	}
	attributed, err := NewAttributor().HeadAttributedTo(ctx, pool, "HEAD-3", "7777777777777777777777777777777777777777")
	if err != nil || attributed {
		t.Fatalf("HeadAttributedTo(HEAD-3) = %v, %v; want false", attributed, err)
	}
}

func TestAPullRequestTitledAfterAnotherRepositorysIssueKeepsItsOwn(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	foreign := seedHeadIssue(t, ctx, pool, 4)
	own := seedGadgetsIssue(t, ctx, pool, 4)

	const sha = "8888888888888888888888888888888888888888"
	title := foreign + ": the other repository's issue, and " + own + " (this one)"

	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/gadgets/pulls/{number}/commits", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{})
	})
	fake.handle("GET /repos/acme/gadgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{map[string]any{
			"number": 22, "title": title, "body": "", "html_url": "https://github.com/acme/gadgets/pull/22",
			"state": "open", "merged": false, "updated_at": "2026-02-05T00:00:00Z",
			"head": map[string]any{
				"ref": "legion/work", "sha": sha,
				"repo": map[string]any{"full_name": "acme/gadgets"},
			},
			"base": map[string]any{"ref": "main"},
		}})
	})
	client := fake.newTestClient()

	intake := newIntake(tuningFor(t), nil, pool, deliveryTestLeases(t, pool), client, events.NewBroker(), nil, NewAttributor())
	if _, err := intake.recordPullRequestHead(ctx, map[string]string{
		"kind": "pr", "action": "opened", "merged": "false", "repo": "acme/gadgets", "number": "21",
		"title": title, "body": "", "head_ref": "legion/work", "head_repo": "acme/gadgets",
		"head_sha": sha, "base_ref": "main", "url": "https://github.com/acme/gadgets/pull/21",
		"updated_at": "2026-02-05T00:00:00Z",
	}, 21); err != nil {
		t.Fatalf("record the head the envelope reports: %v", err)
	}
	fromEnvelope := readHead(t, ctx, pool, "acme/gadgets", 21)
	if fromEnvelope.IssueKey == nil || *fromEnvelope.IssueKey != own || fromEnvelope.AttributionSource != "title_body" {
		t.Fatalf("#21 = %+v, want %s from its title: %s resolves to acme/widgets, %s to this repository",
			fromEnvelope, own, foreign, own)
	}

	if _, _, err := NewAttributor().ReadThroughCommitPulls(ctx, pool, client, nil, "acme/gadgets", sha, time.Now()); err != nil {
		t.Fatalf("read through the commit's pull requests: %v", err)
	}
	fromReadThrough := readHead(t, ctx, pool, "acme/gadgets", 22)
	if fromReadThrough.IssueKey == nil || *fromReadThrough.IssueKey != own || fromReadThrough.AttributionSource != "title_body" {
		t.Fatalf("#22 = %+v, want %s from its title", fromReadThrough, own)
	}

	attributed, err := NewAttributor().HeadAttributedTo(ctx, pool, own, sha)
	if err != nil || !attributed {
		t.Fatalf("HeadAttributedTo(%s) = %v, %v; want true", own, attributed, err)
	}
	elsewhere, err := NewAttributor().HeadAttributedTo(ctx, pool, foreign, sha)
	if err != nil || elsewhere {
		t.Fatalf("HeadAttributedTo(%s) = %v, %v; want false: it is another repository's issue",
			foreign, elsewhere, err)
	}
}

// If this test fails because it is brittle, delete it.
func TestCommitPullsAndCommitOnBranchReadThroughTheApp(t *testing.T) {
	t.Parallel()
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("sha") == "0000000000000000000000000000000000000000" {
			w.WriteHeader(http.StatusUnprocessableEntity)
			fmt.Fprint(w, `{"message":"No commit found"}`)
			return
		}
		mustEncode(t, w, []any{map[string]any{
			"number": 3, "title": "A change", "body": "b", "html_url": "https://github.com/acme/widgets/pull/3",
			"state": "closed", "merged_at": "2026-02-02T00:00:00Z", "updated_at": "2026-02-02T00:00:00Z",
			"head": map[string]any{"ref": "topic", "sha": "6666666666666666666666666666666666666666"},
			"base": map[string]any{"ref": "main"},
		}})
	})
	fake.handle("GET /repos/acme/widgets/compare/{basehead}", func(w http.ResponseWriter, r *http.Request) {
		switch r.PathValue("basehead") {
		case "main...6666666666666666666666666666666666666666":
			mustEncode(t, w, map[string]any{"status": "behind"})
		case "main...7777777777777777777777777777777777777777":
			mustEncode(t, w, map[string]any{"status": "identical"})
		default:
			mustEncode(t, w, map[string]any{"status": "diverged"})
		}
	})
	fake.handle("GET /repos/acme/hidden/compare/{basehead}", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"Not Found"}`)
	})
	fake.handle("GET /repos/acme/hidden/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, `{"message":"Resource not accessible by integration"}`)
	})
	fake.handle("GET /repos/acme/widgets", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, map[string]any{"full_name": "acme/widgets", "default_branch": "main"})
	})
	client := fake.newTestClient()
	ctx := t.Context()
	token, err := client.RepositoryToken(ctx, "acme", "widgets")
	if err != nil {
		t.Fatalf("mint a token: %v", err)
	}

	pulls, err := fetchCommitPullPayloads(ctx, clock.Real(), client, "acme", "widgets", "6666666666666666666666666666666666666666")
	if err != nil {
		t.Fatalf("fetch the pull requests of a commit: %v", err)
	}
	if len(pulls) != 1 || pulls[0].Number != 3 || pulls[0].MergedAt == nil || pulls[0].Base.Ref != "main" {
		t.Fatalf("the pull requests of a commit = %+v, want one merged pull request #3 onto main", pulls)
	}
	if none, err := fetchCommitPullPayloads(ctx, clock.Real(), client, "acme", "widgets", "0000000000000000000000000000000000000000"); err != nil || len(none) != 0 {
		t.Fatalf("the pull requests of a commit the repository lacks = %+v, %v; want none and no error", none, err)
	}
	if _, err := fetchCommitPullPayloads(ctx, clock.Real(), client, "acme", "hidden", "6666666666666666666666666666666666666666"); !errors.Is(err, githubapp.ErrRepositoryUnreadable) {
		t.Fatalf("the pull requests of a commit of an unreadable repository = %v, want ErrRepositoryUnreadable", err)
	}

	for sha, want := range map[string]bool{
		"6666666666666666666666666666666666666666": true,
		"7777777777777777777777777777777777777777": true,
		"8888888888888888888888888888888888888888": false,
	} {
		got, err := client.CommitOnBranch(ctx, token, "acme", "widgets", "main", sha)
		if err != nil {
			t.Fatalf("CommitOnBranch(%s): %v", sha, err)
		}
		if got != want {
			t.Fatalf("CommitOnBranch(%s) = %v, want %v", sha, got, want)
		}
	}
	if repository, err := client.Repository(ctx, token, "acme", "widgets"); err != nil ||
		repository != (githubapp.RepositoryAnswer{DefaultBranch: "main", FullName: "acme/widgets"}) {
		t.Fatalf("Repository = %+v, %v; want main, acme/widgets and no fork", repository, err)
	}
	if _, err := client.CommitOnBranch(ctx, token, "acme", "hidden", "main", "6666666666666666666666666666666666666666"); !errors.Is(err, githubapp.ErrRepositoryUnreadable) {
		t.Fatalf("CommitOnBranch on an unreadable repository = %v, want ErrRepositoryUnreadable", err)
	}
}

func TestReadCommitPullsTellsAPullRequestOfAnotherRepository(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const sha = "6666666666666666666666666666666666666666"
	pull := func(base string) string {
		return fmt.Sprintf(`{"number":3,"title":"the work","body":"","html_url":"https://github.com/acme/widgets/pull/3",
			"state":"open","merged":false,"updated_at":"2026-12-18T07:15:08Z",
			"head":{"ref":"topic","sha":"7777777777777777777777777777777777777777","repo":null},"base":%s}`, base)
	}
	for _, row := range []struct {
		name, answer string
		other        bool
	}{
		{"a base named in another case", "[" + pull(`{"ref":"main","repo":{"full_name":"Acme/Widgets"}}`) + "]", false},
		{"a base of another repository", "[" + pull(`{"ref":"main","repo":{"full_name":"upstream/widgets"}}`) + "]", true},
		{"no base repository", "[" + pull(`{"ref":"main"}`) + "]", true},
		{"no pull request", "[]", false},
	} {
		fake := newFakeGitHub(t)
		fake.handle("GET /repos/acme/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(w, row.answer)
		})
		pulls, err := NewAttributor().ReadCommitPulls(ctx, pool, fake.newTestClient(), nil, "acme/widgets", sha, time.Now())
		if err != nil {
			t.Fatalf("%s: %v", row.name, err)
		}
		if pulls.OtherBase != row.other {
			t.Fatalf("OtherBase of an answer with %s = %v, want %v", row.name, pulls.OtherBase, row.other)
		}
	}
}

func TestCommitPullsReadEveryPageTheLinkNames(t *testing.T) {
	t.Parallel()
	const sha = "6666666666666666666666666666666666666666"
	fake := newFakeGitHub(t)
	var pages atomic.Int32
	fake.handle("GET /repos/acme/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, r *http.Request) {
		number := 3
		switch pages.Add(1) {
		case 1:
			githubtest.LinkNextPage(w, r, 2)
		case 2:
			if page := r.URL.Query().Get("page"); page != "2" {
				t.Errorf("the second request asks page %q, want the page the Link names, 2", page)
			}
			number = 4
		default:
			githubtest.Unexpected(t, w, r)
			return
		}
		mustEncode(t, w, []any{map[string]any{
			"number": number, "title": "A change", "body": "b", "html_url": fmt.Sprintf("https://github.com/acme/widgets/pull/%d", number),
			"state": "open", "updated_at": "2026-02-02T00:00:00Z",
			"head": map[string]any{"ref": "topic", "sha": sha}, "base": map[string]any{"ref": "main"},
		}})
	})
	pulls, err := fetchCommitPullPayloads(t.Context(), clock.Real(), fake.newTestClient(), "acme", "widgets", sha)
	if err != nil || len(pulls) != 2 || pulls[0].Number != 3 || pulls[1].Number != 4 || pages.Load() != 2 {
		t.Fatalf("the pull requests of a commit = %+v after %d pages, %v; want #3 and #4 from 2 pages", pulls, pages.Load(), err)
	}
}

func TestCommitPullsReadAPageLargerThanOneMebibyte(t *testing.T) {
	t.Parallel()
	const sha = "6666666666666666666666666666666666666666"
	padding := strings.Repeat("b", 40_000)
	listed := make([]any, 30)
	for index := range listed {
		number := index + 1
		listed[index] = map[string]any{
			"number": number, "title": "A change", "body": padding, "html_url": fmt.Sprintf("https://github.com/acme/widgets/pull/%d", number),
			"state": "open", "updated_at": "2026-02-02T00:00:00Z",
			"head": map[string]any{"ref": fmt.Sprintf("topic-%d", number), "sha": sha}, "base": map[string]any{"ref": "main"},
		}
	}
	page, err := json.Marshal(listed)
	if err != nil {
		t.Fatal(err)
	}
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
		if _, err := w.Write(page); err != nil {
			t.Errorf("write the page: %v", err)
		}
	})
	pulls, err := fetchCommitPullPayloads(t.Context(), clock.Real(), fake.newTestClient(), "acme", "widgets", sha)
	if err != nil {
		t.Fatalf("the pull requests of a commit whose page is %d bytes: %v; want all 30", len(page), err)
	}
	if len(pulls) != 30 {
		t.Fatalf("the pull requests of a commit = %d, want 30", len(pulls))
	}
	for index, pull := range pulls {
		if pull.Number != index+1 || pull.Body != padding {
			t.Fatalf("pull request %d of the page is #%d with a %d-byte body, want #%d with the 40000-byte body", index, pull.Number, len(pull.Body), index+1)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestCommitPullsPagePastItsBoundIsAFailedRead(t *testing.T) {
	t.Parallel()
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `[{"number":1,"body":"`+strings.Repeat("b", githubapp.CommitPullRequestsResponseLimit)+`"}]`)
	})
	pulls, err := fetchCommitPullPayloads(t.Context(), clock.Real(), fake.newTestClient(), "acme", "widgets", "6666666666666666666666666666666666666666")
	var tooLarge *githubapp.ResponseTooLargeError
	if !errors.As(err, &tooLarge) || tooLarge.Limit != githubapp.CommitPullRequestsResponseLimit || len(pulls) != 0 {
		t.Fatalf("the pull requests of a commit whose page passes the bound = %d, %v; want none and a *ResponseTooLargeError at %d bytes",
			len(pulls), err, githubapp.CommitPullRequestsResponseLimit)
	}
}

func TestAForkPullRequestNamedForACommitIsNoBasisForAResult(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedHeadIssue(t, ctx, pool, 4)

	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{map[string]any{
			"number": 21, "title": "HEAD-4 the work", "body": "Fixes HEAD-4",
			"html_url": "https://github.com/acme/widgets/pull/21",
			"state":    "open", "merged": false, "updated_at": "2026-02-03T00:00:00Z",
			"head": map[string]any{
				"ref": "legion/HEAD-4", "sha": "9999999999999999999999999999999999999999",
				"repo": map[string]any{"full_name": "stranger/widgets"},
			},
			"base": map[string]any{"ref": "main"},
		}})
	})
	fake.handle("GET /repos/acme/widgets/pulls/21/commits", func(w http.ResponseWriter, _ *http.Request) {
		t.Error("the read-through paged a fork's commit messages; a fork attributes nobody whatever they say")
		mustEncode(t, w, []any{})
	})
	if _, _, err := NewAttributor().ReadThroughCommitPulls(ctx, pool, fake.newTestClient(), nil, "acme/widgets",
		"9999999999999999999999999999999999999999", time.Now()); err != nil {
		t.Fatalf("read through the commit's pull requests: %v", err)
	}
	head := readHead(t, ctx, pool, "acme/widgets", 21)
	if head.IssueKey != nil || head.AttributionSource != "none" {
		t.Fatalf("#21 = %+v, want a row attributed to nobody: its head is a fork's", head)
	}
	attributed, err := NewAttributor().HeadAttributedTo(ctx, pool, "HEAD-4", "9999999999999999999999999999999999999999")
	if err != nil || attributed {
		t.Fatalf("HeadAttributedTo(HEAD-4) = %v, %v; want false", attributed, err)
	}
}

func TestAForkPullRequestEnvelopeIsNoBasisForAResult(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedHeadIssue(t, ctx, pool, 5)

	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/pulls/{number}/commits", func(w http.ResponseWriter, _ *http.Request) {
		t.Error("an envelope whose head is not this repository's paged its commit messages; it attributes nobody whatever they say")
		mustEncode(t, w, []any{})
	})
	intake := newIntake(tuningFor(t), nil, pool, nil, fake.newTestClient(), nil, nil, NewAttributor())
	envelope := func(number int, fields map[string]string) map[string]string {
		payload := map[string]string{
			"kind": "pr", "action": "opened", "repo": "acme/widgets", "number": strconv.Itoa(number),
			"title": "HEAD-5 the work", "body": "", "head_ref": "legion/HEAD-5",
			"head_sha": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "base_ref": "main",
			"merged": "false", "url": "https://github.com/acme/widgets/pull/" + strconv.Itoa(number),
			"updated_at": "2026-02-04T00:00:00Z",
		}
		for key, value := range fields {
			payload[key] = value
		}
		return payload
	}
	if _, err := intake.recordPullRequestHead(ctx, envelope(22, map[string]string{"head_repo": "stranger/widgets"}), 22); err != nil {
		t.Fatalf("record the fork's head: %v", err)
	}
	if _, err := intake.recordPullRequestHead(ctx, envelope(23, nil), 23); err != nil {
		t.Fatalf("record the head of an envelope naming no head repository: %v", err)
	}

	fork := readHead(t, ctx, pool, "acme/widgets", 22)
	if fork.IssueKey != nil || fork.AttributionSource != "none" {
		t.Fatalf("#22 = %+v, want a row attributed to nobody: its head is a fork's", fork)
	}
	unsaid := readHead(t, ctx, pool, "acme/widgets", 23)
	if unsaid.IssueKey != nil || unsaid.AttributionSource != "none" {
		t.Fatalf("#23 = %+v, want a row attributed to nobody: the envelope names no head repository", unsaid)
	}
	if unsaid.CheckedAt != nil {
		t.Fatalf("#23's checked_at = %v, want it unstamped so the reconcile reads the head repository itself", unsaid.CheckedAt)
	}
	attributed, err := NewAttributor().HeadAttributedTo(ctx, pool, "HEAD-5", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	if err != nil || attributed {
		t.Fatalf("HeadAttributedTo(HEAD-5) = %v, %v; want false", attributed, err)
	}

	if _, err := intake.recordPullRequestHead(ctx, envelope(24, map[string]string{"head_repo": "Acme/Widgets"}), 24); err != nil {
		t.Fatalf("record the head of a branch of this repository: %v", err)
	}
	own := readHead(t, ctx, pool, "acme/widgets", 24)
	if own.IssueKey == nil || *own.IssueKey != "HEAD-5" || own.AttributionSource != "branch" {
		t.Fatalf("#24 = %+v, want HEAD-5 from its head branch: its head is a branch of this repository", own)
	}
}

func TestTheIntakeStoresWhereAClaimsHeadBranchIs(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedHeadIssue(t, ctx, pool, 5)
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/pulls/{number}/commits", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{})
	})
	intake := newIntake(tuningFor(t), nil, pool, nil, fake.newTestClient(), nil, nil, NewAttributor().WithMergeBotClaims([]string{"acme/widgets"}))
	for number, headRepo := range map[int]string{22: "stranger/widgets", 23: "", 24: "Acme/Widgets"} {
		payload := map[string]string{
			"kind": "pr", "action": "opened", "state": "open", "repo": "acme/widgets", "number": strconv.Itoa(number),
			"title": "the work", "body": "Make the change.\n\nDispatch: HEAD-5", "head_ref": "legion/work",
			"head_sha": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "base_ref": "main",
			"merged": "false", "url": "https://github.com/acme/widgets/pull/" + strconv.Itoa(number),
			"updated_at": "2026-02-04T00:00:00Z",
		}
		if headRepo != "" {
			payload["head_repo"] = headRepo
		}
		if _, err := intake.recordPullRequestHead(ctx, payload, number); err != nil {
			t.Fatalf("record #%d: %v", number, err)
		}
	}
	var unsaid int
	if err := pool.QueryRow(ctx, `select count(*) from merge_bot_pull_request_claims where repo = 'acme/widgets' and number = 23`).Scan(&unsaid); err != nil {
		t.Fatal(err)
	}
	if unsaid != 0 {
		t.Fatalf("#23 holds %d claims, want none: its envelope names no head repository", unsaid)
	}
	for number, wantInRepo := range map[int]bool{22: false, 24: true} {
		var key string
		var inRepo bool
		if err := pool.QueryRow(ctx, `select body_issue_key, head_in_repo from merge_bot_pull_request_claims
			where repo = 'acme/widgets' and number = $1`, number).Scan(&key, &inRepo); err != nil {
			t.Fatalf("read #%d's claim: %v", number, err)
		}
		if key != "HEAD-5" || inRepo != wantInRepo {
			t.Fatalf("#%d's claim = %q, head in the repository %t; want HEAD-5 and %t", number, key, inRepo, wantInRepo)
		}
	}
}

func TestAReadThroughKeepsAnAttributionOnlyTheCommitMessagesName(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedHeadIssue(t, ctx, pool, 6)

	merged := time.Date(2026, 2, 5, 0, 0, 0, 0, time.UTC)
	issue := "HEAD-6"
	for _, number := range []int{31, 32} {
		if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
			Repo: "acme/widgets", Number: number, HeadSHA: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
			HeadRef: "topic", BaseRef: "main", State: "merged", IssueKey: &issue,
			AttributionSource: string(sourceCommitMessage), AttributionComplete: true,
			EventAt: &merged, CheckedAt: &merged,
		}); err != nil {
			t.Fatalf("store the merged head of #%d attributed by its commit messages: %v", number, err)
		}
	}

	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
		pull := func(number int) map[string]any {
			return map[string]any{
				"number": number, "title": "Tidy the walk", "body": "",
				"html_url": fmt.Sprintf("https://github.com/acme/widgets/pull/%d", number),
				"state":    "closed", "merged_at": "2026-02-05T00:00:00Z", "updated_at": "2026-02-05T00:00:00Z",
				"head": map[string]any{
					"ref": "topic", "sha": "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
					"repo": map[string]any{"full_name": "acme/widgets"},
				},
				"base": map[string]any{"ref": "main"},
			}
		}
		mustEncode(t, w, []any{pull(31), pull(32)})
	})
	fake.handle("GET /repos/acme/widgets/pulls/31/commits", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{map[string]any{"commit": map[string]any{"message": "HEAD-6: tidy the walk"}}})
	})
	fake.handle("GET /repos/acme/widgets/pulls/32/commits", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, `{"message":"Resource not accessible by integration"}`)
	})
	if _, _, err := NewAttributor().ReadThroughCommitPulls(ctx, pool, fake.newTestClient(), nil, "acme/widgets",
		"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", time.Now()); err != nil {
		t.Fatalf("read through the commit's pull requests: %v", err)
	}
	head := readHead(t, ctx, pool, "acme/widgets", 31)
	if head.IssueKey == nil || *head.IssueKey != "HEAD-6" || head.AttributionSource != string(sourceCommitMessage) {
		t.Fatalf("#31 = %+v, want HEAD-6 kept from its commit messages", head)
	}
	attributed, err := NewAttributor().HeadAttributedTo(ctx, pool, "HEAD-6", "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb")
	if err != nil || !attributed {
		t.Fatalf("HeadAttributedTo(HEAD-6) = %v, %v; want true: the merged head still answers for the issue", attributed, err)
	}
	unread := readHead(t, ctx, pool, "acme/widgets", 32)
	if unread.IssueKey == nil || *unread.IssueKey != "HEAD-6" || unread.AttributionSource != string(sourceCommitMessage) {
		t.Fatalf("#32 = %+v, want HEAD-6 kept: a read that could not page the commit messages attributes nobody and deletes nobody", unread)
	}
	if unread.CheckedAt != nil {
		t.Fatalf("#32's checked_at = %v, want none: this read-through was no complete read of it, so the reconcile reads it again", unread.CheckedAt)
	}
	if batch, err := ListStalePullRequestHeads(ctx, pool, PullRequestHeadBatch); err != nil || len(batch) != 1 || batch[0].Number != 32 {
		t.Fatalf("the stale batch = %+v, %v; want #32 alone: a merged row left unread is the merged arm's whatever its issue", batch, err)
	}
}

func TestAnUnreadableRepositoryStampsThePullRequestHead(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)

	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/hidden/installation", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"Not Found"}`)
	})
	fake.handle("GET /repos/acme/walled/pulls/51", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, `{"message":"Resource not accessible by integration"}`)
	})
	for _, repo := range []string{"acme/hidden", "acme/walled", "acme/.."} {
		if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
			Repo: repo, Number: 51, HeadSHA: "cccccccccccccccccccccccccccccccccccccccc",
			HeadRef: "topic", BaseRef: "main", State: "open",
		}); err != nil {
			t.Fatalf("store %s's never-read head: %v", repo, err)
		}
	}

	now := time.Now()
	reconcile := NewReconcile(pool, fake.newTestClient(), nil, NewAttributor())
	if err := reconcile.reconcilePullRequestHeads(ctx, now); err != nil {
		t.Fatalf("reconcile the pull request heads: %v", err)
	}
	for _, repo := range []string{"acme/hidden", "acme/walled", "acme/.."} {
		if head := readHead(t, ctx, pool, repo, 51); head.CheckedAt == nil {
			t.Fatalf("%s#51 = %+v, want it stamped read so no later pass reads it again", repo, head)
		}
	}
	stale, err := ListStalePullRequestHeads(ctx, pool, PullRequestHeadBatch)
	if err != nil {
		t.Fatalf("list the stale heads: %v", err)
	}
	if len(stale) != 0 {
		t.Fatalf("the next pass would read %+v again, want nothing: each row is stamped", stale)
	}
}

// If this test fails because it is brittle, delete it.
func TestReconcileAttributesAMergedHeadTheEnvelopeLeftUnattributed(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	issue := seedHeadIssue(t, ctx, pool, 7)

	const mergedHead = "cccccccccccccccccccccccccccccccccccccccc"
	var pullReads atomic.Int32
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/pulls/61", func(w http.ResponseWriter, _ *http.Request) {
		pullReads.Add(1)
		mustEncode(t, w, map[string]any{
			"id": 6161, "number": 61, "title": "HEAD-7 the work", "body": "",
			"html_url": "https://github.com/acme/widgets/pull/61",
			"state":    "closed", "merged": true, "merged_at": "2026-02-06T00:00:00Z",
			"merge_commit_sha": "3333333333333333333333333333333333333333",
			"updated_at":       "2026-02-06T00:00:00Z",
			"head": map[string]any{
				"ref": "legion/HEAD-7", "sha": mergedHead,
				"repo": map[string]any{"full_name": "acme/widgets"},
			},
			"base": map[string]any{"ref": "main", "repo": map[string]any{"id": 31, "full_name": "acme/widgets"}},
		})
	})
	var forkReads atomic.Int32
	fake.handle("GET /repos/acme/widgets/pulls/64", func(w http.ResponseWriter, _ *http.Request) {
		forkReads.Add(1)
		const headRepo = "stranger/widgets"
		mustEncode(t, w, map[string]any{
			"number": 64, "title": "HEAD-7 the work", "body": "",
			"html_url": "https://github.com/acme/widgets/pull/64",
			"state":    "closed", "merged": true, "merged_at": "2026-02-06T00:00:00Z",
			"updated_at": "2026-02-06T00:00:00Z",
			"head": map[string]any{
				"ref": "legion/HEAD-7", "sha": "ffffffffffffffffffffffffffffffffffffffff",
				"repo": map[string]any{"id": testRepositoryID(headRepo), "full_name": headRepo},
			},
			"base": map[string]any{"ref": "main"},
		})
	})
	var goneReads atomic.Int32
	fake.handle("GET /repos/acme/widgets/pulls/65", func(w http.ResponseWriter, _ *http.Request) {
		goneReads.Add(1)
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"Not Found"}`)
	})
	fake.handle("GET /repos/acme/widgets/pulls/{number}/commits", func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("#%s's commit messages were paged; its title attributes it, and an envelope naming no head repository attributes nobody whatever they say", r.PathValue("number"))
		mustEncode(t, w, []any{})
	})
	client := fake.newTestClient()

	intake := newIntake(tuningFor(t), nil, pool, nil, client, nil, nil, NewAttributor())
	wrote, err := intake.handlePullRequestEnvelope(ctx, &settings, map[string]string{
		"kind": "pr", "action": "closed", "merged": "true", "repo": "acme/widgets", "number": "61",
		"title": "HEAD-7 the work", "body": "", "head_ref": "legion/HEAD-7", "head_sha": mergedHead,
		"base_ref": "main", "author": "stranger", "updated_at": "2026-02-06T00:00:00Z",
		"url": "https://github.com/acme/widgets/pull/61",
	})
	if err != nil || wrote {
		t.Fatalf("handle the merge envelope = %v, %v; want it to write the head row alone", wrote, err)
	}
	stored := readHead(t, ctx, pool, "acme/widgets", 61)
	if stored.State != "merged" || stored.HeadSHA != mergedHead {
		t.Fatalf("#61 = %+v, want the merged head the envelope reported", stored)
	}
	if stored.IssueKey != nil || stored.AttributionSource != "none" {
		t.Fatalf("#61 = %+v, want it attributed to nobody: the envelope names no head repository", stored)
	}
	if stored.CheckedAt != nil {
		t.Fatalf("#61's checked_at = %v, want it unstamped: no read of GitHub has reached it", stored.CheckedAt)
	}
	if attributed, err := NewAttributor().HeadAttributedTo(ctx, pool, issue, mergedHead); err != nil || attributed {
		t.Fatalf("HeadAttributedTo(%s) before the pass = %v, %v; want false", issue, attributed, err)
	}

	eventAt := time.Date(2026, 2, 6, 0, 0, 0, 0, time.UTC)
	now := time.Now()
	read := now.Add(-time.Hour).Truncate(time.Microsecond)
	if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
		Repo: "acme/widgets", Number: 62, HeadSHA: "dddddddddddddddddddddddddddddddddddddddd",
		HeadRef: "legion/HEAD-7", BaseRef: "main", State: "merged", IssueKey: &issue,
		AttributionSource: "title_body", AttributionComplete: true, EventAt: &eventAt, CheckedAt: &read,
	}); err != nil {
		t.Fatalf("store the attributed merged head: %v", err)
	}
	if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
		Repo: "acme/widgets", Number: 63, HeadSHA: "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee",
		HeadRef: "topic", BaseRef: "main", State: "merged", EventAt: &eventAt, CheckedAt: &read,
	}); err != nil {
		t.Fatalf("store the merged head this rule has judged already: %v", err)
	}
	if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
		Repo: "acme/widgets", Number: 64, HeadSHA: "ffffffffffffffffffffffffffffffffffffffff",
		HeadRef: "legion/HEAD-7", BaseRef: "main", State: "merged", EventAt: &eventAt,
	}); err != nil {
		t.Fatalf("store the merged head of a fork's pull request: %v", err)
	}
	if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
		Repo: "acme/widgets", Number: 65, HeadSHA: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		HeadRef: "legion/HEAD-7", BaseRef: "main", State: "merged", EventAt: &eventAt,
		CheckedAt: &read,
	}); err != nil {
		t.Fatalf("store the merged head whose pull request is gone: %v", err)
	}
	stampLegacyAttributionRule(t, ctx, pool, "acme/widgets", 65)
	batch, err := ListStalePullRequestHeads(ctx, pool, PullRequestHeadBatch)
	if err != nil {
		t.Fatalf("list the stale heads: %v", err)
	}
	if len(batch) != 3 || batch[0].Number != 61 || batch[1].Number != 64 || batch[2].Number != 65 {
		t.Errorf("the batch = %+v, want #61, #64 and #65: an attributed merged row and one this rule has judged are not taken", batch)
	}

	reconcile := NewReconcile(pool, client, nil, NewAttributor())
	if err := reconcile.reconcilePullRequestHeads(ctx, now); err != nil {
		t.Fatalf("reconcile the pull request heads: %v", err)
	}
	settled := readHead(t, ctx, pool, "acme/widgets", 61)
	if settled.IssueKey == nil || *settled.IssueKey != issue || settled.AttributionSource != "branch" {
		t.Fatalf("#61 after the pass = %+v, want %s from its head branch", settled, issue)
	}
	if settled.State != "merged" || settled.HeadSHA != mergedHead {
		t.Fatalf("#61 after the pass = %+v, want the merged head unchanged", settled)
	}
	if settled.CheckedAt == nil {
		t.Fatalf("#61 after the pass = %+v, want it stamped read", settled)
	}
	requirePullProviderIDs(t, ctx, pool, "acme/widgets", 61, 31, 6161)
	attributed, err := NewAttributor().HeadAttributedTo(ctx, pool, issue, mergedHead)
	if err != nil || !attributed {
		t.Fatalf("HeadAttributedTo(%s) after the pass = %v, %v; want true: a result stands at it",
			issue, attributed, err)
	}
	if credited := readHead(t, ctx, pool, "acme/widgets", 62); credited.CheckedAt == nil || !credited.CheckedAt.Equal(read) {
		t.Fatalf("#62 = %+v, want it left as this rule's read left it", credited)
	}
	if reads := pullReads.Load(); reads != 1 {
		t.Fatalf("the pass read #61 from GitHub %d times, want once", reads)
	}
	fork := readHead(t, ctx, pool, "acme/widgets", 64)
	if fork.IssueKey != nil || fork.AttributionSource != "none" {
		t.Fatalf("#64 after the pass = %+v, want it still attributed to nobody: its head is a fork's", fork)
	}
	if fork.CheckedAt == nil {
		t.Fatalf("#64 after the pass = %+v, want it stamped read even though the read attributed nobody", fork)
	}
	gone := readHead(t, ctx, pool, "acme/widgets", 65)
	if gone.attributionRule != AttributionRuleVersion {
		t.Fatalf("#65's attribution_rule after the pass = %d, want %d: a row the pass could not read at all is one this rule has been offered",
			gone.attributionRule, AttributionRuleVersion)
	}
	if gone.CheckedAt == nil || !gone.CheckedAt.After(read) {
		t.Fatalf("#65's checked_at after the pass = %v, want a time after the stamp it had: its pull request is gone, so the pass stamps the row", gone.CheckedAt)
	}
	if gone.IssueKey != nil {
		t.Fatalf("#65 after the pass = %+v, want it still credited to nobody: GitHub has nothing to say about it", gone)
	}

	if err := reconcile.reconcilePullRequestHeads(ctx, now); err != nil {
		t.Fatalf("reconcile a second time: %v", err)
	}
	if reads := pullReads.Load(); reads != 1 {
		t.Fatalf("a second pass read #61 from GitHub again (%d reads in all), want the row taken once", reads)
	}
	if reads := forkReads.Load(); reads != 1 {
		t.Fatalf("a second pass read #64 from GitHub again (%d reads in all), want the row taken once though it is still attributed to nobody", reads)
	}
	if reads := goneReads.Load(); reads != 1 {
		t.Fatalf("a second pass asked GitHub for the gone #65 again (%d reads in all), want the row taken once: the stamp carries the rule as well as the time", reads)
	}
	again, err := ListStalePullRequestHeads(ctx, pool, PullRequestHeadBatch)
	if err != nil {
		t.Fatalf("list the stale heads again: %v", err)
	}
	if len(again) != 0 {
		t.Fatalf("a third pass would read %+v, want nothing: #65 among them, since the stamp of the rule is what ends a gone row's offer", again)
	}
}

func requirePullProviderIDs(t *testing.T, ctx context.Context, pool *store.Pool, repo string, number int, wantRepositoryID, wantPullID int64) {
	t.Helper()
	var repositoryID, pullID int64
	if err := pool.QueryRow(ctx, `select coalesce(pull_repository_id, 0), coalesce(pull_request_id, 0)
		from pull_request_heads where repo = $1 and number = $2`, repo, number).Scan(&repositoryID, &pullID); err != nil {
		t.Fatal(err)
	}
	if repositoryID != wantRepositoryID || pullID != wantPullID {
		t.Fatalf("%s#%d has provider identity (%d, %d), want (%d, %d)", repo, number, repositoryID, pullID, wantRepositoryID, wantPullID)
	}
}

func TestALegacyMergeEnvelopeLeavesAnIdentityRefreshDue(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, state string
		rule        int
		known       bool
	}{
		{name: "row checked before the rule bump", state: "open", rule: 18},
		{name: "same-time replay after a complete refresh", state: "merged", rule: AttributionRuleVersion, known: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			issue := seedHeadIssue(t, ctx, pool, 8)
			const repo, number = "acme/widgets", 71
			const headSHA = "1212121212121212121212121212121212121212"
			const mergeCommit = "1313131313131313131313131313131313131313"
			at := time.Now().UTC().Truncate(time.Microsecond)
			previous := at
			if tc.state == "open" {
				previous = at.Add(-time.Minute)
			}
			head := PullRequestHead{
				Repo: repo, Number: number, HeadSHA: headSHA, HeadRef: "legion/" + issue, BaseRef: "main",
				State: tc.state, IssueKey: &issue, AttributionSource: "branch", AttributionComplete: true,
				EventAt: &previous, CheckedAt: &previous, MergeCommitSHA: mergeCommit,
			}
			if tc.known {
				head.PullRepositoryID, head.PullRequestID = 31, 7171
			}
			if err := UpsertPullRequestHead(ctx, pool, nil, head); err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(ctx, `update pull_request_heads set attribution_rule = $3 where repo = $1 and number = $2`, repo, number, tc.rule); err != nil {
				t.Fatal(err)
			}

			fake := newFakeGitHub(t)
			intake := newIntake(tuningFor(t), nil, pool, nil, fake.newTestClient(), nil, nil, NewAttributor())
			updated := at.Format(time.RFC3339Nano)
			payload := map[string]string{
				"kind": "pr", "action": "closed", "merged": "true", "repo": repo, "number": "71",
				"title": issue, "head_repo": repo, "head_ref": "legion/" + issue, "head_sha": headSHA,
				"base_ref": "main", "merge_commit_sha": mergeCommit, "updated_at": updated,
				// A legacy envelope names no GitHub ids; withTestIDs fills none for a payload naming them.
				"pull_repository_id": "0", "pull_request_id": "0",
			}
			if _, err := intake.recordPullRequestHead(ctx, payload, number); err != nil {
				t.Fatal(err)
			}
			read := readHead(t, ctx, pool, repo, number)
			if read.State != "merged" || creditedTo(read.IssueKey) != issue {
				t.Fatalf("stored head = %+v, want a merged pull that keeps %s: the envelope names no GitHub ids", read, issue)
			}
			var complete bool
			if err := pool.QueryRow(ctx, `select attribution_complete from pull_request_heads where repo = $1 and number = $2`,
				repo, number).Scan(&complete); err != nil || !complete {
				t.Fatalf("stored attribution complete = %v, %v, want true", complete, err)
			}
			requirePullProviderIDs(t, ctx, pool, repo, number, 0, 0)
			due, err := ListStalePullRequestHeads(ctx, pool, PullRequestHeadBatch)
			if err != nil || len(due) != 1 || due[0].Repo != repo || due[0].Number != number {
				t.Fatalf("identity refresh offered %v, %v, want %s#%d still due", due, err, repo, number)
			}
			if read.attributionRule >= AttributionRuleVersion || read.CheckedAt == nil {
				t.Fatalf("the complete legacy observation stored rule %d and read time %v, want an old rule with a read time",
					read.attributionRule, read.CheckedAt)
			}

			fake.handle("GET /repos/acme/widgets/pulls/71", func(w http.ResponseWriter, _ *http.Request) {
				mustEncode(t, w, map[string]any{
					"id": 7171, "number": number, "title": issue, "state": "closed", "merged": true, "updated_at": updated,
					"merge_commit_sha": mergeCommit,
					"head":             map[string]any{"ref": "legion/" + issue, "sha": headSHA, "repo": map[string]any{"full_name": repo}},
					"base":             map[string]any{"ref": "main", "repo": map[string]any{"id": 31, "full_name": repo}},
				})
			})
			if err := NewReconcile(pool, fake.newTestClient(), nil, NewAttributor()).reconcilePullRequestHeads(ctx, at); err != nil {
				t.Fatal(err)
			}
			requirePullProviderIDs(t, ctx, pool, repo, number, 31, 7171)
			if due, err := ListStalePullRequestHeads(ctx, pool, PullRequestHeadBatch); err != nil || len(due) != 0 {
				t.Fatalf("identity refresh offered %v, %v, want no offer after it learned both IDs", due, err)
			}
		})
	}
}

func TestAMergeEnvelopeNamingNoHeadRepositoryKeepsTheStoredAttribution(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 8)

	const openHead = "1010101010101010101010101010101010101010"
	const mergedHead = "1212121212121212121212121212121212121212"
	const mergeCommit = "1313131313131313131313131313131313131313"
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/pulls/{number}/commits", func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("#%s's commit messages were paged; its head branch attributes it, and an envelope naming no head repository attributes nobody whatever they say", r.PathValue("number"))
		mustEncode(t, w, []any{})
	})
	intake := newIntake(tuningFor(t), nil, pool, nil, fake.newTestClient(), nil, nil, NewAttributor())
	envelope := func(action, merged, headSHA, updatedAt string, fields map[string]string) map[string]string {
		payload := map[string]string{
			"kind": "pr", "action": action, "merged": merged, "repo": "acme/widgets", "number": "71",
			"title": "HEAD-8 the work", "body": "", "head_ref": "legion/HEAD-8", "head_sha": headSHA,
			"base_ref": "main", "url": "https://github.com/acme/widgets/pull/71", "updated_at": updatedAt,
		}
		for key, value := range fields {
			payload[key] = value
		}
		return payload
	}

	if _, err := intake.recordPullRequestHead(ctx, envelope("opened", "false", openHead,
		"2026-02-07T00:00:00Z", map[string]string{"head_repo": "acme/widgets", "pull_repository_id": "31", "pull_request_id": "7171"}), 71); err != nil {
		t.Fatalf("record the opened head: %v", err)
	}
	opened := readHead(t, ctx, pool, "acme/widgets", 71)
	if opened.IssueKey == nil || *opened.IssueKey != issue || opened.AttributionSource != "branch" {
		t.Fatalf("#71 = %+v, want %s from its head branch", opened, issue)
	}
	if opened.CheckedAt == nil {
		t.Fatalf("#71's checked_at = %v, want it stamped: the envelope was a complete read", opened.CheckedAt)
	}
	requirePullProviderIDs(t, ctx, pool, "acme/widgets", 71, 31, 7171)

	if _, err := intake.recordPullRequestHead(ctx, envelope("closed", "true", mergedHead,
		"2026-02-08T00:00:00Z", map[string]string{"pull_request_id": "7171"}), 71); err != nil {
		t.Fatalf("record the merged head of an envelope naming no head repository: %v", err)
	}
	settled := readHead(t, ctx, pool, "acme/widgets", 71)
	if settled.State != "merged" || settled.HeadSHA != mergedHead {
		t.Fatalf("#71 after the merge = %+v, want the merged head the envelope reported", settled)
	}
	if settled.IssueKey == nil || *settled.IssueKey != issue || settled.AttributionSource != "branch" {
		t.Fatalf("#71 after the merge = %+v, want %s still: an incomplete write deletes no attribution", settled, issue)
	}
	requirePullProviderIDs(t, ctx, pool, "acme/widgets", 71, 31, 7171)
	attributed, err := NewAttributor().HeadAttributedTo(ctx, pool, issue, mergedHead)
	if err != nil || !attributed {
		t.Fatalf("HeadAttributedTo(%s) at the merged head = %v, %v; want true: a result stands at it",
			issue, attributed, err)
	}

	if settled.CheckedAt != nil {
		t.Fatalf("#71's checked_at after the merge = %v, want none: the envelope was no complete read", settled.CheckedAt)
	}

	batch, err := ListStalePullRequestHeads(ctx, pool, PullRequestHeadBatch)
	if err != nil {
		t.Fatalf("list the stale heads: %v", err)
	}
	if len(batch) != 1 || batch[0].Number != 71 {
		t.Fatalf("the stale batch = %+v, want #71: the merge left it unread, whatever its issue", batch)
	}
	fake.handle("GET /repos/acme/widgets/pulls/71", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, map[string]any{
			"id": 7172, "number": 71, "title": "HEAD-8 the work", "body": "", "html_url": "https://github.com/acme/widgets/pull/71",
			"state": "closed", "merged": true, "merged_at": "2026-02-08T00:00:00Z", "updated_at": "2026-02-08T00:00:00Z",
			"merge_commit_sha": mergeCommit,
			"head":             map[string]any{"ref": "legion/HEAD-8", "sha": mergedHead, "repo": map[string]any{"full_name": "acme/widgets"}},
			"base":             map[string]any{"ref": "main", "repo": map[string]any{"id": 32, "full_name": "acme/widgets"}},
		})
	})
	if err := NewReconcile(pool, fake.newTestClient(), nil, NewAttributor()).reconcilePullRequestHeads(ctx, time.Now()); err != nil {
		t.Fatalf("reconcile the pull request heads: %v", err)
	}
	read := readHead(t, ctx, pool, "acme/widgets", 71)
	if read.IssueKey != nil || read.CheckedAt == nil { // ruling (a): name-only credit removed
		t.Fatalf("#71 after the pass = %+v, want nobody: repository id 32 is not the project's 31; stamped read", read) // ruling (a): name-only credit removed
	}
	requirePullProviderIDs(t, ctx, pool, "acme/widgets", 71, 32, 7172)
	if again, err := ListStalePullRequestHeads(ctx, pool, PullRequestHeadBatch); err != nil || len(again) != 0 {
		t.Fatalf("the stale batch after the pass = %+v, %v; want nothing: the read ends the offer", again, err)
	}
}

func TestAnIncompleteObservationKeepsOnlyAProvenPullIdentity(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	for i, tc := range []struct {
		name                     string
		repository, pull         int64
		wantRepository, wantPull int64
	}{
		{name: "same pull request", pull: 7171, wantRepository: 31, wantPull: 7171},
		{name: "recycled repository name", repository: 32, pull: 7171},
		{name: "different pull request", pull: 7172},
		{name: "no pull ID", repository: 31},
		{name: "no IDs"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			head := PullRequestHead{Repo: "acme/widgets", Number: 71 + i, HeadSHA: "same-head",
				HeadRef: "topic", BaseRef: "main", State: "open", PullRepositoryID: 31, PullRequestID: 7171}
			if _, _, _, err := upsertHeadRow(ctx, pool, head); err != nil {
				t.Fatal(err)
			}
			requirePullProviderIDs(t, ctx, pool, head.Repo, head.Number, 31, 7171)
			head.State = "merged"
			head.PullRepositoryID, head.PullRequestID = tc.repository, tc.pull
			applied, _, _, err := upsertHeadRow(ctx, pool, head)
			if err != nil || !applied {
				t.Fatalf("write the incomplete merge = %v, %v, want applied", applied, err)
			}
			requirePullProviderIDs(t, ctx, pool, head.Repo, head.Number, tc.wantRepository, tc.wantPull)
		})
	}
}

func gadgetsPullPayload(number int, title, sha string) map[string]any {
	return map[string]any{
		"number": number, "title": title, "body": "",
		"html_url": fmt.Sprintf("https://github.com/%s/pull/%d", gadgetsRepo, number),
		"state":    "open", "merged": false, "updated_at": "2026-03-01T00:00:00Z",
		"head": map[string]any{"ref": "legion/work", "sha": sha, "repo": map[string]any{"full_name": gadgetsRepo}},
		"base": map[string]any{"ref": "main"},
	}
}

func headRepos(t *testing.T, ctx context.Context, pool *store.Pool, number int) []string {
	t.Helper()
	rows, err := pool.Query(ctx, `select repo from pull_request_heads where number = $1 order by repo`, number)
	if err != nil {
		t.Fatalf("list the rows of #%d: %v", number, err)
	}
	defer rows.Close()
	var repos []string
	for rows.Next() {
		var repo string
		if err := rows.Scan(&repo); err != nil {
			t.Fatalf("list the rows of #%d: %v", number, err)
		}
		repos = append(repos, repo)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("list the rows of #%d: %v", number, err)
	}
	return repos
}

func TestFreshPullRequestHeadKeepsIncompleteWindowAttributionPending(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name         string
		pullStatus   int
		commitStatus int
		answered     bool
		complete     bool
		pending      bool
	}{
		{"complete attribution", http.StatusOK, http.StatusOK, true, true, false},
		{"a commit list GitHub refuses for good", http.StatusOK, http.StatusForbidden, true, false, false},
		{"refused head read", http.StatusNotFound, http.StatusOK, false, false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			issue := seedGadgetsIssue(t, ctx, pool, 26)
			attributor := NewAttributor().WithMergeWindow([]string{gadgetsRepo})
			const number = 533
			const sha = "2626262626262626262626262626262626262626"
			if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
				Repo: gadgetsRepo, Number: number, HeadSHA: sha, HeadRef: "topic", BaseRef: "main", State: "open",
			}); err != nil {
				t.Fatal(err)
			}
			fake := newFakeGitHub(t)
			fake.handle("GET /repos/acme/gadgets/pulls/533", func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(row.pullStatus)
				mustEncode(t, w, gadgetsPullPayload(number, "the work", sha))
			})
			fake.handle("GET /repos/acme/gadgets/pulls/533/commits", func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(row.commitStatus)
				mustEncode(t, w, []any{map[string]any{"sha": sha, "commit": map[string]any{"message": issue + ": the work"}}})
			})
			now := time.Now().Truncate(time.Microsecond)
			head, answered, err := attributor.FreshPullRequestHead(ctx, pool, fake.newTestClient(), nil, gadgetsRepo, number, now)
			if err != nil || answered != row.answered {
				t.Fatalf("fresh head: answered = %v, error = %v; want %v and no error", answered, err, row.answered)
			}
			if answered && head.AttributionComplete != row.complete {
				t.Fatalf("fresh head: attribution complete = %v, want %v", head.AttributionComplete, row.complete)
			}
			var pending bool
			var checkedAt *time.Time
			if err := pool.QueryRow(ctx, `
				select checked_at, exists (select from pull_request_link_reads where repo = $1 and number = $2)
				from pull_request_heads where repo = $1 and number = $2
			`, gadgetsRepo, number).Scan(&checkedAt, &pending); err != nil {
				t.Fatal(err)
			}
			if checkedAt == nil || !checkedAt.Equal(now) || pending != row.pending {
				t.Fatalf("stored head: checked_at = %v, window read pending = %v; want %v and %v",
					checkedAt, pending, now, row.pending)
			}
		})
	}
}

func TestFreshPullRequestHeadDoesNotReadAForksCommitsWhenItsTitleNamesAnIssue(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedGadgetsIssue(t, ctx, pool, 25)
	fake := newFakeGitHub(t)
	const number = 527
	fake.handle("GET /repos/acme/gadgets/pulls/527", func(w http.ResponseWriter, _ *http.Request) {
		payload := gadgetsPullPayload(number, issue+": the work", strings.Repeat("a", 40))
		payload["head"].(map[string]any)["repo"] = map[string]any{"full_name": "octocat/gadgets"}
		mustEncode(t, w, payload)
	})
	var commitReads atomic.Int32
	fake.handle("GET /repos/acme/gadgets/pulls/527/commits", func(w http.ResponseWriter, _ *http.Request) {
		commitReads.Add(1)
		mustEncode(t, w, []any{})
	})

	head, ok, err := NewAttributor().FreshPullRequestHead(ctx, pool, fake.newTestClient(), nil, gadgetsRepo, number, time.Now())
	if err != nil || !ok || !head.FromFork() || head.IssueKey != nil {
		t.Fatalf("fresh fork: answered = %v, from fork = %v, issue = %q, error = %v", ok, head.FromFork(), creditedTo(head.IssueKey), err)
	}
	if got := commitReads.Load(); got != 0 {
		t.Errorf("fork commit-list requests = %d, want 0", got)
	}
}

// If this test fails because it is brittle, delete it.
func TestFreshPullRequestHeadSaysWhetherGitHubAnswered(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedGadgetsIssue(t, ctx, pool, 25)
	attributor := NewAttributor()
	fake := newFakeGitHub(t)
	const sha = "2525252525252525252525252525252525252525"
	eventAt := time.Date(2026, time.March, 1, 0, 0, 0, 0, time.UTC)
	now := eventAt.Add(time.Hour)

	answered := []struct {
		name      string
		number    int
		headRepo  string
		state     string
		wantIssue string
		wantFork  bool
		locked    bool
		archived  bool
	}{
		{name: "same repository", number: 526, headRepo: gadgetsRepo, state: "open", wantIssue: issue},
		{name: "fork", number: 527, headRepo: "octocat/gadgets", state: "closed", wantFork: true},
		{name: "deleted fork", number: 528, state: "open", wantFork: true},
		{name: "locked pull request", number: 531, headRepo: gadgetsRepo, state: "open", wantIssue: issue, locked: true},
		{name: "archived base repository", number: 532, headRepo: gadgetsRepo, state: "open", wantIssue: issue, archived: true},
	}
	for _, tt := range answered {
		fake.handle(fmt.Sprintf("GET /repos/%s/pulls/%d", gadgetsRepo, tt.number), func(w http.ResponseWriter, _ *http.Request) {
			payload := gadgetsPullPayload(tt.number, issue+": the work", sha)
			payload["state"] = tt.state
			payload["locked"] = tt.locked
			payload["base"].(map[string]any)["repo"] = map[string]any{"archived": tt.archived}
			head := payload["head"].(map[string]any)
			if tt.headRepo == "" {
				head["repo"] = nil
			} else {
				repo := map[string]any{"full_name": tt.headRepo}
				if tt.headRepo != gadgetsRepo {
					repo["id"] = testRepositoryID(tt.headRepo)
				}
				head["repo"] = repo
			}
			mustEncode(t, w, payload)
		})
		if tt.headRepo == gadgetsRepo {
			fake.handle(fmt.Sprintf("GET /repos/%s/pulls/%d/commits", gadgetsRepo, tt.number), func(w http.ResponseWriter, _ *http.Request) {
				mustEncode(t, w, []any{})
			})
		}
	}
	const notFound, limited = 529, 530
	fake.handle("GET /repos/acme/gadgets/pulls/529", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})
	fake.handle("GET /repos/acme/gadgets/pulls/530", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "60")
		w.WriteHeader(http.StatusTooManyRequests)
	})
	client := fake.newTestClient()

	for _, tt := range answered {
		t.Run(tt.name, func(t *testing.T) {
			head, ok, err := attributor.FreshPullRequestHead(ctx, pool, client, nil, gadgetsRepo, tt.number, now)
			if err != nil || !ok {
				t.Fatalf("fresh head: answered = %v, error = %v; want true and no error", ok, err)
			}
			if head.HeadRepository != tt.headRepo || head.State != tt.state ||
				creditedTo(head.IssueKey) != tt.wantIssue || head.EventAt == nil || !head.EventAt.Equal(eventAt) {
				t.Fatalf("fresh head: repository = %q, state = %q, issue = %q, event_at = %v; want %q, %q, %q, %v",
					head.HeadRepository, head.State, creditedTo(head.IssueKey), head.EventAt, tt.headRepo, tt.state, tt.wantIssue, eventAt)
			}
			if got := head.FromFork(); got != tt.wantFork {
				t.Errorf("FromFork = %v, want %v", got, tt.wantFork)
			}
			if head.Locked != tt.locked || head.BaseArchived != tt.archived {
				t.Errorf("fresh head: locked = %v, base archived = %v; want %v, %v", head.Locked, head.BaseArchived, tt.locked, tt.archived)
			}
			var state string
			var issueKey *string
			var storedEventAt, checkedAt *time.Time
			if err := pool.QueryRow(ctx, `
				select state, issue_key, event_at, checked_at from pull_request_heads where repo = $1 and number = $2
			`, gadgetsRepo, tt.number).Scan(&state, &issueKey, &storedEventAt, &checkedAt); err != nil {
				t.Fatalf("read stored head: %v", err)
			}
			if state != tt.state || creditedTo(issueKey) != tt.wantIssue ||
				storedEventAt == nil || !storedEventAt.Equal(eventAt) || checkedAt == nil || !checkedAt.Equal(now) {
				t.Fatalf("stored head: state = %q, issue = %q, event_at = %v, checked_at = %v; want %q, %q, %v, %v",
					state, creditedTo(issueKey), storedEventAt, checkedAt, tt.state, tt.wantIssue, eventAt, now)
			}
		})
	}

	t.Run("not found only stamps the row", func(t *testing.T) {
		if err := UpsertPullRequestHead(ctx, pool, nil, withReadInputs(PullRequestHead{
			Repo: gadgetsRepo, Number: notFound, HeadSHA: sha, HeadRef: "topic", BaseRef: "main",
			State: "open", IssueKey: &issue, AttributionSource: string(sourceTitleBody),
			AttributionComplete: true, Title: issue + ": the work", EventAt: &eventAt,
		})); err != nil {
			t.Fatalf("seed unread head: %v", err)
		}
		readRow := func() (row string, checkedAt *time.Time, inputs string) {
			t.Helper()
			if err := pool.QueryRow(ctx, `
				select (to_jsonb(h) - 'checked_at' - 'read_inputs_digest')::text, checked_at, coalesce(read_inputs_digest, 'none')
				from pull_request_heads h where repo = $1 and number = $2
			`, gadgetsRepo, notFound).Scan(&row, &checkedAt, &inputs); err != nil {
				t.Fatalf("read stored head: %v", err)
			}
			return row, checkedAt, inputs
		}
		before, _, seeded := readRow()
		if seeded == "" || seeded == "none" {
			t.Fatalf("the seeded row stores the read inputs %q, want the digest a complete read stores", seeded)
		}

		_, ok, err := attributor.FreshPullRequestHead(ctx, pool, client, nil, gadgetsRepo, notFound, now)
		if err != nil || ok {
			t.Fatalf("missing head: answered = %v, error = %v; want false and no error", ok, err)
		}
		after, checkedAt, inputs := readRow()
		if checkedAt == nil || !checkedAt.Equal(now) || after != before {
			t.Fatalf("missing head: checked_at = %v, row = %s; want %v and unchanged row %s", checkedAt, after, now, before)
		}
		if inputs != "" {
			t.Fatalf("missing head: the stamp left the read inputs %q, want none: the row's issue stands for no inputs a later event can match", inputs)
		}
		if repos := headRepos(t, ctx, pool, notFound); len(repos) != 1 || repos[0] != gadgetsRepo {
			t.Fatalf("missing head stored in %v, want only %s", repos, gadgetsRepo)
		}
	})

	t.Run("rate limited", func(t *testing.T) {
		_, ok, err := attributor.FreshPullRequestHead(ctx, pool, client, nil, gadgetsRepo, limited, now)
		if _, isRateLimit := githubapp.AsRateLimit(err); ok || !isRateLimit {
			t.Fatalf("rate-limited head: answered = %v, error = %v; want false and *githubapp.RateLimitError", ok, err)
		}
		if repos := headRepos(t, ctx, pool, limited); len(repos) != 0 {
			t.Fatalf("rate-limited head stored in %v, want no row", repos)
		}
	})
}

const previousReleaseHeadWrite = `
	insert into pull_request_heads as stored (repo, number, head_sha, head_ref, base_ref, state, event_at, checked_at)
	values ($1, $2, $3, 'legion/work', 'main', 'open', $4, $4)
	on conflict (repo, number) do update set
		(head_sha, head_ref, base_ref, state, event_at, checked_at) =
		(excluded.head_sha, excluded.head_ref, excluded.base_ref, excluded.state, excluded.event_at, excluded.checked_at)
	where excluded.event_at >= stored.event_at`

func TestSameEventPullWebhookLeavesTheStoredBaseForAConfirmingRead(t *testing.T) {
	t.Parallel()
	for _, scenario := range []struct {
		name    string
		baseRef string
		baseSHA string
	}{
		{name: "base moved on the same branch", baseRef: "main", baseSHA: formerH1},
		{name: "pull request retargeted", baseRef: "release", baseSHA: formerH2},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			pool, ctx := deliveryTestPool(t)
			eventAt, checkedAt := formerHeadsAt(0), formerHeadsAt(1)
			head := foldHead(deliveryRepo, 73, formerH0)
			head.EventAt, head.CheckedAt, head.BaseSHA = &eventAt, &checkedAt, formerH2
			write := func(observation PullRequestHead) {
				t.Helper()
				if err := UpsertPullRequestHead(ctx, pool, nil, observation); err != nil {
					t.Fatal(err)
				}
			}
			expect := func(ref, base string, checked bool) {
				t.Helper()
				var gotRef, gotBase string
				var gotChecked bool
				if err := pool.QueryRow(ctx, `
					select base_ref, coalesce(base_sha, ''), checked_at is not null
					from pull_request_heads where repo = $1 and number = $2`,
					head.Repo, head.Number).Scan(&gotRef, &gotBase, &gotChecked); err != nil {
					t.Fatal(err)
				}
				if gotRef != ref || gotBase != base || gotChecked != checked {
					t.Fatalf("stored base = %s@%s, checked = %v, want %s@%s, checked = %v",
						gotRef, gotBase, gotChecked, ref, base, checked)
				}
			}
			write(head)
			duplicate := head
			duplicate.FromEvent = true
			write(duplicate)
			expect("main", formerH2, true)

			conflicting := duplicate
			conflicting.BaseRef, conflicting.BaseSHA = scenario.baseRef, scenario.baseSHA
			write(conflicting)
			expect("main", formerH2, false)
			expectUsable := func(want bool) {
				t.Helper()
				var usable bool
				if err := pool.QueryRow(ctx, `
					select not base_sha_unordered from pull_request_heads where repo = $1 and number = $2`,
					head.Repo, head.Number).Scan(&usable); err != nil {
					t.Fatal(err)
				}
				if usable != want {
					t.Fatalf("stored base usable = %v, want %v", usable, want)
				}
			}
			expectUsable(false)
			write(duplicate)
			expect("main", formerH2, false)
			expectUsable(false)

			confirmedAt := formerHeadsAt(2)
			conflicting.FromEvent, conflicting.CheckedAt = false, &confirmedAt
			write(conflicting)
			expect(scenario.baseRef, scenario.baseSHA, true)
			expectUsable(true)
		})
	}
}

func TestPreviousReleaseCannotRevalidateAnOldPullBase(t *testing.T) {
	t.Parallel()
	for _, scenario := range []struct {
		name string
		head string
		ref  string
	}{
		{name: "head change", head: formerH1, ref: "main"},
		{name: "base retarget", head: formerH0, ref: "release"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			pool, ctx := deliveryTestPool(t)
			eventAt := formerHeadsAt(0)
			head := foldHead(deliveryRepo, 73, formerH0)
			head.EventAt, head.CheckedAt, head.BaseSHA = &eventAt, &eventAt, formerH2
			if err := UpsertPullRequestHead(ctx, pool, nil, head); err != nil {
				t.Fatal(err)
			}
			witness := func() string {
				t.Helper()
				var base string
				if err := pool.QueryRow(ctx, `
					select case when base_sha_head = head_sha and base_sha_ref = base_ref
						and base_sha_event_at is not distinct from event_at then coalesce(base_sha, '') else '' end
					from pull_request_heads where repo = $1 and number = $2`,
					head.Repo, head.Number).Scan(&base); err != nil {
					t.Fatal(err)
				}
				return base
			}
			if got := witness(); got != formerH2 {
				t.Fatalf("initial witness = %q, want %q", got, formerH2)
			}
			for _, update := range [][2]string{{scenario.head, scenario.ref}, {head.HeadSHA, head.BaseRef}} {
				if _, err := pool.Exec(ctx, `
					update pull_request_heads set head_sha = $3, base_ref = $4 where repo = $1 and number = $2`,
					head.Repo, head.Number, update[0], update[1]); err != nil {
					t.Fatal(err)
				}
				if got := witness(); got != "" {
					t.Fatalf("previous release stored %s targeting %s, revived base %q", update[0], update[1], got)
				}
			}
		})
	}
}

func TestReconcileRevisitsAnAttributedPullWithoutABaseObservationOnce(t *testing.T) {
	t.Parallel()
	t.Run("GitHub omits the base SHA", func(t *testing.T) {
		checkReconcilePullWithoutBase(t, map[string]any{"ref": "main"})
	})
	t.Run("GitHub returns a base SHA of a different width", func(t *testing.T) {
		checkReconcilePullWithoutBase(t, map[string]any{"ref": "main", "sha": strings.Repeat("b", 64)})
	})
}

func checkReconcilePullWithoutBase(t *testing.T, base map[string]any) {
	t.Helper()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 1)
	const number = 73
	eventAt := formerHeadsAt(0)
	if _, err := pool.Exec(ctx, `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state,
			event_at, checked_at, issue_key, attribution_source, attribution_rule)
		values ($1, $2, $3, 'legion/HEAD-1', 'main', 'open', $4, $4, $5, 'branch', $6)`,
		deliveryRepo, number, formerH0, eventAt, issue, AttributionRuleVersion); err != nil {
		t.Fatal(err)
	}
	var reads atomic.Int32
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/pulls/73", func(w http.ResponseWriter, _ *http.Request) {
		reads.Add(1)
		mustEncode(t, w, map[string]any{
			"number": number, "title": issue + " the work", "body": "",
			"html_url": "https://github.com/acme/widgets/pull/73",
			"state":    "open", "updated_at": eventAt.Format(time.RFC3339),
			"head": map[string]any{
				"ref": "legion/HEAD-1", "sha": formerH0,
				"repo": map[string]any{"full_name": deliveryRepo},
			},
			"base": base,
		})
	})
	reconcile := NewReconcile(pool, fake.newTestClient(), nil, NewAttributor())
	for _, at := range []time.Time{formerHeadsAt(1), formerHeadsAt(2)} {
		if err := reconcile.reconcilePullRequestHeads(ctx, at); err != nil {
			t.Fatal(err)
		}
		if got := reads.Load(); got != 1 {
			t.Fatalf("GitHub reads = %d, want one after each pass", got)
		}
	}
	var observedHead string
	var observedBase *string
	if err := pool.QueryRow(ctx, `
		select base_sha_head, base_sha from pull_request_heads where repo = $1 and number = $2`,
		deliveryRepo, number).Scan(&observedHead, &observedBase); err != nil {
		t.Fatal(err)
	}
	if observedHead != formerH0 || observedBase != nil {
		t.Fatalf("observed head = %q, base = %v, want %s with no base SHA", observedHead, observedBase, formerH0)
	}
}

func TestAWriteThatMovesTheHeadClearsItsCIRecordExpiry(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const number = 560
	expiresAt := formerHeadsAt(3600)
	stamp := func(step string) {
		t.Helper()
		if _, err := pool.Exec(ctx, `update pull_request_heads set ci_record_expires_at = $3 where repo = $1 and number = $2`,
			deliveryRepo, number, expiresAt); err != nil {
			t.Fatalf("%s: stamp the expiry of #%d: %v", step, number, err)
		}
	}
	write := func(step, commit, before string, at time.Time, fromEvent bool) {
		t.Helper()
		head := foldHead(deliveryRepo, number, commit)
		head.EventAt, head.FromEvent, head.Before = &at, fromEvent, before
		if err := UpsertPullRequestHead(ctx, pool, nil, head); err != nil {
			t.Fatalf("%s: write #%d: %v", step, number, err)
		}
	}
	previous := func(step, commit string, at time.Time) {
		t.Helper()
		if _, err := pool.Exec(ctx, previousReleaseHeadWrite, deliveryRepo, number, commit, at); err != nil {
			t.Fatalf("%s: write #%d as the previous release does: %v", step, number, err)
		}
	}
	expect := func(step, head string, want *time.Time) {
		t.Helper()
		var stored string
		var got *time.Time
		if err := pool.QueryRow(ctx, `select head_sha, ci_record_expires_at from pull_request_heads where repo = $1 and number = $2`,
			deliveryRepo, number).Scan(&stored, &got); err != nil {
			t.Fatalf("%s: read #%d: %v", step, number, err)
		}
		if stored != head || !sameMoment(got, want) {
			t.Fatalf("%s: #%d holds %.7s expiring %v, want %.7s expiring %v", step, number, stored, got, head, want)
		}
	}

	write("open at H1", formerH1, "", formerHeadsAt(0), true)
	stamp("open at H1")
	write("a read of H1", formerH1, "", formerHeadsAt(10), false)
	expect("a read of the same head", formerH1, &expiresAt)
	write("push H1 to H2", formerH2, formerH1, formerHeadsAt(20), true)
	expect("a push to H2", formerH2, nil)
	stamp("at H2")
	write("a same-second copy of H1", formerH1, "", formerHeadsAt(20), true)
	expect("a same-second copy of the head the push replaced", formerH2, &expiresAt)
	write("push H2 to H3", formerH3, formerH2, formerHeadsAt(30), true)
	expect("a push to H3", formerH3, nil)
	stamp("at H3")
	previous("the previous release's write of H3", formerH3, formerHeadsAt(40))
	expect("the previous release's write of the same head", formerH3, &expiresAt)
	previous("the previous release's push of H3 to H0", formerH0, formerHeadsAt(50))
	expect("the previous release's push to H0", formerH0, nil)
}

func collidingSpellings(t *testing.T, ctx context.Context, pool *store.Pool, number int, at time.Time) (surviving, dropped string) {
	t.Helper()
	spellings := []string{gadgetsRepo, "Acme/Gadgets"}
	for _, repo := range spellings {
		if _, err := pool.Exec(ctx, `
			insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, event_at)
			values ($1, $2, $3, 'legion/work', 'main', 'open', $4)
		`, repo, number, formerH1, at); err != nil {
			t.Fatalf("store %s#%d: %v", repo, number, err)
		}
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the read of the spelling #%d is written under: %v", number, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	surviving, err = storedHeadSpelling(ctx, tx, gadgetsRepo, number)
	if err != nil {
		t.Fatalf("read the spelling #%d is written under: %v", number, err)
	}
	dropped = spellings[0]
	if surviving == dropped {
		dropped = spellings[1]
	}
	return surviving, dropped
}

func TestARekeyKeepsTheLaterCutoffOfTheTwoRows(t *testing.T) {
	t.Parallel()
	t0, t1, t2, refreshed, t3 := formerHeadsAt(0), formerHeadsAt(10), formerHeadsAt(20), formerHeadsAt(25), formerHeadsAt(30)
	for _, row := range []struct {
		name                           string
		droppedOpened, survivingOpened *time.Time
		droppedFormer                  []string
	}{
		{"the reopen on the dropped row", &t2, nil, nil},
		{"the reopen on the surviving row", nil, &t2, []string{formerH0}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			const number = 540
			surviving, dropped := collidingSpellings(t, ctx, pool, number, t0)
			for repo, opened := range map[string]*time.Time{dropped: row.droppedOpened, surviving: row.survivingOpened} {
				if _, err := pool.Exec(ctx, `update pull_request_heads set opened_at = $3 where repo = $1 and number = $2`, repo, number, opened); err != nil {
					t.Fatalf("reopen %s#%d: %v", repo, number, err)
				}
			}
			for _, former := range row.droppedFormer {
				if _, err := pool.Exec(ctx, `insert into pull_request_former_heads (repo, number, head_sha, event_at) values ($1, $2, $3, $4)`,
					dropped, number, former, t1); err != nil {
					t.Fatalf("store the former head %.7s of %s#%d: %v", former, dropped, number, err)
				}
			}
			read := foldHead(dropped, number, formerH1)
			read.EventAt = &refreshed
			if err := UpsertPullRequestHead(ctx, pool, nil, read); err != nil {
				t.Fatalf("write #%d under %s: %v", number, dropped, err)
			}
			lifetime := lifetimeOf(t, ctx, pool, surviving, number)
			if lifetime.repo != surviving || !sameMoment(lifetime.openedAt, &t2) {
				t.Fatalf("#%d after the rekey = %+v, want one row under %s reopened at %s", number, lifetime, surviving, t2.Format(time.TimeOnly))
			}
			if got := formerHeadsOf(t, ctx, pool, surviving, number); len(got) != 0 {
				t.Fatalf("#%d keeps the former heads %v after the rekey, want none: each is from before the reopen", number, got)
			}
			delayed := foldHead(surviving, number, formerH1)
			delayed.EventAt, delayed.FromEvent, delayed.Before = &t1, true, formerH0
			if err := UpsertPullRequestHead(ctx, pool, nil, delayed); err != nil {
				t.Fatalf("deliver the delayed push of #%d: %v", number, err)
			}
			if got := formerHeadsOf(t, ctx, pool, surviving, number); len(got) != 0 {
				t.Fatalf("#%d keeps the former heads %v after a push from before the reopen, want none", number, got)
			}
			after := foldHead(surviving, number, formerH2)
			after.EventAt, after.FromEvent, after.Before = &t3, true, formerH1
			if err := UpsertPullRequestHead(ctx, pool, nil, after); err != nil {
				t.Fatalf("deliver the push of #%d after the reopen: %v", number, err)
			}
			if got, want := formerHeadsOf(t, ctx, pool, surviving, number), []string{formerAt(formerH1, t3)}; !slices.Equal(got, want) {
				t.Fatalf("#%d keeps the former heads %v after a push after the reopen, want %v", number, got, want)
			}
		})
	}
}

func TestARekeyPrunesAnUndatedFormerHeadOnlyUnderACutoff(t *testing.T) {
	t.Parallel()
	t0, bound, refreshed := formerHeadsAt(0), formerHeadsAt(10), formerHeadsAt(20)
	for _, row := range []struct {
		name                           string
		droppedClosed, survivingClosed *time.Time
		want                           []string
	}{
		{"neither row holds a bound", nil, nil, []string{formerH0 + "@-"}},
		{"the dropped row was closed", &bound, nil, nil},
		{"the surviving row was closed", nil, &bound, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			const number = 541
			surviving, dropped := collidingSpellings(t, ctx, pool, number, t0)
			if _, err := pool.Exec(ctx, `insert into pull_request_former_heads (repo, number, head_sha) values ($1, $2, $3)`,
				dropped, number, formerH0); err != nil {
				t.Fatalf("store the former head %.7s of %s#%d with no time: %v", formerH0, dropped, number, err)
			}
			for repo, closed := range map[string]*time.Time{dropped: row.droppedClosed, surviving: row.survivingClosed} {
				if _, err := pool.Exec(ctx, `update pull_request_heads set closed_at = $3 where repo = $1 and number = $2`, repo, number, closed); err != nil {
					t.Fatalf("bound %s#%d: %v", repo, number, err)
				}
			}
			read := foldHead(dropped, number, formerH1)
			read.EventAt = &refreshed
			if err := UpsertPullRequestHead(ctx, pool, nil, read); err != nil {
				t.Fatalf("write #%d under %s: %v", number, dropped, err)
			}
			if repos := headRepos(t, ctx, pool, number); !slices.Equal(repos, []string{surviving}) {
				t.Fatalf("#%d is stored under %v after the rekey, want %s alone", number, repos, surviving)
			}
			if got := formerHeadsOf(t, ctx, pool, surviving, number); !slices.Equal(got, row.want) {
				t.Fatalf("#%d keeps the former heads %v after the rekey, want %v", number, got, row.want)
			}
			if got := formerHeadsKeyedUnder(t, ctx, pool, number); len(row.want) > 0 && !slices.Equal(got, []string{surviving + "@" + formerH0}) {
				t.Fatalf("the former heads of #%d after the rekey are %v, want %.7s under %s, the exact key of the row that stays", number, got, formerH0, surviving)
			}
		})
	}
}

func TestARekeyKeepsFormerHeadsOfTheMergedLifetime(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const number = 542
	t0, reopened, pushed, merged, refreshed := formerHeadsAt(0), formerHeadsAt(10), formerHeadsAt(20), formerHeadsAt(30), formerHeadsAt(40)
	surviving, dropped := collidingSpellings(t, ctx, pool, number, t0)

	write := func(head PullRequestHead) {
		t.Helper()
		if err := UpsertPullRequestHead(ctx, pool, nil, head); err != nil {
			t.Fatalf("write %s#%d: %v", head.Repo, number, err)
		}
	}

	reopen := foldHead(surviving, number, formerH1)
	reopen.EventAt, reopen.FromEvent, reopen.Reopened = &reopened, true, true
	write(reopen)
	push := foldHead(surviving, number, formerH2)
	push.EventAt, push.FromEvent, push.Before = &pushed, true, formerH1
	write(push)

	if _, err := pool.Exec(ctx, `
		insert into pull_request_former_heads (repo, number, head_sha, event_at)
		values ($1, $2, $3, $4), ($1, $2, $5, $6)
	`, dropped, number, formerH0, pushed, formerH3, t0); err != nil {
		t.Fatalf("store former heads under %s#%d: %v", dropped, number, err)
	}

	merge := foldHead(surviving, number, formerH2)
	merge.State, merge.EventAt, merge.FromEvent = "merged", &merged, true
	write(merge)
	if got, want := formerHeadsOf(t, ctx, pool, surviving, number), []string{
		formerAt(formerH0, pushed), formerAt(formerH1, pushed), formerAt(formerH3, t0),
	}; !slices.Equal(got, want) {
		t.Fatalf("former heads after the merge, before the rekey = %v, want %v", got, want)
	}

	read := foldHead(dropped, number, formerH2)
	read.State, read.EventAt = "merged", &refreshed
	write(read)
	if row := lifetimeOf(t, ctx, pool, surviving, number); row.repo != surviving || row.state != "merged" || row.head != formerH2 {
		t.Fatalf("#%d after the rekey = %+v, want one merged row at %.7s under %s", number, row, formerH2, surviving)
	}
	if got, want := formerHeadsOf(t, ctx, pool, surviving, number), []string{
		formerAt(formerH0, pushed), formerAt(formerH1, pushed),
	}; !slices.Equal(got, want) {
		t.Fatalf("former heads after the rekey = %v, want %v", got, want)
	}
}

func TestARekeyCopiesFormerHeadsFromTheDroppedMergedRow(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const number = 543
	t0, pushed, merged := formerHeadsAt(0), formerHeadsAt(10), formerHeadsAt(20)
	surviving, dropped := collidingSpellings(t, ctx, pool, number, t0)

	if _, err := pool.Exec(ctx, `insert into pull_request_former_heads (repo, number, head_sha, event_at) values ($1, $2, $3, $4)`,
		dropped, number, formerH0, pushed); err != nil {
		t.Fatalf("store former head under %s#%d: %v", dropped, number, err)
	}
	if _, err := pool.Exec(ctx, `update pull_request_heads set state = 'merged', event_at = $3 where repo = $1 and number = $2`,
		dropped, number, merged); err != nil {
		t.Fatalf("merge %s#%d: %v", dropped, number, err)
	}

	read := foldHead(dropped, number, formerH1)
	read.State, read.EventAt = "merged", &merged
	if err := UpsertPullRequestHead(ctx, pool, nil, read); err != nil {
		t.Fatalf("write %s#%d: %v", dropped, number, err)
	}
	if row := lifetimeOf(t, ctx, pool, surviving, number); row.repo != surviving || row.state != "merged" {
		t.Fatalf("#%d after the rekey = %+v, want one merged row under %s", number, row, surviving)
	}
	if got, want := formerHeadsKeyedUnder(t, ctx, pool, number), []string{surviving + "@" + formerH0}; !slices.Equal(got, want) {
		t.Fatalf("former heads after the rekey = %v, want %v", got, want)
	}
}

func formerHeadsKeyedUnder(t *testing.T, ctx context.Context, pool *store.Pool, number int) []string {
	t.Helper()
	rows, err := pool.Query(ctx, `
		select repo || '@' || head_sha from pull_request_former_heads where number = $1 order by repo, head_sha`, number)
	if err != nil {
		t.Fatalf("read the former heads of #%d: %v", number, err)
	}
	heads, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the former heads of #%d: %v", number, err)
	}
	return heads
}

func TestAttributionAndAHeadRefreshAnswerWithRepoProjectsDropped(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedGadgetsIssue(t, ctx, pool, 24)
	if _, err := pool.Exec(ctx, `drop table repo_projects`); err != nil {
		t.Fatalf("drop repo_projects: %v", err)
	}
	attributor := NewAttributor()

	const head = "2424242424242424242424242424242424242424"
	title := issue + ": the work, with repo_projects gone"
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/gadgets/pulls/524", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, gadgetsPullPayload(524, title, head))
	})
	fake.handle("GET /repos/acme/gadgets/pulls/524/commits", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{})
	})
	fake.handle("GET /repos/acme/gadgets/commits/"+head+"/pulls", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{gadgetsPullPayload(524, title, head)})
	})
	client := fake.newTestClient()
	now := time.Now()
	if err := attributor.RefreshPullRequestHead(ctx, pool, client, nil, nil, gadgetsRepo, 524, now); err != nil {
		t.Fatalf("refresh %s#524: %v", gadgetsRepo, err)
	}
	if row := readHead(t, ctx, pool, gadgetsRepo, 524); row.IssueKey == nil || *row.IssueKey != issue {
		t.Fatalf("%s#524 after the refresh = %+v, want %s, which resolves to %s through its project's default",
			gadgetsRepo, row, issue, gadgetsRepo)
	}
	written, _, err := attributor.ReadThroughCommitPulls(ctx, pool, client, nil, gadgetsRepo, head, now)
	if err != nil || written != 1 {
		t.Fatalf("read through %s at %s = %d, %v; want one row written and no error", gadgetsRepo, head, written, err)
	}

	merged := time.Date(2024, 1, 1, 1, 0, 0, 0, time.UTC)
	if err := UpsertPullRequest(ctx, pool, DeliveryPullRequest{
		Repo: gadgetsRepo, Number: 525, Title: issue + ": the stored work",
		URL: "https://github.com/" + gadgetsRepo + "/pull/525", Author: "octocat",
		CreatedAt: &merged, MergedAt: &merged,
		Attribution: ownHead(gadgetsRepo, AttributionInputs{TitleKeys: []string{issue}}),
	}); err != nil {
		t.Fatalf("store %s#525: %v", gadgetsRepo, err)
	}
	seedHeadRowIDs(t, ctx, pool, gadgetsRepo, 525, "")
	if _, err := attributor.AttributePullRequests(ctx, pool, nil, 100); err != nil {
		t.Fatalf("attribute the stored pull requests: %v", err)
	}
	if got := storedIssueKey(t, ctx, pool, gadgetsRepo, 525); got != issue {
		t.Fatalf("the issue of %s#525 = %s, want %s", gadgetsRepo, got, issue)
	}
}

func TestABranchAnswerAlreadyStoredSurvivesAnUnreadableRepository(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	readable := true
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets", func(w http.ResponseWriter, _ *http.Request) {
		if !readable {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
			return
		}
		mustEncode(t, w, map[string]any{"full_name": "acme/widgets", "default_branch": "main"})
	})
	fake.handle("GET /repos/acme/widgets/compare/{basehead}", func(w http.ResponseWriter, r *http.Request) {
		if !readable {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
			return
		}
		if r.PathValue("basehead") == "main..."+landedCommit {
			mustEncode(t, w, map[string]any{"status": "behind"})
			return
		}
		mustEncode(t, w, map[string]any{"status": "diverged"})
	})
	client := fake.newTestClient()
	branches := &Branches{}
	asked := time.Now()

	if answer := branches.ApplyCommitOnBranch(ctx, pool, client, HeadAnswers{}, nil, "acme/widgets", "", landedCommit, asked, nil); answer != BranchCarries {
		t.Fatalf("a commit on the default branch of a readable repository = %v, want %v", answer, BranchCarries)
	}

	readable = false
	later := asked.Add(BranchCommitStaleAfter + time.Minute)
	if answer := branches.ApplyCommitOnBranch(ctx, pool, client, HeadAnswers{}, nil, "acme/widgets", "", landedCommit, later, nil); answer != BranchCarries {
		t.Fatalf("a stored yes while the repository is unreadable = %v, want %v", answer, BranchCarries)
	}
	if _, read := branches.DefaultBranchOf(ctx, client, nil, "acme/widgets", later); read != RepositoryUnseen {
		t.Fatalf("DefaultBranchOf while the App cannot read the repository = %v, want %v", read, RepositoryUnseen)
	}
	if answer := branches.ApplyCommitOnBranch(ctx, pool, client, HeadAnswers{}, nil, "acme/widgets", "", unaskedCommit, later, nil); answer != BranchUnknown {
		t.Fatalf("a commit with no stored answer while the repository is unreadable = %v, want %v", answer, BranchUnknown)
	}

	if answer := branches.ApplyCommitOnBranch(ctx, pool, client, HeadAnswers{}, nil, "acme/hidden", "", landedCommit, later, nil); answer != BranchUnknown {
		t.Fatalf("a commit of a repository no read ever named a branch for = %v, want %v", answer, BranchUnknown)
	}
}

func TestAStaleCompareCannotOverwriteStoredBranchMembership(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const repo, branch = "acme/widgets", "main"
	asked := time.Now()
	var compares atomic.Int32
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, map[string]any{"full_name": repo, "default_branch": branch})
	})
	fake.handle("GET /repos/acme/widgets/compare/{basehead}", func(w http.ResponseWriter, r *http.Request) {
		if compares.Add(1) == 1 {
			if err := writeBranchCommit(r.Context(), pool, repo, branch, landedCommit, true, asked.Add(time.Second)); err != nil {
				t.Errorf("write branch membership while compare is in flight: %v", err)
				http.Error(w, "failed to record the merge", http.StatusInternalServerError)
				return
			}
		}
		mustEncode(t, w, map[string]any{"status": "diverged"})
	})
	branches := &Branches{}
	client := fake.newTestClient()
	if got := branches.ApplyCommitOnBranch(ctx, pool, client, HeadAnswers{}, nil, repo, branch, landedCommit, asked, nil); got != BranchDoesNotCarry {
		t.Fatalf("in-flight compare = %v, want its stale no", got)
	}
	stored, held, err := readBranchCommit(ctx, pool, repo, branch, landedCommit)
	if err != nil || !held || !stored.OnBranch {
		t.Fatalf("stored branch membership after a stale no = %+v, held %t, error %v; want the concurrent yes", stored, held, err)
	}
	if got := branches.ApplyCommitOnBranch(ctx, pool, client, HeadAnswers{}, nil, repo, branch, landedCommit, asked.Add(time.Minute), nil); got != BranchCarries {
		t.Fatalf("next branch read = %v, want carries", got)
	}
	if got := compares.Load(); got != 1 {
		t.Errorf("asked GitHub for %d comparisons, want only the initial read", got)
	}
}

func TestARepositoryReadThatFailedHoldsOnlyTheStepsOfItsOwnRead(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	var failing atomic.Bool
	var repoReads, compares atomic.Int32
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets", func(w http.ResponseWriter, _ *http.Request) {
		repoReads.Add(1)
		if failing.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprint(w, `{"message":"Internal Server Error"}`)
			return
		}
		mustEncode(t, w, map[string]any{"full_name": "acme/widgets", "default_branch": "main"})
	})
	fake.handle("GET /repos/acme/widgets/compare/{basehead}", func(w http.ResponseWriter, _ *http.Request) {
		compares.Add(1)
		mustEncode(t, w, map[string]any{"status": "diverged"})
	})
	client := fake.newTestClient()
	branches := &Branches{}
	asked := time.Now()
	if branch, read := branches.DefaultBranchOf(ctx, client, nil, "acme/widgets", asked); branch != "main" || read != RepositoryReadable {
		t.Fatalf("the first read of the repository = %q, %v; want main, %v", branch, read, RepositoryReadable)
	}

	failing.Store(true)
	later := asked.Add(BranchCommitStaleAfter)
	if branch, read := branches.DefaultBranchOf(ctx, client, nil, "acme/widgets", later); branch != "main" || read != RepositoryReadFailed {
		t.Fatalf("the read GitHub answers 500 = %q, %v; want main, the name it held, and %v", branch, read, RepositoryReadFailed)
	}
	if answer := branches.ApplyCommitOnBranch(ctx, pool, client, HeadAnswers{}, nil, "acme/widgets", "main", unaskedCommit, later, nil); answer != BranchUnknown {
		t.Fatalf("a commit of the default branch after the failed read = %v, want %v", answer, BranchUnknown)
	}
	if reads, compared := repoReads.Load(), compares.Load(); reads != 2 || compared != 0 {
		t.Fatalf("the walk after the failed read made %d reads of the repository in all and %d compare reads, want 2 and none: "+
			"the steps of the read that met the failure believe it", reads, compared)
	}

	var carry BranchCarry
	if branch, read := branches.ReadDefaultBranchOf(ctx, client, &carry, "acme/widgets", later); branch != "main" || read != RepositoryReadFailed {
		t.Fatalf("a read-only read's read of the repository = %q, %v; want main and %v", branch, read, RepositoryReadFailed)
	}
	if answer := branches.ApplyCommitOnBranch(ctx, pool, client, HeadAnswers{}, &carry, "acme/widgets", "main", unaskedCommit, later, nil); answer != BranchUnknown {
		t.Fatalf("the read-only read's walk after its failed read = %v, want %v", answer, BranchUnknown)
	}
	if reads, compared := repoReads.Load(), compares.Load(); reads != 3 || compared != 0 {
		t.Fatalf("the read-only read made the reads of the repository %d in all and %d compare reads, want 3 and none", reads, compared)
	}

	failing.Store(false)
	if branch, read := branches.DefaultBranchOf(ctx, client, nil, "acme/widgets", later); branch != "main" || read != RepositoryReadable {
		t.Fatalf("the read after GitHub recovered = %q, %v; want main, %v", branch, read, RepositoryReadable)
	}
	if answer := branches.ApplyCommitOnBranch(ctx, pool, client, HeadAnswers{}, nil, "acme/widgets", "main", unaskedCommit, later, nil); answer != BranchDoesNotCarry {
		t.Fatalf("a commit of the default branch once GitHub answers = %v, want %v", answer, BranchDoesNotCarry)
	}
	if reads, compared := repoReads.Load(), compares.Load(); reads != 4 || compared != 1 {
		t.Fatalf("the read after GitHub recovered made the reads of the repository %d in all and %d compare reads, want 4 and one", reads, compared)
	}
}

const (
	landedCommit  = "9999999999999999999999999999999999999999"
	unaskedCommit = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	mergeCommit   = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

func branchCommitsOn(t *testing.T, ctx context.Context, pool *store.Pool, repo, branch string) int {
	t.Helper()
	var rows int
	if err := pool.QueryRow(ctx, `
		select count(*) from branch_commits where repo = $1 and branch = $2
	`, repo, branch).Scan(&rows); err != nil {
		t.Fatalf("count the branch answers stored for %s on %s: %v", repo, branch, err)
	}
	return rows
}

func TestAMergeRecordsItsMergeCommitOnItsBaseBranch(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const base = "integration/138"
	merged := PullRequestHead{
		Repo: "acme/widgets", Number: 91, HeadSHA: landedCommit, HeadRef: "legion/INFRA-1691",
		BaseRef: base, State: "merged", AttributionSource: "none", Title: "A change",
		URL: "https://github.com/acme/widgets/pull/91", MergeCommitSHA: mergeCommit,
	}
	if err := UpsertPullRequestHead(ctx, pool, nil, merged); err != nil {
		t.Fatalf("store the head of a merged pull request: %v", err)
	}
	stored, found, err := readBranchCommit(ctx, pool, merged.Repo, base, mergeCommit)
	if err != nil {
		t.Fatalf("read whether the merge commit is on %s: %v", base, err)
	}
	if !found || !stored.OnBranch {
		t.Fatalf("the merge commit on %s = %v, stored %v; want true, true", base, stored.OnBranch, found)
	}

	open := merged
	open.Number, open.State, open.MergeCommitSHA = 92, "open", unaskedCommit
	if err := UpsertPullRequestHead(ctx, pool, nil, open); err != nil {
		t.Fatalf("store the head of an open pull request: %v", err)
	}
	unread := merged
	unread.Number, unread.MergeCommitSHA = 93, ""
	if err := UpsertPullRequestHead(ctx, pool, nil, unread); err != nil {
		t.Fatalf("store the head of a merge whose merge commit nobody read: %v", err)
	}
	if rows := branchCommitsOn(t, ctx, pool, merged.Repo, base); rows != 1 {
		t.Fatalf("answers stored about %s = %d, want only the merge's own", base, rows)
	}
}

func TestAMergeRecordedUnderGitHubsSpellingIsAnsweredForTheLowercasedName(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const base = "integration/138"
	merged := PullRequestHead{
		Repo: "Acme/Widgets", Number: 94, HeadSHA: landedCommit, HeadRef: "legion/INFRA-1691",
		BaseRef: base, State: "merged", AttributionSource: "none", Title: "A change",
		URL: "https://github.com/Acme/Widgets/pull/94", MergeCommitSHA: mergeCommit,
	}
	if err := UpsertPullRequestHead(ctx, pool, nil, merged); err != nil {
		t.Fatalf("store the head of a merged pull request: %v", err)
	}

	var compares atomic.Int64
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/compare/{basehead}", func(w http.ResponseWriter, _ *http.Request) {
		compares.Add(1)
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"Not Found"}`)
	})
	branches := &Branches{}
	answer := branches.ApplyCommitOnBranch(ctx, pool, fake.newTestClient(), HeadAnswers{}, nil, "acme/widgets", base, mergeCommit, time.Now(), nil)
	if answer != BranchCarries {
		t.Fatalf("the merge commit on %s, asked for under the lowercased name = %v, want %v", base, answer, BranchCarries)
	}
	if spent := compares.Load(); spent != 0 {
		t.Fatalf("compare reads spent on a commit the merge itself answered for = %d, want 0", spent)
	}
}

func withoutBranchCommits(t *testing.T, ctx context.Context, pool *store.Pool) (restore func()) {
	t.Helper()
	if _, err := pool.Exec(ctx, "drop table branch_commits"); err != nil {
		t.Fatalf("drop branch_commits: %v", err)
	}
	return func() {
		if _, err := pool.Exec(ctx, "delete from schema_migrations where version = $1::bigint", branchCommitsMigration); err != nil {
			t.Fatalf("forget the migration of branch_commits: %v", err)
		}
		if err := storetest.WithTestDeadline(t, &store.Store{Pool: pool}).Migrate(ctx); err != nil {
			t.Fatalf("put branch_commits back: %v", err)
		}
	}
}

func TestAMergeWhoseBranchSeedCannotBeWrittenStoresNoHead(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	withoutBranchCommits(t, ctx, pool)
	merged := PullRequestHead{
		Repo: "acme/widgets", Number: 95, HeadSHA: landedCommit, HeadRef: "legion/INFRA-1691",
		BaseRef: "integration/138", State: "merged", AttributionSource: "none", Title: "A change",
		URL: "https://github.com/acme/widgets/pull/95", MergeCommitSHA: mergeCommit,
	}
	if err := UpsertPullRequestHead(ctx, pool, nil, merged); err == nil {
		t.Fatal("storing a merged head whose branch seed could not be written = nil, want that write's error")
	}
	var rows int
	if err := pool.QueryRow(ctx, `
		select count(*) from pull_request_heads where repo = $1 and number = $2
	`, merged.Repo, merged.Number).Scan(&rows); err != nil {
		t.Fatalf("count the stored heads of %s#%d: %v", merged.Repo, merged.Number, err)
	}
	if rows != 0 {
		t.Fatalf("stored heads of %s#%d after the failed write = %d, want none: the pair lands together or not at all",
			merged.Repo, merged.Number, rows)
	}

	open := merged
	open.Number, open.State, open.MergeCommitSHA = 96, "open", ""
	if err := UpsertPullRequestHead(ctx, pool, nil, open); err != nil {
		t.Fatalf("store the head of an open pull request, which seeds no branch answer: %v", err)
	}
}

func TestAnEnvelopeWhoseHeadRowNeverStoresIsAcknowledgedAtTheCap(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	seedDeliveryProject(t, ctx, pool)
	withoutBranchCommits(t, ctx, pool)
	capHeadWriteDeliveriesAt(t, 2)
	redeliverHeadWritesSoon(t)
	ackWaitPastTheRun(t)

	natsClient := intakeTestClient(t)
	startIntake(t, newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool),
		newFakeGitHub(t).newTestClient(), events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor()))
	awaitBoundDurable(t, natsClient)
	before := deliveryConsumerInfo(t, natsClient).Delivered.Consumer

	sequence := publishPullRequestEnvelope(t, natsClient, "acme", "widgets", 9102, map[string]string{
		"kind": "pr", "action": "closed", "merged": "true", "repo": "acme/widgets",
		"number": "9102", "author": "octocat", "base_ref": "integration/x",
		"head_sha":         "3333333333333333333333333333333333333333",
		"merge_commit_sha": "4444444444444444444444444444444444444444",
	})

	var info *natsgo.ConsumerInfo
	waitFor(t, func() bool {
		info = deliveryConsumerInfo(t, natsClient)
		return info.Delivered.Consumer-before >= 2
	}, func() string {
		return fmt.Sprintf("the envelope was delivered %d time(s), though a cap of 2 wants both of them: %+v",
			info.Delivered.Consumer-before, info)
	})

	waitFor(t, func() bool {
		info = deliveryConsumerInfo(t, natsClient)
		return info.AckFloor.Stream >= sequence && info.NumAckPending == 0 && info.NumPending == 0
	}, func() string {
		return fmt.Sprintf("the envelope at stream sequence %d was not acknowledged after %d deliveries under a cap of 2: it is being handed back for ever: %+v",
			sequence, info.Delivered.Consumer-before, info)
	})
	if delivered := info.Delivered.Consumer - before; delivered != 2 {
		t.Fatalf("deliveries of an envelope whose head row never stores, once it was acknowledged = %d, want the 2 the cap allows", delivered)
	}

	var stored int
	if err := pool.QueryRow(ctx, "select count(*) from pull_request_heads where number = 9102").Scan(&stored); err != nil {
		t.Fatalf("read the head rows: %v", err)
	}
	if stored != 0 {
		t.Fatalf("head rows stored while branch_commits is away = %d, want none", stored)
	}
}

func TestTheReadsBeforeAHeadWriteAreMarkedAndTheFailureNoRedeliveryMendsIsNot(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliveryProject(t, ctx, pool)
	in := newIntake(tuningFor(t), nil, pool, nil, newFakeGitHub(t).newTestClient(), events.NewBroker(), nil, NewAttributor())
	payload := map[string]string{
		"kind": "pr", "action": "opened", "repo": "acme/widgets", "number": "9103",
		"head_sha": landedCommit, "head_ref": "legion/INFRA-1691", "head_repo": "acme/widgets",
	}

	ended, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := in.recordPullRequestHead(ended, payload, 9103); !errors.Is(err, ErrHeadNotStored) {
		t.Fatalf("recording a head whose read of the attribution's candidates failed = %v, want it marked %v so the envelope is handed back",
			err, ErrHeadNotStored)
	}

	malformed := map[string]string{
		"kind": "pr", "action": "opened", "repo": "widgets", "number": "9103",
		"head_sha": landedCommit, "head_ref": "legion/INFRA-1691", "head_repo": "widgets",
	}
	_, err := in.recordPullRequestHead(ctx, malformed, 9103)
	switch {
	case err == nil:
		t.Fatal("recording a head under a repository name that is not owner/repo = nil, want that name's error")
	case errors.Is(err, ErrHeadNotStored):
		t.Fatalf("the split recordPullRequestHead makes for itself was marked %v, want it left bare: the next delivery of the envelope carries the same name",
			ErrHeadNotStored)
	}
}

// A transient compare failure is BranchUnknown, not a membership answer. The next read can
// ask GitHub again for the same commit.
func TestACompareReadGitHubFailedToAnswerHoldsNothing(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const branch = "integration/138"
	var compares atomic.Int64
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/compare/{basehead}", func(w http.ResponseWriter, _ *http.Request) {
		if compares.Add(1) == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprint(w, `{"message":"Server Error"}`)
			return
		}
		mustEncode(t, w, map[string]any{"status": "diverged"})
	})
	client := fake.newTestClient()
	branches := &Branches{}
	asked := time.Now()

	if answer := branches.ApplyCommitOnBranch(ctx, pool, client, HeadAnswers{}, nil, "acme/widgets", branch, mergeCommit, asked, nil); answer != BranchUnknown {
		t.Fatalf("a commit of a branch GitHub answered 500 about = %v, want %v", answer, BranchUnknown)
	}
	soon := asked.Add(time.Second)
	if answer := branches.ApplyCommitOnBranch(ctx, pool, client, HeadAnswers{}, nil, "acme/widgets", branch, mergeCommit, soon, nil); answer != BranchDoesNotCarry {
		t.Fatalf("the same commit a second later, GitHub answering = %v, want %v", answer, BranchDoesNotCarry)
	}
	if got := compares.Load(); got != 2 {
		t.Fatalf("compare reads = %d, want 2: the second read retries the failed compare", got)
	}
}

// A cancelled compare is BranchUnknown. A later caller can still get a membership answer.
func TestACancelledCompareReadHoldsNothing(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const branch = "integration/138"
	var compares atomic.Int64
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/compare/{basehead}", func(w http.ResponseWriter, _ *http.Request) {
		compares.Add(1)
		mustEncode(t, w, map[string]any{"status": "behind"})
	})
	client := fake.newTestClient()
	branches := &Branches{}
	asked := time.Now()

	if answer := branches.ApplyCommitOnBranch(ctx, pool, client, HeadAnswers{}, nil, "acme/widgets", "main", landedCommit, asked, nil); answer != BranchCarries {
		t.Fatalf("warming the installation token: a commit the branch carries = %v, want %v", answer, BranchCarries)
	}

	abandoned, leave := context.WithCancel(ctx)
	leave()
	if answer := branches.ApplyCommitOnBranch(abandoned, pool, client, HeadAnswers{}, nil, "acme/widgets", branch, mergeCommit, asked, nil); answer != BranchUnknown {
		t.Fatalf("a compare read whose caller went away = %v, want %v", answer, BranchUnknown)
	}
	soon := asked.Add(time.Second)
	if answer := branches.ApplyCommitOnBranch(ctx, pool, client, HeadAnswers{}, nil, "acme/widgets", branch, mergeCommit, soon, nil); answer != BranchCarries {
		t.Fatalf("the same pair for a caller that stayed = %v, want %v", answer, BranchCarries)
	}
	if got := compares.Load(); got != 2 {
		t.Fatalf("compare reads GitHub answered = %d, want 2: the cancelled read never reached it", got)
	}
}

// A refused compare on the default branch answers BranchUnseen without affecting comparisons
// of other commits on that branch.
func TestACompareReadRefusedOnTheDefaultBranchHoldsNothing(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	var compares atomic.Int64
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, map[string]any{"full_name": "acme/widgets", "default_branch": "main"})
	})
	fake.handle("GET /repos/acme/widgets/compare/{basehead}", func(w http.ResponseWriter, _ *http.Request) {
		compares.Add(1)
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"Not Found"}`)
	})
	client := fake.newTestClient()
	branches := &Branches{}
	asked := time.Now()

	for _, sha := range []string{mergeCommit, unaskedCommit} {
		if answer := branches.ApplyCommitOnBranch(ctx, pool, client, HeadAnswers{}, nil, "acme/widgets", DefaultBranch, sha, asked, nil); answer != BranchUnseen {
			t.Fatalf("a commit GitHub answers 404 about on the default branch = %v, want %v", answer, BranchUnseen)
		}
	}
	if got := compares.Load(); got != 2 {
		t.Fatalf("compare reads of the default branch = %d, want one for each commit", got)
	}
}

// A refused compare answers BranchUnseen whether the caller passes the default branch's name
// or asks delivery to resolve it. An explicitly named branch can be compared before or after
// the default branch is resolved.
// If this test fails because it is brittle, delete it.
func TestARefusalUnderTheDefaultBranchsOwnNameHoldsNothing(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	var compares atomic.Int64
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, map[string]any{"full_name": "acme/widgets", "default_branch": "main"})
	})
	fake.handle("GET /repos/acme/widgets/compare/{basehead}", func(w http.ResponseWriter, _ *http.Request) {
		compares.Add(1)
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"Not Found"}`)
	})
	client := fake.newTestClient()
	branches := &Branches{}
	asked := time.Now()

	if answer := branches.ApplyCommitOnBranch(ctx, pool, client, HeadAnswers{}, nil, "acme/widgets", "main", mergeCommit, asked, nil); answer != BranchUnseen {
		t.Fatalf("a commit GitHub answers 404 about, asked for under the default branch's own name = %v, want %v", answer, BranchUnseen)
	}
	if answer := branches.ApplyCommitOnBranch(ctx, pool, client, HeadAnswers{}, nil, "acme/widgets", DefaultBranch, unaskedCommit, asked, nil); answer != BranchUnseen {
		t.Fatalf("another commit of that branch, asked for as the default branch = %v, want %v", answer, BranchUnseen)
	}
	if got := compares.Load(); got != 2 {
		t.Fatalf("compare reads = %d, want one for each commit", got)
	}

	if answer := branches.ApplyCommitOnBranch(ctx, pool, client, HeadAnswers{}, nil, "acme/widgets", "main", landedCommit, asked, nil); answer != BranchUnseen {
		t.Fatalf("a third commit under the name, the default branch resolved by now = %v, want %v", answer, BranchUnseen)
	}
	if got := compares.Load(); got != 3 {
		t.Fatalf("compare reads once the default branch is resolved = %d, want one for each commit", got)
	}
}

// Passing the known default branch's name still refreshes stale repository metadata. Once
// the App loses access, delivery can only answer from stored membership; it makes no compare
// calls while that repository read is fresh.
func TestTheDefaultBranchSpelledOutIsGatedByTheRepositoryRead(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	readable := true
	var compares, repoReads atomic.Int64
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets", func(w http.ResponseWriter, _ *http.Request) {
		repoReads.Add(1)
		if !readable {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
			return
		}
		mustEncode(t, w, map[string]any{"full_name": "acme/widgets", "default_branch": "main"})
	})
	fake.handle("GET /repos/acme/widgets/compare/{basehead}", func(w http.ResponseWriter, _ *http.Request) {
		compares.Add(1)
		if !readable {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
			return
		}
		mustEncode(t, w, map[string]any{"status": "behind"})
	})
	client := fake.newTestClient()
	branches := &Branches{}
	asked := time.Now()

	if answer := branches.ApplyCommitOnBranch(ctx, pool, client, HeadAnswers{}, nil, "acme/widgets", DefaultBranch, landedCommit, asked, nil); answer != BranchCarries {
		t.Fatalf("a commit on the default branch of a readable repository = %v, want %v", answer, BranchCarries)
	}
	spent := compares.Load()

	readable = false
	later := asked.Add(BranchCommitStaleAfter + time.Minute)
	const walked = 10
	answers := make([]BranchAnswer, 0, walked)
	for commit := range walked {
		answers = append(answers, branches.ApplyCommitOnBranch(
			ctx, pool, client, HeadAnswers{}, nil, "acme/widgets", "main", fmt.Sprintf("%040x", commit), later, nil))
	}
	if got := compares.Load() - spent; got != 0 {
		t.Fatalf("compare reads of %d commits named against the lost repository's own default branch = %d, want none: the gate answers before any is spent", walked, got)
	}
	if got := repoReads.Load(); got != 2 {
		t.Fatalf("reads of the repository = %d, want one for the name and one for the loss: the gate costs one per %v", got, BranchCommitStaleAfter)
	}
	for commit, answer := range answers {
		if answer != BranchUnknown {
			t.Fatalf("commit %d of a lost repository, named against its own default branch = %v, want %v", commit, answer, BranchUnknown)
		}
	}
}

func storeAttributedHead(t *testing.T, ctx context.Context, pool *store.Pool, repo string, number int, sha, issue string, at time.Time) {
	t.Helper()
	if _, err := pool.Exec(ctx, `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, event_at, checked_at)
		values ($1, $2, $3, 'legion/work', 'main', 'open', $4, $5, $5)`, repo, number, sha, issue, at); err != nil {
		t.Fatalf("store %s#%d at %.7s: %v", repo, number, sha, err)
	}
}

func TestAHeadsReadKeepsTwoRepositoriesThatShareANumberAndAHead(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 801)
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	shared := sha("7")
	storeAttributedHead(t, ctx, pool, deliveryRepo, 70, shared, issue, at)
	storeAttributedHead(t, ctx, pool, gadgetsRepo, 70, shared, issue, at)
	repos := func() []string {
		heads, err := NewAttributor().HeadsAttributedTo(ctx, pool, issue, HeadAnswers{}, nil, nil)
		if err != nil {
			t.Fatalf("read the heads of %s: %v", issue, err)
		}
		var named []string
		for _, head := range heads {
			named = append(named, head.Repo+"#"+strconv.Itoa(head.Number)+" linked:"+head.LinkedRepo)
		}
		slices.Sort(named)
		return named
	}
	if got, want := repos(), []string{gadgetsRepo + "#70 linked:", deliveryRepo + "#70 linked:"}; !slices.Equal(got, want) {
		t.Fatalf("the heads of %s are %v, want %v: one of each repository", issue, got, want)
	}
	if _, err := pool.Exec(ctx, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`,
		issue, "https://github.com/"+gadgetsRepo+"/pull/70"); err != nil {
		t.Fatalf("link %s to %s#70: %v", issue, gadgetsRepo, err)
	}
	if got, want := repos(), []string{gadgetsRepo + "#70 linked:" + gadgetsRepo, deliveryRepo + "#70 linked:"}; !slices.Equal(got, want) {
		t.Fatalf("with %s#70 linked too, the heads of %s are %v, want %v: the row both arms read once, as the linked arm's", gadgetsRepo, issue, got, want)
	}
}

func TestOnePullRequestThatHeldBothCommitsIsReadFromStoredRowsAlone(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 802)
	at := formerHeadsAt(0)
	storeAttributedHead(t, ctx, pool, gadgetsRepo, 70, formerH1, issue, at)
	storeAttributedHead(t, ctx, pool, deliveryRepo, 71, formerH2, issue, at.Add(time.Second))
	if _, err := pool.Exec(ctx, `insert into pull_request_former_heads (repo, number, head_sha) values ($1, 70, $2), ($3, 71, $2), ($3, 71, $4)`,
		gadgetsRepo, formerH0, deliveryRepo, formerH1); err != nil {
		t.Fatal(err)
	}
	a := NewAttributor()
	heads, err := a.HeadsAttributedTo(ctx, pool, issue, HeadAnswers{}, nil, nil)
	if err != nil || len(heads) != 2 || heads[0].Repo != deliveryRepo {
		t.Fatalf("ordinary heads = %+v, %v, want the newest learned head first", heads, err)
	}
	counter := &storetest.StatementCounter{}
	traced := storetest.Traced(t, pool, counter, nil)
	for _, row := range []struct {
		commits [2]string
		repo    string
		number  int
	}{
		{commits: [2]string{formerH0, formerH1}, repo: gadgetsRepo, number: 70},
		{commits: [2]string{formerH1, formerH2}, repo: deliveryRepo, number: 71},
	} {
		before := counter.Count()
		heads, err = a.HeadsAttributedTo(ctx, traced, issue, HeadAnswers{}, nil, &row.commits)
		if err != nil || len(heads) != 1 || heads[0].Repo != row.repo || heads[0].Number != row.number {
			t.Fatalf("heads holding %v = %+v, %v, want %s#%d", row.commits, heads, err, row.repo, row.number)
		}
		if got := counter.Count() - before; got != 1 {
			t.Fatalf("stored pair read used %d statements, want one snapshot", got)
		}
	}
	before := counter.Count()
	heads, err = a.HeadsAttributedTo(ctx, traced, issue, HeadAnswers{}, nil, &[2]string{formerH0, formerH3})
	if err != nil || len(heads) != 0 {
		t.Fatalf("heads holding an absent pair = %+v, %v, want none", heads, err)
	}
	if got := counter.Count() - before; got != 1 {
		t.Fatalf("absent pair read used %d statements, want one snapshot", got)
	}
	var answers HeadAnswers
	answer := foldHead(gadgetsRepo, 70, formerH3)
	answer.IssueKey = &issue
	answers.Add(CommitPulls{Heads: []PullRequestHead{answer}})
	for _, row := range []struct {
		name     string
		answers  HeadAnswers
		proposed *ProposedHeadBasis
	}{
		{name: "a request's answers", answers: answers},
		{name: "a proposed basis", proposed: &ProposedHeadBasis{}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			counter := &storetest.StatementCounter{}
			traced := storetest.Traced(t, pool, counter, nil)
			heads, err := a.HeadsAttributedTo(ctx, traced, issue, row.answers, row.proposed, &[2]string{formerH0, formerH1})
			if err == nil || heads != nil {
				t.Fatalf("stored pair with %s = %+v, %v, want refusal", row.name, heads, err)
			}
			if got := counter.Count(); got != 0 {
				t.Fatalf("refused pair with %s used %d statements, want none", row.name, got)
			}
		})
	}
}

const (
	identityParent  = "upstream/widgets"
	identityFork    = "acme/widgets"
	identityRenamed = "acme/omp"
	identityForkID  = int64(4242)
	identityOtherID = int64(9999)
	identityBaseID  = int64(1111)
	identityIssue   = "HEAD-3"
	identityMoved   = "HEAD-5"
)

func identityStored(name string, id int64, issue string) storedHead {
	return storedHead{name: name, id: id, issueKey: issue}
}

type identityWant struct {
	answer              identityAnswer
	fork                bool
	heldName, keptIssue string
	writeName           string
	writeID             int64
}

func (w identityWant) check(t *testing.T, row string, got identityOut) {
	t.Helper()
	if got.answer != w.answer || got.fork != w.fork || got.heldName != w.heldName || got.keptIssue != w.keptIssue ||
		got.writeName != w.writeName || got.writeID != w.writeID {
		t.Errorf("%s: headIdentity = %+v, want %+v", row, got, w)
	}
}

// TestHeadIdentityOfABaseHeadNamingNoHeadRepositoryIsNeverSame pins the answer for a case the
// signed tables leave out (review of 274c8866, "Sites"): the payload names no head repository and
// the stored head name is the row's own key. No source may answer same there, or a payload that
// names nothing would be credited as the row's own head (A24's letter). An event's answer is
// unknown, so its write is incomplete and changes nothing of the row; a read of GitHub, whose
// answer names no head repository only for a deleted fork, answers other and credits nobody. Every
// source keeps the stored name and id and holds no name or issue.
//
// Mutant: that case answers same with the stored name held (M-NoHeadOwnKey).
func TestHeadIdentityOfABaseHeadNamingNoHeadRepositoryIsNeverSame(t *testing.T) {
	t.Parallel()
	const ownID = 1111
	for _, tc := range []struct {
		source identitySource
		name   string
		want   identityAnswer
	}{
		{identityEvent, "an event", identityUnknown},
		{identityGitHubRead, "a read of GitHub", identityOther},
		{identityStoredPass, "the stored pass", identityOther},
	} {
		in := identityIn{rowKey: identityParent, pullRepo: identityParent, stored: identityStored(identityParent, ownID, identityIssue), source: tc.source}
		got := headIdentity(in)
		if got.answer != tc.want || got.heldName != "" || got.keptIssue != "" || got.writeName != identityParent || got.writeID != ownID {
			t.Errorf("%s naming no head repository at a row storing its own key: %+v; want answer %d, no held name or kept issue, and the stored %s (id %d) kept",
				tc.name, got, tc.want, identityParent, ownID)
		}
	}
}

// TestHeadIdentityAnswersEveryTableRow holds headIdentity, the one function that decides a head's
// identity, to each row of the signed tables (planB-tables.md): Table A's rows A1 to A34b for the
// live writers and its stored-pass rows S1 to S11, one case for each, named by the row. A recheck
// row calls it twice, with the writer's read and then the locked row, and asserts what "The
// recheck" decides. A row whose "picked held" alone differs from its pair (A2 from A1) gives the
// function the same inputs: that column is the attribution's, which its writer test holds.
func TestHeadIdentityAnswersEveryTableRow(t *testing.T) {
	t.Parallel()
	live := func(headName string, headID int64, stored storedHead, source identitySource) identityIn {
		return identityIn{rowKey: identityParent, pullRepo: identityParent, headName: headName, headID: headID, stored: stored, source: source}
	}
	forkSame := func(held, kept, writeName string, writeID int64) identityWant {
		return identityWant{answer: identitySame, fork: true, heldName: held, keptIssue: kept, writeName: writeName, writeID: writeID}
	}
	baseSame := func(writeID int64) identityWant {
		return identityWant{answer: identitySame, heldName: identityParent, writeName: identityParent, writeID: writeID}
	}
	rows := []struct {
		row  string
		in   identityIn
		want identityWant
	}{
		{"A1", live(identityFork, identityForkID, identityStored(identityFork, identityForkID, identityIssue), identityGitHubRead),
			forkSame(identityFork, identityIssue, identityFork, identityForkID)},
		{"A2", live(identityFork, identityForkID, identityStored(identityFork, identityForkID, identityIssue), identityEvent),
			forkSame(identityFork, identityIssue, identityFork, identityForkID)},
		{"A3", live(identityRenamed, identityForkID, identityStored(identityFork, identityForkID, identityIssue), identityGitHubRead),
			forkSame(identityRenamed, identityIssue, identityRenamed, identityForkID)},
		{"A4", live(identityRenamed, identityForkID, identityStored(identityFork, identityForkID, identityIssue), identityEvent),
			forkSame(identityRenamed, identityIssue, identityRenamed, identityForkID)},
		{"A6", live(identityFork, identityForkID, identityStored(identityFork, identityOtherID, identityIssue), identityGitHubRead),
			identityWant{answer: identityOther, fork: true, writeName: identityFork, writeID: identityOtherID}},
		{"A6 renamed", live(identityRenamed, identityForkID, identityStored(identityFork, identityOtherID, identityIssue), identityEvent),
			identityWant{answer: identityOther, fork: true, writeName: identityFork, writeID: identityOtherID}},
		{"A8", live(identityFork, identityForkID, identityStored(identityFork, 0, identityIssue), identityGitHubRead),
			forkSame(identityFork, "", identityFork, identityForkID)},
		{"A8 none recorded", live(identityFork, identityForkID, identityStored("", 0, ""), identityGitHubRead),
			forkSame(identityFork, "", identityFork, identityForkID)},
		{"A9", live(identityFork, identityForkID, identityStored(identityFork, 0, ""), identityEvent),
			forkSame(identityFork, "", identityFork, identityForkID)},
		{"A10", live(identityRenamed, identityForkID, identityStored(identityFork, 0, identityIssue), identityGitHubRead),
			forkSame(identityRenamed, "", identityRenamed, identityForkID)},
		{"A11", live(identityRenamed, identityForkID, identityStored(identityFork, 0, identityIssue), identityEvent),
			forkSame(identityRenamed, "", identityRenamed, identityForkID)},
		{"A13", live(identityFork, 0, identityStored(identityFork, identityForkID, identityIssue), identityEvent),
			forkSame(identityFork, identityIssue, identityFork, identityForkID)},
		{"A13 other case", live("Acme/Widgets", 0, identityStored(identityFork, identityForkID, identityIssue), identityEvent),
			forkSame("Acme/Widgets", identityIssue, "Acme/Widgets", identityForkID)},
		{"A14", live(identityFork, 0, identityStored(identityFork, identityForkID, ""), identityEvent),
			forkSame(identityFork, "", identityFork, identityForkID)},
		{"A16", live(identityRenamed, 0, identityStored(identityFork, identityForkID, identityIssue), identityEvent),
			identityWant{answer: identityUnknown, fork: true, writeName: identityFork, writeID: identityForkID}},
		{"A17", live(identityFork, 0, identityStored(identityFork, 0, identityIssue), identityEvent),
			forkSame(identityFork, "", identityFork, 0)},
		{"A17 none recorded", live(identityFork, 0, identityStored("", 0, ""), identityEvent),
			forkSame(identityFork, "", identityFork, 0)},
		{"A18", live(identityFork, 0, identityStored("", 0, ""), identityEvent),
			forkSame(identityFork, "", identityFork, 0)},
		{"A20", live(identityRenamed, 0, identityStored(identityFork, 0, identityIssue), identityEvent),
			identityWant{answer: identityUnknown, fork: true, writeName: identityFork}},
		{"A21", live("", 0, identityStored(identityRenamed, identityForkID, identityIssue), identityGitHubRead),
			forkSame(identityRenamed, identityIssue, identityRenamed, identityForkID)},
		{"A22", live("", 0, identityStored(identityFork, identityForkID, ""), identityEvent),
			forkSame(identityFork, "", identityFork, identityForkID)},
		{"A24", live("", 0, identityStored(identityFork, 0, identityIssue), identityGitHubRead),
			forkSame(identityFork, "", identityFork, 0)},
		{"A25", live("", 0, identityStored(identityFork, 0, ""), identityEvent),
			forkSame(identityFork, "", identityFork, 0)},
		{"A26", live("", 0, identityStored("", 0, identityIssue), identityGitHubRead),
			identityWant{answer: identityOther, fork: true}},
		{"A27", live("", 0, identityStored("", 0, identityIssue), identityEvent),
			identityWant{answer: identityUnknown, fork: true}},
		{"A28", live(identityParent, identityBaseID, identityStored(identityParent, identityBaseID, identityIssue), identityGitHubRead),
			baseSame(identityBaseID)},
		{"A29", live(identityParent, identityBaseID, identityStored(identityParent, identityBaseID, identityIssue), identityEvent),
			baseSame(identityBaseID)},
		{"A30", live(identityParent, identityBaseID, identityStored(identityParent, identityOtherID, identityIssue), identityGitHubRead),
			baseSame(identityBaseID)},
		{"A31", live(identityParent, 0, identityStored(identityParent, identityBaseID, identityIssue), identityEvent),
			baseSame(identityBaseID)},
		{"A32 id present", live(identityParent, identityBaseID, identityStored("", 0, ""), identityEvent), baseSame(identityBaseID)},
		{"A32 id absent", live("Upstream/Widgets", 0, identityStored("", 0, ""), identityEvent), baseSame(0)},
		{"A28 after a base rename", identityIn{rowKey: "acme/gadgets", pullRepo: "acme/gizmos", headName: "acme/gizmos", headID: identityBaseID,
			stored: identityStored("acme/gadgets", identityBaseID, identityIssue), source: identityGitHubRead},
			identityWant{answer: identitySame, heldName: "acme/gadgets", writeName: "acme/gadgets", writeID: identityBaseID}},
	}
	for _, row := range rows {
		row.want.check(t, row.row, headIdentity(row.in))
	}

	stored := func(row string, deliveryRepo string, attributionHeadRepo *string, head storedHead, want identityWant) {
		t.Helper()
		in, judged := storedPassIdentity(deliveryRepo, attributionHeadRepo, head)
		if !judged {
			t.Errorf("%s: the stored pass judges nothing, want headIdentity's answer", row)
			return
		}
		if in.source != identityStoredPass || in.headID != 0 || in.rowKey != deliveryRepo || in.pullRepo != deliveryRepo {
			t.Errorf("%s: the stored pass's inputs are %+v, want source storedPass, no id, row key and pull repository %s", row, in, deliveryRepo)
		}
		want.check(t, row, headIdentity(in))
	}
	named := func(name string) *string { return &name }
	stored("S1", identityParent, named(identityFork), identityStored(identityFork, identityForkID, identityIssue),
		forkSame(identityFork, identityIssue, identityFork, identityForkID))
	stored("S2", identityParent, named(identityFork), identityStored(identityFork, identityForkID, ""),
		forkSame(identityFork, "", identityFork, identityForkID))
	stored("S3", identityParent, named(identityFork), identityStored(identityFork, 0, identityIssue), forkSame(identityFork, "", identityFork, 0))
	stored("S3 no head row", identityParent, named(identityFork), storedHead{}, forkSame(identityFork, "", identityFork, 0))
	stored("S4", identityParent, named(identityFork), identityStored("", 0, ""), forkSame(identityFork, "", identityFork, 0))
	stored("S5", identityParent, named(identityRenamed), identityStored(identityFork, identityForkID, identityIssue),
		identityWant{answer: identityUnknown, fork: true, writeName: identityFork, writeID: identityForkID})
	stored("S5 no id", identityParent, named(identityRenamed), identityStored(identityFork, 0, identityIssue),
		identityWant{answer: identityUnknown, fork: true, writeName: identityFork})
	stored("S6", identityParent, named(""), identityStored(identityFork, identityForkID, identityIssue),
		forkSame(identityFork, identityIssue, identityFork, identityForkID))
	stored("S7", identityParent, named(""), identityStored(identityFork, 0, identityIssue), forkSame(identityFork, "", identityFork, 0))
	stored("S8", identityParent, named(""), identityStored("", 0, identityIssue), identityWant{answer: identityOther, fork: true})
	stored("S9", identityParent, named(identityParent), identityStored(identityParent, identityBaseID, identityIssue), baseSame(identityBaseID))
	stored("S9 none recorded", identityParent, named(identityParent), identityStored("", 0, ""), baseSame(0))
	stored("S11", identityParent, named(identityParent), identityStored(identityFork, identityForkID, identityIssue),
		forkSame(identityFork, identityIssue, identityFork, identityForkID))
	stored("S11 no id", identityParent, named(identityParent), identityStored(identityFork, 0, identityIssue),
		forkSame(identityFork, "", identityFork, 0))
	if in, judged := storedPassIdentity(identityParent, nil, identityStored(identityFork, identityForkID, identityIssue)); judged {
		t.Errorf("S10: a delivery row with no attribution_head_repo is judged with %+v, want no call: the backfill reads it first", in)
	}

	agree := func(string, string) bool { return true }
	rejudgeUncredited := func(heldName, keptIssue string) bool {
		return heldName == identityFork && keptIssue == ""
	}
	recheck := func(row string, in identityIn, locked storedHead, judged func(string, string) bool, want recheckOutcome, wantWrite identityWant) {
		t.Helper()
		first := headIdentity(in)
		again := in
		again.stored = locked
		second := headIdentity(again)
		if got := identityRecheck(first, second, in.stored, locked, judged); got != want {
			t.Errorf("%s: the recheck decides %v, want %v (first %+v, second %+v)", row, got, want, first, second)
		}
		if want != recheckOvertaken {
			wantWrite.check(t, row+" second call", second)
		}
	}
	recheck("A5a", live(identityFork, identityForkID, identityStored(identityFork, identityForkID, ""), identityGitHubRead),
		identityStored(identityFork, identityForkID, identityIssue), agree, recheckAgrees,
		forkSame(identityFork, identityIssue, identityFork, identityForkID))
	recheck("A5b", live(identityFork, identityForkID, identityStored(identityFork, identityForkID, identityIssue), identityGitHubRead),
		identityStored(identityFork, identityOtherID, identityIssue), agree, recheckOvertaken, identityWant{})
	recheck("A5b judged again to another issue", live(identityFork, identityForkID, identityStored(identityFork, identityForkID, identityIssue), identityGitHubRead),
		identityStored(identityFork, identityForkID, identityMoved), func(string, string) bool { return false }, recheckOvertaken, identityWant{})
	recheck("A6 changed, still another id", live(identityFork, identityForkID, identityStored(identityFork, identityOtherID, identityIssue), identityGitHubRead),
		identityStored(identityFork, 7777, ""), agree, recheckAgrees,
		identityWant{answer: identityOther, fork: true, writeName: identityFork, writeID: 7777})
	recheck("A7", live(identityFork, identityForkID, identityStored(identityFork, identityOtherID, identityIssue), identityGitHubRead),
		identityStored(identityFork, identityForkID, identityIssue), agree, recheckOvertaken, identityWant{})
	recheck("A12a", live(identityFork, identityForkID, identityStored(identityFork, 0, ""), identityGitHubRead),
		identityStored(identityFork, identityForkID, ""), rejudgeUncredited, recheckAgrees, forkSame(identityFork, "", identityFork, identityForkID))
	recheck("A12b", live(identityFork, identityForkID, identityStored(identityFork, 0, ""), identityGitHubRead),
		identityStored(identityFork, identityOtherID, ""), agree, recheckOvertaken, identityWant{})
	recheck("A12b rejudgement finds the locked row keeps an issue", live(identityFork, identityForkID, identityStored(identityFork, 0, ""), identityGitHubRead),
		identityStored(identityFork, identityForkID, identityIssue), rejudgeUncredited, recheckOvertaken, identityWant{})
	recheck("A15a", live(identityFork, 0, identityStored(identityFork, identityForkID, identityIssue), identityEvent),
		identityStored(identityFork, identityForkID, identityMoved), agree, recheckAgrees,
		forkSame(identityFork, identityMoved, identityFork, identityForkID))
	recheck("A15b", live(identityFork, 0, identityStored(identityFork, identityForkID, identityIssue), identityEvent),
		identityStored(identityRenamed, identityForkID, identityIssue), agree, recheckOvertaken, identityWant{})
	recheck("A19a", live(identityFork, 0, identityStored("", 0, ""), identityEvent),
		identityStored(identityFork, identityForkID, ""), agree, recheckAgrees, forkSame(identityFork, "", identityFork, identityForkID))
	recheck("A19b", live(identityFork, 0, identityStored("", 0, ""), identityEvent),
		identityStored(identityRenamed, 0, ""), agree, recheckOvertaken, identityWant{})
	recheck("A23a", live("", 0, identityStored(identityRenamed, identityForkID, identityIssue), identityGitHubRead),
		identityStored(identityRenamed, identityForkID, identityMoved), agree, recheckAgrees,
		forkSame(identityRenamed, identityMoved, identityRenamed, identityForkID))
	recheck("A23b", live("", 0, identityStored(identityRenamed, identityForkID, identityIssue), identityGitHubRead),
		identityStored("", 0, ""), agree, recheckOvertaken, identityWant{})
	recheck("A34a", live("", 0, identityStored(identityFork, 0, ""), identityGitHubRead),
		identityStored(identityFork, identityForkID, ""), agree, recheckAgrees, forkSame(identityFork, "", identityFork, identityForkID))
	recheck("A34b", live("", 0, identityStored(identityFork, 0, ""), identityGitHubRead),
		identityStored("", 0, ""), agree, recheckOvertaken, identityWant{})
	recheck("A33", live(identityParent, identityBaseID, identityStored(identityParent, identityBaseID, identityIssue), identityGitHubRead),
		identityStored(identityParent, 5555, identityMoved), agree, recheckAgrees, baseSame(identityBaseID))
	recheck("A33 no id", live(identityParent, 0, identityStored(identityParent, identityBaseID, identityIssue), identityEvent),
		identityStored(identityParent, 5555, identityMoved), agree, recheckAgrees, baseSame(5555))
	recheck("same row", live(identityFork, identityForkID, identityStored(identityFork, identityForkID, identityIssue), identityGitHubRead),
		identityStored(identityFork, identityForkID, identityIssue), agree, recheckSameRow, forkSame(identityFork, identityIssue, identityFork, identityForkID))
	recheck("same row judged again to another issue", live(identityFork, identityForkID, identityStored(identityFork, identityForkID, identityIssue), identityGitHubRead),
		identityStored(identityFork, identityForkID, identityIssue), func(string, string) bool { return false }, recheckOvertaken, identityWant{})
}

func TestAHeadNamesEitherRepository(t *testing.T) {
	t.Parallel()
	parent := AttributedHead{Repo: "acme-upstream/widgets", HeadRepo: "acme/widgets", Number: 70, HeadSHA: "h1"}
	own := AttributedHead{Repo: "acme/widgets", HeadRepo: "acme/widgets", Number: 5, HeadSHA: "h1"}
	for _, tc := range []struct {
		head AttributedHead
		repo string
		want bool
	}{
		{parent, "acme-upstream/widgets", true}, {parent, "ACME/Widgets", true}, {parent, "acme/third", false}, {parent, "", false},
		{own, "acme/widgets", true}, {own, "acme-upstream/widgets", false},
	} {
		if got := tc.head.Names(tc.repo); got != tc.want {
			t.Errorf("%+v.Names(%q) = %v, want %v", tc.head, tc.repo, got, tc.want)
		}
		if got := tc.head.Newest().Names(tc.repo); got != tc.want {
			t.Errorf("%+v.Newest().Names(%q) = %v, want %v", tc.head, tc.repo, got, tc.want)
		}
	}
	if newest := parent.Newest(); newest.Repo != parent.Repo || newest.HeadRepo != parent.HeadRepo || newest.Number != 70 || newest.HeadSHA != "h1" {
		t.Errorf("%+v.Newest() = %+v, want both repositories, the number and the commit", parent, newest)
	}
	if scoped := parent.Newest().ScopedRepo("acme/widgets"); scoped != "acme/widgets" {
		t.Errorf("ScopedRepo(acme/widgets) = %q, want the head's own spelling", scoped)
	}
	if scoped := parent.Newest().ScopedRepo("acme/third"); scoped != "acme/third" {
		t.Errorf("ScopedRepo(acme/third) = %q, want the scope itself", scoped)
	}
}

func TestTheCIRecordOfAHeadIsThePullRequestsWhereItHoldsAFact(t *testing.T) {
	t.Parallel()
	own := NewestHead{Repo: "acme/widgets", HeadRepo: "acme/widgets", Number: 5, HeadSHA: "h1"}
	parent := NewestHead{Repo: "acme-upstream/widgets", HeadRepo: "acme/widgets", Number: 70, HeadSHA: "h1"}
	calls := 0
	if got := own.CIRecordRepo(func(string) (bool, error) { calls++; return false, nil }); got != own.Repo || calls != 0 {
		t.Errorf("a head of its own repository reads %q after %d fact reads, want %q and none", got, calls, own.Repo)
	}
	for _, tc := range []struct {
		name string
		fact bool
		err  error
		want string
	}{
		{"a fact of the pull request's repository", true, nil, parent.Repo},
		{"a failed read of it", false, errors.New("read failed"), parent.Repo},
		{"no fact of it", false, nil, parent.HeadRepo},
	} {
		var asked []string
		got := parent.CIRecordRepo(func(repo string) (bool, error) { asked = append(asked, repo); return tc.fact, tc.err })
		if got != tc.want || fmt.Sprint(asked) != "["+parent.Repo+"]" {
			t.Errorf("%s: CIRecordRepo = %q after asking %v, want %q after asking [%s]", tc.name, got, asked, tc.want, parent.Repo)
		}
	}
}

func TestCIHeadForChoosesAnApplyingCurrentHeadOfTheLowestNumber(t *testing.T) {
	t.Parallel()
	head := func(repo, headRepo string, number int) NewestHead {
		return NewestHead{Repo: repo, HeadRepo: headRepo, Number: number, HeadSHA: "h1"}
	}
	fork5 := head("acme/widgets", "acme/widgets", 5)
	parent70 := head("acme-upstream/widgets", "acme/widgets", 70)
	third3 := head("acme/third", "acme/third", 3)
	all := func(NewestHead) bool { return true }
	for _, tc := range []struct {
		name             string
		heads            []NewestHead
		scope            string
		applies, current func(NewestHead) bool
		want             string
	}{
		{"the lowest number", []NewestHead{parent70, fork5}, "", all, all, "acme/widgets#5"},
		{"an applying head before a lower one it does not apply to", []NewestHead{fork5, parent70}, "", func(h NewestHead) bool { return h.Number == 70 }, all, "acme-upstream/widgets#70"},
		{"a head in the scope before a lower one out of it", []NewestHead{third3, parent70}, "acme-upstream/widgets", all, all, "acme-upstream/widgets#70"},
		{"a fork scope names the parent's pull request by its head", []NewestHead{third3, parent70}, "acme/widgets", all, all, "acme-upstream/widgets#70"},
		{"a current head before a lower former one", []NewestHead{fork5, parent70}, "", all, func(h NewestHead) bool { return h.Number == 70 }, "acme-upstream/widgets#70"},
		{"ties by repository in byte order", []NewestHead{head("b/x", "b/x", 5), head("a/x", "a/x", 5)}, "", all, all, "a/x#5"},
		{"none applying", []NewestHead{fork5, parent70}, "", func(NewestHead) bool { return false }, all, ""},
		{"none in scope", []NewestHead{fork5}, "acme/third", all, all, ""},
	} {
		got, found := CIHeadFor(tc.heads, tc.scope, tc.applies, tc.current)
		answer := ""
		if found {
			answer = fmt.Sprintf("%s#%d", got.Repo, got.Number)
		}
		if answer != tc.want {
			t.Errorf("%s: CIHeadFor = %q, want %q", tc.name, answer, tc.want)
		}
	}
}
