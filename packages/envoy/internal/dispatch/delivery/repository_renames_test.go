package delivery

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	formerName, presentName = "acme/former", "acme/present"

	renameToPresent = `insert into github_repository_observations
		(source, source_key, repository_id, repository, previous_repository, action, observed_at, last_observed_at)
		values ('github_delivery', 'rename', 41, 'Acme/Present', 'Acme/Former', 'renamed', now(), now())`
)

// The pull requests of a renamed repository, by what claims them.
const (
	linkedPull         = 7  // HIDE-1 links it under the other name.
	freePull           = 8  // Nobody claims it.
	citingPull         = 11 // It cites an issue of its repository, which HIDE-2 links under the other name.
	citingElsewherePul = 12 // It cites an issue of another repository, which HIDE-3 links by the same address.
	citingAnyPull      = 15 // It cites an issue of its repository, which HIDE-1, whose project uses no repository, links under the other name.
	linkedLaterPull    = 14 // HIDE-1 links it under the present name, after the former one went to another repository.
	storedBeforePull   = 16 // As the one before, but it has rows of its own under the former name.
)

// oneNameAlone is the control: each repository has the name that it is asked by, and a link stands for that name alone.
var oneNameAlone = []string{
	`create or replace function public.repository_names_of(p_repo text) returns setof text
		language sql stable parallel safe rows 2 as $$ select regexp_replace(lower(p_repo), '\.git$', '') $$`,
	keepsNoLinkTarget,
}

const keepsNoLinkTarget = `create or replace function public.keep_github_link_targets(p_urls text[]) returns void language sql as $$ select $$`

func renameStore(t *testing.T, statements ...string) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	for _, statement := range append(statements, `insert into projects (key, name, default_assignee, owner, visibility) values
			('PUB', 'Public', 'alice', 'alice', 'public'), ('HIDE', 'Hidden', 'alice', 'alice', 'private')`,
		`insert into issues (key, project_key, number, title, created_by, rank, repo) values
			('PUB-1', 'PUB', 1, 'Public', '{"kind":"user","id":"alice"}', '1', '`+formerName+`'),
			('PUB-2', 'PUB', 2, 'Public', '{"kind":"user","id":"alice"}', '2', '`+presentName+`'),
			('HIDE-1', 'HIDE', 1, 'Hidden', '{"kind":"user","id":"alice"}', '3', null),
			('HIDE-2', 'HIDE', 2, 'Hidden', '{"kind":"user","id":"alice"}', '4', null),
			('HIDE-3', 'HIDE', 3, 'Hidden', '{"kind":"user","id":"alice"}', '5', null)`) {
		claimMarkExec(t, database.Pool, statement)
	}
	return database
}

func renamedCommit(number int) string { return fmt.Sprintf("%040x", number) }

