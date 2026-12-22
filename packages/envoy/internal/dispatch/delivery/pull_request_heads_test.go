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
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// seedHeadIssue records one issue the attribution can name, in the project that owns
// acme/widgets (seedDeliveryProject): a head row is attributed only to an issue that resolves
// to the pull request's own repository (headAttribution), so an issue of no repository is
// attributed to nobody. The key is HEAD-<n>, which is what a failure names; the number is n in
// this fixture's band of the shared project.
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

// gadgetsRepo is the repository project GDGT owns, a second repository beside deliveryRepo.
const gadgetsRepo = "acme/gadgets"

// seedGadgetsIssue writes project GDGT with gadgetsRepo as its default and writes GDGT-<number>:
// an issue that resolves to the second repository a two-key title needs, since every issue of
// deliveryProject resolves to acme/widgets.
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

// storedHead is one stored row as a test reads it: the shape every writer fills in
// (PullRequestHead), plus the attribution_rule column, which is no field of it —
// UpsertPullRequestHead binds AttributionRuleVersion itself, so only the row says which rule
// judged it.
type storedHead struct {
	PullRequestHead
	attributionRule int
}

// stampLegacyAttributionRule sets a stored row's attribution_rule to 0, the rule a row written
// before that column has: the rule that took the first candidate outright, whatever repository
// its issue resolved to. No writer stamps it, so a test that needs such a row writes it with
// this one update (UpsertPullRequestHead).
func stampLegacyAttributionRule(t *testing.T, ctx context.Context, pool *store.Pool, repo string, number int) {
	t.Helper()
	if _, err := pool.Exec(ctx, `
		update pull_request_heads set attribution_rule = 0 where repo = $1 and number = $2
	`, repo, number); err != nil {
		t.Fatalf("make %s#%d a row of the rule before this one: %v", repo, number, err)
	}
}

func readHead(t *testing.T, ctx context.Context, pool *store.Pool, repo string, number int) storedHead {
	t.Helper()
	var head storedHead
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

// The reconcile reads an open pull request's row only while no read has decided it: a row a write
// left unread is read once, at the next pass, which writes the head GitHub reports with the issue
// the attribution picks and stamps the row. Later passes do not read it again, however long ago
// that read was, while nothing touches the row: GitHub's `pull_request` events carry each change
// of the pull request. A write that leaves the row unread (UpsertPullRequestHead) puts it in the
// next pass's batch, for one read. A pull request its head branch already attributes costs no
// commits read: the commit messages are the last of the five sources, and the event path skips
// them in the same case.
//
// The negative control is the open arm that read every open row again once its read was 4.5
// minutes old: #43, read an hour ago, is then read at the first pass.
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
	// The moment of the rows' stamps and of every pass below, read once.
	now := time.Now()
	reconcile := NewReconcile(pool, fake.newTestClient(), nil, NewAttributor())
	pass := func(after string) {
		t.Helper()
		if err := reconcile.reconcilePullRequestHeads(ctx, now); err != nil {
			t.Fatalf("reconcile the pull request heads %s: %v", after, err)
		}
	}
	readsOf := func() (int32, int32) { return reads[0].Load(), reads[1].Load() }

	// #42 stands at an older head that no read has reached, as an event's incomplete write leaves
	// it. #43 was read an hour ago, at GitHub's update time of the pull request then.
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

	// Nothing touches either row, so no pass reads either again.
	pass("a second time")
	pass("a third time")
	if first, second := readsOf(); first != 1 || second != 0 {
		t.Fatalf("after three passes #42 was read %d times and #43 %d times, want 1 and 0: a read row is not read again while nothing touches it", first, second)
	}

	// A push whose envelope named no head repository moves #43 with an incomplete write, which
	// leaves the row unread: the next pass reads it once, and the pass after that not again.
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

// An issue write that adds or removes a link to a pull request's URL leaves that pull request's
// open or merged row unread (Attributor.LeaveLinkedHeadsUnread): the link is the first source of
// the pull request's attribution, and no GitHub event reports it, so the next pass reads the row
// once and credits the issue that now links it. A link is matched as the attribution matches it,
// without case. A link that is no pull request's own URL, a closed row, which no pass reads, and a
// row no link names are left as they are.
//
// The negative control is the same link with no such write: the row stays read, no pass offers
// it, and the issue that links it never holds its head.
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
		mustEncode(t, w, headCommitJSON(head))
	})

	// The moment of the rows' read an hour back and of both passes below, read once.
	now := time.Now()
	read := now.Add(-time.Hour)
	eventAt := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	for number, state := range map[int]string{77: "open", 78: "merged", 79: "closed", 80: "open"} {
		if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
			Repo: "acme/widgets", Number: number, HeadSHA: head, HeadRef: "topic", BaseRef: "main", State: state,
			AttributionSource: string(sourceNone), AttributionComplete: true, Title: "the work",
			URL: url(number), EventAt: &eventAt, CheckedAt: &read,
		}); err != nil {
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

// The read-through stores every pull request GitHub names for one commit, each attributed as the
// stored pull requests are.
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
	// Nothing in #8's title, body or branch names an issue, so the read-through reads its commit
	// messages, the fifth source; they name none either.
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
	// Only a head of a pull request attributed to the issue answers for it.
	attributed, err := NewAttributor().HeadAttributedTo(ctx, pool, "HEAD-2", "5555555555555555555555555555555555555555")
	if err != nil || !attributed {
		t.Fatalf("HeadAttributedTo(HEAD-2) = %v, %v; want true", attributed, err)
	}
	other, err := NewAttributor().HeadAttributedTo(ctx, pool, "HEAD-1", "5555555555555555555555555555555555555555")
	if err != nil || other {
		t.Fatalf("HeadAttributedTo(HEAD-1) = %v, %v; want false", other, err)
	}
}

func TestReadThroughCommitPullsPersistsDiscoveryFailure(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const repo, sha = "acme/widgets", "806d92a3a68f2b1754c34bc6d6b70dc05f58b83a"
	fake := newFakeGitHub(t)
	var healthy atomic.Bool
	fake.handle("GET /repos/acme/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
		if healthy.Load() {
			mustEncode(t, w, []any{})
			return
		}
		http.Error(w, "discovery unavailable", http.StatusBadGateway)
	})
	start := time.Now().UTC().Truncate(time.Microsecond)
	_, _, readErr := NewAttributor().ReadThroughCommitPulls(WithReadID(ctx, "post-failing-discovery"), pool, fake.newTestClient(), nil, repo, sha, start)
	if readErr == nil || !strings.Contains(readErr.Error(), "502") {
		t.Fatalf("expected a discovery error from GitHub's 502, got %v", readErr)
	}
	if err := SweepCommitPullReads(ctx, pool, start.Add(CommitPullHeldMost)); err != nil {
		t.Fatal(err)
	}
	got, found, err := ResultsCommitPullFailure(ctx, pool, "ACME/Widgets", sha)
	if err != nil || !found {
		t.Fatalf("the failed write left no durable discovery failure: %v", err)
	}
	if got.By != "post-failing-discovery" || !got.At.Equal(start) || got.Cause != readErr.Error() {
		t.Fatalf("stored failure = %+v, want request post-failing-discovery at %v with original error %q", got, start, readErr)
	}
	failures, err := ResultsCommitPullFailures(ctx, pool, []string{sha, strings.Repeat("1", 40)})
	if err != nil || len(failures) != 1 || failures[[2]string{repo, sha}] != got {
		t.Fatalf("batched failures = %+v, %v; want only %+v for %s at %s", failures, err, got, repo, sha)
	}

	healthy.Store(true)
	if _, _, err := NewAttributor().ReadThroughCommitPulls(WithReadID(ctx, "post-whole-discovery"), pool, fake.newTestClient(), nil, repo, sha, start.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	covered, err := ResultsAnsweredCommitPulls(ctx, pool, []string{sha}, start.Add(time.Hour))
	if _, ok := covered[[2]string{repo, sha}]; err != nil || !ok {
		t.Fatalf("newer whole write left no coverage: %v", err)
	}
	if got, found, err := ResultsCommitPullFailure(ctx, pool, repo, sha); err != nil || found {
		t.Fatalf("newer whole write left failure %+v, %t, %v", got, found, err)
	}
}

func TestReadThroughCommitPullsRejectsStaleOutcomes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		olderStatus int
		newerStatus int
	}{
		{"stale failure cannot replace coverage", http.StatusInternalServerError, http.StatusOK},
		{"stale whole write cannot clear failure", http.StatusOK, http.StatusInternalServerError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			const repo = "acme/widgets"
			sha := fmt.Sprintf("%040x", tc.olderStatus)
			fake := newFakeGitHub(t)
			var asks atomic.Int32
			olderAsked, letOlderGo := make(chan struct{}), make(chan struct{})
			release := sync.OnceFunc(func() { close(letOlderGo) })
			fake.handle("GET /repos/acme/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, r *http.Request) {
				status := tc.newerStatus
				if asks.Add(1) == 1 {
					close(olderAsked)
					select {
					case <-letOlderGo:
					case <-r.Context().Done():
						return
					}
					status = tc.olderStatus
				}
				if status != http.StatusOK {
					http.Error(w, http.StatusText(status), status)
					return
				}
				mustEncode(t, w, []any{})
			})
			client := fake.newTestClient()
			defer release()
			start := time.Now().UTC().Truncate(time.Microsecond)
			newerAt := start.Add(time.Microsecond)
			older := make(chan error, 1)
			go func() {
				_, _, err := NewAttributor().ReadThroughCommitPulls(WithReadID(ctx, "older-post"), pool, client, nil, repo, sha, start)
				older <- err
			}()
			testwait.Receive(t, "the older writer to send discovery", olderAsked)
			_, _, newerErr := NewAttributor().ReadThroughCommitPulls(WithReadID(ctx, "newer-post"), pool, client, nil, repo, sha, newerAt)
			release()
			olderErr := testwait.Receive(t, "the older writer to finish", older)
			if (newerErr != nil) != (tc.newerStatus != http.StatusOK) || (olderErr != nil) != (tc.olderStatus != http.StatusOK) {
				t.Fatalf("older error = %v, newer error = %v, want errors for HTTP statuses %d and %d", olderErr, newerErr, tc.olderStatus, tc.newerStatus)
			}
			got, found, err := ResultsCommitPullFailure(ctx, pool, repo, sha)
			if err != nil || found != (newerErr != nil) ||
				(found && (got.By != "newer-post" || !got.At.Equal(newerAt) || got.Cause != newerErr.Error())) {
				t.Fatalf("durable failure = %+v, %t, %v; want only the newer writer's outcome: %v", got, found, err, newerErr)
			}
			covered, err := ResultsAnsweredCommitPulls(ctx, pool, []string{sha}, newerAt)
			_, proved := covered[[2]string{repo, sha}]
			if err != nil || proved != (newerErr == nil) {
				t.Fatalf("coverage = %t, %v; want coverage only for the newer writer's success", proved, err)
			}
		})
	}
}

// HeadStoredAt compares the repository without case, and the two spellings meet here: a row the
// intake writes carries GitHub's own spelling of the repository, from the envelope's
// `full_name` (`Acme/Widgets`), while the results read passes the lowercase spelling an issue's
// repository is stored under (api/results_comparison.go, comparisonReader.repositoryOf).
// An exact comparison would answer "no row" for every repository whose owner writes their name
// with capitals, and the read would spend a GitHub call on each commit Dispatch already holds
// the pull request for. Another repository's row is still another repository's: the case is all
// that is forgiven.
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

	stored, err := HeadStoredAt(ctx, pool, "acme/widgets", sha, "", HeadAnswers{})
	if err != nil || len(stored) != 1 || stored[0].Number != 41 {
		t.Fatalf("HeadStoredAt(acme/widgets) = %+v, %v; want #41: the row is that repository's, spelt as GitHub spells it",
			stored, err)
	}
	elsewhere, err := HeadStoredAt(ctx, pool, "acme/gadgets", sha, "", HeadAnswers{})
	if err != nil || len(elsewhere) != 0 {
		t.Fatalf("HeadStoredAt(acme/gadgets) = %+v, %v; want none: another repository's commit is not this one's",
			elsewhere, err)
	}
}

