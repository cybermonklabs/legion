package delivery

import (
	"context"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const hiddenIssue = "HIDE-1"

type itemProtectionRig struct {
	ctx                      context.Context
	pool, requests           *store.Pool
	own, away                string
	outsider, both, everyone context.Context
}

// HIDE-1 is of the repository the pull requests are in, which is what lets a branch, a commit or a
// cited GitHub issue choose it. SEALED claims no pull request: it is what both cannot see, and a
// reader who may not see every project is refused a pull request whose words are unread.
func newItemProtectionRig(t *testing.T) *itemProtectionRig {
	t.Helper()
	database := storetest.Open(t)
	rig := &itemProtectionRig{ctx: t.Context(), pool: database.Pool, requests: storetest.Request(t, database).Pool}
	rig.own, rig.away = seedGadgetsIssue(t, rig.ctx, rig.pool, 501), seedHeadIssue(t, rig.ctx, rig.pool, 47)
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee, owner, visibility)
			values ('HIDE', 'Hidden', 'alice', 'alice', 'private'), ('SEALED', 'Sealed', 'alice', 'alice', 'private')`,
		`insert into issues (key, project_key, number, title, status, created_by, rank, repo)
			values ('HIDE-1', 'HIDE', 1, 'The hidden work', 'todo', '{"kind":"system","id":"test"}', 'HIDE-1', 'acme/gadgets')`,
	} {
		if _, err := rig.pool.Exec(rig.ctx, statement); err != nil {
			t.Fatalf("seed the private projects: %v\n%s", err, statement)
		}
	}
	rig.outsider = rig.as(deliveryProject, "GDGT")
	rig.both = rig.as(deliveryProject, "GDGT", "HIDE")
	rig.everyone = store.WithViewer(rig.as(deliveryProject, "GDGT", "HIDE", "SEALED"), store.Viewer{
		Person: "reader@example.com", Sees: []string{deliveryProject, "GDGT", "HIDE", "SEALED"}, Open: true, EveryProject: true,
	})
	for _, reader := range []struct {
		as    context.Context
		every bool
	}{{rig.outsider, false}, {rig.both, false}, {rig.everyone, true}} {
		var role string
		var every bool
		if err := rig.requests.QueryRow(reader.as, `select current_user::text, public.dispatch_viewer_sees_every_project()`).Scan(&role, &every); err != nil {
			t.Fatalf("read who a reader's statements run as: %v", err)
		}
		if role != store.RequestRole || every != reader.every {
			t.Fatalf("a reader runs as %q and sees every project: %t, want %q and %t", role, every, store.RequestRole, reader.every)
		}
	}
	return rig
}

// Each reader is a full member, whom an unfilled row does not stop, and declares no owner rule, so a
// read that turned to the tables' owner is refused.
func (r *itemProtectionRig) as(sees ...string) context.Context {
	viewer := store.Viewer{Person: "reader@example.com", Sees: sees, Open: true}
	return store.WithOwnerRules(store.WithViewer(r.ctx, viewer), "a stored delivery read", nil)
}

func (r *itemProtectionRig) link(t *testing.T, issue, url string) {
	t.Helper()
	if _, err := r.pool.Exec(r.ctx, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`, issue, url); err != nil {
		t.Fatalf("link %s to %s: %v", issue, url, err)
	}
}

// settle does what the item worker does after a commit that no request settles itself.
func (r *itemProtectionRig) settle(t *testing.T) {
	t.Helper()
	if err := (&store.Store{Pool: r.pool}).SettleItemClaimMarks(r.ctx, ""); err != nil {
		t.Fatalf("settle the item claim marks: %v", err)
	}
}

func (r *itemProtectionRig) refresh(t *testing.T, fake *fakeGitHub, number int) {
	t.Helper()
	if err := NewAttributor().RefreshPullRequestHead(r.ctx, r.pool, fake.newTestClient(), nil, nil, gadgetsRepo, number, time.Now()); err != nil {
		t.Fatalf("refresh #%d: %v", number, err)
	}
}