// storeReadPull stores a merged pull request whose words are read, and a CI run of its commit under each name.
func storeReadPull(t *testing.T, database *store.Store, repo string, number int, cites ...string) {
	t.Helper()
	if cites == nil {
		cites = []string{}
	}
	claimMarkExec(t, database.Pool, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, title, url, event_at, merged_at)
		values ($1, $2, $3, 'work', 'main', 'merged', 'Work', 'https://github.com/' || $1 || '/pull/' || $2::integer, now(), now())`, repo, number, renamedCommit(number))
	claimMarkExec(t, database.Pool, `insert into delivery_pull_requests (repo, number, title, url, author, merged_at, attribution_title_keys,
			attribution_cited_issues, attribution_branch_keys, attribution_commit_keys, attribution_body_trailer_keys,
			attribution_commit_trailer_keys, attribution_title_only_keys, attribution_head_repo)
		values ($1, $2, 'Work', 'https://github.com/' || $1 || '/pull/' || $2::integer, 'octocat', now(), '{}', $3, '{}', '{}', '{}', '{}', '{}', $1)`, repo, number, cites)
	for index, name := range []string{formerName, presentName} {
		claimMarkExec(t, database.Pool, `insert into ci_workflow_runs (run_id, run_attempt, repo, head_sha, first_stored_at, last_message_at,
				stream_seq, stream_epoch, delivery, stub)
			values ($1, 1, $2, $3, now(), now(), 1, 1, 'x', true)
			on conflict do nothing`, 1000*(index+1)+number, name, renamedCommit(number))
	}
}

func settleEveryMark(t *testing.T, database *store.Store) {
	t.Helper()
	if err := database.SettleEveryItemClaimMark(t.Context()); err != nil {
		t.Fatal(err)
	}
	if left := claimMarkCount(t, database.Pool); left != 0 {
		t.Fatalf("the worker left %d marks", left)
	}
}

// pullRowsClosedTo are the rows about the pull request that a reader without HIDE may not read, by their stored keys, and
// those that he may. A row whose commit or words are unread is neither.
func pullRowsClosedTo(t *testing.T, database *store.Store, number int) (closed, open, unread []string) {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select named, target_project_keys && '{HIDE,*,!}', words_unread from (
			select 'head of ' || repo as named, target_project_keys, words_unread from pull_request_heads where number = $1
			union all select 'delivery of ' || repo, target_project_keys, words_unread from delivery_pull_requests where number = $1
			union all select 'CI run of ' || repo, target_project_keys, words_unread from ci_workflow_runs where head_sha = $2
		) kept order by named`, number, renamedCommit(number))
	if err != nil {
		t.Fatal(err)
	}
	var named string
	var hidden, wordsUnread bool
	if _, err := pgx.ForEachRow(rows, []any{&named, &hidden, &wordsUnread}, func() error {
		switch {
		case hidden:
			closed = append(closed, named)
		case wordsUnread:
			unread = append(unread, named)
		default:
			open = append(open, named)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return closed, open, unread
}

func TestAHiddenIssueClaimsAPullRequestUnderEveryNameOfItsRepository(t *testing.T) {
	t.Parallel()
	for _, names := range []struct{ stored, linked string }{{presentName, formerName}, {formerName, presentName}} {
		pulls := func(t *testing.T, database *store.Store) {
			storeReadPull(t, database, names.stored, linkedPull)
			storeReadPull(t, database, names.stored, freePull)
			storeReadPull(t, database, names.stored, citingPull, "https://github.com/"+names.stored+"/issues/50")
			storeReadPull(t, database, names.stored, citingElsewherePul, "https://github.com/acme/elsewhere/issues/9")
			storeReadPull(t, database, names.stored, citingAnyPull, "https://github.com/"+names.stored+"/issues/77")
		}
		links := func(t *testing.T, database *store.Store) {
			claimMarkExec(t, database.Pool, `update issues set repo = case key when 'HIDE-2' then $1 else $2 end where key in ('HIDE-2', 'HIDE-3')`, names.stored, names.linked)
			claimMarkExec(t, database.Pool, `insert into issue_external_links (issue_key, url, kind) values
				('HIDE-1', 'https://github.com/' || $1 || '/pull/' || $2::integer, 'url'),
				('HIDE-1', 'https://github.com/' || $1 || '/issues/77', 'url'),
				('HIDE-2', 'https://github.com/' || $1 || '/issues/50', 'url'),
				('HIDE-3', 'https://github.com/acme/elsewhere/issues/9', 'url')`, names.linked, linkedPull)
		}
		rename := func(t *testing.T, database *store.Store) { claimMarkExec(t, database.Pool, renameToPresent) }
		for _, order := range []struct {
			name  string
			steps []func(*testing.T, *store.Store)
		}{
			{"the link comes after the rename", []func(*testing.T, *store.Store){rename, settleEveryMark, pulls, settleEveryMark, links}},
			{"the rename becomes known after the link", []func(*testing.T, *store.Store){pulls, links, settleEveryMark, rename}},
			{"the pull requests are stored last", []func(*testing.T, *store.Store){links, rename, settleEveryMark, pulls}},
		} {
			for _, control := range []bool{false, true} {
				name := fmt.Sprintf("rows of %s, links to %s, %s", names.stored, names.linked, order.name)
				var alone []string
				if control {
					name, alone = "control: one name alone, "+name, oneNameAlone
				}
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					database := renameStore(t, alone...)
					for _, step := range order.steps {
						step(t, database)
					}
					settleEveryMark(t, database)
					requests := storetest.Request(t, database).Pool
					reader := store.WithOwnerRules(store.WithViewer(t.Context(), store.Viewer{
						Person: "reader@example.com", Sees: []string{"PUB"}, Open: true,
					}), t.Name(), nil)
					for _, number := range []int{linkedPull, citingPull, citingAnyPull, citingElsewherePul} {
						closed, open, unread := pullRowsClosedTo(t, database, number)
						var readable []string
						if err := requests.QueryRow(reader, `select array(select named from (
							select 'head of ' || repo as named from pull_request_heads where number = $1
							union all select 'delivery of ' || repo from delivery_pull_requests where number = $1
							union all select 'CI run of ' || repo from ci_workflow_runs where head_sha = $2
						) visible order by named)`, number, renamedCommit(number)).Scan(&readable); err != nil {
							t.Fatal(err)
						}
						if control {
							if number == citingElsewherePul {
								if len(closed) != 3 || len(open) != 0 || len(readable) != 0 || !slices.Equal(unread, []string{"CI run of " + names.linked}) {
									t.Errorf("the same-address citation of #%d closes %v, opens %v and leaves %v unread; outsider reads %v, want none and only the CI run of %s unread", number, closed, open, unread, readable, names.linked)
								}
							} else if !slices.Contains(readable, "head of "+names.stored) || !slices.Contains(readable, "delivery of "+names.stored) {
								t.Errorf("one name alone lets the outsider read %v of #%d; want its stored head and delivery, not merely unread rows", readable, number)
							}
							continue
						}
						if len(closed) != 4 || len(readable) != 0 {
							t.Errorf("of #%d, which an issue of HIDE claims, %v are open and %v unread; outsider reads %v", number, open, unread, readable)
						}
					}
					if _, open, _ := pullRowsClosedTo(t, database, freePull); !control && len(open) != 4 {
						t.Errorf("of #%d, which nobody claims, only %v are open", freePull, open)
					}
				})
			}
		}
	}
}

