package delivery

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/attributiontext"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const newPullRequest = 3401

func storingNewPullRequest(title string) []crossingWriter {
	var writes []crossingWriter
	for _, write := range []struct{ name, statement string }{
		{"pull_request_heads", `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, title, attribution_source, event_at)
			values ($1, $2, '` + formerCommit + `', 'work', 'main', 'open', $3, 'none', now())`},
		{"delivery_pull_requests", `insert into delivery_pull_requests (repo, number, title, url, author, merged_at)
			values ($1, $2, $3, 'https://github.com/' || $1 || '/pull/' || $2::integer, 'octocat', now())`},
	} {
		writes = append(writes, crossingWriter{write.name, func(ctx context.Context, pool *store.Pool) error {
			return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
				if err := LockPullRequestHead(ctx, tx, gadgetsRepo, newPullRequest); err != nil {
					return err
				}
				_, err := tx.Exec(ctx, write.statement, gadgetsRepo, newPullRequest, title)
				return err
			})
		}})
	}
	return writes
}

func TestRowsThatNameAPullRequestAndItsFirstWriteAgree(t *testing.T) {
	t.Parallel()
	for _, write := range storingNewPullRequest("GDGT-48: work") {
		rows := storingRows(newPullRequest, pushedCommit)
		for _, order := range [][2]crossingWriter{{rows, write}, {write, rows}} {
			for _, locked := range []bool{true, false} {
				if !locked && order[1].name == "delivery_pull_requests" {
					continue
				}
				t.Run(fmt.Sprintf("%s then %s, with the lock %t", order[0].name, order[1].name, locked), func(t *testing.T) {
					t.Parallel()
					m, database, _ := newKeyedPullRequest(t, false, "GDGT-647")
					m.withoutRows()
					if !locked {
						executing(`drop trigger pull_request_items_value_lock on pull_request_items`)(m)
					}
					runCrossing(t, m.pool, order[0], committing, order[1])
					if err := database.SettleItemClaimMarks(m.ctx, ""); err != nil {
						t.Fatal(err)
					}
					if stale := slices.Sorted(maps.Keys(staleKeys(t, m.ctx, m.pool))); (len(stale) == 0) != locked {
						t.Errorf("tables with stale keys after both: %v; want none: %t", stale, locked)
					}
				})
			}
		}
	}
}

const hiddenIssueKey = "HIDE-7"

