package delivery

import (
	"context"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"time"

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

func newItemProtectionRig(t *testing.T) *itemProtectionRig {
	t.Helper()
	return itemProtectionRigOn(t, storetest.Open(t))
}

func itemProtectionRigOn(t *testing.T, database *store.Store) *itemProtectionRig {
	t.Helper()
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
	seedProjectRepositoryID(t, rig.ctx, rig.pool, "HIDE", gadgetsRepo, testRepositoryID(gadgetsRepo))
	rig.outsider = rig.as(deliveryProject, "GDGT")
	rig.both = rig.as(deliveryProject, "GDGT", "HIDE")
	rig.everyone = rig.as(deliveryProject, "GDGT", "HIDE", "SEALED")
	for _, reader := range []context.Context{rig.outsider, rig.both, rig.everyone} {
		var role string
		if err := rig.requests.QueryRow(reader, `select current_user::text`).Scan(&role); err != nil {
			t.Fatalf("read who a reader's statements run as: %v", err)
		}
		if role != store.RequestRole {
			t.Fatalf("a reader runs as %q, want %q", role, store.RequestRole)
		}
	}
	return rig
}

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

func (r *itemProtectionRig) headCredit(t *testing.T, number int) firstSourcePick {
	t.Helper()
	head := readHead(t, r.ctx, r.pool, gadgetsRepo, number)
	return firstSourcePick{key: creditedTo(head.IssueKey), source: attributionSource(head.AttributionSource)}
}

// storeDeliveryRow stores a row that a server of an earlier release left. No server writes one, and the claim functions of the
// schema read it.
func storeDeliveryRow(t *testing.T, pool *store.Pool, number int, title string, issue *string, inputs *AttributionInputs) {
	t.Helper()
	claimMarkExec(t, pool, `insert into delivery_pull_requests (repo, number, title, url, author, created_at, merged_at, issue_key)
		values ($1, $2, $3, $4, 'octocat', $5, $5, $6)`, gadgetsRepo, number, title, firstSourceURL(number), firstSourceMerged, issue)
	if inputs != nil {
		claimMarkExec(t, pool, `update delivery_pull_requests set attribution_title_only_keys = $3, attribution_title_keys = $4, attribution_cited_issues = $5,
			attribution_branch_keys = $6, attribution_commit_keys = $7, attribution_body_trailer_keys = $8, attribution_commit_trailer_keys = $9,
			attribution_head_repo = $10 where repo = $1 and number = $2`, gadgetsRepo, number, nonNil(inputs.TitleOnlyKeys), nonNil(inputs.TitleKeys),
			nonNil(inputs.CitedIssues), nonNil(inputs.BranchKeys), nonNil(inputs.CommitKeys), nonNil(inputs.BodyTrailerKeys),
			nonNil(inputs.CommitTrailerKeys), inputs.HeadRepo)
	}
	if err := settleItemMarks(t.Context(), pool); err != nil {
		t.Fatalf("settle the item of the delivery row #%d: %v", number, err)
	}
}

func storeFirstSourceDelivery(t *testing.T, pool *store.Pool, number int, pull firstSourcePull, issue *string) {
	t.Helper()
	inputs := attributionInputsFrom(attributionFacts{
		Repo: gadgetsRepo, URL: firstSourceURL(number), Title: pull.title, Body: pull.body, HeadRef: pull.branch, CommitMessages: pull.commits,
	})
	inputs.HeadRepo = new(gadgetsRepo)
	storeDeliveryRow(t, pool, number, pull.title, issue, &inputs)
}

func (r *itemProtectionRig) admits(t *testing.T, as context.Context, number int) (bool, []string) {
	t.Helper()
	var admitted bool
	var projects []string
	if err := r.requests.QueryRow(as, `select admitted, target_project_keys from public.pull_request_item_admission($1::text, $2::integer)`,
		gadgetsRepo, number).Scan(&admitted, &projects); err != nil {
		t.Fatalf("decide on #%d: %v", number, err)
	}
	return admitted, projects
}

func (r *itemProtectionRig) requireAdmitted(t *testing.T, who string, as context.Context, number int, want bool, projects ...string) {
	t.Helper()
	admitted, got := r.admits(t, as, number)
	if admitted != want {
		t.Errorf("%s is admitted to #%d: %t, want %t", who, number, admitted, want)
	}
	for _, project := range projects {
		if !slices.Contains(got, project) {
			t.Errorf("#%d is of the projects %q for %s, want %s among them", number, got, who, project)
		}
	}
}

// A link is not a pull request's own word. Where a link decides a stored pull request's issue, each
// project with a claim on it is required too: of every issue that links it, of every issue that links
// a GitHub issue it cites, and of the issue its own words choose. An issue that links it is required
// even where its own words decide, whatever form the link's address has.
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
		targets       []string
		readable      bool
		ownClaimed    bool
	}{
		{
			name: "named by its branch, taken by a link from its repository's issue", number: 701,
			pull: firstSourcePull{branch: "legion/HIDE-1"}, before: firstSourcePick{hiddenIssue, sourceBranch},
			by: rig.own, url: firstSourceURL(701), after: firstSourcePick{rig.own, sourceExternalLink},
			targets: []string{"GDGT", "HIDE"}, ownClaimed: true,
		},
		{
			name: "held through a GitHub issue it cites, taken by a link from its repository's issue", number: 702,
			pull: firstSourcePull{branch: "work", body: "Closes " + cited + "60."}, held: cited + "60", before: firstSourcePick{hiddenIssue, sourceGitHubIssueLink},
			by: rig.own, url: firstSourceURL(702), after: firstSourcePick{rig.own, sourceExternalLink},
			targets: []string{"GDGT", "HIDE"},
		},
		{
			name: "named by its branch, erased by a link from another repository's issue", number: 703,
			pull: firstSourcePull{branch: "legion/HIDE-1"}, before: firstSourcePick{hiddenIssue, sourceBranch},
			by: rig.away, url: firstSourceURL(703), after: firstSourcePick{"", sourceNone},
			targets: []string{deliveryProject, "HIDE"}, ownClaimed: true,
		},
		{
			name: "held through a GitHub issue it cites, erased by a link from another repository's issue", number: 704,
			pull: firstSourcePull{branch: "work", body: "Closes " + cited + "61."}, held: cited + "61", before: firstSourcePick{hiddenIssue, sourceGitHubIssueLink},
			by: rig.away, url: firstSourceURL(704), after: firstSourcePick{"", sourceNone},
			targets: []string{deliveryProject, "HIDE"},
		},
		{
			name: "named by its branch, taken by a link to a GitHub issue it cites", number: 705,
			pull: firstSourcePull{branch: "legion/HIDE-1", body: "Closes " + cited + "62."}, before: firstSourcePick{hiddenIssue, sourceBranch},
			by: rig.own, url: cited + "62", after: firstSourcePick{rig.own, sourceGitHubIssueLink},
			targets: []string{"GDGT", "HIDE"}, ownClaimed: true,
		},
		{
			name: "held through a GitHub issue it cites, taken by a link to another it cites first", number: 706,
			pull: firstSourcePull{branch: "work", body: "Closes " + cited + "64 and " + cited + "63."}, held: cited + "63", before: firstSourcePick{hiddenIssue, sourceGitHubIssueLink},
			by: rig.own, url: cited + "64", after: firstSourcePick{rig.own, sourceGitHubIssueLink},
			targets: []string{"GDGT", "HIDE"},
		},
		{
			name: "named only by a commit, taken by a link from its repository's issue", number: 707,
			pull: firstSourcePull{branch: "work", commits: []string{"feat: the work\n\nDispatch: HIDE-1"}}, before: firstSourcePick{hiddenIssue, sourceCommitMessage},
			by: rig.own, url: firstSourceURL(707), after: firstSourcePick{rig.own, sourceExternalLink},
			targets: []string{"GDGT", "HIDE"}, ownClaimed: true,
		},
		{
			name: "named by its branch as a visible issue's, linked by a hidden one through its files page", number: 708,
			pull: firstSourcePull{branch: "legion/GDGT-501"}, before: firstSourcePick{rig.own, sourceBranch},
			by: hiddenIssue, url: firstSourceURL(708) + "/files", after: firstSourcePick{rig.own, sourceBranch},
			targets: []string{"GDGT", "HIDE"}, ownClaimed: true,
		},
		{
			name: "named by its branch as a visible issue's, linked by another visible one", number: 709,
			pull: firstSourcePull{branch: "legion/GDGT-501"}, before: firstSourcePick{rig.own, sourceBranch},
			by: rig.away, url: firstSourceURL(709) + "/files", after: firstSourcePick{rig.own, sourceBranch},
			targets: []string{deliveryProject, "GDGT"}, readable: true, ownClaimed: true,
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
			}

			if tc.held != "" {
				rig.link(t, hiddenIssue, tc.held)
			}
			fake := newFakeGitHub(t)
			serveFirstSourcePull(t, fake, tc.number, &tc.pull)
			rig.refresh(t, fake, tc.number)
			wantCredit("before the link", tc.before)
			reconcile := NewReconcile(rig.pool, fake.newTestClient(), nil, NewAttributor())
			reconcile.readsEveryWord = true
			if err := reconcile.readObservedItemClaims(rig.ctx, PullRequestKey{Repo: gadgetsRepo, Number: tc.number}, time.Now(), newCallBudget(attributionBackfillCalls)); err != nil {
				t.Fatalf("read every word of #%d: %v", tc.number, err)
			}

			rig.link(t, tc.by, tc.url)
			rig.refresh(t, fake, tc.number)
			rig.settle(t)
			wantCredit("after the link", tc.after)

			for _, reader := range []struct {
				who   string
				as    context.Context
				reads bool
			}{
				{"an outsider to the hidden project", rig.outsider, tc.readable},
				{"a reader of every project that claims it", rig.both, true},
			} {
				rig.requireAdmitted(t, reader.who, reader.as, tc.number, reader.reads)
			}
			if _, got := rig.admits(t, rig.both, tc.number); !slices.Equal(got, tc.targets) {
				t.Errorf("#%d is of the projects %q, want %q", tc.number, got, tc.targets)
			}
			for _, table := range []string{"pull_request_heads", "pull_request_items"} {
				var got bool
				if err := rig.pool.QueryRow(rig.ctx, `select item_own_claimed from `+table+` where lower(repo) = $1 and number = $2`,
					gadgetsRepo, tc.number).Scan(&got); err != nil {
					t.Fatalf("read whether %s holds the own claim of #%d: %v", table, tc.number, err)
				}
				if got != tc.ownClaimed {
					t.Errorf("%s holds an own claim of #%d: %t, want %t", table, tc.number, got, tc.ownClaimed)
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

		rig.requireAdmitted(t, "an outsider to the hidden project", rig.outsider, number, false)
		rig.requireAdmitted(t, "a reader who misses one private project", rig.both, number, false)
		known := []string{store.EveryProjectTarget, "GDGT"}
		if holds {
			known = append(known, "HIDE")
		}
		rig.requireAdmitted(t, "a reader of every project", rig.everyone, number, true, known...)
	})
}

