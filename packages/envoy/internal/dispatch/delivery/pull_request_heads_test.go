package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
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

// gadgetsRepo is the repository project GDGT owns and gadgetsOldRepo the name GitHub knew it by
// before it was renamed: the pair INFRA-1240 is about, where Dispatch reads the two names as one
// repository and the App can read only the new one.
const (
	gadgetsRepo    = "acme/gadgets"
	gadgetsOldRepo = "oldco/gadgets"
)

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

// seedRenamedGadgets records the rename pair gadgetsOldRepo to gadgetsRepo: a repo_projects row of
// GDGT under the old name whose renamed_to is the new one, so both names canonicalise to
// gadgetsRepo once a test reads the pairs after it (renamesOf). The row is not the project's
// default: GDGT's default stays gadgetsRepo, which is what an issue of the project with no
// repository of its own resolves to.
func seedRenamedGadgets(t *testing.T, ctx context.Context, pool *store.Pool) {
	t.Helper()
	seedProjectRepository(t, ctx, pool, "GDGT", "Gadgets", gadgetsRepo)
	if _, err := pool.Exec(ctx, `
		insert into repo_projects (repo, project, created_by, is_default, renamed_to)
		values ($1, 'GDGT', '{"kind":"system","id":"delivery-test"}'::jsonb, false, $2)
		on conflict (repo) do update set renamed_to = excluded.renamed_to
	`, gadgetsOldRepo, gadgetsRepo); err != nil {
		t.Fatalf("record %s as renamed to %s: %v", gadgetsOldRepo, gadgetsRepo, err)
	}
}

// renamesOf is the rename pairs the database holds now, read as the boot reads them
// (store.ReadRepoRenames). A test that seeds a pair by SQL builds its Renames from this after
// the seed, as a process builds its own once at boot.
func renamesOf(t *testing.T, ctx context.Context, pool *store.Pool) refs.Renames {
	t.Helper()
	pairs, err := store.ReadRepoRenames(ctx, pool)
	if err != nil {
		t.Fatalf("read the rename pairs: %v", err)
	}
	return refs.NewRenames(pairs)
}

// unrenamed is an Attributor with no rename pairs, which every test that is not about a rename
// attributes with.
func unrenamed() *Attributor {
	return NewAttributor(refs.Renames{})
}