func hiddenNames(t *testing.T, database *store.Store, sees string) []string {
	t.Helper()
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	var names []string
	if _, err := tx.Exec(t.Context(), `select set_config('dispatch.viewer_sees', $1, true), set_config('dispatch.viewer_open', 'true', true)`, sees); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(t.Context(), `select array(select unnest(dispatch_viewer_hidden_named_repositories()) order by 1)`).Scan(&names); err != nil {
		t.Fatal(err)
	}
	return names
}

// A row under a name that no item knows yet counts as unread, and an unread row is closed where a hidden project names the
// repository. Until the last pull request is judged, somebody might name each of them under the other name.
func TestTheNamesOfARenamedRepositoryStayClosedUntilItsLastPullRequestIsJudged(t *testing.T) {
	t.Parallel()
	database := renameStore(t)
	storeReadPull(t, database, formerName, linkedPull)
	storeReadPull(t, database, formerName, freePull)
	storeReadPull(t, database, presentName, linkedPull)
	claimMarkExec(t, database.Pool, `insert into issue_external_links (issue_key, url, kind)
		values ('HIDE-1', 'https://github.com/`+formerName+`/pull/7', 'url')`)
	settleEveryMark(t, database)
	if _, open, _ := pullRowsClosedTo(t, database, linkedPull); !slices.Contains(open, "head of "+presentName) {
		t.Fatalf("before the rename is known, %v are open, want the head under the present name among them", open)
	}

	claimMarkExec(t, database.Pool, renameToPresent)
	both := []string{formerName, presentName}
	if closed, open, _ := pullRowsClosedTo(t, database, linkedPull); len(open) != 0 {
		t.Errorf("right after the transaction of the rename %v of #%d are open, and %v closed", open, linkedPull, closed)
	}
	for turn := 1; ; turn++ {
		var left int
		var repo string
		var number int
		err := database.Pool.QueryRow(t.Context(), `select count(*) over (), repo, number from pull_request_item_claim_marks order by later, id limit 1`).Scan(&left, &repo, &number)
		if err == pgx.ErrNoRows {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if got := hiddenNames(t, database, "PUB"); !slices.Equal(got, both) {
			t.Errorf("with %d marks left, names closed to an outsider are %v, want %v", left, got, both)
		}
		if got := hiddenNames(t, database, "HIDE,PUB"); len(got) != 0 {
			t.Errorf("with %d marks left, names closed to a member are %v, want none", left, got)
		}
		if turn > 20 {
			t.Fatalf("%d marks are left after %d settlements", left, turn)
		}
		claimMarkExec(t, database.Pool, `select settle_pull_request_item_claim_marks($1, $2)`, repo, number)
	}
	if got := hiddenNames(t, database, "PUB"); !slices.Equal(got, []string{formerName}) {
		t.Errorf("once all are judged, names closed to an outsider are %v, want the one that HIDE names", got)
	}
}

// A write reads the names once. One that did not see the rename, and that the rename did not see, leaves nothing under the
// other name, so the marks of the pull requests are left only after it has ended.
func TestARenameWaitsForTheWritesThatDidNotSeeIt(t *testing.T) {
	t.Parallel()
	for _, control := range []bool{false, true} {
		t.Run(fmt.Sprintf("control %t", control), func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database := renameStore(t)
			if control {
				var definition string
				if err := database.Pool.QueryRow(ctx, `select pg_get_functiondef('public.settle_repository_rename(text)'::regprocedure)`).Scan(&definition); err != nil {
					t.Fatal(err)
				}
				unlocked := strings.Replace(definition, "perform pg_advisory_xact_lock(", "perform pg_try_advisory_xact_lock_shared(", 1)
				if unlocked == definition {
					t.Fatal("the function takes no lock that the control could leave out")
				}
				claimMarkExec(t, database.Pool, unlocked)
			}
			storeReadPull(t, database, presentName, linkedPull)
			settleEveryMark(t, database)
			writer, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = writer.Rollback(context.Background()) }()
			claimMarkExec(t, writer, `insert into issue_external_links (issue_key, url, kind)
				values ('HIDE-1', 'https://github.com/`+formerName+`/pull/7', 'url')`)
			claimMarkExec(t, database.Pool, renameToPresent)

			worker, err := database.Pool.Acquire(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer worker.Release()
			settled := make(chan error, 1)
			go func() {
				_, err := worker.Exec(ctx, `select settle_pull_request_item_claim_marks(repo, number) from pull_request_item_claim_marks where number = 0`)
				settled <- err
			}()
			if control {
				if err := testwait.Receive(t, "the rename that does not wait", settled); err != nil {
					t.Fatal(err)
				}
			} else if err, early := storetest.WaitForQueuedBehind(t, writer, worker.Conn().PgConn().PID(), settled); early {
				t.Fatalf("the rename did not wait for the write: %v", err)
			}
			if err := writer.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if !control {
				if err := testwait.Receive(t, "the rename once the write has ended", settled); err != nil {
					t.Fatal(err)
				}
			}
			var marked bool
			if err := database.Pool.QueryRow(ctx, `select exists (select from pull_request_item_claim_marks where repo = $1 and number = $2)`, presentName, linkedPull).Scan(&marked); err != nil {
				t.Fatal(err)
			}
			settleEveryMark(t, database)
			_, open, _ := pullRowsClosedTo(t, database, linkedPull)
			if control && len(open) == 0 {
				t.Errorf("a rename that does not wait closes every row too (marked %t), so the test proves nothing", marked)
			}
			if !control && len(open) != 0 {
				t.Errorf("%v of the pull request that HIDE links stay open", open)
			}
		})
	}
}