var creatingIssue = crossingWriter{"the issue", func(ctx context.Context, pool *store.Pool) error {
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `insert into projects (key, name, default_assignee, owner, visibility)
			values ('HIDE', 'Hidden', 'alice', 'alice', 'private') on conflict do nothing`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into issues (key, project_key, number, title, status, created_by, rank)
			values ($1, 'HIDE', 7, 'Hidden work', 'todo', '{"kind":"system","id":"test"}', '7')`, hiddenIssueKey)
		return err
	})
}}

func targetsOfNewPullRequest(t *testing.T, ctx context.Context, database *store.Store, table string) []string {
	t.Helper()
	if err := database.SettleItemClaimMarks(ctx, ""); err != nil {
		t.Fatal(err)
	}
	var targets []string
	if err := database.Pool.QueryRow(ctx, `select target_project_keys from `+table+` where number = $1`, newPullRequest).Scan(&targets); err != nil {
		t.Fatal(err)
	}
	return targets
}

func TestAPullRequestAndTheIssueThatItNamesAgree(t *testing.T) {
	t.Parallel()
	for _, write := range storingNewPullRequest(hiddenIssueKey + ": work") {
		for _, order := range [][2]crossingWriter{{creatingIssue, write}, {write, creatingIssue}} {
			for _, locked := range []bool{true, false} {
				t.Run(fmt.Sprintf("%s then %s, with the lock %t", order[0].name, order[1].name, locked), func(t *testing.T) {
					t.Parallel()
					database := storetest.Open(t)
					ctx := t.Context()
					want := []string{"HIDE"}
					if !locked {
						want = []string{}
						if _, err := database.Pool.Exec(ctx, `drop trigger issues_value_lock on issues`); err != nil {
							t.Fatal(err)
						}
					}
					runCrossing(t, database.Pool, order[0], committing, order[1])
					if targets := targetsOfNewPullRequest(t, ctx, database, write.name); !slices.Equal(targets, want) {
						t.Errorf("the row is for the projects %v, want %v", targets, want)
					}
				})
			}
		}
	}
}

func TestAnIssueClaimsThePullRequestThatNamedItsKeyBefore(t *testing.T) {
	t.Parallel()
	const wordsRead = `update pull_request_items set own_inputs = jsonb_build_object('version', %d, 'head_sha', h.head_sha, 'base_ref', h.base_ref,
			'head_ref', h.head_ref, 'title', h.title, 'read_inputs_digest', h.read_inputs_digest, 'url', 'x', 'inputs',
			'{"TitleKeys":[],"CitedIssues":[],"BranchKeys":[],"CommitKeys":[],"CommitTrailerKeys":[],"TitleOnlyKeys":[],"HeadRepo":"acme/gadgets","BodyTrailerKeys":[%s]}'::jsonb)
		from pull_request_heads h where h.number = pull_request_items.number;
		select refresh_pull_request_item_claims(repo, number) from pull_request_items`
	const head = `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, title, attribution_source, event_at)
		values ('acme/gadgets', 3401, 'first', %s, 'main', 'open', %s, 'none', now())`
	const delivered = `insert into delivery_pull_requests (repo, number, title, url, author, merged_at)
		values ('acme/gadgets', 3401, 'HIDE-7: work', 'https://github.com/acme/gadgets/pull/3401', 'octocat', now())`
	const byKey = "public.item_search_hashes(i.unfound_issue_keys) && public.item_search_hashes(v_keys)"
	hidden := `insert into projects (key, name, default_assignee, owner, visibility) values ('HIDE', 'Hidden', 'alice', 'alice', '%s')`

	for _, tc := range []struct {
		name, table string
		before      []string
		want        []string
		unsearched  bool
	}{
		{name: "the title of a head", table: "pull_request_heads",
			before: []string{fmt.Sprintf(hidden, "private"), fmt.Sprintf(head, `'work'`, `'HIDE-7: work'`)}, want: []string{"HIDE"}},
		{name: "its branch", table: "pull_request_heads",
			before: []string{fmt.Sprintf(hidden, "private"), fmt.Sprintf(head, `'HIDE-7/work'`, `'Work'`)}, want: []string{"HIDE"}},
		{name: "its body", table: "pull_request_heads",
			before: []string{fmt.Sprintf(hidden, "private"), fmt.Sprintf(head, `'work'`, `'Work'`), fmt.Sprintf(wordsRead, attributiontext.Version, `"HIDE-7"`)}, want: []string{"HIDE"}},
		{name: "the title of a delivery row", table: "delivery_pull_requests",
			before: []string{fmt.Sprintf(hidden, "private"), delivered}, want: []string{"HIDE"}},
		{name: "in a visible project", table: "pull_request_heads",
			before: []string{fmt.Sprintf(hidden, "public"), fmt.Sprintf(head, `'work'`, `'HIDE-7: work'`)}, want: []string{"HIDE"}},
		{name: "in a project that does not exist yet", table: "pull_request_heads",
			before: []string{fmt.Sprintf(head, `'work'`, `'HIDE-7: work'`)}, want: []string{"HIDE"}},
		{name: "after the title dropped the key", table: "pull_request_heads",
			before: []string{fmt.Sprintf(head, `'work'`, `'HIDE-7: work'`), `update pull_request_heads set title = 'Work'`}, want: []string{}},
		{name: "after the body dropped the key", table: "pull_request_heads",
			before: []string{fmt.Sprintf(head, `'work'`, `'Work'`), fmt.Sprintf(wordsRead, attributiontext.Version, `"HIDE-7"`), fmt.Sprintf(wordsRead, attributiontext.Version, ``)}, want: []string{}},
		{name: "without the search, a head", table: "pull_request_heads", unsearched: true,
			before: []string{fmt.Sprintf(head, `'work'`, `'HIDE-7: work'`)}, want: []string{}},
		{name: "without the search, a delivery row", table: "delivery_pull_requests", unsearched: true,
			before: []string{delivered}, want: []string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			ctx := t.Context()
			exec := func(statement string) {
				t.Helper()
				if _, err := database.Pool.Exec(ctx, statement); err != nil {
					t.Fatalf("%s: %v", statement, err)
				}
				if err := database.SettleItemClaimMarks(ctx, ""); err != nil {
					t.Fatal(err)
				}
			}
			for _, statement := range tc.before {
				exec(statement)
			}
			if targets := targetsOfNewPullRequest(t, ctx, database, tc.table); len(targets) != 0 {
				t.Fatalf("before the issue the row is for the projects %v, want none", targets)
			}
			if tc.unsearched {
				var search string
				if err := database.Pool.QueryRow(ctx, `select pg_get_functiondef('public.issues_item_claims()'::regprocedure)`).Scan(&search); err != nil {
					t.Fatal(err)
				}
				if strings.Count(search, byKey) != 1 {
					t.Fatalf("the search of a new issue holds %q %d times, want once", byKey, strings.Count(search, byKey))
				}
				exec(strings.Replace(search, byKey, "false", 1))
			}
			if err := creatingIssue.run(ctx, database.Pool); err != nil {
				t.Fatal(err)
			}
			if targets := targetsOfNewPullRequest(t, ctx, database, tc.table); !slices.Equal(targets, tc.want) {
				t.Errorf("after the issue the row is for the projects %v, want %v", targets, tc.want)
			}
		})
	}
}

func TestTheWordsThatCiteAnAddressAndTheLinkToItAgree(t *testing.T) {
	t.Parallel()
	const address = "https://github.com/acme/gadgets/issues/9001"
	reading := crossingWriter{"the read", func(ctx context.Context, pool *store.Pool) error {
		return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			if err := LockPullRequestHead(ctx, tx, gadgetsRepo, newPullRequest); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `update pull_request_items set own_inputs = jsonb_build_object('version', $3::integer, 'head_sha', h.head_sha,
					'base_ref', h.base_ref, 'head_ref', h.head_ref, 'title', h.title, 'read_inputs_digest', h.read_inputs_digest, 'url', 'x', 'inputs',
					'{"TitleKeys":[],"BranchKeys":[],"CommitKeys":[],"BodyTrailerKeys":[],"CommitTrailerKeys":[],"TitleOnlyKeys":[]}'::jsonb
						|| jsonb_build_object('HeadRepo', h.repo, 'CitedIssues', array[$4::text]))
				from pull_request_heads h where h.repo = $1 and h.number = $2 and pull_request_items.number = $2`,
				gadgetsRepo, newPullRequest, attributiontext.Version, address)
			if err != nil {
				return err
			}
			_, err = tx.Exec(ctx, refreshItemClaims, gadgetsRepo, newPullRequest)
			return err
		})
	}}
	linking := crossingWriter{"the link", func(ctx context.Context, pool *store.Pool) error {
		return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'github_issue')`, hiddenIssueKey, address)
			return err
		})
	}}
	for _, order := range [][2]crossingWriter{{reading, linking}, {linking, reading}} {
		for _, spelled := range []bool{false, true} {
			for _, locked := range []bool{true, false} {
				t.Run(fmt.Sprintf("%s then %s, linked in another spelling %t, with the lock %t", order[0].name, order[1].name, spelled, locked), func(t *testing.T) {
					t.Parallel()
					database := storetest.Open(t)
					ctx := t.Context()
					if err := creatingIssue.run(ctx, database.Pool); err != nil {
						t.Fatal(err)
					}
					var want []string
					if spelled {
						want = append(want, "SEEN")
						if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('SEEN', 'Seen', 'alice')`); err != nil {
							t.Fatal(err)
						}
						if _, err := database.Pool.Exec(ctx, `with seen as (insert into issues (key, project_key, number, title, status, created_by, rank)
								values ('SEEN-1', 'SEEN', 1, 'Seen work', 'todo', '{"kind":"system","id":"test"}', '1') returning key)
							insert into issue_external_links (issue_key, url, kind) select key, $1, 'github_issue' from seen`, strings.ToUpper(address)); err != nil {
							t.Fatal(err)
						}
					}
					if _, err := database.Pool.Exec(ctx, `update issues set repo = $1`, gadgetsRepo); err != nil {
						t.Fatal(err)
					}
					if err := storingNewPullRequest("Work")[0].run(ctx, database.Pool); err != nil {
						t.Fatal(err)
					}
					if locked {
						want = append([]string{"HIDE"}, want...)
					} else {
						const lock = `perform pg_advisory_xact_lock(1397052244, v_key);`
						var linked string
						if err := database.Pool.QueryRow(ctx, `select pg_get_functiondef('public.issue_external_links_item_claims()'::regprocedure)`).Scan(&linked); err != nil {
							t.Fatal(err)
						}
						if strings.Count(linked, lock) != 1 {
							t.Fatalf("the trigger of a new link holds %q %d times, want once", lock, strings.Count(linked, lock))
						}
						if _, err := database.Pool.Exec(ctx, strings.Replace(linked, lock, "null;", 1)); err != nil {
							t.Fatal(err)
						}
					}
					runCrossing(t, database.Pool, order[0], committing, order[1])
					if targets := targetsOfNewPullRequest(t, ctx, database, "pull_request_heads"); !slices.Equal(targets, want) {
						t.Errorf("the head is for the projects %v, want %v", targets, want)
					}
				})
			}
		}
	}
}

// A server of the release before asks for no limit, and it has no answer for a save that one ended. PostgreSQL keeps the
// name of a setting on the connection after the transaction that set it, so each save follows one that asked for the limit.
func TestOnlyASaveThatAsksForALimitStopsAtALockedValue(t *testing.T) {
	t.Parallel()
	const address = "https://github.com/acme/gadgets/issues/31"
	for _, save := range []struct{ parent, named, value, statement string }{
		{"issues", "$2::text", "HIDE-8", `insert into issues (key, project_key, number, title, status, created_by, rank)
			values ($1, 'HIDE', 8, 'Later work', 'todo', '{"kind":"system","id":"test"}', '8')`},
		{"issue_external_links", store.GitHubItemNamed("$2::text"), address, `insert into issue_external_links (issue_key, url, kind) values ('HIDE-7', $1, 'github_issue')`},
	} {
		for _, limit := range []struct {
			name, asks  string
			held, stops bool
		}{
			{name: "without a limit", asks: `set local lock_timeout = '40s'`, held: true},
			{name: "with a lock_timeout of its own", asks: `set local lock_timeout = '200ms'`, held: true, stops: true},
			{name: "with the limit", asks: `set local lock_timeout = '40s'; select set_config('dispatch.value_lock_limit', '200', true)`, held: true, stops: true},
			{name: "with the limit at a free lock", asks: `set local lock_timeout = '40s'; select set_config('dispatch.value_lock_limit', '200', true)`},
		} {
			t.Run(save.parent+" "+limit.name, func(t *testing.T) {
				t.Parallel()
				database := storetest.Open(t)
				ctx := testwait.Context(t)
				if err := creatingIssue.run(ctx, database.Pool); err != nil {
					t.Fatal(err)
				}
				holder, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = holder.Rollback(context.Background()) }()
				if limit.held {
					claimMarkExec(t, holder, `select pg_advisory_xact_lock_shared($1, `+store.ValueLockKey(save.parent, save.named)+`)`, store.ValueLockNamespace, save.value)
				}
				connection, err := database.Pool.Acquire(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer connection.Release()
				claimMarkExec(t, connection, store.LimitSaveLocks)
				var after string
				saved := make(chan error, 1)
				go func() {
					saved <- pgx.BeginFunc(ctx, connection, func(tx pgx.Tx) error {
						if _, err := tx.Exec(ctx, limit.asks, pgx.QueryExecModeSimpleProtocol); err != nil {
							return err
						}
						if _, err := tx.Exec(ctx, save.statement, save.value); err != nil {
							return err
						}
						return tx.QueryRow(ctx, `select current_setting('lock_timeout')`).Scan(&after)
					})
				}()
				if limit.held && !limit.stops {
					testwait.UntilBeforeAnswer(t, "the save to wait for longer than the limit of a save that asks for one", "the save", saved, func() (bool, bool) {
						var waits bool
						if err := database.Pool.QueryRow(ctx, `select coalesce(bool_or(clock_timestamp() - waitstart > make_interval(secs => $1)), false) from pg_locks
							where locktype = 'advisory' and not granted and database = (select oid from pg_database where datname = current_database())`,
							store.SaveLockWait.Seconds()).Scan(&waits); err != nil {
							t.Fatal(err)
						}
						return waits, waits
					})
					if err := holder.Rollback(ctx); err != nil {
						t.Fatal(err)
					}
				}
				err = testwait.Receive(t, "the save to end", saved)
				if stopped := store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable); stopped != limit.stops || err != nil && !stopped {
					t.Fatalf("the save ends with %v, want it stopped at the lock: %t", err, limit.stops)
				}
				if !limit.stops && after != "40s" {
					t.Errorf("the save leaves its transaction a lock_timeout of %s, want its own 40s", after)
				}
			})
		}
	}
}