// seedGadgetsIssueUnderTheOldName is seedGadgetsIssue with the issue's own repo set to
// gadgetsOldRepo: an issue recorded under the name its repository was renamed away from, which
// 243 of INFRA's issues are. It sets the repository rather than leaving it, so the issue
// resolves to the old name itself and not through its project's default.
func seedGadgetsIssueUnderTheOldName(t *testing.T, ctx context.Context, pool *store.Pool, number int) string {
	t.Helper()
	seedRenamedGadgets(t, ctx, pool)
	key := seedGadgetsIssue(t, ctx, pool, number)
	if _, err := pool.Exec(ctx, `update issues set repo = $2 where key = $1`, key, gadgetsOldRepo); err != nil {
		t.Fatalf("record %s under %s: %v", key, gadgetsOldRepo, err)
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
	fastPageRetries(t)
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
	reconcile := NewReconcile(pool, fake.newTestClient(), nil, unrenamed())
	pass := func(after string) {
		t.Helper()
		if err := reconcile.reconcilePullRequestHeads(ctx, time.Now()); err != nil {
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
	readLongAgo := time.Now().Add(-time.Hour)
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
	fastPageRetries(t)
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

	read := time.Now().Add(-time.Hour)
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

	if err := unrenamed().LeaveLinkedHeadsUnread(ctx, pool, []string{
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

	reconcile := NewReconcile(pool, fake.newTestClient(), nil, unrenamed())
	for range 2 {
		if err := reconcile.reconcilePullRequestHeads(ctx, time.Now()); err != nil {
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
	held, err := unrenamed().HeadAttributedTo(ctx, pool, issue, head)
	if err != nil || !held {
		t.Fatalf("HeadAttributedTo(%s) = %v, %v; want true: the link reached the row", issue, held, err)
	}
}

// A link spelled with the name a repository was renamed away from marks the row keyed by the new
// name, the name every row is stored under (refs.Renames.Canonical): LeaveLinkedHeadsUnread reads
// the link's repository through the Attributor's rename pairs.
//
// The negative control is an Attributor that holds no rename pair: the link then names another
// repository, and the row stays read.
func TestALinkUnderARenamedRepositorysOldNameLeavesItsRowUnread(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedRenamedGadgets(t, ctx, pool)
	read := time.Now().Add(-time.Hour)
	eventAt := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
		Repo: gadgetsRepo, Number: 81, HeadSHA: "8181818181818181818181818181818181818181", HeadRef: "topic",
		BaseRef: "main", State: "open", AttributionSource: string(sourceNone), AttributionComplete: true,
		Title: "the work", URL: "https://github.com/" + gadgetsRepo + "/pull/81", EventAt: &eventAt, CheckedAt: &read,
	}); err != nil {
		t.Fatalf("store %s#81: %v", gadgetsRepo, err)
	}
	oldNameLink := []string{"https://github.com/" + gadgetsOldRepo + "/pull/81"}

	if err := unrenamed().LeaveLinkedHeadsUnread(ctx, pool, oldNameLink); err != nil {
		t.Fatalf("leave the old-name link's head unread with no rename pair: %v", err)
	}
	if row := readHead(t, ctx, pool, gadgetsRepo, 81); row.CheckedAt == nil {
		t.Fatalf("%s#81 is unread after an Attributor with no rename pair marked %s, want it read: that link names another repository",
			gadgetsRepo, oldNameLink[0])
	}
	if err := NewAttributor(renamesOf(t, ctx, pool)).LeaveLinkedHeadsUnread(ctx, pool, oldNameLink); err != nil {
		t.Fatalf("leave the old-name link's head unread: %v", err)
	}
	if row := readHead(t, ctx, pool, gadgetsRepo, 81); row.CheckedAt != nil {
		t.Fatalf("%s#81 is read at %v after its link under the old name changed, want unread", gadgetsRepo, row.CheckedAt)
	}
}

// The read-through stores every pull request GitHub names for one commit, each attributed as the
// stored pull requests are.
func TestReadThroughCommitPullsStoresEveryPullRequestNamedForACommit(t *testing.T) {
	fastPageRetries(t)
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
	written, _, err := unrenamed().ReadThroughCommitPulls(ctx, pool, fake.newTestClient(), nil, "acme/widgets",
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
	attributed, err := unrenamed().HeadAttributedTo(ctx, pool, "HEAD-2", "5555555555555555555555555555555555555555")
	if err != nil || !attributed {
		t.Fatalf("HeadAttributedTo(HEAD-2) = %v, %v; want true", attributed, err)
	}
	other, err := unrenamed().HeadAttributedTo(ctx, pool, "HEAD-1", "5555555555555555555555555555555555555555")
	if err != nil || other {
		t.Fatalf("HeadAttributedTo(HEAD-1) = %v, %v; want false", other, err)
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

	stored, err := HeadStoredAt(ctx, pool, "acme/widgets", sha, HeadAnswers{})
	if err != nil || !stored {
		t.Fatalf("HeadStoredAt(acme/widgets) = %v, %v; want true: the row is that repository's, spelt as GitHub spells it",
			stored, err)
	}
	elsewhere, err := HeadStoredAt(ctx, pool, "acme/gadgets", sha, HeadAnswers{})
	if err != nil || elsewhere {
		t.Fatalf("HeadStoredAt(acme/gadgets) = %v, %v; want false: another repository's commit is not this one's",
			elsewhere, err)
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

	pulls, err := unrenamed().LinkedPullRequests(ctx, pool, issue)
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
	fastPageRetries(t)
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
	if _, _, err := unrenamed().ReadThroughCommitPulls(ctx, pool, fake.newTestClient(), nil, "acme/other",
		"7777777777777777777777777777777777777777", time.Now()); err != nil {
		t.Fatalf("read through the commit's pull requests: %v", err)
	}
	head := readHead(t, ctx, pool, "acme/other", 11)
	if head.IssueKey != nil || head.AttributionSource != "none" {
		t.Fatalf("#11 = %+v, want a row attributed to nobody: HEAD-3 resolves to acme/widgets", head)
	}
	attributed, err := unrenamed().HeadAttributedTo(ctx, pool, "HEAD-3", "7777777777777777777777777777777777777777")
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
	fastPageRetries(t)
	pool, ctx := deliveryTestPool(t)
	foreign := seedHeadIssue(t, ctx, pool, 4)
	own := seedGadgetsIssue(t, ctx, pool, 4)

	const sha = "8888888888888888888888888888888888888888"
	title := foreign + ": the other repository's issue, and " + own + " (this one)"

	fake := newFakeGitHub(t)
	// The title names a candidate held to this repository, so neither path needs the commit
	// messages, the fifth source and the only one GitHub is paged for; the handler answers an
	// empty page for a path that asks anyway. How often they ask is no part of this test: what
	// the row holds is.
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

	// The envelope path: #21, reported by a `pull_request` event.
	intake := newIntake(tuningFor(t), nil, pool, deliveryTestLeases(t, pool), client, events.NewBroker(), nil, unrenamed())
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
	if _, _, err := unrenamed().ReadThroughCommitPulls(ctx, pool, client, nil, "acme/gadgets", sha, time.Now()); err != nil {
		t.Fatalf("read through the commit's pull requests: %v", err)
	}
	fromReadThrough := readHead(t, ctx, pool, "acme/gadgets", 22)
	if fromReadThrough.IssueKey == nil || *fromReadThrough.IssueKey != own || fromReadThrough.AttributionSource != "title_body" {
		t.Fatalf("#22 = %+v, want %s from its title", fromReadThrough, own)
	}

	// What the results route asks of this package.
	attributed, err := unrenamed().HeadAttributedTo(ctx, pool, own, sha)
	if err != nil || !attributed {
		t.Fatalf("HeadAttributedTo(%s) = %v, %v; want true", own, attributed, err)
	}
	elsewhere, err := unrenamed().HeadAttributedTo(ctx, pool, foreign, sha)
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
	fastPageRetries(t)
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

	pulls, err := fetchCommitPullPayloads(ctx, client, token, "acme", "widgets", "6666666666666666666666666666666666666666")
	if err != nil {
		t.Fatalf("fetch the pull requests of a commit: %v", err)
	}
	if len(pulls) != 1 || pulls[0].Number != 3 || pulls[0].MergedAt == nil || pulls[0].Base.Ref != "main" {
		t.Fatalf("the pull requests of a commit = %+v, want one merged pull request #3 onto main", pulls)
	}
	if none, err := fetchCommitPullPayloads(ctx, client, token, "acme", "widgets", "0000000000000000000000000000000000000000"); err != nil || len(none) != 0 {
		t.Fatalf("the pull requests of a commit the repository lacks = %+v, %v; want none and no error", none, err)
	}
	if _, err := fetchCommitPullPayloads(ctx, client, token, "acme", "hidden", "6666666666666666666666666666666666666666"); !errors.Is(err, githubapp.ErrRepositoryUnreadable) {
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
	if branch, err := client.DefaultBranch(ctx, token, "acme", "widgets"); err != nil || branch != "main" {
		t.Fatalf("DefaultBranch = %q, %v; want main", branch, err)
	}
	if _, err := client.CommitOnBranch(ctx, token, "acme", "hidden", "main", "6666666666666666666666666666666666666666"); !errors.Is(err, githubapp.ErrRepositoryUnreadable) {
		t.Fatalf("CommitOnBranch on an unreadable repository = %v, want ErrRepositoryUnreadable", err)
	}
}

// Security, the read-through path: anyone may open a pull request from a fork of a public
// repository, at any commit of their choosing, with any title. A fork's head is another
// repository's, so the row is written but attributed to nobody, and a result recorded at that
// commit never stands at it.
func TestAForkPullRequestNamedForACommitIsNoBasisForAResult(t *testing.T) {
	fastPageRetries(t)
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
	if _, _, err := unrenamed().ReadThroughCommitPulls(ctx, pool, fake.newTestClient(), nil, "acme/widgets",
		"9999999999999999999999999999999999999999", time.Now()); err != nil {
		t.Fatalf("read through the commit's pull requests: %v", err)
	}
	head := readHead(t, ctx, pool, "acme/widgets", 21)
	if head.IssueKey != nil || head.AttributionSource != "none" {
		t.Fatalf("#21 = %+v, want a row attributed to nobody: its head is a fork's", head)
	}
	attributed, err := unrenamed().HeadAttributedTo(ctx, pool, "HEAD-4", "9999999999999999999999999999999999999999")
	if err != nil || attributed {
		t.Fatalf("HeadAttributedTo(HEAD-4) = %v, %v; want false", attributed, err)
	}
}

// Security, the envelope path: the same fork, reported by a `pull_request` event. An envelope
// that names no head repository at all — one an older publisher made — attributes nobody
// either, and leaves the row unstamped for the reconcile to settle from GitHub's own answer.
func TestAForkPullRequestEnvelopeIsNoBasisForAResult(t *testing.T) {
	fastPageRetries(t)
	pool, ctx := deliveryTestPool(t)
	seedHeadIssue(t, ctx, pool, 5)

	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/pulls/{number}/commits", func(w http.ResponseWriter, _ *http.Request) {
		t.Error("an envelope whose head is not this repository's paged its commit messages; it attributes nobody whatever they say")
		mustEncode(t, w, []any{})
	})
	intake := newIntake(tuningFor(t), nil, pool, nil, fake.newTestClient(), nil, nil, unrenamed())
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
	attributed, err := unrenamed().HeadAttributedTo(ctx, pool, "HEAD-5", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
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

// An attribution the read-through cannot make from a title, body or branch is not deleted by
// it. The read-through reads the commit messages, the fifth source, exactly as the event path
// does, so a merged row attributed by them keeps its issue when another result's read-through
// lists it again. #32 is the same row when that read fails with something other than a rate
// limit: an incomplete read attributes nobody, and nobody is not an answer it may write over the
// issue the row holds; nor is it a read of the row, so it leaves the row unread for the
// reconcile's merged arm to read again.
func TestAReadThroughKeepsAnAttributionOnlyTheCommitMessagesName(t *testing.T) {
	fastPageRetries(t)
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
	// #32's commit messages are refused, which is no rate limit: the read-through writes the row
	// incomplete, so it deletes nothing and leaves the row unread.
	fake.handle("GET /repos/acme/widgets/pulls/32/commits", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, `{"message":"Resource not accessible by integration"}`)
	})
	if _, _, err := unrenamed().ReadThroughCommitPulls(ctx, pool, fake.newTestClient(), nil, "acme/widgets",
		"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", time.Now()); err != nil {
		t.Fatalf("read through the commit's pull requests: %v", err)
	}
	head := readHead(t, ctx, pool, "acme/widgets", 31)
	if head.IssueKey == nil || *head.IssueKey != "HEAD-6" || head.AttributionSource != string(sourceCommitMessage) {
		t.Fatalf("#31 = %+v, want HEAD-6 kept from its commit messages", head)
	}
	attributed, err := unrenamed().HeadAttributedTo(ctx, pool, "HEAD-6", "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb")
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
	fastPageRetries(t)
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
	reconcile := NewReconcile(pool, fake.newTestClient(), nil, unrenamed())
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
	fastPageRetries(t)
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
	intake := newIntake(tuningFor(t), nil, pool, nil, client, nil, nil, unrenamed())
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
	if attributed, err := unrenamed().HeadAttributedTo(ctx, pool, issue, mergedHead); err != nil || attributed {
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
	read := time.Now().Add(-time.Hour).Truncate(time.Microsecond)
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

	reconcile := NewReconcile(pool, client, nil, unrenamed())
	if err := reconcile.reconcilePullRequestHeads(ctx, time.Now()); err != nil {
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
	attributed, err := unrenamed().HeadAttributedTo(ctx, pool, issue, mergedHead)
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
	if err := reconcile.reconcilePullRequestHeads(ctx, time.Now()); err != nil {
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
	fastPageRetries(t)
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 8)

	const openHead = "1010101010101010101010101010101010101010"
	const mergedHead = "1212121212121212121212121212121212121212"
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/pulls/{number}/commits", func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("#%s's commit messages were paged; its head branch attributes it, and an envelope naming no head repository attributes nobody whatever they say", r.PathValue("number"))
		mustEncode(t, w, []any{})
	})
	intake := newIntake(tuningFor(t), nil, pool, nil, fake.newTestClient(), nil, nil, unrenamed())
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
	attributed, err := unrenamed().HeadAttributedTo(ctx, pool, issue, mergedHead)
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
	if err := NewReconcile(pool, fake.newTestClient(), nil, unrenamed()).reconcilePullRequestHeads(ctx, time.Now()); err != nil {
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

// gadgetsFake answers GitHub's reads of one pull request of gadgetsRepo, by number and by its
// head commit, and 404s the installation lookup of gadgetsOldRepo, which is what GitHub answers
// for a name a repository was renamed away from: a read that does not canonicalise that name
// mints no token for it and learns nothing.
func gadgetsFake(t *testing.T, number int, title, sha string) *fakeGitHub {
	t.Helper()
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/oldco/gadgets/installation", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		mustEncode(t, w, map[string]any{"message": "Not Found"})
	})
	fake.handle(fmt.Sprintf("GET /repos/acme/gadgets/pulls/%d", number), func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, gadgetsPullPayload(number, title, sha))
	})
	fake.handle(fmt.Sprintf("GET /repos/acme/gadgets/pulls/%d/commits", number), func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{})
	})
	fake.handle("GET /repos/acme/gadgets/commits/"+sha+"/pulls", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{gadgetsPullPayload(number, title, sha)})
	})
	return fake
}

// headRepos is every repository holding a row for one pull request number, in order: one
// pull request has one row, and which name keys it is the whole of a rename.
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
			attributor := unrenamed().WithMergeWindow([]string{gadgetsRepo})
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
				mustEncode(t, w, []any{map[string]any{"commit": map[string]any{"message": issue + ": the work"}}})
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
	attributor := unrenamed()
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

// A head row stored under the name its repository was renamed away from, and unread. The
// reconcile is handed that key and can do nothing with it as it stands — the App answers 404 for
// the old name's installation, so no token is minted and no pull request is read — so it
// canonicalises the key first (refs.Renames.Canonical, over the pairs read after the seed as a
// boot reads them): one pass leaves one row, keyed by the name the App can read, attributed to the
// issue, with the old row gone and a result at that head standing at it. A stamped row under an
// old name is the boot's rename pass's to rewrite (store.RewriteRenamedRepositories), and every
// open row was left unread once by 20261129203708_pull_request_heads_open_unread.
func TestReconcileRekeysAHeadStoredUnderARepositorysOldName(t *testing.T) {
	fastPageRetries(t)
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	issue := seedGadgetsIssue(t, ctx, pool, 20)
	seedRenamedGadgets(t, ctx, pool)

	const head = "3131313131313131313131313131313131313131"
	fake := gadgetsFake(t, 520, issue+": the renamed repository's work", head)
	fake.handle("POST /graphql", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, searchResponseJSON(0, nil, false, ""))
	})
	noRuns(t, fake)

	if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
		Repo: gadgetsOldRepo, Number: 520, HeadSHA: "2020202020202020202020202020202020202020",
		HeadRef: "legion/work", BaseRef: "main", State: "open",
	}); err != nil {
		t.Fatalf("store the head under the old name: %v", err)
	}

	NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor(renamesOf(t, ctx, pool))).runOnce(ctx)

	if repos := headRepos(t, ctx, pool, 520); len(repos) != 1 || repos[0] != gadgetsRepo {
		t.Fatalf("#520 is stored under %v after one pass, want only %s: a row keyed by a name the App cannot read is a row nothing can refresh", repos, gadgetsRepo)
	}
	row := readHead(t, ctx, pool, gadgetsRepo, 520)
	if row.HeadSHA != head || row.IssueKey == nil || *row.IssueKey != issue {
		t.Fatalf("#520 after the pass = %+v, want %s at %s", row, issue, head)
	}
	attributed, err := NewAttributor(renamesOf(t, ctx, pool)).HeadAttributedTo(ctx, pool, issue, head)
	if err != nil || !attributed {
		t.Fatalf("HeadAttributedTo(%s, %s) = %v, %v; want true", issue, head, attributed, err)
	}
}