// keepsNothing is the control of what is kept when a name goes to another repository.
var keepsNothing = []string{
	`create or replace function public.keep_moving_repository_name(p_name text) returns void language sql as $$ select $$`,
	keepsNoLinkTarget,
}

// formerNameGoesTo has GitHub answer for the former name with the repository id, turn seconds after the rename.
func formerNameGoesTo(id, turn int) string {
	return fmt.Sprintf(`insert into github_repository_observations
		(source, source_key, repository_id, queried_repository, visibility, observed_at, last_observed_at)
		values ('repository_authority_rest', 'moved-%[2]d', %[1]d, '%[3]s', 'private', now() + interval '%[2]d seconds', now() + interval '%[2]d seconds')`,
		id, turn, formerName)
}

// What an issue linked, and what the words of a pull request said, before a name went to another repository stays with the
// first one, also where the project turns private only later. A later link under the name is about the other one alone.
func TestANameThatGoesToAnotherRepositoryOpensNothing(t *testing.T) {
	t.Parallel()
	const namingPull = 13 // Its title names HIDE-1, and its rows are under the former name.
	for _, control := range []bool{false, true} {
		t.Run(fmt.Sprintf("control %t", control), func(t *testing.T) {
			t.Parallel()
			database := renameStore(t, map[bool][]string{true: keepsNothing}[control]...)
			settled := func(statements ...string) {
				t.Helper()
				for _, statement := range statements {
					claimMarkExec(t, database.Pool, statement)
					settleEveryMark(t, database)
				}
			}
			settled(`update projects set visibility = 'public' where key = 'HIDE'`)
			storeReadPull(t, database, presentName, linkedPull)
			storeReadPull(t, database, presentName, freePull)
			storeReadPull(t, database, presentName, linkedLaterPull)
			storeReadPull(t, database, presentName, storedBeforePull)
			storeReadPull(t, database, formerName, storedBeforePull)
			storeReadPull(t, database, presentName, citingPull, "https://github.com/"+formerName+"/issues/50")
			storeReadPull(t, database, formerName, namingPull)
			settled(
				`update delivery_pull_requests set attribution_title_keys = '{HIDE-1}' where number = 13`,
				`update pull_request_heads set title = 'HIDE-1: work' where number = 13`,
				`update issues set repo = '`+presentName+`' where key = 'HIDE-2'`,
				`insert into issue_external_links (issue_key, url, kind) values
					('HIDE-1', 'https://github.com/`+formerName+`/pull/7', 'url'), ('HIDE-2', 'https://github.com/`+presentName+`/issues/50', 'url')`,
				renameToPresent,
				formerNameGoesTo(42, 1),
				`insert into issue_external_links (issue_key, url, kind) values ('HIDE-3', 'https://github.com/`+formerName+`/pull/8', 'url')`,
				// The pull request 13 of the other repository.
				`update delivery_pull_requests set title = 'Other work', attribution_title_keys = '{}' where number = 13`,
				`update pull_request_heads set head_sha = repeat('d', 40), title = 'Other work', event_at = now() where number = 13`,
				`update projects set visibility = 'private' where key = 'HIDE'`)

			require := func(when string) {
				t.Helper()
				for _, number := range []int{linkedPull, citingPull, namingPull} {
					_, open, unread := pullRowsClosedTo(t, database, number)
					if control && len(open)+len(unread) == 0 {
						t.Errorf("%s, #%d is closed although nothing is kept, so the test proves nothing", when, number)
					}
					if !control && len(open)+len(unread) != 0 {
						t.Errorf("%s, of #%d, which an issue of HIDE claimed before, %v are open and %v unread", when, number, open, unread)
					}
				}
			}
			require("after the name went to another repository")
			if control {
				return
			}
			_, open, _ := pullRowsClosedTo(t, database, freePull)
			for _, row := range []string{"head of ", "delivery of ", "CI run of "} {
				if !slices.Contains(open, row+presentName) {
					t.Errorf("the %s%s#%d is not open, although only a later link under the former name names that number", row, presentName, freePull)
				}
			}
			var later []string
			if err := database.Pool.QueryRow(t.Context(), `select issue_keys from pull_request_item_claims($1, $2)`, formerName, freePull).Scan(&later); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(later, []string{"HIDE-3"}) {
				t.Errorf("#%d of the other repository is claimed by %v, want HIDE-3", freePull, later)
			}

			if _, open, _ := pullRowsClosedTo(t, database, storedBeforePull); len(open) != 6 {
				t.Errorf("before an issue of HIDE links #%d only %v are open, want its six rows", storedBeforePull, open)
			}
			settled(`insert into issue_external_links (issue_key, url, kind) values
				('HIDE-1', 'https://github.com/` + presentName + `/pull/14', 'url'), ('HIDE-1', 'https://github.com/` + presentName + `/pull/16', 'url')`)
			for number, rows := range map[int]int{linkedLaterPull: 4, storedBeforePull: 6} {
				if closed, open, unread := pullRowsClosedTo(t, database, number); len(closed) != rows {
					t.Errorf("of #%d, which an issue of HIDE links once the name is lost, %v are open and %v unread", number, open, unread)
				}
			}

			var kept [2]int
			for round := range kept {
				for place, id := range []int{43, 41, 42, 43, 41} {
					settled(formerNameGoesTo(id, 10*(round+1)+place))
				}
				require(fmt.Sprintf("after the name went round %d times", round+1))
				if err := database.Pool.QueryRow(t.Context(), `select (select count(*) from github_link_targets)
					+ (select sum(cardinality(issue_keys)) from pull_request_item_former_claims) + (select count(*) from github_repository_names)`).Scan(&kept[round]); err != nil {
					t.Fatal(err)
				}
			}
			if kept[0] != kept[1] {
				t.Errorf("a second round of the same repositories keeps %d entries, want the %d of the first", kept[1], kept[0])
			}
		})
	}
}