func (r *itemProtectionRig) recordRun(t *testing.T, number int) {
	t.Helper()
	started := firstSourceMerged.Add(-time.Hour)
	run := changeTestRun(int64(number), DeliveryRunKindPRChecks, started, started)
	run.Repo, run.PRNumber, run.HeadSHA = gadgetsRepo, &number, firstSourceHead(number)
	if err := UpsertRun(r.ctx, r.pool, run); err != nil {
		t.Fatalf("store the checks run of #%d: %v", number, err)
	}
	jobs := []DeliveryRunJob{{Repo: gadgetsRepo, RunID: run.RunID, Name: "build", StartedAt: &started}}
	if err := UpsertRunJobs(r.ctx, r.pool, gadgetsRepo, run.RunID, nil, jobs, ListedWhileRunning()); err != nil {
		t.Fatalf("store the job of #%d's run: %v", number, err)
	}
}

func (r *itemProtectionRig) headCredit(t *testing.T, number int) firstSourcePick {
	t.Helper()
	head := readHead(t, r.ctx, r.pool, gadgetsRepo, number)
	return firstSourcePick{key: creditedTo(head.IssueKey), source: attributionSource(head.AttributionSource)}
}

type inputEvidence struct {
	issue           string
	arrays          int
	headRead, stale bool
}

func (r *itemProtectionRig) evidence(t *testing.T, number int) inputEvidence {
	t.Helper()
	var got inputEvidence
	if err := r.pool.QueryRow(r.ctx, `
		select coalesce(issue_key, ''), num_nonnulls(attribution_title_keys, attribution_cited_issues, attribution_branch_keys, attribution_commit_keys,
			attribution_body_trailer_keys, attribution_commit_trailer_keys, attribution_title_only_keys), attribution_head_repo is not null, attribution_inputs_stale
		from delivery_pull_requests where repo = $1 and number = $2`, gadgetsRepo, number).Scan(&got.issue, &got.arrays, &got.headRead, &got.stale); err != nil {
		t.Fatalf("read the inputs of the delivery row #%d: %v", number, err)
	}
	return got
}

func (r *itemProtectionRig) windowHolds(t *testing.T, as context.Context, number int) bool {
	t.Helper()
	pulls, err := ListPullRequestsInWindow(as, r.requests, firstSourceMerged, firstSourceMerged.Add(time.Hour))
	if err != nil {
		t.Fatalf("read the delivery window: %v", err)
	}
	return slices.ContainsFunc(pulls, func(pull DeliveryPullRequest) bool { return pull.Repo == gadgetsRepo && pull.Number == number })
}

type itemRows struct{ name, from string }

var (
	itemPull       = itemRows{"the delivery row", `delivery_pull_requests t where t.repo = 'acme/gadgets' and t.number = $1::int`}
	itemPullChange = itemRows{"a logged change of the delivery row", `delivery_changes t where t.repo = 'acme/gadgets' and t.kind = 'pull_request' and t.ref = $1::int::text`}
	itemHead       = itemRows{"the head row", `pull_request_heads t where t.repo = 'acme/gadgets' and t.number = $1::int`}
	itemRun        = itemRows{"the checks run", `delivery_runs t where t.repo = 'acme/gadgets' and t.pr_number = $1::int`}
	itemRunJob     = itemRows{"the run's job", `delivery_run_jobs t where t.repo = 'acme/gadgets' and t.run_id = $1::int`}
	itemRunChange  = itemRows{"a logged change of the run", `delivery_changes t where t.repo = 'acme/gadgets' and t.kind in ('run', 'run_job') and t.ref = $1::int::text`}
)

// The column is read through the row's JSON, so a table without one answers nil and not an error.
func (r *itemProtectionRig) targets(t *testing.T, rows itemRows, number int) [][]string {
	t.Helper()
	found, err := r.pool.Query(r.ctx, `select coalesce(to_jsonb(t) -> 'target_project_keys', 'null'::jsonb) from `+rows.from, number)
	if err != nil {
		t.Fatalf("read the targets of %s of #%d: %v", rows.name, number, err)
	}
	targets, err := pgx.CollectRows(found, pgx.RowTo[[]string])
	if err != nil {
		t.Fatalf("read the targets of %s of #%d: %v", rows.name, number, err)
	}
	if len(targets) == 0 {
		t.Fatalf("#%d stored no row for %s", number, rows.name)
	}
	for _, keys := range targets {
		slices.Sort(keys)
	}
	return targets
}