// The issue recorded under the old name, the pull request on the new one: the attribution
// canonicalises both sides, so the issue is held to a pull request of the repository it names
// under the name that repository had. Before the pair was recorded the two strings differed and
// the pull request was attributed to nobody, which is what left every `before_merge` result of
// such an issue unmarked. The pair is seeded by SQL and the Renames read after it, as a boot
// reads it.
func TestAPullRequestIsAttributedToAnIssueRecordedUnderTheOldName(t *testing.T) {
	fastPageRetries(t)
	pool, ctx := deliveryTestPool(t)
	issue := seedGadgetsIssueUnderTheOldName(t, ctx, pool, 21)

	const head = "4141414141414141414141414141414141414141"
	fake := gadgetsFake(t, 521, issue+": the work, on the new name", head)
	attributor := NewAttributor(renamesOf(t, ctx, pool))
	if err := attributor.RefreshPullRequestHead(ctx, pool, fake.newTestClient(), nil, gadgetsRepo, 521, time.Now()); err != nil {
		t.Fatalf("refresh %s#521: %v", gadgetsRepo, err)
	}

	row := readHead(t, ctx, pool, gadgetsRepo, 521)
	if row.IssueKey == nil || *row.IssueKey != issue || row.AttributionSource != "title_body" {
		t.Fatalf("%s#521 = %+v, want %s from its title: the issue's own repo is %s, which is %s under another name",
			gadgetsRepo, row, issue, gadgetsOldRepo, gadgetsRepo)
	}
	attributed, err := attributor.HeadAttributedTo(ctx, pool, issue, head)
	if err != nil || !attributed {
		t.Fatalf("HeadAttributedTo(%s, %s) = %v, %v; want true", issue, head, attributed, err)
	}
}