// The transaction that stores a link and the one that moves its name may not see each other. Whichever commits first, the
// link was stored under the name of the first repository, and stands for both.
func TestALinkThatIsStoredWhileItsNameMovesStandsForBothRepositories(t *testing.T) {
	t.Parallel()
	const link = `insert into issue_external_links (issue_key, url, kind) values ('HIDE-1', 'https://github.com/` + formerName + `/pull/7', 'url')`
	for _, order := range []struct{ name, first, second string }{
		{"the link ends last", link, formerNameGoesTo(42, 1)},
		{"the move ends last", formerNameGoesTo(42, 1), link},
	} {
		for _, control := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, control %t", order.name, control), func(t *testing.T) {
				t.Parallel()
				database := renameStore(t, map[bool][]string{true: keepsNothing}[control]...)
				storeReadPull(t, database, presentName, linkedPull)
				claimMarkExec(t, database.Pool, renameToPresent)
				settleEveryMark(t, database)
				first, err := database.Pool.Begin(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = first.Rollback(context.Background()) }()
				claimMarkExec(t, first, order.first)
				claimMarkExec(t, database.Pool, order.second)
				if err := first.Commit(t.Context()); err != nil {
					t.Fatal(err)
				}
				settleEveryMark(t, database)
				for _, repo := range []string{formerName, presentName} {
					var claims []string
					if err := database.Pool.QueryRow(t.Context(), `select issue_keys from pull_request_item_claims($1, $2)`, repo, linkedPull).Scan(&claims); err != nil {
						t.Fatal(err)
					}
					if stands := slices.Equal(claims, []string{"HIDE-1"}); stands == (control && repo == presentName) {
						t.Errorf("%s#%d is claimed by %v", repo, linkedPull, claims)
					}
				}
				if _, open, _ := pullRowsClosedTo(t, database, linkedPull); !control && len(open) != 0 {
					t.Errorf("%v of the pull request that HIDE links are open", open)
				}
			})
		}
	}
}