func (r *itemProtectionRig) wantAtLeast(t *testing.T, rows itemRows, number int, known ...string) {
	t.Helper()
	for _, got := range r.targets(t, rows, number) {
		for _, project := range known {
			if !slices.Contains(got, project) {
				t.Errorf("%s of #%d requires %q, want %s at least: words that are unread leave no target missing or empty", rows.name, number, got, project)
			}
		}
	}
}

// A link is not a pull request's own word. Where a link decides a stored pull request's issue, each
// project with a claim on it is required too: of every issue that links it, of every issue that links
// a GitHub issue it cites, and of the issue its own words choose.
//
// Each hidden row is stored as HIDE-1's and then moved by a link of an issue the outsider sees, so its
// stored issue alone would serve it: after the link that is an issue the outsider sees, or none.
func TestALinkTakesNoClaimFromAStoredPullRequest(t *testing.T) {
	t.Parallel()
	rig := newItemProtectionRig(t)
	const cited = "https://github.com/acme/gadgets/issues/"
	for _, tc := range []struct {
		name          string
		number        int
		pull          firstSourcePull
		held          string
		by, url       string
		before, after firstSourcePick
		asked         string
		targets       []string
		readable      bool
	}{
		{
			name: "named by its branch, taken by a link from its repository's issue", number: 701,
			pull: firstSourcePull{branch: "legion/HIDE-1"}, before: firstSourcePick{hiddenIssue, sourceBranch},
			by: rig.own, url: firstSourceURL(701), after: firstSourcePick{rig.own, sourceExternalLink},
			asked: rig.own, targets: []string{"GDGT", "HIDE"},
		},
		{
			name: "held through a GitHub issue it cites, taken by a link from its repository's issue", number: 702,
			pull: firstSourcePull{branch: "work", body: "Closes " + cited + "60."}, held: cited + "60", before: firstSourcePick{hiddenIssue, sourceGitHubIssueLink},
			by: rig.own, url: firstSourceURL(702), after: firstSourcePick{rig.own, sourceExternalLink},
			asked: rig.own, targets: []string{"GDGT", "HIDE"},
		},
		{
			name: "named by its branch, erased by a link from another repository's issue", number: 703,
			pull: firstSourcePull{branch: "legion/HIDE-1"}, before: firstSourcePick{hiddenIssue, sourceBranch},
			by: rig.away, url: firstSourceURL(703), after: firstSourcePick{"", sourceNone},
			asked: rig.away, targets: []string{deliveryProject, "HIDE"},
		},
		{
			name: "held through a GitHub issue it cites, erased by a link from another repository's issue", number: 704,
			pull: firstSourcePull{branch: "work", body: "Closes " + cited + "61."}, held: cited + "61", before: firstSourcePick{hiddenIssue, sourceGitHubIssueLink},
			by: rig.away, url: firstSourceURL(704), after: firstSourcePick{"", sourceNone},
			asked: rig.away, targets: []string{deliveryProject, "HIDE"},
		},
		{
			name: "named by its branch, taken by a link to a GitHub issue it cites", number: 705,
			pull: firstSourcePull{branch: "legion/HIDE-1", body: "Closes " + cited + "62."}, before: firstSourcePick{hiddenIssue, sourceBranch},
			by: rig.own, url: cited + "62", after: firstSourcePick{rig.own, sourceGitHubIssueLink},
			asked: rig.own, targets: []string{"GDGT", "HIDE"},
		},
		{
			name: "held through a GitHub issue it cites, taken by a link to another it cites first", number: 706,
			pull: firstSourcePull{branch: "work", body: "Closes " + cited + "64 and " + cited + "63."}, held: cited + "63", before: firstSourcePick{hiddenIssue, sourceGitHubIssueLink},
			by: rig.own, url: cited + "64", after: firstSourcePick{rig.own, sourceGitHubIssueLink},
			asked: rig.own, targets: []string{"GDGT", "HIDE"},
		},
		{
			name: "named only by a commit, taken by a link from its repository's issue", number: 707,
			pull: firstSourcePull{branch: "work", commits: []string{"feat: the work\n\nDispatch: HIDE-1"}}, before: firstSourcePick{hiddenIssue, sourceCommitMessage},
			by: rig.own, url: firstSourceURL(707), after: firstSourcePick{rig.own, sourceExternalLink},
			asked: rig.own, targets: []string{"GDGT", "HIDE"},
		},
		{
			name: "named by its branch as a visible issue's, linked by a hidden one", number: 708,
			pull: firstSourcePull{branch: "legion/GDGT-501"}, before: firstSourcePick{rig.own, sourceBranch},
			by: hiddenIssue, url: firstSourceURL(708) + "/files", after: firstSourcePick{rig.own, sourceBranch},
			asked: rig.own, targets: []string{"GDGT"}, readable: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.pull.title, tc.pull.merged = "Work", true
			if tc.pull.commits == nil {
				tc.pull.commits = []string{"feat: the work"}
			}
			wantCredit := func(when string, want firstSourcePick) {
				t.Helper()
				if got := rig.headCredit(t, tc.number); got != want {
					t.Fatalf("%s, the head row is credited to %q from %q, want %q from %q", when, got.key, got.source, want.key, want.source)
				}
				if got, read := rig.evidence(t, tc.number), (inputEvidence{issue: want.key, arrays: 7, headRead: true}); got != read {
					t.Fatalf("%s, the delivery row holds %+v, want %+v: every word read, and current", when, got, read)
				}
			}

			if tc.held != "" {
				rig.link(t, hiddenIssue, tc.held)
			}
			fake := newFakeGitHub(t)
			serveFirstSourcePull(t, fake, tc.number, &tc.pull)
			rig.refresh(t, fake, tc.number)
			storeFirstSourceDelivery(t, rig.ctx, rig.pool, tc.number, tc.pull, &tc.before.key)
			rig.recordRun(t, tc.number)
			wantCredit("before the link", tc.before)

			// The stored pass moves a merged pull request's two rows together. A second refresh would mark the
			// delivery row's inputs stale, which is another case: words that are no longer read.
			rig.link(t, tc.by, tc.url)
			if _, err := NewAttributor().AttributePullRequests(rig.ctx, rig.pool, nil, AttributionResolveBatch); err != nil {
				t.Fatalf("attribute the stored rows: %v", err)
			}
			wantCredit("after the link", tc.after)

			for _, reader := range []struct {
				who   string
				as    context.Context
				reads bool
			}{
				{"an outsider to the hidden project", rig.outsider, tc.readable},
				{"a reader of every project that claims it", rig.both, true},
			} {
				if got := rig.windowHolds(t, reader.as, tc.number); got != reader.reads {
					t.Errorf("the delivery window answers %s with #%d: %t, want %t", reader.who, tc.number, got, reader.reads)
				}
				if got := headSetHolds(t, reader.as, rig.requests, tc.asked, tc.number); got != reader.reads {
					t.Errorf("%s's heads answer %s with #%d: %t, want %t", tc.asked, reader.who, tc.number, got, reader.reads)
				}
			}
			for _, rows := range []itemRows{itemPull, itemPullChange, itemHead, itemRun, itemRunJob, itemRunChange} {
				for _, got := range rig.targets(t, rows, tc.number) {
					if !slices.Equal(got, tc.targets) {
						t.Errorf("%s of #%d requires %q, want %q", rows.name, tc.number, got, tc.targets)
					}
				}
			}
		})
	}
}