// A pull request on the new name whose own URL an issue links under the old name. The link
// source compares every spelling of the pull request's URL (refs.URLSpellingsSQL), so the link
// stored before the rename still credits the issue, as the link source and not through the
// title, which names nothing here.
func TestAPullRequestOnTheNewNameIsAttributedByALinkStoredUnderTheOldName(t *testing.T) {
	fastPageRetries(t)
	pool, ctx := deliveryTestPool(t)
	issue := seedGadgetsIssue(t, ctx, pool, 23)
	seedRenamedGadgets(t, ctx, pool)
	if _, err := pool.Exec(ctx, `
		insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'github')
	`, issue, "https://github.com/OldCo/Gadgets/pull/523"); err != nil {
		t.Fatalf("link %s to the pull request under the old name: %v", issue, err)
	}

	const head = "5353535353535353535353535353535353535353"
	fake := gadgetsFake(t, 523, "Work that names no issue", head)
	if err := NewAttributor(renamesOf(t, ctx, pool)).RefreshPullRequestHead(ctx, pool, fake.newTestClient(), nil, gadgetsRepo, 523, time.Now()); err != nil {
		t.Fatalf("refresh %s#523: %v", gadgetsRepo, err)
	}
	row := readHead(t, ctx, pool, gadgetsRepo, 523)
	if row.IssueKey == nil || *row.IssueKey != issue || row.AttributionSource != string(sourceExternalLink) {
		t.Fatalf("%s#523 = %+v, want %s from its external link, which names the pull request under %s",
			gadgetsRepo, row, issue, gadgetsOldRepo)
	}
}

// One pull request that arrived under both names. The read-through writes it under the
// canonical name while the older row still stands under the old one, and the reconcile's
// per-row step, handed the old key, merges them: the canonical row wins, the old row goes, and
// the facts that stand are the ones the upsert's event-time rule keeps.
func TestOnePullRequestStoredUnderBothNamesEndsAsOneRow(t *testing.T) {
	fastPageRetries(t)
	pool, ctx := deliveryTestPool(t)
	issue := seedGadgetsIssue(t, ctx, pool, 22)
	seedRenamedGadgets(t, ctx, pool)

	const head = "5151515151515151515151515151515151515151"
	// The row the old name left: an earlier head, read long enough ago to be stale, attributed
	// to nobody, and its event older than the one GitHub answers with below.
	earlier := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	stale := time.Now().Add(-10 * time.Minute)
	if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
		Repo: gadgetsOldRepo, Number: 522, HeadSHA: "6262626262626262626262626262626262626262",
		HeadRef: "legion/work", BaseRef: "main", State: "open", EventAt: &earlier, CheckedAt: &stale,
	}); err != nil {
		t.Fatalf("store the head under the old name: %v", err)
	}

	fake := gadgetsFake(t, 522, issue+": the work", head)
	client := fake.newTestClient()
	attributor := NewAttributor(renamesOf(t, ctx, pool))
	written, _, err := attributor.ReadThroughCommitPulls(ctx, pool, client, nil, gadgetsRepo, head, time.Now())
	if err != nil || written != 1 {
		t.Fatalf("read through %s at %s = %d, %v; want one row written", gadgetsRepo, head, written, err)
	}
	if repos := headRepos(t, ctx, pool, 522); len(repos) != 2 {
		t.Fatalf("#522 is stored under %v once it has arrived under both names, want both rows", repos)
	}

	if err := attributor.RefreshPullRequestHead(ctx, pool, client, nil, gadgetsOldRepo, 522, time.Now()); err != nil {
		t.Fatalf("refresh the row stored under the old name: %v", err)
	}
	if repos := headRepos(t, ctx, pool, 522); len(repos) != 1 || repos[0] != gadgetsRepo {
		t.Fatalf("#522 is stored under %v after the refresh, want only %s: one pull request, one row, one attribution", repos, gadgetsRepo)
	}
	row := readHead(t, ctx, pool, gadgetsRepo, 522)
	if row.HeadSHA != head || row.IssueKey == nil || *row.IssueKey != issue {
		t.Fatalf("#522 after the refresh = %+v, want %s at %s: the newer event's facts stand", row, issue, head)
	}
}