// HeadsStoredAt answers, in one statement, for each commit it is given what HeadStoredAt answers
// for that commit: the open and merged rows stored there, each unattributed for the asking issue
// or not and with the stamp of the read that left it incomplete, over the stored rows as a
// writer's read reads them and with a request's answers laid on, as a read-only caller's read
// reads them. The fold histories are its cases: for each spelling of a repository a history names
// and each issue the fold asks about, every commit a step names a head at there.
func TestHeadsStoredAtAnswersAsHeadStoredAtForEachCommit(t *testing.T) {
	t.Parallel()
	var unattributed, laid atomic.Int32
	t.Cleanup(func() {
		if unattributed.Load() == 0 || laid.Load() == 0 {
			t.Errorf("the histories gave %d answers with a row unattributed for the issue and %d with a request's answers laid on, want some of each",
				unattributed.Load(), laid.Load())
		}
	})
	for _, history := range foldHistories() {
		t.Run(history.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx, answers := foldSetup(t, history.steps)
			recorder := &storetest.StatementRecorder{}
			traced := storetest.Traced(t, pool, recorder, nil)
			for _, read := range []struct {
				name    string
				answers HeadAnswers
			}{{"the stored rows", HeadAnswers{}}, {"the request's answers laid on the stored rows", answers}} {
				for _, issue := range []string{foldIssue, foldLinkingIssue} {
					for _, question := range foldStoredAtCommits(history.steps, "HeadsStoredAt", issue) {
						repo, shas := question.args[0], question.args[2:]
						before := len(recorder.Statements())
						heads, err := HeadsStoredAt(ctx, traced, repo, shas, issue, read.answers)
						if err != nil {
							t.Fatalf("%s, %s: %v", read.name, question, err)
						}
						if sent := len(recorder.Statements()) - before; sent != 1 {
							t.Errorf("%s, %s sent %d statements, want one for its %d commits", read.name, question, sent, len(shas))
						}
						for _, sha := range shas {
							each, err := HeadStoredAt(ctx, pool, repo, sha, issue, read.answers)
							if err != nil {
								t.Fatalf("%s, HeadStoredAt(%s, %s, %s): %v", read.name, repo, sha, issue, err)
							}
							if got, want := describeStoredHeads(heads[sha], issue), describeStoredHeads(each, issue); got != want {
								t.Errorf("%s, %s answers %.7s as\n\t%s\nwant HeadStoredAt's\n\t%s", read.name, question, sha, got, want)
							}
							if slices.ContainsFunc(each, func(head StoredHead) bool { return head.Unattributed }) {
								unattributed.Add(1)
							}
							if !read.answers.empty() {
								laid.Add(1)
							}
						}
					}
				}
			}
		})
	}
}

// Within one read a pull request's row is written once for each set of its facts: an answer with
// the facts the read last wrote for it, other than the read time the walk stamps, is no write
// and counts as written. An answer whose head, base, state, updated_at, attribution or
// completeness differs from the read's last write writes again, and so does one that returns to
// facts an earlier write held after another write changed them. Another read's memo writes the row
// again.
func TestAReadWritesEachHeadRowOnce(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 1)
	recorder := &storetest.StatementRecorder{}
	traced := storetest.Traced(t, pool, recorder, nil)
	at := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	answer := func(edit func(*PullRequestHead)) PullRequestHead {
		read := at
		head := PullRequestHead{
			Repo: "acme/widgets", Number: 61, HeadSHA: sha("1"), HeadRef: "legion/x", BaseRef: "main", State: "open",
			IssueKey: &issue, AttributionSource: string(sourceTitleBody), AttributionComplete: true,
			Title: issue + " the work", URL: "https://github.com/acme/widgets/pull/61", EventAt: &at, CheckedAt: &read,
		}
		if edit != nil {
			edit(&head)
		}
		return head
	}
	scope := &ReadScope{}
	for _, row := range []struct {
		name   string
		scope  *ReadScope
		answer PullRequestHead
		writes bool
	}{
		{"the first answer", scope, answer(nil), true},
		{"the same facts read a minute later", scope, answer(func(head *PullRequestHead) {
			later := at.Add(time.Minute)
			head.CheckedAt = &later
		}), false},
		{"another head", scope, answer(func(head *PullRequestHead) { head.HeadSHA = sha("2") }), true},
		{"another base", scope, answer(func(head *PullRequestHead) { head.BaseRef = "release" }), true},
		{"another state", scope, answer(func(head *PullRequestHead) { head.State = "closed" }), true},
		{"another updated_at", scope, answer(func(head *PullRequestHead) {
			later := at.Add(time.Second)
			head.EventAt = &later
		}), true},
		{"another attribution", scope, answer(func(head *PullRequestHead) {
			head.IssueKey, head.AttributionSource = nil, string(sourceNone)
		}), true},
		{"an incomplete attribution", scope, answer(func(head *PullRequestHead) {
			head.AttributionComplete, head.CheckedAt = false, nil
		}), true},
		{"the first answer again, after other writes", scope, answer(nil), true},
		{"the first answer in another read", &ReadScope{}, answer(nil), true},
	} {
		before := len(recorder.Statements())
		written, err := StoreCommitPulls(ctx, traced, nil, CommitPulls{Heads: []PullRequestHead{row.answer}}, row.scope)
		if err != nil {
			t.Fatalf("%s: %v", row.name, err)
		}
		upserts := 0
		for _, statement := range recorder.Statements()[before:] {
			if strings.Contains(statement, "insert into pull_request_heads as stored") {
				upserts++
			}
		}
		if want := map[bool]int{true: 1, false: 0}[row.writes]; upserts != want || written != 1 {
			t.Errorf("%s: %d upserts and %d rows counted written, want %d upserts and the row counted written", row.name, upserts, written, want)
		}
	}
}

// storedRowsRecorder records the SQL of every statement run on the pool it traces, as
// storetest.StatementRecorder does, and the pull request numbers each read of the stored rows a
// commit-pulls read's histories stand in from (storedHistoryKeysQuery) asked for.
type storedRowsRecorder struct {
	storetest.StatementRecorder
	mu    sync.Mutex
	asked [][]int32
}

func (r *storedRowsRecorder) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.HasSuffix(data.SQL, storedHistoryKeysQuery) {
		numbers, _ := data.Args[1].([]int32)
		r.mu.Lock()
		r.asked = append(r.asked, slices.Clone(numbers))
		r.mu.Unlock()
	}
	return r.StatementRecorder.TraceQueryStart(ctx, conn, data)
}

// takeAsked is the numbers each read of the stored rows asked for since the last take, in the
// order the reads started.
func (r *storedRowsRecorder) takeAsked() [][]int32 {
	r.mu.Lock()
	defer r.mu.Unlock()
	asked := r.asked
	r.asked = nil
	return asked
}

// describeStoredHistories is a read of the stored rows (storedHistoryKeys) in short, by number:
// each row's base branch, rule and proof, and the commit keys it holds with the head they were
// read at.
func describeStoredHistories(stored map[int]storedHistory) string {
	rows := make([]string, 0, len(stored))
	for _, number := range slices.Sorted(maps.Keys(stored)) {
		row := stored[number]
		keys := "no keys"
		if row.keys != nil {
			keys = fmt.Sprintf("keys %v %v at %.7s", row.keys.trailers, row.keys.mentions, row.keysHead)
		}
		rows = append(rows, fmt.Sprintf("#%d on %s by rule %d proven %t, %s", number, row.baseRef, row.rule, row.proven, keys))
	}
	return "[" + strings.Join(rows, "; ") + "]"
}

// payloadAt is GitHub's answer for a pull request at the commit head on the branch base, as
// storedHistory.keysFor reads it.
func payloadAt(head, base string) pullRequestPayload {
	var payload pullRequestPayload
	payload.Head.SHA, payload.Base.Ref = head, base
	return payload
}

// TestAReadReadsEachPullRequestsStoredRowOnce: within one read (ReadScope), the commit-pulls reads
// of its commits read the stored rows their pull requests' histories stand in from
// (storedHistoryKeys) once for each pull request, in one statement for those the read does not
// hold: a second commit naming the same pull requests sends none, and a third naming one more
// reads that one alone. A pull request no row is stored for is held as none, so a later commit
// naming it reads nothing. Each commit answers as a read with no scope, which reads every time,
// does. Another read reads them again.
//
// The negative control is storedHistoryKeys with no memo: every commit reads every pull request
// it names.
func TestAReadReadsEachPullRequestsStoredRowOnce(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 71)
	for _, step := range []foldStep{
		delivered(timed(historyRead(credited(head(71, sha("1")), issue), true), at(1), read(2))),
		delivered(timed(credited(head(72, sha("2")), issue), at(1), read(2))),
		delivered(timed(historyRead(credited(head(73, sha("3")), issue), true), at(1), read(2))),
	} {
		foldWrite(t, ctx, pool, step)
	}
	recorder := &storedRowsRecorder{}
	traced := storetest.Traced(t, pool, recorder, nil)
	scoped := WithReadScope(ctx, &ReadScope{})
	for _, row := range []struct {
		name    string
		ctx     context.Context
		numbers []int32
		asked   [][]int32
	}{
		{"the first commit", scoped, []int32{71, 72}, [][]int32{{71, 72}}},
		{"a second commit naming the same pull requests", scoped, []int32{72, 71}, nil},
		{"a third commit naming one more", scoped, []int32{71, 73, 72}, [][]int32{{73}}},
		{"a commit naming a pull request no row is stored for", scoped, []int32{74, 73}, [][]int32{{74}}},
		{"a later commit naming it again", scoped, []int32{74, 71}, nil},
		{"the first commit in another read", WithReadScope(ctx, &ReadScope{}), []int32{71, 72}, [][]int32{{71, 72}}},
	} {
		before := len(recorder.Statements())
		stored, err := storedHistoryKeys(row.ctx, traced, deliveryRepo, row.numbers, HeadAnswers{})
		if err != nil {
			t.Fatalf("%s: %v", row.name, err)
		}
		if sent, asked := len(recorder.Statements())-before, recorder.takeAsked(); sent != len(row.asked) || fmt.Sprint(asked) != fmt.Sprint(row.asked) {
			t.Errorf("%s sent %d statements, reading the stored rows of %v, want %d, reading %v", row.name, sent, asked, len(row.asked), row.asked)
		}
		want, err := storedHistoryKeys(ctx, pool, deliveryRepo, row.numbers, HeadAnswers{})
		if err != nil {
			t.Fatalf("%s, with no scope: %v", row.name, err)
		}
		if got, want := describeStoredHistories(stored), describeStoredHistories(want); got != want {
			t.Errorf("%s answered\n\t%s\nwant a read with no scope's\n\t%s", row.name, got, want)
		}
	}
}