// Words nobody has read are not words that name nobody. Until they are read, a pull request that a
// link holds is answered only to a reader of every project.
func TestAStoredPullRequestsUnreadWordsAreNotReadAsNamingNobody(t *testing.T) {
	t.Parallel()
	rig := newItemProtectionRig(t)

	// The two rows differ in their evidence alone, so a rule that takes unread for empty answers both alike.
	t.Run("a delivery row", func(t *testing.T) {
		const unread, empty = 721, 722
		rig.link(t, rig.own, firstSourceURL(unread))
		rig.link(t, rig.own, firstSourceURL(empty))
		pull := firstSourcePull{title: "Work", body: "Some work.", branch: "work", commits: []string{"feat: the work"}, merged: true}
		storeFirstSourceDelivery(t, rig.ctx, rig.pool, empty, pull, &rig.own)
		if err := UpsertPullRequest(rig.ctx, rig.pool, DeliveryPullRequest{
			Repo: gadgetsRepo, Number: unread, Title: pull.title, URL: firstSourceURL(unread), Author: "octocat",
			CreatedAt: &firstSourceMerged, MergedAt: &firstSourceMerged, IssueKey: &rig.own, Attribution: nil,
		}); err != nil {
			t.Fatalf("store #%d with no input read: %v", unread, err)
		}
		if got, want := rig.evidence(t, empty), (inputEvidence{issue: rig.own, arrays: 7, headRead: true}); got != want {
			t.Fatalf("the read row holds %+v, want %+v", got, want)
		}
		if got, want := rig.evidence(t, unread), (inputEvidence{issue: rig.own}); got != want {
			t.Fatalf("the unread row holds %+v, want %+v", got, want)
		}

		for _, reader := range []struct {
			who    string
			as     context.Context
			number int
			reads  bool
		}{
			{"an outsider to the hidden project", rig.outsider, empty, true},
			{"an outsider to the hidden project", rig.outsider, unread, false},
			{"a reader who misses one private project", rig.both, unread, false},
			{"a reader of every project", rig.everyone, unread, true},
		} {
			if got := rig.windowHolds(t, reader.as, reader.number); got != reader.reads {
				t.Errorf("the delivery window answers %s with #%d: %t, want %t", reader.who, reader.number, got, reader.reads)
			}
		}
		for _, rows := range []itemRows{itemPull, itemPullChange} {
			for _, got := range rig.targets(t, rows, empty) {
				if want := []string{"GDGT"}; !slices.Equal(got, want) {
					t.Errorf("%s of #%d requires %q, want %q", rows.name, empty, got, want)
				}
			}
			rig.wantAtLeast(t, rows, unread, "GDGT")
		}
	})

	// The link is there before the first read, so that read decides without the commits, and only a commit
	// names HIDE-1. A delivery row would store the commits' keys and hide what this head row lacks.
	t.Run("a head row whose link decided before its commits were read", func(t *testing.T) {
		const number = 731
		rig.link(t, rig.own, firstSourceURL(number))
		pull := firstSourcePull{title: "Work", body: "Some work.", branch: "work", commits: []string{"feat: the work\n\nDispatch: HIDE-1"}}
		fake := newFakeGitHub(t)
		listed := serveFirstSourcePull(t, fake, number, &pull)
		var compared atomic.Int32
		fake.handle("GET /repos/acme/gadgets/compare/{basehead}", func(w http.ResponseWriter, _ *http.Request) {
			compared.Add(1)
			mustEncode(t, w, map[string]any{"total_commits": 1, "commits": firstSourceCommitsJSON(number, pull)})
		})
		rig.refresh(t, fake, number)
		rig.recordRun(t, number)
		if got, want := rig.headCredit(t, number), (firstSourcePick{rig.own, sourceExternalLink}); got != want {
			t.Fatalf("the head row is credited to %q from %q, want %q from %q", got.key, got.source, want.key, want.source)
		}
		var complete, holds bool
		if err := rig.pool.QueryRow(rig.ctx, `
			select attribution_complete and coalesce(read_inputs_digest, '') <> '',
				num_nonnulls(commit_keys_head, commit_keys_base, commit_keys, commit_trailer_keys, commit_keys_version) > 0
			from pull_request_heads where repo = $1 and number = $2`, gadgetsRepo, number).Scan(&complete, &holds); err != nil {
			t.Fatalf("read what the head row holds of its commits: %v", err)
		}
		if read := listed.Load()+compared.Load() > 0; !complete || holds != read {
			t.Fatalf("the refresh listed the commits %d times and compared them %d, and the row is a complete read: %t, that holds their keys: %t",
				listed.Load(), compared.Load(), complete, holds)
		}

		for _, reader := range []struct {
			who   string
			as    context.Context
			reads bool
		}{
			{"an outsider to the hidden project", rig.outsider, false},
			{"a reader of every project", rig.everyone, true},
		} {
			if got := headSetHolds(t, reader.as, rig.requests, rig.own, number); got != reader.reads {
				t.Errorf("%s's heads answer %s with #%d: %t, want %t", rig.own, reader.who, number, got, reader.reads)
			}
		}
		known := []string{"GDGT"}
		if holds {
			known = append(known, "HIDE")
		}
		for _, rows := range []itemRows{itemHead, itemRun, itemRunJob, itemRunChange} {
			rig.wantAtLeast(t, rows, number, known...)
		}
	})
}