// dispatch://INFRA-4411 drops repo_projects. Once the boot has read the rename pairs, no
// statement of the attribution names that table: an issue resolves to its project's default
// through projects.default_repo. So with the table gone, a head refresh, a read through a
// commit's pull requests (what a results read asks of delivery) and the attribution of a stored
// pull request each answer with no error, and each credits the issue that resolves to the pull
// request's repository through its project's default.
func TestAttributionAndAHeadRefreshAnswerWithRepoProjectsDropped(t *testing.T) {
	fastPageRetries(t)
	pool, ctx := deliveryTestPool(t)
	issue := seedGadgetsIssue(t, ctx, pool, 24)
	if _, err := pool.Exec(ctx, `drop table repo_projects`); err != nil {
		t.Fatalf("drop repo_projects: %v", err)
	}
	attributor := NewAttributor(renamesOf(t, ctx, pool))

	const head = "2424242424242424242424242424242424242424"
	client := gadgetsFake(t, 524, issue+": the work, with repo_projects gone", head).newTestClient()
	if err := attributor.RefreshPullRequestHead(ctx, pool, client, nil, gadgetsRepo, 524, time.Now()); err != nil {
		t.Fatalf("refresh %s#524: %v", gadgetsRepo, err)
	}
	if row := readHead(t, ctx, pool, gadgetsRepo, 524); row.IssueKey == nil || *row.IssueKey != issue {
		t.Fatalf("%s#524 after the refresh = %+v, want %s, which resolves to %s through its project's default",
			gadgetsRepo, row, issue, gadgetsRepo)
	}
	written, _, err := attributor.ReadThroughCommitPulls(ctx, pool, client, nil, gadgetsRepo, head, time.Now())
	if err != nil || written != 1 {
		t.Fatalf("read through %s at %s = %d, %v; want one row written and no error", gadgetsRepo, head, written, err)
	}

	merged := time.Date(2024, 1, 1, 1, 0, 0, 0, time.UTC)
	if err := UpsertPullRequest(ctx, pool, DeliveryPullRequest{
		Repo: gadgetsRepo, Number: 525, Title: issue + ": the stored work",
		URL: "https://github.com/" + gadgetsRepo + "/pull/525", Author: "octocat",
		CreatedAt: &merged, MergedAt: &merged,
		Attribution: &AttributionInputs{TitleKeys: []string{issue}},
	}); err != nil {
		t.Fatalf("store %s#525: %v", gadgetsRepo, err)
	}
	if _, err := attributor.AttributePullRequests(ctx, pool, 100); err != nil {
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

	if answer := branches.CommitOnBranch(ctx, pool, client, "acme/widgets", "", landedCommit, asked); answer != BranchCarries {
		t.Fatalf("a commit on the default branch of a readable repository = %v, want %v", answer, BranchCarries)
	}

	// GitHub stops answering, and the Branches cache of the default branch goes stale, so the
	// name can no longer be read. The stored yes still answers under the name already resolved.
	readable = false
	later := asked.Add(BranchCommitStaleAfter + time.Minute)
	if answer := branches.CommitOnBranch(ctx, pool, client, "acme/widgets", "", landedCommit, later); answer != BranchCarries {
		t.Fatalf("a stored yes while the repository is unreadable = %v, want %v", answer, BranchCarries)
	}
	if _, canRead := branches.DefaultBranchOf(ctx, client, "acme/widgets", later); canRead {
		t.Fatal("DefaultBranchOf while the App cannot read the repository = true, want false")
	}
	if answer := branches.CommitOnBranch(ctx, pool, client, "acme/widgets", "", unaskedCommit, later); answer != BranchUnknown {
		t.Fatalf("a commit with no stored answer while the repository is unreadable = %v, want %v", answer, BranchUnknown)
	}

	// A repository this process never resolved a default branch for has no name to ask the
	// stored answer about, so it is unknown rather than answered from another repository's.
	if answer := branches.CommitOnBranch(ctx, pool, client, "acme/hidden", "", landedCommit, later); answer != BranchUnknown {
		t.Fatalf("a commit of a repository no read ever named a branch for = %v, want %v", answer, BranchUnknown)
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
// (`Acme/Widgets`) and refs.Renames.Canonical hands a caller's own spelling back where no rename
// is recorded, while the results read asks under the lowercased name an issue's repository is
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
	answer := branches.CommitOnBranch(ctx, pool, fake.newTestClient(), "acme/widgets", base, mergeCommit, time.Now())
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
// The measure is the consumer's delivery count, read twice: once when the cap has been spent,
// and again after two whole redelivery delays, which is when the third delivery would have
// arrived had the envelope been handed back again. An acknowledged message is delivered no
// more, and the count is the one number no other test's leftovers move for this envelope.
func TestAnEnvelopeWhoseHeadRowNeverStoresIsAcknowledgedAtTheCap(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	seedDeliveryProject(t, ctx, pool)
	withoutBranchCommits(t, ctx, pool)
	capHeadWriteDeliveriesAt(t, 2)

	natsClient := intakeTestClient(t)
	startIntake(t, newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool),
		newFakeGitHub(t).newTestClient(), events.NewBroker(), loadedSettingsCache(t, ctx, pool), unrenamed()))
	awaitBoundDurable(t, natsClient)
	before := deliveryConsumerInfo(t, natsClient).Delivered.Consumer

	// A merge, so the seed is written beside the head row and the write is the one that fails.
	publishPullRequestEnvelope(t, natsClient, "acme", "widgets", 9102, map[string]string{
		"kind": "pr", "action": "closed", "merged": "true", "repo": "acme/widgets",
		"number": "9102", "author": "octocat", "base_ref": "integration/x",
		"head_sha":         "3333333333333333333333333333333333333333",
		"merge_commit_sha": "4444444444444444444444444444444444444444",
	})

	var info *natsgo.ConsumerInfo
	waitFor(t, 45*time.Second, func() bool {
		info = deliveryConsumerInfo(t, natsClient)
		return info.Delivered.Consumer-before >= 2
	}, func() string {
		return fmt.Sprintf("the envelope was delivered %d time(s), though a cap of 2 wants both of them: %+v",
			info.Delivered.Consumer-before, info)
	})

	time.Sleep(2 * headWriteRedeliverAfter)
	if delivered := deliveryConsumerInfo(t, natsClient).Delivered.Consumer - before; delivered != 2 {
		t.Fatalf("deliveries of an envelope whose head row never stores, %s after the cap of 2 was spent = %d, want the 2 the cap allows: it is being handed back for ever",
			2*headWriteRedeliverAfter, delivered)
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
// itself is. recordPullRequestHead reads once before it writes — the attribution's candidates;
// the repository's canonical name is no read, since the boot read the rename pairs — and in a
// connection-level outage that is the read that fails first; the head row of a new pull request
// is lost whichever step lost it, since no reconcile pass offers a row that was never written.
// So ErrHeadNotStored marks every failure of that path that making the same attempt again may
// get past (markHeadNotStored).
//
// The failure it leaves unmarked is here too, since what the sentinel is worth is in the line it
// draws. A repository name that is not `owner/repo` never reaches markHeadNotStored at all:
// recordPullRequestHead splits the canonical name for itself, before the attribution, and returns
// that failure bare; every redelivery of the envelope carries the same name. A rate limit is no
// failure of the write at all, which TestARateLimitedEditAfterTheMergeLeavesTheHeadRowUnread
// holds.
func TestTheReadsBeforeAHeadWriteAreMarkedAndTheFailureNoRedeliveryMendsIsNot(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliveryProject(t, ctx, pool)
	in := newIntake(tuningFor(t), nil, pool, nil, newFakeGitHub(t).newTestClient(), events.NewBroker(), nil, unrenamed())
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
		if answer := branches.CommitOnBranch(ctx, pool, client, "acme/widgets", gone, mergeCommit, at); answer != BranchUnseen {
			t.Fatalf("a commit of a branch GitHub cannot answer for = %v, want %v", answer, BranchUnseen)
		}
	}
	if got := compares.Load(); got != 1 {
		t.Fatalf("compare reads within BranchCommitStaleAfter = %d, want 1", got)
	}

	later := asked.Add(BranchCommitStaleAfter + time.Minute)
	if answer := branches.CommitOnBranch(ctx, pool, client, "acme/widgets", gone, mergeCommit, later); answer != BranchUnseen {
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

	if answer := branches.CommitOnBranch(ctx, pool, client, "acme/widgets", branch, mergeCommit, asked); answer != BranchUnknown {
		t.Fatalf("a commit of a branch GitHub answered 500 about = %v, want %v", answer, BranchUnknown)
	}
	soon := asked.Add(time.Second)
	if answer := branches.CommitOnBranch(ctx, pool, client, "acme/widgets", branch, mergeCommit, soon); answer != BranchDoesNotCarry {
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
	if answer := branches.CommitOnBranch(ctx, pool, client, "acme/widgets", "main", landedCommit, asked); answer != BranchCarries {
		t.Fatalf("warming the installation token: a commit the branch carries = %v, want %v", answer, BranchCarries)
	}

	abandoned, leave := context.WithCancel(ctx)
	leave()
	if answer := branches.CommitOnBranch(abandoned, pool, client, "acme/widgets", branch, mergeCommit, asked); answer != BranchUnknown {
		t.Fatalf("a compare read whose caller went away = %v, want %v", answer, BranchUnknown)
	}
	soon := asked.Add(time.Second)
	if answer := branches.CommitOnBranch(ctx, pool, client, "acme/widgets", branch, mergeCommit, soon); answer != BranchCarries {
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
		if answer := branches.CommitOnBranch(ctx, pool, client, "acme/widgets", DefaultBranch, sha, asked); answer != BranchUnseen {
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

	if answer := branches.CommitOnBranch(ctx, pool, client, "acme/widgets", "main", mergeCommit, asked); answer != BranchUnseen {
		t.Fatalf("a commit GitHub answers 404 about, asked for under the default branch's own name = %v, want %v", answer, BranchUnseen)
	}
	if answer := branches.CommitOnBranch(ctx, pool, client, "acme/widgets", DefaultBranch, unaskedCommit, asked); answer != BranchUnseen {
		t.Fatalf("another commit of that branch, asked for as the default branch = %v, want %v", answer, BranchUnseen)
	}
	if got := compares.Load(); got != 2 {
		t.Fatalf("compare reads = %d, want one for each commit: a refusal under the default branch's own name holds nothing", got)
	}
	if got := len(branches.compares); got != 0 {
		t.Fatalf("hold entries once the default branch's name is resolved = %d, want none: the entry the cold cache left is deleted as the name is recognised", got)
	}

	if answer := branches.CommitOnBranch(ctx, pool, client, "acme/widgets", "main", landedCommit, asked); answer != BranchUnseen {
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
	if answer := branches.CommitOnBranch(ctx, pool, client, "acme/widgets", DefaultBranch, landedCommit, asked); answer != BranchCarries {
		t.Fatalf("a commit on the default branch of a readable repository = %v, want %v", answer, BranchCarries)
	}
	spent := compares.Load()

	// The App loses the repository, and the read that named the branch goes stale.
	readable = false
	later := asked.Add(BranchCommitStaleAfter + time.Minute)
	const walked = 10
	answers := make([]BranchAnswer, 0, walked)
	for commit := range walked {
		answers = append(answers, branches.CommitOnBranch(
			ctx, pool, client, "acme/widgets", "main", fmt.Sprintf("%040x", commit), later))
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
	arrived, release := make(chan struct{}), make(chan struct{})
	fake := newFakeGitHub(t)
	// The first compare read is the slow refusal and every read after it is answered, which
	// orders the race without the handler having to read the commit out of the path.
	fake.handle("GET /repos/acme/widgets/compare/{basehead}", func(w http.ResponseWriter, _ *http.Request) {
		if compares.Add(1) == 1 {
			close(arrived)
			<-release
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
	go func() {
		refused <- branches.CommitOnBranch(ctx, pool, client, "acme/widgets", branch, unaskedCommit, asked)
	}()
	<-arrived
	if answer := branches.CommitOnBranch(ctx, pool, client, "acme/widgets", branch, landedCommit, asked.Add(time.Second)); answer != BranchCarries {
		t.Fatalf("a commit the branch carries, read while the refusal is in flight = %v, want %v", answer, BranchCarries)
	}
	close(release)
	if answer := <-refused; answer != BranchUnseen {
		t.Fatalf("the read GitHub refused = %v, want %v", answer, BranchUnseen)
	}

	if answer := branches.CommitOnBranch(ctx, pool, client, "acme/widgets", branch, mergeCommit, asked.Add(2*time.Second)); answer != BranchCarries {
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
// (markUnseen), and the entry goes on the first read past its own span.
func TestAHoldNothingStandsForIsDroppedAsItIsRead(t *testing.T) {
	t.Parallel()
	branches := &Branches{}
	pair := repoBranch{repo: "acme/widgets", branch: "integration/138"}
	asked := time.Now()

	branches.markUnseen(nil, pair, asked)
	if !branches.unseenHeld(nil, pair, asked.Add(BranchCommitStaleAfter/2)) {
		t.Fatal("a pair held half the span ago reads unheld, want held")
	}
	if branches.unseenHeld(nil, pair, asked.Add(BranchCommitStaleAfter+time.Minute)) {
		t.Fatal("a pair held past the span reads held, want unheld")
	}
	if got := len(branches.compares); got != 0 {
		t.Fatalf("entries after reading a hold nothing stands for = %d, want none", got)
	}

	branches.markSeen(nil, pair, asked)
	if branches.unseenHeld(nil, pair, asked.Add(time.Minute)) {
		t.Fatal("a pair GitHub answered reads held, want unheld")
	}
	if got := len(branches.compares); got != 1 {
		t.Fatalf("entries after reading a pair answered a minute ago = %d, want the answer kept", got)
	}
	if branches.unseenHeld(nil, pair, asked.Add(BranchCommitStaleAfter+time.Minute)) {
		t.Fatal("a pair answered past the span reads held, want unheld")
	}
	if got := len(branches.compares); got != 0 {
		t.Fatalf("entries after reading a pair whose answer is older than the span = %d, want none", got)
	}
}

// capturedRepo is the repository the GitHub answers under testdata/github-pulls were read from
// (its README.md says how each was captured).
const capturedRepo = "cybermonklabs/legion"

// capturedBytes is the captured GitHub answer name, as GitHub gave it.
func capturedBytes(t testing.TB, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "github-pulls", name))
	if err != nil {
		t.Fatalf("read the captured %s: %v", name, err)
	}
	return raw
}

// capturedObject is the captured GitHub answer name decoded as a webhook body's objects are.
func capturedObject(t testing.TB, name string) map[string]any {
	t.Helper()
	var object map[string]any
	if err := json.Unmarshal(capturedBytes(t, name), &object); err != nil {
		t.Fatalf("decode the captured %s: %v", name, err)
	}
	return object
}

// capturedPayload is the captured pull request name decoded as Dispatch's GitHub reads decode one.
func capturedPayload(t testing.TB, name string) pullRequestPayload {
	t.Helper()
	var payload pullRequestPayload
	if err := json.Unmarshal(capturedBytes(t, name), &payload); err != nil {
		t.Fatalf("decode the captured %s as a pull request: %v", name, err)
	}
	return payload
}

// capturedPullRequestEnvelope is the payload of the `pull_request` envelope the listener's own
// writer (contracts.GithubEnvelopes) makes of the webhook body GitHub sends for action on the
// captured pull request name: its action, number, the captured pull request, the captured
// repository and, as the sender, the pull request's merger, else its author. Every GitHub value in
// it is a captured one.
func capturedPullRequestEnvelope(t testing.TB, name, action string) string {
	t.Helper()
	pull := capturedObject(t, name)
	sender := pull["merged_by"]
	if sender == nil {
		sender = pull["user"]
	}
	body := map[string]any{
		"action": action, "number": pull["number"], "pull_request": pull,
		"repository": capturedObject(t, "repository.json"), "sender": sender,
	}
	delivery := "captured-" + strings.TrimSuffix(name, ".json") + "-" + action
	for _, item := range contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{
		Event: "pull_request", Delivery: delivery, Body: body, EventID: "event-" + delivery, TraceID: "trace-" + delivery,
	}, "@legion") {
		if err := item.Validate(); err != nil {
			t.Fatalf("the envelope of %s %s: %v", action, name, err)
		}
		var fields struct {
			Kind string `json:"kind"`
		}
		if err := json.Unmarshal([]byte(item.Payload), &fields); err == nil && fields.Kind == "pr" {
			return item.Payload
		}
	}
	t.Fatalf("the listener's writer makes no pull request envelope of %s %s", action, name)
	return ""
}

// headMerge is what a head row holds of its pull request's merge, beside the facts a late merge
// event must keep.
type headMerge struct {
	state, mergeCommit, title, headSHA string
	mergedBy                           *string
	mergedAt, unreadableAt, triedAt    *time.Time
	eventAt                            *time.Time
}

func readHeadMerge(t testing.TB, ctx context.Context, pool *store.Pool, repo string, number int) headMerge {
	t.Helper()
	var merge headMerge
	if err := pool.QueryRow(ctx, `
		select state, merge_commit_sha, title, head_sha, merged_by, merged_at, merged_by_unreadable_at,
			merged_by_tried_at, event_at
		from pull_request_heads where repo = $1 and number = $2
	`, repo, number).Scan(&merge.state, &merge.mergeCommit, &merge.title, &merge.headSHA, &merge.mergedBy,
		&merge.mergedAt, &merge.unreadableAt, &merge.triedAt, &merge.eventAt); err != nil {
		t.Fatalf("read the merge of %s#%d: %v", repo, number, err)
	}
	return merge
}

// shownLogin is a stored login for a failure's message.
func shownLogin(login *string) string {
	if login == nil {
		return "no merger"
	}
	return *login
}

// requestLog records every request a fake GitHub is sent, the App's installation lookups, grants
// and token mints included, as "<METHOD> <path>".
type requestLog struct {
	mu   sync.Mutex
	seen []string
}

func (l *requestLog) record(r *http.Request) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.seen = append(l.seen, r.Method+" "+r.URL.Path)
}

func (l *requestLog) all() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.seen)
}

// countedClient is the App client of the fake, whose every request log records.
func (f *fakeGitHub) countedClient(log *requestLog) *githubapp.Client {
	f.t.Helper()
	return newAppClient(f.t, githubtest.Spec{Record: log.record, Handle: f.mux.ServeHTTP})
}

// A read of GitHub that answers a merged pull request stores its merger, the account GitHub names
// in merged_by: a person's login (6553, merged by sjawhar) and an App's (6944, merged by
// legion-implementer[bot]), which carries GitHub's bot mark, the "[bot]" GitHub ends every App
// account's login with, exactly where GitHub types the account Bot. An open pull request (the
// open one captured) has no merger.
func TestAGitHubReadOfAMergedPullRequestStoresItsMerger(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	for _, row := range []struct {
		file string
		want string
	}{
		{"6553.json", "sjawhar"},
		{"6944.json", "legion-implementer[bot]"},
		{"open.json", ""},
	} {
		payload := capturedPayload(t, row.file)
		head := headRow(capturedRepo, payload, headAttributionResult{source: string(sourceNone)}, nil)
		if head.MergedBy != row.want {
			t.Errorf("%s reads the merger %q, want %q", row.file, head.MergedBy, row.want)
		}
		if err := UpsertPullRequestHead(ctx, pool, nil, head); err != nil {
			t.Fatalf("store %s: %v", row.file, err)
		}
		stored := readHeadMerge(t, ctx, pool, capturedRepo, payload.Number)
		if got := shownLogin(stored.mergedBy); (row.want == "" && stored.mergedBy != nil) || (row.want != "" && got != row.want) {
			t.Errorf("%s's row holds %s, want %q", row.file, got, row.want)
		}
		mergedBy, _ := capturedObject(t, row.file)["merged_by"].(map[string]any)
		bot := mergedBy != nil && mergedBy["type"] == "Bot"
		if strings.HasSuffix(row.want, "[bot]") != bot {
			t.Errorf("%s's merger %q carries the bot mark %t, and GitHub types it a Bot: %t", row.file, row.want, !bot, bot)
		}
	}
}

// A `pull_request` envelope stores the merger it names: the captured merges of a person (6553) and
// of an App (6944), each closed, and the captured open pull request, opened, which names none. Each
// body is built from captured objects alone and goes through the listener's own writer and
// Dispatch's envelope intake, which asks GitHub nothing for them: each body is longer than an
// envelope carries, so its attribution reads nothing.
func TestAPullRequestEventStoresItsMergedBy(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	requests := &requestLog{}
	intake := newIntake(tuningFor(t), nil, pool, nil, newFakeGitHub(t).countedClient(requests), nil, nil, unrenamed())
	for _, row := range []struct {
		file, action, want string
	}{
		{"6553.json", "closed", "sjawhar"},
		{"6944.json", "closed", "legion-implementer[bot]"},
		{"open.json", "opened", ""},
	} {
		if _, err := intake.route(ctx, nil, capturedPullRequestEnvelope(t, row.file, row.action)); err != nil {
			t.Fatalf("the intake of %s %s: %v", row.action, row.file, err)
		}
		stored := readHeadMerge(t, ctx, pool, capturedRepo, capturedPayload(t, row.file).Number)
		if (row.want == "") != (stored.mergedBy == nil) || row.want != "" && *stored.mergedBy != row.want {
			t.Errorf("after %s %s the row holds %s, want %q", row.action, row.file, shownLogin(stored.mergedBy), row.want)
		}
	}
	if seen := requests.all(); len(seen) != 0 {
		t.Errorf("the intake asked GitHub %q, want nothing", seen)
	}
}

// A merge event that reaches Dispatch after a newer observation of its pull request, which named
// no merger, fills the merge's facts the row lacks and keeps every newer fact: the upsert's
// event-time guard refuses the older event's write whole, and its merge facts are filled apart
// (fillMergeFacts). A merge time and commit the row holds are kept, and so is a merger. A fill
// that fails stores nothing of the head write: the row and the events stand as they were.
func TestALateMergeEventFillsTheMergerAndKeepsNewerFacts(t *testing.T) {
	captured := capturedPayload(t, "6553.json")
	newer := time.Date(2026, time.December, 2, 9, 0, 0, 0, time.UTC)
	if !captured.UpdatedAt.Before(newer) {
		t.Fatalf("the captured event is of %s, want it older than the row's %s", captured.UpdatedAt, newer)
	}
	const newerSHA = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	const newerTitle = "A title edited after the merge"
	held := time.Date(2026, time.December, 1, 8, 0, 0, 0, time.UTC)
	const heldCommit = "cccccccccccccccccccccccccccccccccccccccc"
	someone := "someone-else"

	// seed writes the newer observation through upsertHeadRow, merged, with the merge facts given,
	// and answers the intake the event goes through, whose fake GitHub must be sent nothing.
	seed := func(t *testing.T, mergedAt *time.Time, mergeCommit, mergedBy string) (*Intake, *requestLog, *store.Pool, context.Context) {
		t.Helper()
		pool, ctx := deliveryTestPool(t)
		if _, err := upsertHeadRow(ctx, pool, PullRequestHead{
			Repo: capturedRepo, Number: captured.Number, HeadSHA: newerSHA, HeadRef: captured.Head.Ref,
			BaseRef: captured.Base.Ref, State: "merged", AttributionSource: string(sourceNone), Title: newerTitle,
			URL: captured.HTMLURL, EventAt: &newer, MergedAt: mergedAt, MergeCommitSHA: mergeCommit, MergedBy: mergedBy,
		}); err != nil {
			t.Fatalf("store the newer observation: %v", err)
		}
		requests := &requestLog{}
		return newIntake(tuningFor(t), nil, pool, nil, newFakeGitHub(t).countedClient(requests), nil, nil, unrenamed()), requests, pool, ctx
	}
	event := capturedPullRequestEnvelope(t, "6553.json", "closed")
	keepsNewer := func(t *testing.T, stored headMerge) {
		t.Helper()
		if stored.title != newerTitle || stored.headSHA != newerSHA || stored.eventAt == nil || !stored.eventAt.Equal(newer) {
			t.Errorf("the row holds title %q, head %s, event_at %v; want the newer observation's %q, %s, %s",
				stored.title, stored.headSHA, stored.eventAt, newerTitle, newerSHA, newer)
		}
	}
	noRequest := func(t *testing.T, requests *requestLog) {
		t.Helper()
		if seen := requests.all(); len(seen) != 0 {
			t.Errorf("the intake asked GitHub %q, want nothing", seen)
		}
	}

	t.Run("a row that holds the merge time and commit keeps them and gains the merger", func(t *testing.T) {
		intake, requests, pool, ctx := seed(t, &held, heldCommit, "")
		if _, err := intake.route(ctx, nil, event); err != nil {
			t.Fatalf("the intake of the merge: %v", err)
		}
		stored := readHeadMerge(t, ctx, pool, capturedRepo, captured.Number)
		if shownLogin(stored.mergedBy) != "sjawhar" {
			t.Errorf("the row holds %s, want the event's sjawhar", shownLogin(stored.mergedBy))
		}
		if stored.mergedAt == nil || !stored.mergedAt.Equal(held) || stored.mergeCommit != heldCommit {
			t.Errorf("the row holds the merge %v at %s, want the %s at %s it held", stored.mergedAt, stored.mergeCommit, held, heldCommit)
		}
		keepsNewer(t, stored)
		noRequest(t, requests)
	})

	t.Run("a row that holds no merge time and commit gains the event's", func(t *testing.T) {
		intake, requests, pool, ctx := seed(t, nil, "", "")
		if _, err := intake.route(ctx, nil, event); err != nil {
			t.Fatalf("the intake of the merge: %v", err)
		}
		stored := readHeadMerge(t, ctx, pool, capturedRepo, captured.Number)
		if shownLogin(stored.mergedBy) != "sjawhar" {
			t.Errorf("the row holds %s, want the event's sjawhar", shownLogin(stored.mergedBy))
		}
		if stored.mergedAt == nil || !stored.mergedAt.Equal(*captured.MergedAt) || stored.mergeCommit != *captured.MergeCommitSHA {
			t.Errorf("the row holds the merge %v at %s, want the event's %s at %s", stored.mergedAt, stored.mergeCommit,
				*captured.MergedAt, *captured.MergeCommitSHA)
		}
		keepsNewer(t, stored)
		noRequest(t, requests)
	})

	t.Run("a row that holds a merger keeps it", func(t *testing.T) {
		intake, requests, pool, ctx := seed(t, &held, heldCommit, someone)
		if _, err := intake.route(ctx, nil, event); err != nil {
			t.Fatalf("the intake of the merge: %v", err)
		}
		stored := readHeadMerge(t, ctx, pool, capturedRepo, captured.Number)
		if shownLogin(stored.mergedBy) != someone {
			t.Errorf("the row holds %s, want the %s it held", shownLogin(stored.mergedBy), someone)
		}
		keepsNewer(t, stored)
		noRequest(t, requests)
	})

	t.Run("a fill that fails stores nothing of the head write", func(t *testing.T) {
		intake, requests, pool, ctx := seed(t, nil, "", "")
		failed := errors.New("the fill of the merge facts failed")
		previous := fillMergeFacts
		fillMergeFacts = func(context.Context, Querier, string, int, string, *time.Time, string) error { return failed }
		t.Cleanup(func() { fillMergeFacts = previous })
		row := func() (string, int) {
			var text string
			var count int
			if err := pool.QueryRow(ctx, `
				select (select to_jsonb(h)::text from pull_request_heads h where repo = $1 and number = $2),
					(select count(*) from events)
			`, capturedRepo, captured.Number).Scan(&text, &count); err != nil {
				t.Fatalf("read the row and the events: %v", err)
			}
			return text, count
		}
		beforeRow, beforeEvents := row()
		_, err := intake.route(ctx, nil, event)
		if !errors.Is(err, ErrHeadNotStored) || !errors.Is(err, failed) {
			t.Fatalf("the intake of the merge answered %v, want ErrHeadNotStored over the failed fill", err)
		}
		afterRow, afterEvents := row()
		if afterRow != beforeRow || afterEvents != beforeEvents {
			t.Errorf("after the failed fill the row is\n%s\nwith %d events, want\n%s\nwith %d", afterRow, afterEvents, beforeRow, beforeEvents)
		}
		noRequest(t, requests)
	})
}

// A commit's pull request list, which GitHub answers with merged_at and without merged or
// merged_by, writes no merger: a row that holds one keeps it, and a row that holds none keeps none
// and stays a row the merger fill reads, with no merged_by_unreadable_at and no
// merged_by_tried_at, as its next pass shows.
func TestACommitListReadKeepsAKnownMergerAndLeavesAnUnknownOneEligible(t *testing.T) {
	t.Parallel()
	captured := capturedPayload(t, "6944.json")
	sha := *captured.MergeCommitSHA
	listed := capturedBytes(t, "commit-pulls-6944.json")
	var list []map[string]any
	if err := json.Unmarshal(listed, &list); err != nil || len(list) != 1 {
		t.Fatalf("the captured list holds %d pull requests (%v), want 6944 alone", len(list), err)
	}
	if _, named := list[0]["merged_by"]; named {
		t.Fatal("the captured list names a merger; this test is of a list that names none")
	}
	github := func(t *testing.T) (*githubapp.Client, *requestLog) {
		fake := newFakeGitHub(t)
		fake.handle("GET /repos/cybermonklabs/legion/commits/{sha}/pulls", func(w http.ResponseWriter, r *http.Request) {
			if r.PathValue("sha") != sha {
				t.Errorf("the list of %s was asked, want %s's", r.PathValue("sha"), sha)
			}
			_, _ = w.Write(listed)
		})
		fake.handle("GET /repos/cybermonklabs/legion/pulls/6944/commits", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`[]`))
		})
		fake.handle("GET /repos/cybermonklabs/legion/pulls/6944", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write(capturedBytes(t, "6944.json"))
		})
		requests := &requestLog{}
		return fake.countedClient(requests), requests
	}

	t.Run("a row that holds a merger keeps it", func(t *testing.T) {
		t.Parallel()
		pool, ctx := deliveryTestPool(t)
		older := captured.CreatedAt
		if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
			Repo: capturedRepo, Number: captured.Number, HeadSHA: captured.Head.SHA, HeadRef: captured.Head.Ref,
			BaseRef: captured.Base.Ref, State: "merged", AttributionSource: string(sourceNone), Title: captured.Title,
			EventAt: &older, MergedAt: captured.MergedAt, MergeCommitSHA: sha, MergedBy: "legion-implementer[bot]",
		}); err != nil {
			t.Fatalf("store the row with its merger: %v", err)
		}
		client, _ := github(t)
		if _, _, err := unrenamed().ReadThroughCommitPulls(ctx, pool, client, nil, capturedRepo, sha, time.Now()); err != nil {
			t.Fatalf("read the commit's pull requests: %v", err)
		}
		stored := readHeadMerge(t, ctx, pool, capturedRepo, captured.Number)
		if stored.state != "merged" || shownLogin(stored.mergedBy) != "legion-implementer[bot]" {
			t.Errorf("after the list's write the row is %s with %s, want merged with the merger it held", stored.state, shownLogin(stored.mergedBy))
		}
	})

	t.Run("a row that holds none keeps none and the fill reads it", func(t *testing.T) {
		t.Parallel()
		pool, ctx := deliveryTestPool(t)
		client, requests := github(t)
		if _, _, err := unrenamed().ReadThroughCommitPulls(ctx, pool, client, nil, capturedRepo, sha, time.Now()); err != nil {
			t.Fatalf("read the commit's pull requests: %v", err)
		}
		stored := readHeadMerge(t, ctx, pool, capturedRepo, captured.Number)
		if stored.state != "merged" || stored.mergedBy != nil || stored.unreadableAt != nil || stored.triedAt != nil {
			t.Fatalf("after the list's write the row is %s with %s, unreadable at %v, tried at %v; want merged with no merger, never read by the fill",
				stored.state, shownLogin(stored.mergedBy), stored.unreadableAt, stored.triedAt)
		}
		before := len(requests.all())
		testFill(t, pool, client, unrenamed(), endTheMinute).fillMergers(ctx)
		if reads := pullReads(requests.all()[before:]); !slices.Equal(reads, []string{"GET /repos/cybermonklabs/legion/pulls/6944"}) {
			t.Errorf("the fill read %q, want 6944 once", reads)
		}
		if stored := readHeadMerge(t, ctx, pool, capturedRepo, captured.Number); shownLogin(stored.mergedBy) != "legion-implementer[bot]" {
			t.Errorf("after the fill the row holds %s, want legion-implementer[bot]", shownLogin(stored.mergedBy))
		}
	})
}