// TestAReadReadsAgainTheStoredRowItsOwnWriteChanged: within one read (ReadScope), a write of a
// pull request's row made under the read's context drops what the read holds of that row
// (storedHistoryKeys), so the next commit's read reads the row once more, as the write left it, as
// a read with no scope does, and a later commit's read takes that from the memo: the keys a whole
// read of the stored head wrote stand in at that head, those of a whole read at a new head stand in
// at the new head, and those of one on a new base branch stand in on it. The stamp of a refresh
// GitHub refused (RefreshPullRequestHead, MarkPullRequestHeadChecked) writes the row too: it
// stamps a row an older rule judged with this build's rule, whose keys then stand in. Before each
// write no keys stand in there.
//
// The negative controls: a write that drops nothing, after which the next read answers the row as
// it stood before the write and no keys stand in; and no memo, under which the later read reads
// the row again.
func TestAReadReadsAgainTheStoredRowItsOwnWriteChanged(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	recorder := &storedRowsRecorder{}
	traced := storetest.Traced(t, pool, recorder, nil)
	issue := seedHeadIssue(t, ctx, pool, 81)
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/pulls/{number}", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"Not Found"}`)
	})
	client := fake.newTestClient()
	wholeRead := func(number int, commit string, event int) PullRequestHead {
		return timed(historyRead(credited(head(number, commit), issue), true), at(event), read(event+5))
	}
	storeAnswer := func(head PullRequestHead) func(context.Context, *ReadScope) error {
		return func(ctx context.Context, scope *ReadScope) error {
			_, err := StoreCommitPulls(ctx, pool, nil, CommitPulls{Heads: []PullRequestHead{head}}, scope)
			return err
		}
	}
	refresh := func(number int) func(context.Context, *ReadScope) error {
		return func(ctx context.Context, _ *ReadScope) error {
			if err := NewAttributor().RefreshPullRequestHead(ctx, pool, client, nil, nil, deliveryRepo, number, time.Now()); !PullRequestRefused(err) {
				return fmt.Errorf("the refresh answered %v, want GitHub's refusal", err)
			}
			return nil
		}
	}
	for _, row := range []struct {
		name   string
		stored PullRequestHead
		// older is whether the stored row is judged by the rule before this build's.
		older      bool
		write      func(context.Context, *ReadScope) error
		head, base string
	}{
		{name: "a whole read of the stored head", stored: timed(credited(head(81, sha("1")), issue), at(5), read(10)),
			write: storeAnswer(wholeRead(81, sha("1"), 6)), head: sha("1"), base: "main"},
		{name: "a whole read at a new head", stored: wholeRead(82, sha("1"), 5),
			write: storeAnswer(wholeRead(82, sha("2"), 6)), head: sha("2"), base: "main"},
		{name: "a whole read on a new base branch", stored: wholeRead(83, sha("1"), 5),
			write: storeAnswer(based(wholeRead(83, sha("1"), 6), "release")), head: sha("1"), base: "release"},
		{name: "a refresh GitHub refused of a row an older rule judged", stored: wholeRead(84, sha("1"), 5), older: true,
			write: refresh(84), head: sha("1"), base: "main"},
	} {
		foldWrite(t, ctx, pool, delivered(row.stored))
		if row.older {
			if _, err := pool.Exec(ctx, `update pull_request_heads set attribution_rule = $3 where repo = $1 and number = $2`,
				deliveryRepo, row.stored.Number, AttributionRuleVersion-1); err != nil {
				t.Fatalf("%s: judge the row by the rule before this one: %v", row.name, err)
			}
		}
		scope := &ReadScope{}
		scoped := WithReadScope(ctx, scope)
		number, payload := row.stored.Number, payloadAt(row.head, row.base)
		numbers := []int32{int32(number)}
		before, err := storedHistoryKeys(scoped, traced, deliveryRepo, numbers, HeadAnswers{})
		if err != nil {
			t.Fatalf("%s: the read before the write: %v", row.name, err)
		}
		if keys := before[number].keysFor(payload); keys != nil {
			t.Fatalf("setup: %s: before the write keys stand in at %.7s on %s: %v", row.name, row.head, row.base, *keys)
		}
		if err := row.write(scoped, scope); err != nil {
			t.Fatalf("%s: %v", row.name, err)
		}
		recorder.takeAsked()
		after, err := storedHistoryKeys(scoped, traced, deliveryRepo, numbers, HeadAnswers{})
		if err != nil {
			t.Fatalf("%s: the read after the write: %v", row.name, err)
		}
		if asked, want := recorder.takeAsked(), [][]int32{numbers}; fmt.Sprint(asked) != fmt.Sprint(want) {
			t.Errorf("%s: the read after the write read the stored rows of %v, want %v", row.name, asked, want)
		}
		want, err := storedHistoryKeys(ctx, pool, deliveryRepo, numbers, HeadAnswers{})
		if err != nil {
			t.Fatalf("%s: the read with no scope: %v", row.name, err)
		}
		if got, want := describeStoredHistories(after), describeStoredHistories(want); got != want {
			t.Errorf("%s: the read after the write answered\n\t%s\nwant the row as the write left it\n\t%s", row.name, got, want)
		}
		if after[number].keysFor(payload) == nil {
			t.Errorf("%s: after the write no keys stand in at %.7s on %s", row.name, row.head, row.base)
		}
		later, err := storedHistoryKeys(scoped, traced, deliveryRepo, numbers, HeadAnswers{})
		if err != nil {
			t.Fatalf("%s: a later read: %v", row.name, err)
		}
		if asked := recorder.takeAsked(); len(asked) != 0 {
			t.Errorf("%s: a later read read the stored rows of %v, want none: the read holds the row it read after the write", row.name, asked)
		}
		if got, want := describeStoredHistories(later), describeStoredHistories(after); got != want {
			t.Errorf("%s: a later read answered\n\t%s\nwant the read after the write's\n\t%s", row.name, got, want)
		}
	}
}

// holdStoredRowsRead counts the reads of the stored rows (storedHistoryKeysQuery) on the pool it
// traces, and holds the first once it has read its rows: it closes reached, and the read returns
// only once release is closed or its context ends.
type holdStoredRowsRead struct {
	reads            atomic.Int32
	held             atomic.Bool
	reached, release chan struct{}
}

// heldStoredRowsRead marks the context of the read holdStoredRowsRead holds.
type heldStoredRowsRead struct{}

func (h *holdStoredRowsRead) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !strings.HasSuffix(data.SQL, storedHistoryKeysQuery) {
		return ctx
	}
	h.reads.Add(1)
	if h.held.CompareAndSwap(false, true) {
		return context.WithValue(ctx, heldStoredRowsRead{}, true)
	}
	return ctx
}

func (h *holdStoredRowsRead) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if ctx.Value(heldStoredRowsRead{}) == nil {
		return
	}
	close(h.reached)
	select {
	case <-h.release:
	case <-ctx.Done():
	}
}

// TestAReadUnderWayWhenItsRowIsWrittenKeepsNothing: a read of a pull request's stored row
// (storedHistoryKeys) that read the row before a write made under the same read's context, and
// ends after it, answers the row it read and keeps none of it in the read's memo (ReadScope): the
// next commit's read reads the row as the write left it, which a later commit's read takes from
// the memo.
//
// The negative controls: a memo that keeps each read it made, whatever was written while it was
// under way, after which the next read answers the row as it stood before the write, whose keys
// stand in at the old head and none at the new one; and no memo, under which the later read reads
// the row again.
func TestAReadUnderWayWhenItsRowIsWrittenKeepsNothing(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 91)
	foldWrite(t, ctx, pool, delivered(timed(historyRead(credited(head(91, sha("1")), issue), true), at(5), read(10))))
	hold := &holdStoredRowsRead{reached: make(chan struct{}), release: make(chan struct{})}
	traced := storetest.Traced(t, pool, hold, nil)
	scope := &ReadScope{}
	scoped := WithReadScope(ctx, scope)
	answered := make(chan map[int]storedHistory, 1)
	go func() {
		stored, err := storedHistoryKeys(scoped, traced, deliveryRepo, []int32{91}, HeadAnswers{})
		if err != nil {
			t.Errorf("the read under way: %v", err)
		}
		answered <- stored
	}()
	testwait.Receive(t, "the read under way to read the row", hold.reached)
	moved := timed(historyRead(credited(head(91, sha("2")), issue), true), at(6), read(11))
	if _, err := StoreCommitPulls(scoped, pool, nil, CommitPulls{Heads: []PullRequestHead{moved}}, scope); err != nil {
		t.Fatalf("write the row at a new head: %v", err)
	}
	close(hold.release)
	if testwait.Receive(t, "the read under way to end", answered)[91].keysFor(payloadAt(sha("1"), "main")) == nil {
		t.Error("the read under way answered no keys at the old head, want the row as it read it")
	}
	stored, err := storedHistoryKeys(scoped, traced, deliveryRepo, []int32{91}, HeadAnswers{})
	if err != nil {
		t.Fatalf("the next read: %v", err)
	}
	want, err := storedHistoryKeys(ctx, pool, deliveryRepo, []int32{91}, HeadAnswers{})
	if err != nil {
		t.Fatalf("the read with no scope: %v", err)
	}
	if got, want := describeStoredHistories(stored), describeStoredHistories(want); got != want {
		t.Errorf("the next read answered\n\t%s\nwant the row as the write left it\n\t%s", got, want)
	}
	if stored[91].keysFor(payloadAt(sha("2"), "main")) == nil {
		t.Error("after the write no keys stand in at the new head")
	}
	reads := hold.reads.Load()
	later, err := storedHistoryKeys(scoped, traced, deliveryRepo, []int32{91}, HeadAnswers{})
	if err != nil {
		t.Fatalf("a later read: %v", err)
	}
	if sent := hold.reads.Load() - reads; sent != 0 {
		t.Errorf("a later read read the stored rows %d times, want none: the read holds the row it read after the write", sent)
	}
	if got, want := describeStoredHistories(later), describeStoredHistories(stored); got != want {
		t.Errorf("a later read answered\n\t%s\nwant the next read's\n\t%s", got, want)
	}
}

// A link names a pull request only where its owner and its name are GitHub's own characters, by
// the patterns refs reads every name with (refs.GitHubOwnerPattern, refs.GitHubNamePattern) — an
// owner of a letter or digit and then letters, digits, `-` and `_`, as a managed user's login
// (`mona-cat_octo`) is, and a name of those and `.` — and the name is not `.` or `..`. The reads
// build `/repos/{owner}/{repo}/...` from the two parts and url.PathEscape keeps a dot, so
// `https://github.com/../x/pull/1` would send the installation read to `/repos/../x/installation`.
// Such a URL stays a link of the issue and names no pull request, and neither does one whose
// owner or name holds a character GitHub's never do, nor one whose owner starts with `-`; a name
// with a dot inside it, as `tools.js` and `.github` are, is GitHub's own and names one.
//
// The negative control is the owner pattern as it was written here, letters, digits and `-`,
// which drops the two links whose owner holds an `_` and names `-linkcheck/tools#13`.
func TestALinkNamesAPullRequestOnlyOfARepositoryGitHubCanName(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 80)
	// deliveryTestPool clears only the delivery tables, so the links an earlier run wrote go
	// first.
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

// A link's scheme and host are case-insensitive, but its path must be the pull request's own
// path. The results read must find the stored head through the real linked-pulls SQL parser.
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
			heads, err := a.HeadsAttributedTo(ctx, pool, issue, HeadAnswers{})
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

// Two repositories can have the same pull request number, commit and observation times.
// A stale attribution of the linked row must still be deduplicated across the two arms.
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
		heads, err := NewAttributor().HeadsAttributedTo(ctx, pool, issue, HeadAnswers{})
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
	if _, err := pool.Exec(ctx, `update pull_request_heads set issue_key = $1, attribution_whole_read_at = clock_timestamp()
		where repo = 'acme/gadgets' and number = $2`, issue, number); err != nil {
		t.Fatal(err)
	}
	assertHeads()
	// More tied repositories make the outer sort exercise a tie rather than inherit the inner
	// DISTINCT ON sort's order by chance.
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
	heads, err := NewAttributor().HeadsAttributedTo(ctx, pool, issue, HeadAnswers{})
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

