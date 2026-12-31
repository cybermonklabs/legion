package delivery

import (
	"context"
	"fmt"
	"io/fs"
	"net/http"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	claimedRepositoryID    = 9001
	repositoryNamesVersion = 20261230213509
	versionBeforeNames     = 20261230165500

	firstClaimedName, secondClaimedName, presentClaimedName = "acme/old", "acme/new", "octo/moved"
)

var claimedRepositoryNames = []string{firstClaimedName, secondClaimedName, presentClaimedName}

type claimedPull struct {
	title, body, branch, sha, updated string
	commits                           []string
}

type claimChangesRig struct {
	ctx                        context.Context
	database                   *store.Store
	pool, requests             *store.Pool
	client                     *githubapp.Client
	reconcile                  *Reconcile
	pulls                      map[int]*claimedPull
	outsider, member, everyone context.Context
}

func newClaimChangesRig(t *testing.T, database *store.Store) *claimChangesRig {
	t.Helper()
	r := &claimChangesRig{ctx: t.Context(), database: database, pool: database.Pool, requests: storetest.Request(t, database).Pool, pulls: map[int]*claimedPull{}}
	claimMarkExec(t, r.pool, `insert into projects (key, name, default_assignee, owner, visibility, default_repo) values
		('PUB', 'Public', 'alice', 'alice', 'public', $1),
		('HIDE', 'Hidden', 'alice', 'alice', 'private', null),
		('SEALED', 'Sealed', 'alice', 'alice', 'private', null)`, presentClaimedName)
	claimMarkExec(t, r.pool, `insert into issues (key, project_key, number, title, status, created_by, rank) values
		('PUB-1', 'PUB', 1, 'Public work', 'todo', '{"kind":"system","id":"test"}', '00000001'),
		('HIDE-1', 'HIDE', 1, 'Hidden work', 'todo', '{"kind":"system","id":"test"}', '00000001')`)
	for _, name := range claimedRepositoryNames {
		seedProjectRepositoryID(t, r.ctx, r.pool, "PUB", name, claimedRepositoryID)
	}
	fake := newFakeGitHub(t)
	pull := func(w http.ResponseWriter, request *http.Request) (*claimedPull, int) {
		number, _ := strconv.Atoi(request.PathValue("number"))
		held := r.pulls[number]
		if held == nil {
			refuseRequest(t, w, "GitHub's stand-in holds no pull request %q", request.PathValue("number"))
		}
		return held, number
	}
	fake.handle("GET /repos/{owner}/{repo}/pulls/{number}", func(w http.ResponseWriter, request *http.Request) {
		if held, number := pull(w, request); held != nil {
			mustEncode(t, w, held.json(number))
		}
	})
	fake.handle("GET /repos/{owner}/{repo}/pulls/{number}/commits", func(w http.ResponseWriter, request *http.Request) {
		held, _ := pull(w, request)
		if held == nil {
			return
		}
		commits := make([]any, len(held.commits))
		for index, message := range held.commits {
			sha := fmt.Sprintf("%040x", index+1)
			if index == len(held.commits)-1 {
				sha = held.sha
			}
			commits[index] = headReadCommit(sha, message)
		}
		mustEncode(t, w, commits)
	})
	fake.handle("GET /repos/{owner}/{repo}", func(w http.ResponseWriter, request *http.Request) {
		name := request.PathValue("owner") + "/" + request.PathValue("repo")
		if !slices.Contains(claimedRepositoryNames, name) {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		mustEncode(t, w, map[string]any{"id": claimedRepositoryID, "visibility": "private", "full_name": presentClaimedName})
	})
	r.client = fake.newTestClient()
	r.reconcile = NewReconcile(r.pool, r.client, events.NewBroker(), NewAttributor())
	r.reconcile.readsEveryWord = true
	reader := func(sees ...string) context.Context {
		viewer := store.Viewer{Person: "reader@example.com", Sees: sees, Open: true}
		return store.WithOwnerRules(store.WithViewer(r.ctx, viewer), "a stored delivery read", nil)
	}
	r.outsider, r.member, r.everyone = reader("PUB"), reader("PUB", "HIDE"), reader("PUB", "HIDE", "SEALED")
	return r
}

func (p *claimedPull) json(number int) map[string]any {
	repository := repositoryJSON(presentClaimedName, claimedRepositoryID)
	return map[string]any{
		"id": claimedRepositoryID*100_000 + number, "number": number, "title": p.title, "body": p.body,
		"html_url": claimedURL(presentClaimedName, "pull", number), "user": map[string]any{"login": "octocat"},
		"state": "open", "merged": false, "updated_at": p.updated, "commits": len(p.commits),
		"head": map[string]any{"ref": p.branch, "sha": p.sha, "repo": repository},
		"base": map[string]any{"ref": "main", "repo": repository},
	}
}

func claimedURL(repo, kind string, number int) string {
	return fmt.Sprintf("https://github.com/%s/%s/%d", repo, kind, number)
}

func (r *claimChangesRig) read(t *testing.T, repo string, number int, pull claimedPull) {
	t.Helper()
	moment := firstSourceMerged.Add(time.Duration(len(pull.branch)) * time.Minute)
	pull.sha, pull.updated = fmt.Sprintf("%040x", number*1000+len(pull.branch)), moment.Format(time.RFC3339)
	if pull.commits == nil {
		pull.commits = []string{"feat: work"}
	}
	r.pulls[number] = &pull
	if err := NewAttributor().RefreshPullRequestHead(r.ctx, r.pool, r.client, nil, nil, repo, number, moment); err != nil {
		t.Fatalf("store %s#%d: %v", repo, number, err)
	}
	r.settle(t)
	if err := r.reconcile.readObservedItemClaims(r.ctx, PullRequestKey{Repo: repo, Number: number}, moment, newCallBudget(attributionBackfillCalls)); err != nil {
		t.Fatalf("read every word of %s#%d: %v", repo, number, err)
	}
	r.settle(t)
	var unread bool
	if err := r.pool.QueryRow(r.ctx, `select item_words_unread or own_inputs is null from pull_request_items where repo = $1 and number = $2`,
		repo, number).Scan(&unread); err != nil || unread {
		t.Fatalf("the words of %s#%d are unread: %t, %v", repo, number, unread, err)
	}
}

func (r *claimChangesRig) settle(t *testing.T) {
	t.Helper()
	if err := r.database.SettleItemClaimMarks(r.ctx, ""); err != nil {
		t.Fatalf("work off the marks: %v", err)
	}
	if left := claimMarkCount(t, r.pool); left != 0 {
		t.Fatalf("%d marks are left", left)
	}
}

func (r *claimChangesRig) link(t *testing.T, url string) {
	t.Helper()
	claimMarkExec(t, r.pool, `insert into issue_external_links (issue_key, url, kind) values ('HIDE-1', $1, 'url')`, url)
}

func (r *claimChangesRig) removeHead(t *testing.T, repo string, number int) {
	t.Helper()
	claimMarkExec(t, r.pool, `delete from pull_request_heads where repo = $1 and number = $2`, repo, number)
	r.settle(t)
}

type claimReaders struct{ outsider, member, everyone bool }

var (
	everyReader    = claimReaders{true, true, true}
	hiddenFromSome = claimReaders{false, true, true}
)

func (r *claimChangesRig) requireAdmission(t *testing.T, when, asked string, number int, want claimReaders) {
	t.Helper()
	var got claimReaders
	for _, reader := range []struct {
		ctx      context.Context
		admitted *bool
	}{{r.outsider, &got.outsider}, {r.member, &got.member}, {r.everyone, &got.everyone}} {
		var role string
		if err := r.requests.QueryRow(reader.ctx, `select current_user::text, admitted from public.pull_request_item_admission($1::text, $2::integer)`,
			asked, number).Scan(&role, reader.admitted); err != nil {
			t.Fatalf("%s, ask for %s#%d: %v", when, asked, number, err)
		}
		if role != store.RequestRole {
			t.Fatalf("the question is asked as %q, want %q", role, store.RequestRole)
		}
	}
	if got != want {
		t.Errorf("%s, %s#%d admits %+v, want %+v", when, asked, number, got, want)
	}
}

func (r *claimChangesRig) requireStored(t *testing.T, when, repo string, number int, want ...string) {
	t.Helper()
	var keys []string
	if err := r.pool.QueryRow(r.ctx, `select item_claim_issue_keys from pull_request_items where repo = $1 and number = $2`, repo, number).Scan(&keys); err != nil {
		t.Fatalf("%s, read the stored keys of %s#%d: %v", when, repo, number, err)
	}
	if !slices.Equal(keys, want) {
		t.Errorf("%s, %s#%d stores the keys %q, want %q", when, repo, number, keys, want)
	}
}

func (r *claimChangesRig) requireCredit(t *testing.T, when, repo string, number int, key string, source attributionSource) {
	t.Helper()
	head := readHead(t, r.ctx, r.pool, repo, number)
	if creditedTo(head.IssueKey) != key || head.AttributionSource != string(source) {
		t.Errorf("%s, %s#%d is attributed to %q by %q, want %q by %q", when, repo, number, creditedTo(head.IssueKey), head.AttributionSource, key, source)
	}
}

func (r *claimChangesRig) storeDelivery(t *testing.T, repo string, number int, issue *string, title, branch []string) {
	t.Helper()
	claimMarkExec(t, r.pool, `insert into delivery_pull_requests (repo, number, title, url, author, merged_at, issue_key,
		attribution_title_keys, attribution_cited_issues, attribution_branch_keys, attribution_commit_keys,
		attribution_body_trailer_keys, attribution_commit_trailer_keys, attribution_title_only_keys, attribution_head_repo)
		values ($1, $2, 'Work', $3, 'octocat', now(), $4, $5, '{}', $6, '{}', '{}', '{}', '{}', $1)`,
		repo, number, claimedURL(repo, "pull", number), issue, title, branch)
	r.settle(t)
}

func TestAKeyThatWasTakenBackStaysGone(t *testing.T) {
	t.Parallel()
	const repo = presentClaimedName
	for _, tc := range []struct {
		name  string
		first func(*testing.T, *claimChangesRig, int)
	}{
		{"the first head's row named it", func(t *testing.T, r *claimChangesRig, number int) {
			r.read(t, repo, number, claimedPull{title: "Work", branch: "HIDE-1"})
			r.requireAdmission(t, "with the first head", repo, number, hiddenFromSome)
			r.removeHead(t, repo, number)
		}},
		{"a delivery row named it", func(t *testing.T, r *claimChangesRig, number int) {
			r.storeDelivery(t, repo, number, nil, []string{}, []string{"HIDE-1"})
			r.requireAdmission(t, "with the delivery row", repo, number, hiddenFromSome)
			claimMarkExec(t, r.pool, `delete from delivery_pull_requests where repo = $1 and number = $2`, repo, number)
			r.settle(t)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const number = 11
			r := newClaimChangesRig(t, storetest.Open(t))
			tc.first(t, r, number)
			r.requireAdmission(t, "with the first row deleted", repo, number, hiddenFromSome)
			r.requireStored(t, "with the first row deleted", repo, number, "HIDE-1")

			r.read(t, repo, number, claimedPull{title: "Work again", branch: "work/PUB-1"})
			r.requireAdmission(t, "with another head read whole", repo, number, everyReader)
			r.requireStored(t, "with another head read whole", repo, number, "PUB-1")
			r.removeHead(t, repo, number)
			r.requireAdmission(t, "with that head's row deleted too", repo, number, everyReader)
			r.requireStored(t, "with that head's row deleted too", repo, number, "PUB-1")
		})
	}
}

func TestAReadTakesThePlaceOfAKeyWhoseRowWasJustDeleted(t *testing.T) {
	t.Parallel()
	const repo, number = presentClaimedName, 15
	r := newClaimChangesRig(t, storetest.Open(t))
	r.read(t, repo, number, claimedPull{title: "Work", branch: "work", commits: []string{"feat: work\n\nDispatch: PUB-1"}})
	r.storeDelivery(t, repo, number, nil, []string{}, []string{"HIDE-1"})
	r.requireAdmission(t, "with the delivery row", repo, number, hiddenFromSome)
	claimMarkExec(t, r.pool, `delete from delivery_pull_requests where repo = $1 and number = $2`, repo, number)
	if open := claimMarkCount(t, r.pool); open == 0 {
		t.Fatal("the deletion left no mark")
	}
	later := firstSourceMerged.Add(time.Hour)
	r.pulls[number].updated = later.Format(time.RFC3339)
	if err := NewAttributor().RefreshPullRequestHead(r.ctx, r.pool, r.client, nil, nil, repo, number, later); err != nil {
		t.Fatalf("read the unchanged head again: %v", err)
	}
	r.settle(t)
	r.removeHead(t, repo, number)
	r.requireAdmission(t, "with the head's row deleted too", repo, number, everyReader)
	r.requireStored(t, "with the head's row deleted too", repo, number, "PUB-1")
}

func TestADeletedRowKeepsAKeyThatNoIssueHasYet(t *testing.T) {
	t.Parallel()
	const repo, number = presentClaimedName, 12
	for _, table := range []string{"pull_request_heads", "delivery_pull_requests"} {
		t.Run(table, func(t *testing.T) {
			t.Parallel()
			r := newClaimChangesRig(t, storetest.Open(t))
			visible := "PUB-1"
			if table == "pull_request_heads" {
				claimMarkExec(t, r.pool, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source, title, url)
					values ($1, $2, repeat('a', 40), 'PUB-1', 'main', 'open', $3, 'branch', 'HIDE-7 work', $4)`, repo, number, visible, claimedURL(repo, "pull", number))
				r.settle(t)
			} else {
				r.storeDelivery(t, repo, number, &visible, []string{"HIDE-7"}, []string{visible})
			}
			r.requireAdmission(t, "with the row", repo, number, everyReader)
			claimMarkExec(t, r.pool, `delete from `+table+` where repo = $1 and number = $2`, repo, number)
			r.settle(t)
			r.requireAdmission(t, "with the row deleted", repo, number, everyReader)
			claimMarkExec(t, r.pool, `insert into issues (key, project_key, number, title, status, created_by, rank)
				values ('HIDE-7', 'HIDE', 7, 'Hidden later', 'todo', '{"kind":"system","id":"test"}', '00000007')`)
			r.requireAdmission(t, "with the issue just created", repo, number, hiddenFromSome)
			r.settle(t)
			r.requireAdmission(t, "with the issue created", repo, number, hiddenFromSome)
			r.requireStored(t, "with the issue created", repo, number, "HIDE-7", "PUB-1")
		})
	}
}

func TestAnUnreadPullRequestThatAnIssueLinksAdmitsTheReaderOfEveryProjectAlone(t *testing.T) {
	t.Parallel()
	const repo, number = presentClaimedName, 13
	r := newClaimChangesRig(t, storetest.Open(t))
	claimMarkExec(t, r.pool, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, attribution_source, title, url)
		values ($1, $2, repeat('a', 40), 'work', 'main', 'open', 'none', 'Work', $3)`, repo, number, claimedURL(repo, "pull", number))
	r.link(t, claimedURL(repo, "pull", number))
	r.settle(t)
	r.requireAdmission(t, "unread and linked", repo, number, claimReaders{everyone: true})
	r.requireStored(t, "unread and linked", repo, number, "HIDE-1")
}

func TestAnUnreadPullRequestAnswersAlikeWhicheverNameIsLinked(t *testing.T) {
	t.Parallel()
	const first, unlinked = 51, 54
	r := newClaimChangesRig(t, storetest.Open(t))
	r.learnNames(t)
	for number := first; number <= unlinked; number++ {
		claimMarkExec(t, r.pool, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source, title, url)
			values ($1, $2, repeat('a', 40), 'PUB-1', 'main', 'open', 'PUB-1', 'branch', 'Work', $3)`,
			firstClaimedName, number, claimedURL(firstClaimedName, "pull", number))
	}
	for index, linked := range claimedRepositoryNames {
		r.link(t, claimedURL(linked, "pull", first+index))
	}
	r.settle(t)
	require := func(when string, wantUnlinked claimReaders) {
		for _, asked := range claimedRepositoryNames {
			for index, linked := range claimedRepositoryNames {
				r.requireAdmission(t, when+", linked as "+linked, asked, first+index, claimReaders{everyone: true})
			}
			r.requireAdmission(t, when+", not linked", asked, unlinked, wantUnlinked)
		}
	}
	require("named by its own branch", hiddenFromSome)
	claimMarkExec(t, r.pool, `insert into issues (key, project_key, number, title, status, created_by, rank)
		values ('SEALED-1', 'SEALED', 1, 'Sealed work', 'todo', '{"kind":"system","id":"test"}', '00000001')`)
	claimMarkExec(t, r.pool, `insert into issue_external_links (issue_key, url, kind) values ('SEALED-1', $1, 'url')`, claimedURL(presentClaimedName, "pull", 99))
	r.settle(t)
	require("with a sealed project that names the present repository", claimReaders{everyone: true})
}

// TestALinkThatIsGoneHidesNothing removes a link while a pull request first stores that it cites the linked address, in the
// transaction that settles it. The second transaction starts before the first one ends, in both orders.
func TestALinkThatIsGoneHidesNothing(t *testing.T) {
	t.Parallel()
	const repo, number = presentClaimedName, 14
	cited := claimedURL(repo, "issues", 60)
	for _, removalFirst := range []bool{true, false} {
		for _, rolledBack := range []bool{false, true} {
			t.Run(fmt.Sprintf("the removal is first %t, rolled back %t", removalFirst, rolledBack), func(t *testing.T) {
				t.Parallel()
				r := newClaimChangesRig(t, storetest.Open(t))
				r.link(t, cited)
				r.pulls[number] = &claimedPull{
					title: "Work", branch: "work", body: "Closes " + cited, commits: []string{"feat: work"},
					sha: fmt.Sprintf("%040x", number), updated: firstSourceUpdated,
				}
				ctx := testwait.Context(t)
				remove := crossingWriter{"the removal of the link", func(ctx context.Context, pool *store.Pool) error {
					tx, err := pool.Begin(ctx)
					if err != nil {
						return err
					}
					defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
					if _, err := tx.Exec(ctx, `delete from issue_external_links where url = $1`, cited); err != nil {
						return err
					}
					if rolledBack {
						return tx.Rollback(ctx)
					}
					return tx.Commit(ctx)
				}}
				record := crossingWriter{"the pull request's first record", func(ctx context.Context, pool *store.Pool) error {
					return NewAttributor().RefreshPullRequestHead(ctx, pool, r.client, nil, nil, repo, number, firstSourceMerged)
				}}
				first, second, last := record, remove, refreshItemClaims
				if removalFirst {
					first, second, last = remove, record, `delete from issue_external_links where url = $1`
				}
				pause := &pauseAfterQuery{sql: last, paused: make(chan struct{}), release: make(chan struct{})}
				firstPool := storetest.Traced(t, r.pool, pause, map[string]string{"application_name": "first"})
				secondPool, secondPID := crossingPool(t, r.pool, nil, leavesTheCycle)
				firstDone, secondDone := make(chan error, 1), make(chan error, 1)
				go func() { firstDone <- first.run(ctx, firstPool) }()
				testwait.Receive(t, first.name+" to reach its last statement", pause.paused)
				var firstPID uint32
				if err := r.pool.QueryRow(ctx, `select pid from pg_stat_activity where datname = current_database() and application_name = 'first' and xact_start is not null`).Scan(&firstPID); err != nil {
					t.Fatalf("find the backend of %s: %v", first.name, err)
				}
				go func() { secondDone <- second.run(ctx, secondPool) }()
				secondErr, ended := storetest.WaitForQueuedBehindBackend(t, r.database, firstPID, secondPID, secondDone)
				if ended {
					t.Errorf("%s ended while %s was open", second.name, first.name)
				}
				close(pause.release)
				if err := testwait.Receive(t, first.name, firstDone); err != nil {
					t.Fatalf("%s: %v", first.name, err)
				}
				if !ended {
					secondErr = testwait.Receive(t, second.name, secondDone)
				}
				if secondErr != nil {
					t.Fatalf("%s: %v", second.name, secondErr)
				}
				r.settle(t)
				if rolledBack {
					r.requireAdmission(t, "with the link still there", repo, number, hiddenFromSome)
					r.requireStored(t, "with the link still there", repo, number, "HIDE-1")
				} else {
					r.requireAdmission(t, "with the link gone", repo, number, everyReader)
					r.requireStored(t, "with the link gone", repo, number)
				}
			})
		}
	}
}

func (r *claimChangesRig) learnNames(t *testing.T) {
	t.Helper()
	if err := pgx.BeginFunc(r.ctx, r.pool, func(tx pgx.Tx) error {
		_, err := store.RecordGitHubRepositoryObservation(r.ctx, tx, store.GitHubRepositoryObservation{
			Source: store.GitHubRepositoryObservationDelivery, SourceKey: "rename-1", RepositoryID: claimedRepositoryID,
			Repository: "Acme/New", PreviousRepository: "Acme/Old", Action: "renamed", ObservedAt: firstSourceMerged,
		})
		return err
	}); err != nil {
		t.Fatalf("record the first rename: %v", err)
	}
	if err := r.reconcile.reconcileRepositoryIdentities(r.ctx); err != nil {
		t.Fatalf("read the present name: %v", err)
	}
	var names []string
	if err := r.pool.QueryRow(r.ctx, `select array_agg(name order by name) from (`+store.RepositoryIdentitiesSQL+`) known where repository_id = $1`,
		claimedRepositoryID).Scan(&names); err != nil || !slices.Equal(names, slices.Sorted(slices.Values(claimedRepositoryNames))) {
		t.Fatalf("the repository is known as %q, want each of %q: %v", names, claimedRepositoryNames, err)
	}
}

type renamedClaim struct {
	stored, linked string
	number         int
	cites          bool
}

func (c renamedClaim) String() string {
	kind := "a pull request"
	if c.cites {
		kind = "an issue that the pull request cites"
	}
	return fmt.Sprintf("%s linked as %s, with rows of %s", kind, c.linked, c.stored)
}

// TestARenamedRepositoryHidesUnderEveryName stores rows under one of a repository's three names and links them under another.
func TestARenamedRepositoryHidesUnderEveryName(t *testing.T) {
	t.Parallel()
	for _, order := range []struct {
		name                       string
		namesFirst, beforeMigrated bool
	}{
		{name: "the link comes after the rename is known", namesFirst: true},
		{name: "the rename becomes known after the link"},
		{name: "both are there before the migration", beforeMigrated: true},
	} {
		t.Run(order.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			if order.beforeMigrated {
				database = storetest.OpenFrom(t, "before the names of a repository", migrateBeforeRepositoryNames)
			}
			r := newClaimChangesRig(t, database)
			if order.namesFirst {
				r.learnNames(t)
			}
			var claims []renamedClaim
			for _, stored := range claimedRepositoryNames {
				for _, linked := range claimedRepositoryNames {
					if stored != linked {
						claims = append(claims, renamedClaim{stored, linked, 100 + len(claims), false}, renamedClaim{stored, linked, 101 + len(claims), true})
					}
				}
			}
			for index, claim := range claims {
				issue := 600 + claim.number
				pull, url := claimedPull{title: "Work", branch: "PUB-1"}, claimedURL(claim.linked, "pull", claim.number)+"/files"
				if claim.cites {
					other := claimedRepositoryNames[slices.IndexFunc(claimedRepositoryNames, func(name string) bool { return name != claim.linked && name != claim.stored })]
					cited := []string{claim.stored, other}[index/2%2]
					pull, url = claimedPull{title: "Work", branch: "work", body: "Closes " + claimedURL(cited, "issues", issue)}, claimedURL(claim.linked, "issues", issue)
				}
				r.read(t, claim.stored, claim.number, pull)
				r.link(t, url)
			}
			for index, name := range claimedRepositoryNames {
				r.read(t, name, 200+index, claimedPull{title: "Work", branch: "PUB-1"})
			}
			r.settle(t)
			if !order.namesFirst {
				r.learnNames(t)
			}
			if order.beforeMigrated {
				if err := r.database.Migrate(r.ctx); err != nil {
					t.Fatalf("migrate: %v", err)
				}
			}
			r.settle(t)

			for _, claim := range claims {
				for _, asked := range claimedRepositoryNames {
					r.requireAdmission(t, claim.String(), asked, claim.number, hiddenFromSome)
				}
				if claim.cites {
					r.requireStored(t, claim.String(), claim.stored, claim.number, "HIDE-1")
					r.requireCredit(t, claim.String(), claim.stored, claim.number, "", sourceNone)
				} else {
					r.requireStored(t, claim.String(), claim.stored, claim.number, "HIDE-1", "PUB-1")
					r.requireCredit(t, claim.String(), claim.stored, claim.number, "PUB-1", sourceBranch)
				}
			}
			for index, name := range claimedRepositoryNames {
				for _, asked := range claimedRepositoryNames {
					r.requireAdmission(t, "named by no hidden issue, with rows of "+name, asked, 200+index, everyReader)
				}
				r.requireStored(t, "named by no hidden issue", name, 200+index, "PUB-1")
				r.requireCredit(t, "named by no hidden issue", name, 200+index, "PUB-1", sourceBranch)
			}

			claimMarkExec(t, r.pool, `update projects set visibility = 'public'`)
			for _, claim := range claims {
				for _, asked := range claimedRepositoryNames {
					r.requireAdmission(t, "with every project public, "+claim.String(), asked, claim.number, everyReader)
				}
			}
		})
	}
}

func migrateBeforeRepositoryNames(databaseURL string) error {
	database, err := store.Open(context.Background(), databaseURL)
	if err != nil {
		return err
	}
	defer database.Pool.Close()
	return database.MigrateThrough(context.Background(), versionBeforeNames)
}

// TestAForksWordsHideItsPullRequestAndAttributeNothing reads a fork's pull request to a repository where the App is not
// installed. A parent's words are no evidence of attribution, and they still name the issue. Dispatch does not hear of a
// change to them, so they never count as read whole.
func TestAForksWordsHideItsPullRequestAndAttributeNothing(t *testing.T) {
	t.Parallel()
	const number, sha = 41, "4141414141414141414141414141414141414141"
	cited := claimedURL(forkRepo, "issues", 60)
	for _, tc := range []struct {
		name, body, commit string
		linked             bool
		admits             claimReaders
		stored             []string
		credit             string
		source             attributionSource
	}{
		{"its body names an issue", "Dispatch: HIDE-1", "feat: work\n\nDispatch: PUB-1", false, hiddenFromSome, []string{"HIDE-1", "PUB-1"}, "PUB-1", sourceCommitMessage},
		{"its body cites a GitHub issue that an issue links", "Closes " + cited, "feat: work", true, claimReaders{everyone: true}, []string{"HIDE-1"}, "", sourceNone},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newClaimChangesRig(t, storetest.Open(t))
			claimMarkExec(t, r.pool, `update projects set default_repo = $1 where key = 'PUB'`, forkRepo)
			claimMarkExec(t, r.pool, `update issues set repo = $1 where key = 'HIDE-1'`, forkRepo)
			for _, project := range []string{"PUB", "HIDE"} {
				seedProjectRepositoryID(t, r.ctx, r.pool, project, forkRepo, testRepositoryID(forkRepo))
			}
			if tc.linked {
				r.link(t, cited)
			}
			fake := newFakeGitHub(t)
			fake.answerInstallation(parentRepo, http.StatusNotFound)
			serveForkOf(t, fake, forkRepo, parentRepo)
			pull := parentPullJSON(number, "Work", "work", sha, "open")
			pull["body"], pull["commits"] = tc.body, 1
			fake.handle("GET /repos/acme/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
				mustEncode(t, w, []any{pull})
			})
			path := fmt.Sprintf("/repos/%s/pulls/%d", parentRepo, number)
			fake.handle("GET "+path, func(w http.ResponseWriter, _ *http.Request) { mustEncode(t, w, pull) })
			fake.handle("GET "+path+"/commits", func(w http.ResponseWriter, _ *http.Request) {
				mustEncode(t, w, []any{headReadCommit(sha, tc.commit)})
			})
			client := fake.newTestClient()
			require := func(when string) {
				t.Helper()
				r.settle(t)
				r.requireAdmission(t, when, parentRepo, number, tc.admits)
				r.requireStored(t, when, parentRepo, number, tc.stored...)
				r.requireCredit(t, when, parentRepo, number, tc.credit, tc.source)
				var unread bool
				if err := r.pool.QueryRow(r.ctx, `select item_words_unread from pull_request_items where repo = $1 and number = $2`, parentRepo, number).Scan(&unread); err != nil || !unread {
					t.Errorf("%s, the words count as read whole: %t, %v", when, !unread, err)
				}
			}
			if written, _, err := NewAttributor().ReadThroughCommitPulls(r.ctx, r.pool, client, nil, forkRepo, sha, time.Now()); err != nil || written != 1 {
				t.Fatalf("the read through the fork's commit wrote %d rows, %v; want 1", written, err)
			}
			require("read through the fork's commit")
			if err := NewAttributor().RefreshPullRequestHead(r.ctx, r.pool, client, nil, nil, parentRepo, number, time.Now()); err != nil {
				t.Fatalf("read the pull request again: %v", err)
			}
			require("read again")
		})
	}
}

const renameFirstName = `insert into github_repository_observations
	(source, source_key, repository_id, repository, previous_repository, action, observed_at, last_observed_at)
	values ('github_delivery', 'rename-1', 9001, 'Acme/New', 'Acme/Old', 'renamed', now(), now())`

func (r *claimChangesRig) pendingRenames(t *testing.T) int {
	t.Helper()
	var pending int
	if err := r.pool.QueryRow(r.ctx, `select count(*) from pull_request_item_renames`).Scan(&pending); err != nil {
		t.Fatalf("count the renames that wait: %v", err)
	}
	return pending
}

func (r *claimChangesRig) work(t *testing.T) {
	t.Helper()
	if err := r.database.SettleItemClaimMarks(r.ctx, ""); err != nil {
		t.Fatalf("run the worker: %v", err)
	}
}

// TestARenameWaitsForASaveThatReadTheOldNames runs one order: a save reads the names, the rename commits, the worker runs, the
// save commits.
func TestARenameWaitsForASaveThatReadTheOldNames(t *testing.T) {
	t.Parallel()
	const number, issue = 31, 61
	storesThePull := func(t *testing.T, r *claimChangesRig) (commit func() error) {
		tx, err := r.pool.Begin(r.ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
		claimMarkExec(t, tx, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source, title, url)
			values ($1, $2, repeat('a', 40), 'PUB-1', 'main', 'open', 'PUB-1', 'branch', 'Work', $3)`, firstClaimedName, number, claimedURL(firstClaimedName, "pull", number))
		claimMarkExec(t, tx, `select settle_pull_request_item_claim_marks($1, $2)`, firstClaimedName, number)
		return func() error { return tx.Commit(r.ctx) }
	}
	storesACitedAddress := func(t *testing.T, r *claimChangesRig) (commit func() error) {
		r.pulls[number] = &claimedPull{
			title: "Work", branch: "work", body: "Closes " + claimedURL(firstClaimedName, "issues", issue), commits: []string{"feat: work"},
			sha: fmt.Sprintf("%040x", number), updated: firstSourceUpdated,
		}
		pause := &pauseAfterQuery{sql: refreshItemClaims, paused: make(chan struct{}), release: make(chan struct{})}
		pool, saved := storetest.Traced(t, r.pool, pause, nil), make(chan error, 1)
		go func() {
			saved <- NewAttributor().RefreshPullRequestHead(r.ctx, pool, r.client, nil, nil, firstClaimedName, number, firstSourceMerged)
		}()
		testwait.Receive(t, "the save to read the names", pause.paused)
		return func() error {
			close(pause.release)
			return testwait.Receive(t, "the save", saved)
		}
	}
	for _, tc := range []struct {
		name, link string
		save       func(*testing.T, *claimChangesRig) func() error
		admits     claimReaders
		want       []string
	}{
		{"the save stores an unread pull request", claimedURL(secondClaimedName, "pull", number), storesThePull, claimReaders{everyone: true}, []string{"HIDE-1", "PUB-1"}},
		{"the save stores a cited address", claimedURL(secondClaimedName, "issues", issue), storesACitedAddress, hiddenFromSome, []string{"HIDE-1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newClaimChangesRig(t, storetest.Open(t))
			r.link(t, tc.link)
			commit := tc.save(t, r)
			claimMarkExec(t, r.pool, renameFirstName)
			r.work(t)
			if pending := r.pendingRenames(t); pending != 1 {
				t.Errorf("%d renames wait while a save that read the old names is open, want 1", pending)
			}
			if err := commit(); err != nil {
				t.Fatalf("save: %v", err)
			}
			r.requireAdmission(t, "before the worker's next pass", firstClaimedName, number, tc.admits)
			r.settle(t)
			if pending := r.pendingRenames(t); pending != 0 {
				t.Errorf("%d renames wait after the save, want none", pending)
			}
			r.requireAdmission(t, "after the worker's next pass", firstClaimedName, number, tc.admits)
			r.requireStored(t, "after the worker's next pass", firstClaimedName, number, tc.want...)
		})
	}
}

// TestAPendingRenameIsCountedLive keeps the worker from passing by a save that stays open.
func TestAPendingRenameIsCountedLive(t *testing.T) {
	t.Parallel()
	const linked, citing, elsewhere, other = 41, 42, 43, "octo/other"
	r := newClaimChangesRig(t, storetest.Open(t))
	seedProjectRepositoryID(t, r.ctx, r.pool, "PUB", other, testRepositoryID(other))
	r.read(t, firstClaimedName, linked, claimedPull{title: "Work", branch: "PUB-1"})
	r.read(t, firstClaimedName, citing, claimedPull{title: "Work", branch: "work", body: "Closes " + claimedURL(firstClaimedName, "issues", 71)})
	r.storeDelivery(t, other, elsewhere, nil, []string{}, []string{"PUB-1"})
	r.link(t, claimedURL(secondClaimedName, "pull", linked))
	r.link(t, claimedURL(secondClaimedName, "issues", 71))
	r.settle(t)
	r.requireAdmission(t, "before the rename", firstClaimedName, linked, everyReader)
	r.requireAdmission(t, "before the rename", firstClaimedName, citing, everyReader)

	save, err := r.pool.Begin(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = save.Rollback(context.WithoutCancel(r.ctx)) }()
	claimMarkExec(t, save, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, attribution_source, title, url)
		values ($1, 44, repeat('b', 40), 'work', 'main', 'open', 'none', 'Work', $2)`, firstClaimedName, claimedURL(firstClaimedName, "pull", 44))
	claimMarkExec(t, save, `select settle_pull_request_item_claim_marks($1, 44)`, firstClaimedName)
	claimMarkExec(t, r.pool, `update pull_request_items set item_claim_issue_keys = '{HIDE-1}' where repo = $1 and number = $2`, other, elsewhere)
	claimMarkExec(t, r.pool, renameFirstName)
	r.work(t)
	if pending := r.pendingRenames(t); pending != 1 {
		t.Fatalf("%d renames wait while a save holds the name, want 1", pending)
	}
	const when = "while the rename waits"
	for _, name := range []string{firstClaimedName, secondClaimedName} {
		r.requireAdmission(t, when, name, linked, hiddenFromSome)
	}
	r.requireAdmission(t, when, firstClaimedName, citing, hiddenFromSome)
	r.requireStored(t, when, firstClaimedName, linked, "PUB-1")
	r.requireStored(t, when, firstClaimedName, citing)
	r.requireAdmission(t, when+", from the stored answer", other, elsewhere, hiddenFromSome)

	if err := save.Commit(r.ctx); err != nil {
		t.Fatalf("commit the save: %v", err)
	}
	r.settle(t)
	r.requireAdmission(t, "after the worker", firstClaimedName, linked, hiddenFromSome)
	r.requireAdmission(t, "after the worker", firstClaimedName, citing, hiddenFromSome)
	r.requireStored(t, "after the worker", firstClaimedName, linked, "HIDE-1", "PUB-1")
	r.requireStored(t, "after the worker", firstClaimedName, citing, "HIDE-1")
}

// TestTheRepositoryNamesMigrationRunsBothWaysOnStoredPullRequests judges one pull request by each schema.
func TestTheRepositoryNamesMigrationRunsBothWaysOnStoredPullRequests(t *testing.T) {
	t.Parallel()
	const number = 51
	database := storetest.OpenFrom(t, "before the names of a repository", migrateBeforeRepositoryNames)
	r := newClaimChangesRig(t, database)
	r.read(t, firstClaimedName, number, claimedPull{title: "Work", branch: "PUB-1"})
	r.link(t, claimedURL(presentClaimedName, "pull", number))
	r.settle(t)
	r.learnNames(t)
	var before string
	const stored = `select jsonb_agg(to_jsonb(i) - 'own_inputs' order by repo, number)::text from pull_request_items i`
	if err := r.pool.QueryRow(r.ctx, stored).Scan(&before); err != nil {
		t.Fatal(err)
	}
	r.requireAdmission(t, "before the migration", firstClaimedName, number, everyReader)
	for range 2 {
		if err := r.database.Migrate(r.ctx); err != nil {
			t.Fatalf("migrate: %v", err)
		}
		r.requireAdmission(t, "after the migration, before the worker", firstClaimedName, number, hiddenFromSome)
		r.settle(t)
		r.requireStored(t, "after the migration", firstClaimedName, number, "HIDE-1", "PUB-1")
		r.requireAdmission(t, "after the migration", firstClaimedName, number, hiddenFromSome)

		for _, name := range []string{"20261230213509_pull_request_item_repository_names.down.sql", "20261230213508_github_repository_observations_names.down.sql"} {
			down, err := fs.ReadFile(store.Migrations(), "migrations/"+name)
			if err != nil {
				t.Fatal(err)
			}
			claimMarkExec(t, r.pool, string(down))
		}
		claimMarkExec(t, r.pool, `delete from schema_migrations where version >= $1`, repositoryNamesVersion-1)
		claimMarkExec(t, r.pool, `insert into pull_request_item_claim_marks (repo, number) values ($1, $2)`, firstClaimedName, number)
		r.settle(t)
		var after string
		if err := r.pool.QueryRow(r.ctx, stored).Scan(&after); err != nil || after != before {
			t.Fatalf("after the down files the rows are %s, want %s: %v", after, before, err)
		}
		r.requireAdmission(t, "after the down files", firstClaimedName, number, everyReader)
	}
}

// TestALinkedTaskHidesUnderEveryName binds a task of a hidden issue under one name to a pull request stored under another.
func TestALinkedTaskHidesUnderEveryName(t *testing.T) {
	t.Parallel()
	const number = 52
	r := newClaimChangesRig(t, storetest.Open(t))
	r.learnNames(t)
	r.read(t, firstClaimedName, number, claimedPull{title: "Work", branch: "PUB-1"})
	r.requireAdmission(t, "without a task", firstClaimedName, number, everyReader)
	bind := func(statement string) {
		t.Helper()
		claimMarkExec(t, r.pool, statement, secondClaimedName, number)
		r.settle(t)
	}
	bind(`insert into workflow_task_pull_requests (repo, number, issue_key, task_key) values ($1, $2, 'HIDE-1', 'the-task')`)
	r.requireAdmission(t, "with a task of a hidden issue", firstClaimedName, number, hiddenFromSome)
	r.requireStored(t, "with a task of a hidden issue", firstClaimedName, number, "HIDE-1", "PUB-1")
	bind(`delete from workflow_task_pull_requests where repo = $1 and number = $2`)
	r.requireAdmission(t, "with the task gone", firstClaimedName, number, everyReader)
	r.requireStored(t, "with the task gone", firstClaimedName, number, "PUB-1")
}