// Every existing Dispatch issue key a pull request's own words name enters its item claims,
// including keys that attribution skipped (another repository's issue or a fork). Keys that name
// no existing issue count for nothing.
func TestEveryExistingIssueItsWordsNameIsClaimed(t *testing.T) {
	t.Parallel()
	rig := newItemProtectionRig(t)
	const otherRepo, forkRepo = "acme/other-repo", "fork/gadgets"
	if _, err := rig.pool.Exec(rig.ctx, `
		with project as (
			insert into projects (key, name, default_assignee, default_repo, visibility)
			values ('XREPO', 'Other Repo Private', 'owner@example.com', $1, 'private') returning key
		)
		insert into issues (key, project_key, number, title, status, created_by, rank)
		select 'XREPO-1', key, 1, 'Hidden cross-repo issue', 'todo', '{"kind":"user","id":"owner@example.com"}', '00000001' from project`,
		otherRepo); err != nil {
		t.Fatalf("seed cross-repo private issue: %v", err)
	}
	for _, tc := range []struct {
		name       string
		number     int
		pull       firstSourcePull
		headRepo   string
		credit     *string
		targets    []string
		readable   bool
		ownClaimed bool
	}{
		{
			name: "branch names visible issue while body mentions hidden issue in same repo", number: 741,
			pull: firstSourcePull{branch: "legion/GDGT-501", body: "Follows up HIDE-1."}, headRepo: gadgetsRepo,
			credit: &rig.own, targets: []string{"GDGT", "HIDE"}, ownClaimed: true,
		},
		{
			name: "branch names visible issue while body mentions hidden issue in another repository", number: 742,
			pull: firstSourcePull{branch: "legion/GDGT-501", body: "Coordinates with XREPO-1."}, headRepo: gadgetsRepo,
			credit: &rig.own, targets: []string{"GDGT", "XREPO"}, ownClaimed: true,
		},
		{
			name: "fork pull request names hidden issue in body", number: 743,
			pull: firstSourcePull{branch: "work", body: "Fixes HIDE-1."}, headRepo: forkRepo,
			credit: nil, targets: []string{"HIDE"}, ownClaimed: true,
		},
		{
			name: "words name only a nonexistent issue key", number: 744,
			pull: firstSourcePull{branch: "legion/NOPE-999", body: "Mentions NOPE-998."}, headRepo: gadgetsRepo,
			credit: nil, targets: []string{}, readable: true, ownClaimed: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.pull.title, tc.pull.merged = "Work", true
			tc.pull.commits = []string{"feat: the work"}
			inputs := attributionInputsFrom(attributionFacts{
				Repo: gadgetsRepo, Title: tc.pull.title, Body: tc.pull.body, HeadRef: tc.pull.branch, CommitMessages: tc.pull.commits,
			})
			inputs.HeadRepo = new(tc.headRepo)
			storeDeliveryRow(t, rig.pool, tc.number, tc.pull.title, tc.credit, &inputs)
			storetest.StoreWholeRead(t, rig.pool, gadgetsRepo, tc.number)
			everyone := rig.as(deliveryProject, "GDGT", "HIDE", "SEALED", "XREPO")
			if _, got := rig.admits(t, everyone, tc.number); !slices.Equal(got, tc.targets) {
				t.Errorf("#%d is of the projects %q, want %q", tc.number, got, tc.targets)
			}
			var ownClaimed, wordsUnread bool
			if err := rig.pool.QueryRow(rig.ctx, `select item_own_claimed, item_words_unread from delivery_pull_requests where repo = $1 and number = $2`,
				gadgetsRepo, tc.number).Scan(&ownClaimed, &wordsUnread); err != nil {
				t.Fatalf("read flags of #%d: %v", tc.number, err)
			}
			if ownClaimed != tc.ownClaimed || wordsUnread {
				t.Errorf("#%d flags = (ownClaimed=%t, wordsUnread=%t), want (%t, false)", tc.number, ownClaimed, wordsUnread, tc.ownClaimed)
			}
			rig.requireAdmitted(t, "an outsider", rig.outsider, tc.number, tc.readable)
		})
	}

	t.Run("head row without stored body words keeps words_unread true even when own_decided", func(t *testing.T) {
		const number = 745
		pull := firstSourcePull{title: "Work", branch: "legion/GDGT-501", commits: []string{"feat: the work"}}
		fake := newFakeGitHub(t)
		serveFirstSourcePull(t, fake, number, &pull)
		rig.refresh(t, fake, number)
		var ownClaimed, wordsUnread, unread bool
		if err := rig.pool.QueryRow(rig.ctx, `select item_own_claimed, item_words_unread, item_claims_unread
			from pull_request_heads where repo = $1 and number = $2`, gadgetsRepo, number).Scan(&ownClaimed, &wordsUnread, &unread); err != nil {
			t.Fatalf("read head flags of #%d: %v", number, err)
		}
		if !ownClaimed || !wordsUnread || unread {
			t.Errorf("head-only own_decided #%d = (ownClaimed=%t, wordsUnread=%t, unread=%t), want (true, true, false)",
				number, ownClaimed, wordsUnread, unread)
		}
	})
}