// NewestPullRequestHead answers the head of an issue's open pull request of the highest number,
// and only where none is open the head of its merged pull request of the highest number. An open
// pull request of a lower number wins over a merged one of a higher, a closed-unmerged pull
// request is no head whatever its number, another issue's pull request answers for nothing, and
// an issue holding no pull request has no head.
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
	if head, found := newest(issue); !found || head != (NewestHead{Repo: "acme/widgets", Number: 909, HeadSHA: newerMerged}) {
		t.Fatalf("NewestPullRequestHead(%s) with no open pull request = %+v, %v; want the merged #909 at %s",
			issue, head, found, newerMerged)
	}

	writeHead(903, olderOpen, "open", issue)
	writeHead(907, newerOpen, "open", issue)
	if head, found := newest(issue); !found || head != (NewestHead{Repo: "acme/widgets", Number: 907, HeadSHA: newerOpen}) {
		t.Fatalf("NewestPullRequestHead(%s) = %+v, %v; want the open #907 at %s over the merged #909 and the closed #912",
			issue, head, found, newerOpen)
	}
	if head, found := newest(other); !found || head.Number != 920 {
		t.Fatalf("NewestPullRequestHead(%s) = %+v, %v; want its own open #920", other, head, found)
	}
}

// A pull request's title, body and branch are text any account that can open one writes, and an
// attributed head row is what a `before_merge` result's commit stands at, so an issue that
// resolves to another repository attributes nothing: the row is still written, with no issue.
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

// A title that names another repository's issue before this repository's own does not cost the
// pull request its attribution: the attribution takes the first held candidate of the first
// source that names an issue (attributionCandidates, attributionHeld), and both keys are in the
// title, one source, so the other repository's issue is passed over and the one that belongs here
// is kept. An attributed head is exactly the basis a `before_merge` result at that head stands at
// (HeadAttributedTo, the question api/results_comparison.go asks). Both writers of the row answer
// for it: the `pull_request` envelope and the read-through a recorded result makes.
func TestAPullRequestTitledAfterAnotherRepositorysIssueKeepsItsOwn(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	foreign := seedHeadIssue(t, ctx, pool, 4)
	own := seedGadgetsIssue(t, ctx, pool, 4)

	const sha = "8888888888888888888888888888888888888888"
	title := foreign + ": the other repository's issue, and " + own + " (this one)"

	fake := newFakeGitHub(t)
	// Both paths read the commit messages before accepting a title mention, since a commit
	// trailer would outrank it. The one commit names no issue, which leaves the title's first held
	// candidate in place.
	fake.handle("GET /repos/acme/gadgets/pulls/{number}/commits", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, headCommitJSON(sha))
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

	// The envelope path: #21, reported by a `pull_request` event.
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

	// The read-through path: #22, the same title, learned from the commit alone.
	if _, _, err := NewAttributor().ReadThroughCommitPulls(ctx, pool, client, nil, "acme/gadgets", sha, time.Now()); err != nil {
		t.Fatalf("read through the commit's pull requests: %v", err)
	}
	fromReadThrough := readHead(t, ctx, pool, "acme/gadgets", 22)
	if fromReadThrough.IssueKey == nil || *fromReadThrough.IssueKey != own || fromReadThrough.AttributionSource != "title_body" {
		t.Fatalf("#22 = %+v, want %s from its title", fromReadThrough, own)
	}

	// What the results route asks of this package.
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

// The three reads a result's answer turns on, against this package's REST fake: the pull
// requests GitHub names for a commit (delivery's own, through readGitHubPage's bounded
// retry), whether a commit is on a branch, and the default branch. A repository the
// installation cannot read is ErrRepositoryUnreadable whichever read asks, which the results
// read takes as unknown rather than as a commit it placed elsewhere.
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

// A pull request GitHub names for a commit is of another repository than the one read where its
// base repository's name differs from it, compared without case as GitHub compares names, or
// where GitHub names no base repository: Dispatch hears no event of that pull request under the
// repository read, so a results read keeps the short spans for such an answer.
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
		pulls, err := NewAttributor().ReadCommitPulls(ctx, pool, fake.newTestClient(), nil, HeadAnswers{}, "acme/widgets", sha, time.Now())
		if err != nil {
			t.Fatalf("%s: %v", row.name, err)
		}
		if pulls.OtherBase != row.other {
			t.Fatalf("OtherBase of an answer with %s = %v, want %v", row.name, pulls.OtherBase, row.other)
		}
	}
}

// TestAFailedReadOfTheCandidatesIssuesIsTheDatabases: a commit-pulls read whose attribution's read
// of the issues a pull request's candidates name fails in the database answers that failure as a
// StoreReadError, which its caller tells from GitHub's. The control is the same read with the
// statement NewAttributor builds, which answers the pull request.
func TestAFailedReadOfTheCandidatesIssuesIsTheDatabases(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `[{"number":3,"title":"the work","body":"","html_url":"https://github.com/acme/widgets/pull/3",
			"state":"open","merged":false,"updated_at":"2026-12-18T07:15:08Z",
			"head":{"ref":"topic","sha":"7777777777777777777777777777777777777777","repo":null},
			"base":{"ref":"main","repo":{"full_name":"acme/widgets"}}}]`)
	})
	read := func(attributor *Attributor) (CommitPulls, error) {
		return attributor.ReadCommitPulls(ctx, pool, fake.newTestClient(), nil, HeadAnswers{}, "acme/widgets", sha("6"), time.Now())
	}
	if pulls, err := read(NewAttributor()); err != nil || len(pulls.Heads) != 1 {
		t.Fatalf("the control read answered %+v and %v, want #3", pulls.Heads, err)
	}
	failing := NewAttributor()
	// Postgres refuses to divide by zero, so each run of the statement fails in the database.
	failing.candidatesQuery += " limit 1/0"
	_, err := read(failing)
	var stored *StoreReadError
	var refused *pgconn.PgError
	if !errors.As(err, &stored) || !errors.As(stored.Err, &refused) || refused.Code != pgerrcode.DivisionByZero {
		t.Fatalf("the read whose read of the candidates' issues fails in the database answered %v, want a StoreReadError holding Postgres's refusal", err)
	}
}

// The pull requests of a commit are every page GitHub's Link names, not its first page alone.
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

// A commit that many pull requests hold lists them as whole objects, 30 to a page, and such a page
// passes the 1 MiB bound of a single GitHub read: here each of the 30 carries a body of 40,000
// bytes. The read answers every one of them.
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
	if len(page) <= 1<<20 {
		t.Fatalf("the page is %d bytes, want more than 1 MiB", len(page))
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

// A page past githubapp.CommitPullRequestsResponseLimit answers no pull request, only the bound's
// error, so the results read takes the commit as a failed read, never as a commit no pull request
// holds.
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

// Security, the read-through path: anyone may open a pull request from a fork of a public
// repository, at any commit of their choosing, with any title. A fork's head is another
// repository's, so the row is written but attributed to nobody, and a result recorded at that
// commit never stands at it.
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

// Security, the envelope path: the same fork, reported by a `pull_request` event. An envelope
// that names no head repository at all — one an older publisher made — attributes nobody
// either, and leaves the row unstamped for the reconcile to settle from GitHub's own answer.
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

	// The same pull request from a branch of this repository is attributed, so the refusal is
	// the head's repository and nothing else.
	if _, err := intake.recordPullRequestHead(ctx, envelope(24, map[string]string{"head_repo": "Acme/Widgets"}), 24); err != nil {
		t.Fatalf("record the head of a branch of this repository: %v", err)
	}
	own := readHead(t, ctx, pool, "acme/widgets", 24)
	if own.IssueKey == nil || *own.IssueKey != "HEAD-5" || own.AttributionSource != "branch" {
		t.Fatalf("#24 = %+v, want HEAD-5 from its head branch: its head is a branch of this repository", own)
	}
}

// An envelope's read of a merge bot claim records whether the head branch is the repository's
// own: a fork's claim (#22) is stored as a fork's, and a branch of the repository's (#24) as its
// own. An envelope that names no head repository (#23) cannot say which, so it stores no claim
// and leaves the claim to the window's read of the pull request.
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

// An attribution the read-through cannot make from a title, body or branch is not deleted by
// it. The read-through reads the commit messages, the fifth source, exactly as the event path
// does, so a merged row attributed by them keeps its issue when another result's read-through
// lists it again. #32 is the same row when that read fails with something other than a rate
// limit: an incomplete read attributes nobody, and nobody is not an answer it may write over the
// issue the row holds; nor is it a read of the row, so it leaves the row unread for the
// reconcile's merged arm to read again.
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
		mustEncode(t, w, []any{map[string]any{"sha": "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", "commit": map[string]any{"message": "HEAD-6: tidy the walk"}}})
	})
	// #32's commit messages are refused, which is no rate limit: the read-through writes the row
	// incomplete, so it deletes nothing and leaves the row unread.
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

// A row whose repository the App cannot read is stamped, not warned about forever: the reconcile
// reads every unread row at each pass, so an unstamped row would be read, and warned about, at
// every pass. So is a row stored under a name GitHub does not allow, `acme/..`, which no read can
// reach.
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

// A merge reported by a `pull_request` envelope that names no head repository is attributed by
// the next reconcile pass, and by that pass alone. The envelope attributes nobody, since a head
// it cannot show to be this repository's is a fork's as far as Dispatch knows, and nothing but
// the reconcile ever looks at a merged row again: without the merged arm of
// ListStalePullRequestHeads the issue's results at its own merged head would stand at no
// basis for good. HeadAttributedTo is the read api/results.go's comparisonReader makes of
// this package, so the test asserts through it rather than standing an API up.
//
// The rows beside it are the arm's bound: a merged row that carries an issue, one this rule has
// judged already, a fork's head the read credits to nobody, and a row whose pull request GitHub
// no longer has, which the pass cannot read at all and stamps instead
// (MarkPullRequestHeadChecked) — rule and time together, since the rule is what ends the offer
// of a row whose checked_at an older rule already set.
func TestReconcileAttributesAMergedHeadTheEnvelopeLeftUnattributed(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	issue := seedHeadIssue(t, ctx, pool, 7)

	const mergedHead = "cccccccccccccccccccccccccccccccccccccccc"
	var pullReads atomic.Int32
	fake := newFakeGitHub(t)
	// GitHub's own answer always names head.repo, which is what attributes the row.
	fake.handle("GET /repos/acme/widgets/pulls/61", func(w http.ResponseWriter, _ *http.Request) {
		pullReads.Add(1)
		mustEncode(t, w, map[string]any{
			"number": 61, "title": "HEAD-7 the work", "body": "",
			"html_url": "https://github.com/acme/widgets/pull/61",
			"state":    "closed", "merged": true, "merged_at": "2026-02-06T00:00:00Z",
			"updated_at": "2026-02-06T00:00:00Z",
			"head": map[string]any{
				"ref": "legion/HEAD-7", "sha": mergedHead,
				"repo": map[string]any{"full_name": "acme/widgets"},
			},
			"base": map[string]any{"ref": "main"},
		})
	})
	// #64's head is a fork's, so GitHub's answer attributes it to nobody either: the row is
	// taken once all the same, and stamped, which is the whole of the bound.
	var forkReads atomic.Int32
	fake.handle("GET /repos/acme/widgets/pulls/64", func(w http.ResponseWriter, _ *http.Request) {
		forkReads.Add(1)
		mustEncode(t, w, map[string]any{
			"number": 64, "title": "HEAD-7 the work", "body": "",
			"html_url": "https://github.com/acme/widgets/pull/64",
			"state":    "closed", "merged": true, "merged_at": "2026-02-06T00:00:00Z",
			"updated_at": "2026-02-06T00:00:00Z",
			"head": map[string]any{
				"ref": "legion/HEAD-7", "sha": "ffffffffffffffffffffffffffffffffffffffff",
				"repo": map[string]any{"full_name": "stranger/widgets"},
			},
			"base": map[string]any{"ref": "main"},
		})
	})
	// #65's pull request is gone — GitHub answers 404 — so the pass can read nothing about it
	// and stamps the row instead (MarkPullRequestHeadChecked). The stamp carries the rule as
	// well as the time, which is what ends this row's offer: a merged row credited to nobody is
	// taken while its stored rule is older than this one, whatever its checked_at
	// (ListStalePullRequestHeads).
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

	// The merge, as an envelope a publisher older than head_repo made. Its author is outside the
	// delivery population, so the envelope writes the head row and nothing else.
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

	// The bound, from the other side: a merged row this rule has already read, whether the read
	// credited it (#62) or left it unattributed (#63), is no business of the pass. Read an hour ago
	// by this build's own rule, which is what takes each out of the merged arm: the arm offers a
	// merged row once to each rule and once after each write that left it unread, and these rows
	// have had their offer. A row stamped by an older rule is taken, which is
	// TestReconcileAttributesAMergedHeadAnEarlierPassLeftCreditedToNobody (reconcile_test.go), and
	// so is a row a later incomplete write left unread, whatever its issue, which is
	// TestAMergeEnvelopeNamingNoHeadRepositoryKeepsTheStoredAttribution below.
	eventAt := time.Date(2026, 2, 6, 0, 0, 0, 0, time.UTC)
	// One reading: the judged rows' read an hour before it, and the moment of both passes below.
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
	// The gone pull request, as a row an older rule judged: merged, credited to nobody, and
	// stamped read by that rule's own pass. Its offer to this rule is open, so the pass takes it.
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
	// Not fatal: the pass below is the behaviour this test is for, and its own assertions say
	// what an empty batch costs the issue.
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

	// Once, and once only: the refresh stamps the row whether or not it could attribute it, and
	// a row it could not read at all is stamped too, so no row comes back to the list.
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

// The other side of that merged arm: an envelope naming no head repository is an incomplete
// read, so it attributes nobody but writes over nobody's issue either. The listener ships from
// its own release workflow, so until it is redeployed every envelope it publishes is such a
// one — and the merge of a pull request an earlier `opened` envelope attributed and stamped
// would otherwise land as "attributed to nobody, read already": out of the merged arm, and no
// basis for good at the issue's own merged head. Nor is the write a read: it leaves the row
// unread, so the merged arm takes it once, whatever its issue, and the reconcile's read of GitHub
// decides, since the pull request may have been edited to name another issue before it merged.
func TestAMergeEnvelopeNamingNoHeadRepositoryKeepsTheStoredAttribution(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 8)

	const openHead = "1010101010101010101010101010101010101010"
	const mergedHead = "1212121212121212121212121212121212121212"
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

	// The `opened` envelope of a listener that carries head_repo: a complete read, which
	// attributes the row from its title and stamps it.
	if _, err := intake.recordPullRequestHead(ctx, envelope("opened", "false", openHead,
		"2026-02-07T00:00:00Z", map[string]string{"head_repo": "acme/widgets"}), 71); err != nil {
		t.Fatalf("record the opened head: %v", err)
	}
	opened := readHead(t, ctx, pool, "acme/widgets", 71)
	if opened.IssueKey == nil || *opened.IssueKey != issue || opened.AttributionSource != "branch" {
		t.Fatalf("#71 = %+v, want %s from its head branch", opened, issue)
	}
	if opened.CheckedAt == nil {
		t.Fatalf("#71's checked_at = %v, want it stamped: the envelope was a complete read", opened.CheckedAt)
	}

	// The merge, from the same listener before its redeploy: no head_repo, so an incomplete read.
	if _, err := intake.recordPullRequestHead(ctx, envelope("closed", "true", mergedHead,
		"2026-02-08T00:00:00Z", nil), 71); err != nil {
		t.Fatalf("record the merged head of an envelope naming no head repository: %v", err)
	}
	settled := readHead(t, ctx, pool, "acme/widgets", 71)
	if settled.State != "merged" || settled.HeadSHA != mergedHead {
		t.Fatalf("#71 after the merge = %+v, want the merged head the envelope reported", settled)
	}
	if settled.IssueKey == nil || *settled.IssueKey != issue || settled.AttributionSource != "branch" {
		t.Fatalf("#71 after the merge = %+v, want %s still: an incomplete write deletes no attribution", settled, issue)
	}
	attributed, err := NewAttributor().HeadAttributedTo(ctx, pool, issue, mergedHead)
	if err != nil || !attributed {
		t.Fatalf("HeadAttributedTo(%s) at the merged head = %v, %v; want true: a result stands at it",
			issue, attributed, err)
	}

	if settled.CheckedAt != nil {
		t.Fatalf("#71's checked_at after the merge = %v, want none: the envelope was no complete read", settled.CheckedAt)
	}

	// So the reconcile's merged arm takes the row once, and its read of GitHub decides.
	batch, err := ListStalePullRequestHeads(ctx, pool, PullRequestHeadBatch)
	if err != nil {
		t.Fatalf("list the stale heads: %v", err)
	}
	if len(batch) != 1 || batch[0].Number != 71 {
		t.Fatalf("the stale batch = %+v, want #71: the merge left it unread, whatever its issue", batch)
	}
	fake.handle("GET /repos/acme/widgets/pulls/71", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, map[string]any{
			"number": 71, "title": "HEAD-8 the work", "body": "", "html_url": "https://github.com/acme/widgets/pull/71",
			"state": "closed", "merged": true, "merged_at": "2026-02-08T00:00:00Z", "updated_at": "2026-02-08T00:00:00Z",
			"head": map[string]any{"ref": "legion/HEAD-8", "sha": mergedHead, "repo": map[string]any{"full_name": "acme/widgets"}},
			"base": map[string]any{"ref": "main"},
		})
	})
	if err := NewReconcile(pool, fake.newTestClient(), nil, NewAttributor()).reconcilePullRequestHeads(ctx, time.Now()); err != nil {
		t.Fatalf("reconcile the pull request heads: %v", err)
	}
	read := readHead(t, ctx, pool, "acme/widgets", 71)
	if read.IssueKey == nil || *read.IssueKey != issue || read.CheckedAt == nil {
		t.Fatalf("#71 after the pass = %+v, want %s from GitHub's answer, stamped read", read, issue)
	}
	if again, err := ListStalePullRequestHeads(ctx, pool, PullRequestHeadBatch); err != nil || len(again) != 0 {
		t.Fatalf("the stale batch after the pass = %+v, %v; want nothing: the read ends the offer", again, err)
	}
}

// gadgetsPullPayload is what GitHub answers about one open pull request of gadgetsRepo: the
// shape both the per-pull read and the commit's pull listing carry.
func gadgetsPullPayload(number int, title, sha string) map[string]any {
	return map[string]any{
		"number": number, "title": title, "body": "",
		"html_url": fmt.Sprintf("https://github.com/%s/pull/%d", gadgetsRepo, number),
		"state":    "open", "merged": false, "updated_at": "2026-03-01T00:00:00Z",
		"head": map[string]any{"ref": "legion/work", "sha": sha, "repo": map[string]any{"full_name": gadgetsRepo}},
		"base": map[string]any{"ref": "main"},
	}
}

// headRepos is every repository holding a row for one pull request number, in order.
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
		pending      bool
	}{
		{"complete attribution", http.StatusOK, http.StatusOK, true, false},
		{"unread commit messages", http.StatusOK, http.StatusForbidden, true, true},
		{"refused head read", http.StatusNotFound, http.StatusOK, false, true},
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
			if answered && head.AttributionComplete != !row.pending {
				t.Fatalf("fresh head: attribution complete = %v, want %v", head.AttributionComplete, !row.pending)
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
				head["repo"] = map[string]any{"full_name": tt.headRepo}
			}
			mustEncode(t, w, payload)
		})
		// A head in this repository has its commit messages read before its title decides, since
		// a commit trailer would outrank the title; its one commit names no issue, which leaves the
		// title's issue in place. A fork's head attributes nobody, so its commit messages are never
		// read.
		if tt.headRepo == gadgetsRepo {
			fake.handle(fmt.Sprintf("GET /repos/%s/pulls/%d/commits", gadgetsRepo, tt.number), func(w http.ResponseWriter, _ *http.Request) {
				mustEncode(t, w, headCommitJSON(sha))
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
		if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
			Repo: gadgetsRepo, Number: notFound, HeadSHA: sha, HeadRef: "topic", BaseRef: "main",
			State: "open", IssueKey: &issue, AttributionSource: string(sourceTitleBody),
			AttributionComplete: true, Title: issue + ": the work", EventAt: &eventAt,
		}); err != nil {
			t.Fatalf("seed unread head: %v", err)
		}
		readRow := func() (row string, checkedAt *time.Time) {
			t.Helper()
			if err := pool.QueryRow(ctx, `
				select (to_jsonb(h) - 'checked_at')::text, checked_at from pull_request_heads h where repo = $1 and number = $2
			`, gadgetsRepo, notFound).Scan(&row, &checkedAt); err != nil {
				t.Fatalf("read stored head: %v", err)
			}
			return row, checkedAt
		}
		before, _ := readRow()

		_, ok, err := attributor.FreshPullRequestHead(ctx, pool, client, nil, gadgetsRepo, notFound, now)
		if err != nil || ok {
			t.Fatalf("missing head: answered = %v, error = %v; want false and no error", ok, err)
		}
		after, checkedAt := readRow()
		if checkedAt == nil || !checkedAt.Equal(now) || after != before {
			t.Fatalf("missing head: checked_at = %v, row = %s; want %v and unchanged row %s", checkedAt, after, now, before)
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

// previousReleaseHeadWrite is the head write of the release before 20261206090013 in the shape
// that matters here: that release serves beside this one while a release rolls, and its upsert
// names head_sha in its `do update set`, as every writer of the row names each column it knows,
// and never names ci_record_expires_at, which it does not know. $1 is the repository, $2 the
// pull request's number, $3 the head and $4 the event's time.
const previousReleaseHeadWrite = `
	insert into pull_request_heads as stored (repo, number, head_sha, head_ref, base_ref, state, event_at, checked_at)
	values ($1, $2, $3, 'legion/work', 'main', 'open', $4, $4)
	on conflict (repo, number) do update set
		(head_sha, head_ref, base_ref, state, event_at, checked_at) =
		(excluded.head_sha, excluded.head_ref, excluded.base_ref, excluded.state, excluded.event_at, excluded.checked_at)
	where excluded.event_at >= stored.event_at`

// A write that moves a pull request's head to another commit clears the time the CI record of its
// head expires (ci_record_expires_at), since that time is of the commit the row no longer holds;
// a write that keeps the head keeps it, a read of the same head and a same-second copy of the head
// the row's push replaced alike, which keeps the row's head (upsertHeadReplaced). The trigger
// pull_request_heads_ci_record_expiry clears it, so a write of the release before this one, which
// names no ci_record_expires_at (previousReleaseHeadWrite), clears it over a push too and keeps it
// over the same head. It fails where the write leaves the time as it was over a push: where Go's
// own write cleared it alone, the previous release's push left the time of the head it replaced.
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

// collidingSpellings stores pull request number of gadgetsRepo open at formerH1, its event at at,
// under gadgetsRepo and under Acme/Gadgets, two spellings that differ in letter case alone, as a
// writer that keyed each row by the name it was given stored them, and answers them as a write of
// the pull request takes them: surviving, the row the write lands on (storedHeadSpelling), and
// dropped, the other, which the write drops once it lands (rekeyAndDropHead).
func collidingSpellings(t *testing.T, ctx context.Context, pool *store.Pool, number int, at time.Time) (surviving, dropped string) {
	t.Helper()
	spellings := []string{gadgetsRepo, "Acme/Gadgets"}
	for _, repo := range spellings {
		if _, err := pool.Exec(ctx, `
			insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, event_at, attribution_whole_read_at)
			values ($1, $2, $3, 'legion/work', 'main', 'open', $4, clock_timestamp())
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

// A rekey keeps the later cutoff of the two rows (check_states_rekey_former_heads): where the
// dropped row was reopened at T2 and the surviving row holds no bound, and where the surviving row
// holds the reopen and the dropped row none, the surviving row holds opened_at T2 once a write
// under the dropped row's spelling drops it (rekeyAndDropHead), a delayed push stamped
// before T2 adds no former head, and a push after T2 adds one. A former head the dropped row kept
// under its own bounds, from before T2, is dropped where the surviving row holds the reopen. It
// fails at main, where no row bounds a lifetime and a push records no former head.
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

// A former head with no event time, which a push that carried none records while its pull request
// has never closed or reopened, survives a rekey where neither row holds a bound of the lifetime,
// under the exact key of the row that survives, which the former heads' foreign key requires, and
// is dropped where either row holds one (check_states_rekey_former_heads): with a bound, no push
// with no time can be told to be of the current lifetime. It fails at main, where the dropped
// row's delete takes every former head with it.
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

// formerHeadsKeyedUnder is every former head of pull request number in any repository, as
// repo@sha in order: the exact key each is stored under.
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

// No statement of the attribution names that table:
// an issue resolves to its project's default through projects.default_repo. So with the table
// gone, a head refresh, a read through a commit's pull requests (what a results read asks of
// delivery) and the attribution of a stored pull request each answer with no error, and each
// credits the issue that resolves to the pull request's repository through its project's default.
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
		mustEncode(t, w, headCommitJSON(head))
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
	if _, err := attributor.AttributePullRequests(ctx, pool, nil, 100); err != nil {
		t.Fatalf("attribute the stored pull requests: %v", err)
	}
	if got := storedIssueKey(t, ctx, pool, gadgetsRepo, 525); got != issue {
		t.Fatalf("the issue of %s#525 = %s, want %s", gadgetsRepo, got, issue)
	}
}

// A commit the App has already answered for goes on answering while the App cannot read the
// repository. The stored answer is keyed by a branch, so the branch has to be named before
// branch_commits can be asked at all, and a check measured against the default branch names
// none: without the last name this process resolved, the first unreadable moment past the
// Branches cache's five minutes would turn every such result from `at_basis` to `unknown`,
// although the permanent yes is stored. A commit with no stored answer is unknown there, as it
// must be: nothing can be asked.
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

	if answer, _ := branches.ApplyCommitOnBranch(ctx, pool, client, HeadAnswers{}, nil, "acme/widgets", "", landedCommit, asked, nil); answer != BranchCarries {
		t.Fatalf("a commit on the default branch of a readable repository = %v, want %v", answer, BranchCarries)
	}

	// GitHub stops answering, and the Branches cache of the default branch goes stale, so the
	// name can no longer be read. The stored yes still answers under the name already resolved.
	readable = false
	later := asked.Add(BranchCommitStaleAfter + time.Minute)
	if answer, _ := branches.ApplyCommitOnBranch(ctx, pool, client, HeadAnswers{}, nil, "acme/widgets", "", landedCommit, later, nil); answer != BranchCarries {
		t.Fatalf("a stored yes while the repository is unreadable = %v, want %v", answer, BranchCarries)
	}
	if _, read, _ := branches.DefaultBranchOf(ctx, client, "acme/widgets", later); read != RepositoryUnseen {
		t.Fatalf("DefaultBranchOf while the App cannot read the repository = %v, want %v", read, RepositoryUnseen)
	}
	if answer, _ := branches.ApplyCommitOnBranch(ctx, pool, client, HeadAnswers{}, nil, "acme/widgets", "", unaskedCommit, later, nil); answer != BranchUnknown {
		t.Fatalf("a commit with no stored answer while the repository is unreadable = %v, want %v", answer, BranchUnknown)
	}

	// A repository this process never resolved a default branch for has no name to ask the
	// stored answer about, so it is unknown rather than answered from another repository's.
	if answer, _ := branches.ApplyCommitOnBranch(ctx, pool, client, HeadAnswers{}, nil, "acme/hidden", "", landedCommit, later, nil); answer != BranchUnknown {
		t.Fatalf("a commit of a repository no read ever named a branch for = %v, want %v", answer, BranchUnknown)
	}
}

// A read of the repository that fails for a reason other than the App not seeing it, here a 500,
// is an answer of its own (RepositoryReadFailed) rather than the App's refusal, and it holds no
// later read off GitHub. The steps of the read that met it believe it: a walk of the default
// branch makes no second read of the repository and no compare read, and answers unknown
// (readCommitOnBranch). The next read's own read of the repository asks GitHub again however
// fresh the failure is, a read-only read's as a writer's (DefaultBranchOf, ReadDefaultBranchOf),
// and answers the branch once GitHub does.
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
	if branch, read, _ := branches.DefaultBranchOf(ctx, client, "acme/widgets", asked); branch != "main" || read != RepositoryReadable {
		t.Fatalf("the first read of the repository = %q, %v; want main, %v", branch, read, RepositoryReadable)
	}

	// The name goes stale, and GitHub fails the next read of the repository.
	failing.Store(true)
	later := asked.Add(BranchCommitStaleAfter)
	if branch, read, _ := branches.DefaultBranchOf(ctx, client, "acme/widgets", later); branch != "main" || read != RepositoryReadFailed {
		t.Fatalf("the read GitHub answers 500 = %q, %v; want main, the name it held, and %v", branch, read, RepositoryReadFailed)
	}
	if answer, _ := branches.ApplyCommitOnBranch(ctx, pool, client, HeadAnswers{}, nil, "acme/widgets", "main", unaskedCommit, later, nil); answer != BranchUnknown {
		t.Fatalf("a commit of the default branch after the failed read = %v, want %v", answer, BranchUnknown)
	}
	if reads, compared := repoReads.Load(), compares.Load(); reads != 2 || compared != 0 {
		t.Fatalf("the walk after the failed read made %d reads of the repository in all and %d compare reads, want 2 and none: "+
			"the steps of the read that met the failure believe it", reads, compared)
	}

	// A read-only read that begins while the failure is fresh asks the repository again, and its
	// own steps believe what it found, as a writer's do.
	var carry BranchCarry
	if branch, read, _ := branches.ReadDefaultBranchOf(ctx, client, &carry, "acme/widgets", later); branch != "main" || read != RepositoryReadFailed {
		t.Fatalf("a read-only read's read of the repository = %q, %v; want main and %v", branch, read, RepositoryReadFailed)
	}
	if answer, _ := branches.ApplyCommitOnBranch(ctx, pool, client, HeadAnswers{}, &carry, "acme/widgets", "main", unaskedCommit, later, nil); answer != BranchUnknown {
		t.Fatalf("the read-only read's walk after its failed read = %v, want %v", answer, BranchUnknown)
	}
	if reads, compared := repoReads.Load(), compares.Load(); reads != 3 || compared != 0 {
		t.Fatalf("the read-only read made the reads of the repository %d in all and %d compare reads, want 3 and none", reads, compared)
	}

	// GitHub answers again, and the next read asks the repository again at the same moment.
	failing.Store(false)
	if branch, read, _ := branches.DefaultBranchOf(ctx, client, "acme/widgets", later); branch != "main" || read != RepositoryReadable {
		t.Fatalf("the read after GitHub recovered = %q, %v; want main, %v", branch, read, RepositoryReadable)
	}
	if answer, _ := branches.ApplyCommitOnBranch(ctx, pool, client, HeadAnswers{}, nil, "acme/widgets", "main", unaskedCommit, later, nil); answer != BranchDoesNotCarry {
		t.Fatalf("a commit of the default branch once GitHub answers = %v, want %v", answer, BranchDoesNotCarry)
	}
	if reads, compared := repoReads.Load(), compares.Load(); reads != 4 || compared != 1 {
		t.Fatalf("the read after GitHub recovered made the reads of the repository %d in all and %d compare reads, want 4 and one", reads, compared)
	}
}

const (
	// landedCommit is on acme/widgets' default branch; unaskedCommit is on no branch and is
	// never asked about while the App can read the repository. mergeCommit is the commit
	// GitHub makes when a pull request merges, which is no pull request's head and the commit
	// an `after_merge` result of a squash-merged issue is recorded at.
	landedCommit  = "9999999999999999999999999999999999999999"
	unaskedCommit = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	mergeCommit   = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

// branchCommitsOn is how many answers branch_commits holds about one branch of one repository,
// whatever commit each is about: how a test says that a write recorded nothing.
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

// Recording a merge records its merge commit as on its base branch, for good. GitHub
// completing the merge is the only proof Dispatch will ever have: in a repository that deletes
// a branch when its pull request merges and merges by squash, by the time an `after_merge`
// result of an issue that merged into an integration branch is measured — after that branch
// has itself landed on the default branch and gone — no compare read can show the commit on
// the base branch and the default branch holds only a squash of it.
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

	// GitHub answers a merge commit for an open pull request too — the test merge it keeps for
	// the mergeability check, which is on no branch — and a writer that read no merge commit
	// has nothing to record. Neither leaves a row, so the one row above is still the only one.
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

// A merge recorded under GitHub's own spelling of a repository is answered for the lowercased
// name the results read asks under. GitHub spells an owner and a repository as their owners do
// (`Acme/Widgets`), while the results read asks under the lowercased name an issue's repository is
// stored under (refs.ExternalRepo); branch_commits is keyed by one lowercased name so that the
// two meet (readBranchCommit). Without it, every result of a squash-merged issue of a repository
// whose owner writes their name with capitals would stand at no basis for good once its base
// branch was deleted, which is the case the seed exists for.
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

	// The answer is read through the production path, with a compare read that refuses every
	// question: the base branch of such a merge is deleted, so a read that reaches GitHub at
	// all is the failure this test is about, whatever GitHub would then say.
	var compares atomic.Int64
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/compare/{basehead}", func(w http.ResponseWriter, _ *http.Request) {
		compares.Add(1)
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"Not Found"}`)
	})
	branches := &Branches{}
	answer, _ := branches.ApplyCommitOnBranch(ctx, pool, fake.newTestClient(), HeadAnswers{}, nil, "acme/widgets", base, mergeCommit, time.Now(), nil)
	if answer != BranchCarries {
		t.Fatalf("the merge commit on %s, asked for under the lowercased name = %v, want %v", base, answer, BranchCarries)
	}
	if spent := compares.Load(); spent != 0 {
		t.Fatalf("compare reads spent on a commit the merge itself answered for = %d, want 0", spent)
	}
}

// withoutBranchCommits drops branch_commits, so a write of it fails the way a write fails, and
// answers the repair that puts it back, for the row that needs the table back while it still
// runs. The database is the test's own clone (deliveryTestPool), dropped with the test, so a row
// that never repairs it leaves nothing for another test or a later run to find.
//
// The repair forgets the recorded version of branchCommitsMigration and migrates, which makes
// the table again from that migration rather than from a second copy of it.
func withoutBranchCommits(t *testing.T, ctx context.Context, pool *store.Pool) (restore func()) {
	t.Helper()
	if _, err := pool.Exec(ctx, "drop table branch_commits"); err != nil {
		t.Fatalf("drop branch_commits: %v", err)
	}
	return func() {
		if _, err := pool.Exec(ctx, "delete from schema_migrations where version = $1::bigint", branchCommitsMigration); err != nil {
			t.Fatalf("forget the migration of branch_commits: %v", err)
		}
		if err := (&store.Store{Pool: pool}).Migrate(ctx); err != nil {
			t.Fatalf("put branch_commits back: %v", err)
		}
	}
}

// A merge whose branch seed cannot be written stores no head row and says so. The seed is the
// one fact nothing can prove later (UpsertPullRequestHead), so a head row stored beside a lost
// seed would leave every `after_merge` result of that issue standing at no basis for good behind
// a log line nobody reads: the two go in one transaction, and the caller is handed the error to
// make of what it will.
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

	// A write with nothing to pair runs its one statement on the pool and opens no transaction,
	// so the table being gone costs it nothing at all.
	open := merged
	open.Number, open.State, open.MergeCommitSHA = 96, "open", ""
	if err := UpsertPullRequestHead(ctx, pool, nil, open); err != nil {
		t.Fatalf("store the head of an open pull request, which seeds no branch answer: %v", err)
	}
}

// An envelope whose head row fails the same way at every attempt is acknowledged once it has
// had every delivery the cap allows, rather than handed back for ever. A hand-back with a
// delay leaves the message in the consumer's ack-pending set until it is redelivered, so an
// envelope handed back without end holds one of the four in-flight slots (intakeMaxAckPending)
// for the life of the process, and four of them stop the intake being given anything at all.
//
// Driven as the hand-back's own test drives it: branch_commits is away, so the transaction
// that writes a merge's head row and its branch seed together rolls back at every delivery and
// no attempt can ever store the row. The cap is shrunk to two deliveries, since what is
// measured here is that there is a cap at all and not the number it is shipped at
// (headWriteMaxDeliveries).
//
// The measure is the consumer's delivery count, read once the envelope is acknowledged: nothing
// outstanding and the ack floor at the envelope's sequence. An acknowledged message is delivered no
// more, so the count read then is final, and it is the one number no other test's leftovers move
// for this envelope; an envelope handed back for ever is never acknowledged. The hand-back's delay
// is the server's own, which no clock of this module reaches, so the row shortens it
// (redeliverHeadWritesSoon): no verdict reads its length.
func TestAnEnvelopeWhoseHeadRowNeverStoresIsAcknowledgedAtTheCap(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	seedDeliveryProject(t, ctx, pool)
	withoutBranchCommits(t, ctx, pool)
	capHeadWriteDeliveriesAt(t, 2)
	redeliverHeadWritesSoon(t)
	// The second delivery must be the hand-back's, so the server's own redelivery at the ack wait
	// never comes inside the run (ackWaitPastTheRun).
	ackWaitPastTheRun(t)

	natsClient := intakeTestClient(t)
	startIntake(t, newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool),
		newFakeGitHub(t).newTestClient(), events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor()))
	awaitBoundDurable(t, natsClient)
	before := deliveryConsumerInfo(t, natsClient).Delivered.Consumer

	// A merge, so the seed is written beside the head row and the write is the one that fails.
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

// A read of Postgres that failed before the head write is handed back exactly as the write
// itself is. recordPullRequestHead reads once before it writes — the attribution's candidates —
// and in a connection-level outage that is the read that fails first; the head row of a new pull
// request is lost whichever step lost it, since no reconcile pass offers a row that was never
// written.
// So ErrHeadNotStored marks every failure of that path that making the same attempt again may
// get past (markHeadNotStored).
//
// The failure it leaves unmarked is here too, since what the sentinel is worth is in the line it
// draws. A repository name that is not `owner/repo` never reaches markHeadNotStored at all:
// recordPullRequestHead splits the envelope's name for itself, before the attribution, and returns
// that failure bare; every redelivery of the envelope carries the same name. A rate limit is no
// failure of the write at all, which TestARateLimitedEditAfterTheMergeLeavesTheHeadRowUnread
// holds.
func TestTheReadsBeforeAHeadWriteAreMarkedAndTheFailureNoRedeliveryMendsIsNot(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliveryProject(t, ctx, pool)
	in := newIntake(tuningFor(t), nil, pool, nil, newFakeGitHub(t).newTestClient(), events.NewBroker(), nil, NewAttributor())
	payload := map[string]string{
		"kind": "pr", "action": "opened", "repo": "acme/widgets", "number": "9103",
		"head_sha": landedCommit, "head_ref": "legion/INFRA-1691", "head_repo": "acme/widgets",
	}

	// A context already ended is Postgres out of reach: pgx answers the first read with it, as
	// a pool whose every connection is gone answers every read with its own failure.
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

// A branch GitHub cannot answer a compare read about is not asked about again at once. A base
// branch deleted when its pull request merged is the ordinary case here, and a compare read
// against it answers 404; without the hold, every result commit measured against that branch
// would spend one refused GitHub call on every read of the Verification tab, for as long as
// the issue exists.
func TestABranchGitHubCannotAnswerForIsNotAskedAgainAtOnce(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const gone = "integration/138"
	var compares atomic.Int64
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/compare/{basehead}", func(w http.ResponseWriter, _ *http.Request) {
		compares.Add(1)
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"Not Found"}`)
	})
	client := fake.newTestClient()
	branches := &Branches{}
	asked := time.Now()

	for _, at := range []time.Time{asked, asked.Add(BranchCommitStaleAfter / 2)} {
		if answer, _ := branches.ApplyCommitOnBranch(ctx, pool, client, HeadAnswers{}, nil, "acme/widgets", gone, mergeCommit, at, nil); answer != BranchUnseen {
			t.Fatalf("a commit of a branch GitHub cannot answer for = %v, want %v", answer, BranchUnseen)
		}
	}
	if got := compares.Load(); got != 1 {
		t.Fatalf("compare reads within BranchCommitStaleAfter = %d, want 1", got)
	}

	later := asked.Add(BranchCommitStaleAfter + time.Minute)
	if answer, _ := branches.ApplyCommitOnBranch(ctx, pool, client, HeadAnswers{}, nil, "acme/widgets", gone, mergeCommit, later, nil); answer != BranchUnseen {
		t.Fatalf("a commit of that branch once the hold is stale = %v, want %v", answer, BranchUnseen)
	}
	if got := compares.Load(); got != 2 {
		t.Fatalf("compare reads once the hold is stale = %d, want 2", got)
	}
}

// A compare read GitHub failed to answer holds nothing: the next read asks it again. A 5xx, a
// rate limit and a timeout are all of a minute's standing, where the hold is of five minutes'
// and is about a branch rather than about one unlucky call; holding one would make every
// result measured against that branch read unknown for five minutes over one bad second.
// Nor is the failure an answer about the commit: it is BranchUnknown, which no later "not on
// it" may turn into `other_commit` (api/results_comparison.go, of).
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

	if answer, _ := branches.ApplyCommitOnBranch(ctx, pool, client, HeadAnswers{}, nil, "acme/widgets", branch, mergeCommit, asked, nil); answer != BranchUnknown {
		t.Fatalf("a commit of a branch GitHub answered 500 about = %v, want %v", answer, BranchUnknown)
	}
	soon := asked.Add(time.Second)
	if answer, _ := branches.ApplyCommitOnBranch(ctx, pool, client, HeadAnswers{}, nil, "acme/widgets", branch, mergeCommit, soon, nil); answer != BranchDoesNotCarry {
		t.Fatalf("the same commit a second later, GitHub answering = %v, want %v", answer, BranchDoesNotCarry)
	}
	if got := compares.Load(); got != 2 {
		t.Fatalf("compare reads = %d, want 2: a failure of GitHub's holds the pair for no time at all", got)
	}
}

// A compare read whose caller went away holds nothing either. The results route passes the
// request's own context (api/results.go, listCheckResults), so a client that disconnects or
// times out cancels every read still in flight; a hold taken from that would let one abandoned
// tab turn the branch unknown for five minutes for every other reader.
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

	// One read of another branch first, so the installation and its token are already minted
	// and cached: what the cancelled read below then fails at is the compare itself, which is
	// the read this test is about.
	if answer, _ := branches.ApplyCommitOnBranch(ctx, pool, client, HeadAnswers{}, nil, "acme/widgets", "main", landedCommit, asked, nil); answer != BranchCarries {
		t.Fatalf("warming the installation token: a commit the branch carries = %v, want %v", answer, BranchCarries)
	}

	abandoned, leave := context.WithCancel(ctx)
	leave()
	if answer, _ := branches.ApplyCommitOnBranch(abandoned, pool, client, HeadAnswers{}, nil, "acme/widgets", branch, mergeCommit, asked, nil); answer != BranchUnknown {
		t.Fatalf("a compare read whose caller went away = %v, want %v", answer, BranchUnknown)
	}
	soon := asked.Add(time.Second)
	if answer, _ := branches.ApplyCommitOnBranch(ctx, pool, client, HeadAnswers{}, nil, "acme/widgets", branch, mergeCommit, soon, nil); answer != BranchCarries {
		t.Fatalf("the same pair for a caller that stayed = %v, want %v", answer, BranchCarries)
	}
	if got := compares.Load(); got != 2 {
		t.Fatalf("compare reads GitHub answered = %d, want 2: the cancelled read never reached it and held nothing", got)
	}
}

// A compare read of the repository's own default branch holds nothing, whatever it is refused
// with. GitHub answers 403 and 404 for a branch it no longer holds, for a repository the
// installation has lost, and for a commit the repository does not hold — and only the last of
// the three can be what is happening here, since branchOf read this repository and GitHub
// named this branch within the same five minutes, and a repository lost since costs compare
// reads only until that read is made again and answers nothing. One commit nobody pushed must
// not hold the branch every `default_branch` result of the repository is measured against.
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
		if answer, _ := branches.ApplyCommitOnBranch(ctx, pool, client, HeadAnswers{}, nil, "acme/widgets", DefaultBranch, sha, asked, nil); answer != BranchUnseen {
			t.Fatalf("a commit GitHub answers 404 about on the default branch = %v, want %v", answer, BranchUnseen)
		}
	}
	if got := compares.Load(); got != 2 {
		t.Fatalf("compare reads of the default branch = %d, want one for each commit: the pair is never held", got)
	}
}

// A refusal of the repository's own default branch holds nothing where the caller spelled that
// branch out either, and not only where it passed DefaultBranch. An `after_merge` walk asks
// about the branch the issue merged into and then about the default branch
// (api/results_comparison.go, branchesIn), and for an issue merged the ordinary way those
// two steps are one branch under two names; a hold taken under the spelled-out name would
// answer the default-branch step from it without a read, and every `default_branch` result of
// the repository, and every `after_merge` result of it no stored row answers, would read
// unknown for five minutes over one commit the repository does not hold.
//
// The first ask is also the cold cache this walk starts from: nothing has resolved
// acme/widgets' default branch when the named refusal is taken, so a hold is written under
// `main` that only the ask resolving that name can recognise. That ask must spend a compare
// read of its own, and must leave the entry nothing will ever read again deleted; the third
// ask, under the name again and with the default branch resolved by now, must take no hold at
// all.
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

	if answer, _ := branches.ApplyCommitOnBranch(ctx, pool, client, HeadAnswers{}, nil, "acme/widgets", "main", mergeCommit, asked, nil); answer != BranchUnseen {
		t.Fatalf("a commit GitHub answers 404 about, asked for under the default branch's own name = %v, want %v", answer, BranchUnseen)
	}
	if answer, _ := branches.ApplyCommitOnBranch(ctx, pool, client, HeadAnswers{}, nil, "acme/widgets", DefaultBranch, unaskedCommit, asked, nil); answer != BranchUnseen {
		t.Fatalf("another commit of that branch, asked for as the default branch = %v, want %v", answer, BranchUnseen)
	}
	if got := compares.Load(); got != 2 {
		t.Fatalf("compare reads = %d, want one for each commit: a refusal under the default branch's own name holds nothing", got)
	}
	if got := len(branches.compares); got != 0 {
		t.Fatalf("hold entries once the default branch's name is resolved = %d, want none: the entry the cold cache left is deleted as the name is recognised", got)
	}

	if answer, _ := branches.ApplyCommitOnBranch(ctx, pool, client, HeadAnswers{}, nil, "acme/widgets", "main", landedCommit, asked, nil); answer != BranchUnseen {
		t.Fatalf("a third commit under the name, the default branch resolved by now = %v, want %v", answer, BranchUnseen)
	}
	if got := compares.Load(); got != 3 {
		t.Fatalf("compare reads once the default branch is resolved = %d, want one for each commit: the branch is held under neither of its names", got)
	}
}

// The branch spelled out is read for as the branch resolved is. The pair of a repository's own
// default branch is never held, on purpose (the test above), so a repository the App has lost
// would otherwise cost one refused compare read per result commit on every read of the
// Verification tab for as long as it stays lost — the very cost the hold saves for every other
// branch, and the reason the default branch is gated on the repository read instead.
//
// The caller is the `after_merge` walk of an issue merged the ordinary way: its first step
// names `main`, the trunk this process resolved on an earlier read. Once the App has lost the
// repository and the read that named the branch is stale, that step goes through branchOf as
// the walk's second step does, and answers from the stored row while it stands and
// BranchUnknown otherwise. What the walk spends is one refused read of the repository per
// BranchCommitStaleAfter, whatever the number of result commits, and no compare read at all.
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

	// `main` is resolved while the App can still read the repository, as the default-branch
	// step of any earlier read of the issue's results resolves it.
	if answer, _ := branches.ApplyCommitOnBranch(ctx, pool, client, HeadAnswers{}, nil, "acme/widgets", DefaultBranch, landedCommit, asked, nil); answer != BranchCarries {
		t.Fatalf("a commit on the default branch of a readable repository = %v, want %v", answer, BranchCarries)
	}
	spent := compares.Load()

	// The App loses the repository, and the read that named the branch goes stale.
	readable = false
	later := asked.Add(BranchCommitStaleAfter + time.Minute)
	const walked = 10
	answers := make([]BranchAnswer, 0, walked)
	for commit := range walked {
		answer, _ := branches.ApplyCommitOnBranch(
			ctx, pool, client, HeadAnswers{}, nil, "acme/widgets", "main", fmt.Sprintf("%040x", commit), later, nil)
		answers = append(answers, answer)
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

// A compare read that is slow to be refused must not hold a pair a quicker read has been
// answered about meanwhile. The refusal is the older fact however the two returned, and the
// answer is the newer one: GitHub can see the branch again, and a hold taken after it would
// turn every result measured against that branch unknown for five minutes although nothing
// was wrong with it any more.
func TestALateRefusalDoesNotHoldAPairAnAnswerOvertook(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const branch = "integration/138"
	var compares atomic.Int64
	arrived, released := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(released) })
	fake := newFakeGitHub(t)
	// The first compare read is the slow refusal and every read after it is answered, which
	// orders the race without the handler having to read the commit out of the path.
	fake.handle("GET /repos/acme/widgets/compare/{basehead}", func(w http.ResponseWriter, _ *http.Request) {
		if compares.Add(1) == 1 {
			close(arrived)
			<-released
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
			return
		}
		mustEncode(t, w, map[string]any{"status": "behind"})
	})
	client := fake.newTestClient()
	branches := &Branches{}
	asked := time.Now()

	refused := make(chan BranchAnswer, 1)
	answered := make(chan struct{})
	go func() {
		defer close(answered)
		answer, _ := branches.ApplyCommitOnBranch(ctx, pool, client, HeadAnswers{}, nil, "acme/widgets", branch, unaskedCommit, asked, nil)
		refused <- answer
	}()
	// A row that fails before the release still lets the compare go, and waits for the refused
	// read to return before it ends.
	t.Cleanup(func() {
		testwait.Receive(t, "the refused read's ApplyCommitOnBranch to return once the row's cleanup released its compare", answered)
	})
	t.Cleanup(release)
	testwait.Receive(t, "the refused read's compare to reach GitHub", arrived)
	if answer, _ := branches.ApplyCommitOnBranch(ctx, pool, client, HeadAnswers{}, nil, "acme/widgets", branch, landedCommit, asked.Add(time.Second), nil); answer != BranchCarries {
		t.Fatalf("a commit the branch carries, read while the refusal is in flight = %v, want %v", answer, BranchCarries)
	}
	release()
	if answer := testwait.Receive(t, "the refused read's ApplyCommitOnBranch to answer once its compare was released", refused); answer != BranchUnseen {
		t.Fatalf("the read GitHub refused = %v, want %v", answer, BranchUnseen)
	}

	if answer, _ := branches.ApplyCommitOnBranch(ctx, pool, client, HeadAnswers{}, nil, "acme/widgets", branch, mergeCommit, asked.Add(2*time.Second), nil); answer != BranchCarries {
		t.Fatalf("a third commit of a pair GitHub answered = %v, want %v: the late refusal held nothing", answer, BranchCarries)
	}
	if got := compares.Load(); got != 3 {
		t.Fatalf("compare reads = %d, want 3: the pair was asked about again rather than held", got)
	}
}

// What the map of compare holds keeps and what it drops. A pair nothing about which still
// stands — the hold has run out, and the pair was answered longer ago than the same span, so
// no read still in flight can have begun before that answer — is dropped as it is read, which
// is what stops a branch deleted once from costing an entry for the life of the process. An
// answer of a minute ago is kept, since a read in flight may yet have to lose to it
// (markUnseen), and the entry goes on the first read past its own span. A hold names the read that
// was refused: its id, the moment it began and its refusal.
func TestAHoldNothingStandsForIsDroppedAsItIsRead(t *testing.T) {
	t.Parallel()
	branches := &Branches{}
	pair := repoBranch{repo: "acme/widgets", branch: "integration/138"}
	asked := time.Now()

	branches.markUnseen(nil, pair, asked, "read-a", "status 403")
	refused, held := branches.unseenHeld(nil, pair, asked.Add(BranchCommitStaleAfter/2))
	if !held {
		t.Fatal("a pair held half the span ago reads unheld, want held")
	}
	if want := (EarlierRead{By: "read-a", At: asked, Cause: "status 403"}); refused != want {
		t.Fatalf("the hold names the read %+v, want the read refused, %+v", refused, want)
	}
	if _, held := branches.unseenHeld(nil, pair, asked.Add(BranchCommitStaleAfter+time.Minute)); held {
		t.Fatal("a pair held past the span reads held, want unheld")
	}
	if got := len(branches.compares); got != 0 {
		t.Fatalf("entries after reading a hold nothing stands for = %d, want none", got)
	}

	branches.markSeen(nil, pair, asked)
	if _, held := branches.unseenHeld(nil, pair, asked.Add(time.Minute)); held {
		t.Fatal("a pair GitHub answered reads held, want unheld")
	}
	if got := len(branches.compares); got != 1 {
		t.Fatalf("entries after reading a pair answered a minute ago = %d, want the answer kept", got)
	}
	if _, held := branches.unseenHeld(nil, pair, asked.Add(BranchCommitStaleAfter+time.Minute)); held {
		t.Fatal("a pair answered past the span reads held, want unheld")
	}
	if got := len(branches.compares); got != 0 {
		t.Fatalf("entries after reading a pair whose answer is older than the span = %d, want none", got)
	}
}

// storeAttributedHead stores repo's pull request number open at sha and credited to issue, with
// plain SQL, its event and read times both at.
func storeAttributedHead(t *testing.T, ctx context.Context, pool *store.Pool, repo string, number int, sha, issue string, at time.Time) {
	t.Helper()
	if _, err := pool.Exec(ctx, `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, event_at, checked_at,
			attribution_whole_read_at)
		values ($1, $2, $3, 'legion/work', 'main', 'open', $4, $5, $5, clock_timestamp())`, repo, number, sha, issue, at); err != nil {
		t.Fatalf("store %s#%d at %.7s: %v", repo, number, sha, err)
	}
}

// TestAHeadsReadKeepsTwoRepositoriesThatShareANumberAndAHead: an issue holds #70 of acme/widgets
// and #70 of acme/gadgets, open at one head with equal read and event times. HeadsAttributedTo
// answers two rows, one of each repository. Once the issue also links acme/gadgets#70, a repository
// it does not resolve to, the linked arm reads that row too, and it is still answered once, as
// the linked arm's. The settler's half, an event for each repository at that head, is api's test
// of the same name. Without the repository in the read's `distinct on`, one of the two repositories
// is no head of the issue.
func TestAHeadsReadKeepsTwoRepositoriesThatShareANumberAndAHead(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 801)
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	shared := sha("7")
	storeAttributedHead(t, ctx, pool, deliveryRepo, 70, shared, issue, at)
	storeAttributedHead(t, ctx, pool, gadgetsRepo, 70, shared, issue, at)
	repos := func() []string {
		heads, err := NewAttributor().HeadsAttributedTo(ctx, pool, issue, HeadAnswers{})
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

// TestAHeadAnswersCloneKeepsItsAnswersAsEitherTakesMore: a clone of a request's answers
// (HeadAnswers.Clone) answers the parameters it answered when it was taken while the original takes
// more: a repeat of a held answer with another read time, which Add writes over that answer's read
// time in place, and a new pull request, which Add appends and adds to its maps. An answer the
// clone takes leaves the original as it was.
func TestAHeadAnswersCloneKeepsItsAnswersAsEitherTakesMore(t *testing.T) {
	t.Parallel()
	issue := "HEAD-1"
	at := func(minute int) *time.Time {
		moment := time.Date(2026, 12, 21, 9, minute, 0, 0, time.UTC)
		return &moment
	}
	head := func(number int, checked *time.Time) CommitPulls {
		return CommitPulls{Heads: []PullRequestHead{{
			Repo: deliveryRepo, Number: number, HeadSHA: fmt.Sprintf("%040x", number), HeadRef: "legion/work", BaseRef: "main",
			State: "open", IssueKey: &issue, AttributionSource: "branch", AttributionComplete: true, EventAt: at(0), CheckedAt: checked,
		}}}
	}
	var answers HeadAnswers
	answers.Add(head(40, at(1)))
	answers.Add(head(41, at(1)))
	answers.Add(head(41, at(2)))
	clone := answers.Clone()
	taken := fmt.Sprint(clone.args()...)
	answers.Add(head(41, at(3)))
	answers.Add(head(42, at(4)))
	if got := fmt.Sprint(clone.args()...); got != taken {
		t.Errorf("the clone's answers changed as the original took more:\nwas %s\nnow %s", taken, got)
	}
	if len(clone.runs) != 2 || len(clone.headCodes) != 2 {
		t.Errorf("the clone holds the runs %v and the head codes %v, want pull requests 40 and 41 alone", clone.runs, clone.headCodes)
	}
	original := fmt.Sprint(answers.args()...)
	clone.Add(head(43, at(5)))
	if got := fmt.Sprint(answers.args()...); got != original {
		t.Errorf("the original's answers changed as the clone took more:\nwas %s\nnow %s", original, got)
	}
}
