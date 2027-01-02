<<<<<<< 4ed2100ed8ec8c0fc1821a65c70630d6beea8f14
package delivery

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const formerCommit, pushedCommit = "0987654321098765432109876543210987654321", "1234567890123456789012345678901234567890"

func committing(sql string, _ []any) bool { return sql == "commit" }

func emptyStoredKeys(t *testing.T, ctx context.Context, pool *store.Pool) {
	t.Helper()
	const claims = " set item_claim_issue_keys = null, item_claims_unread = null, item_own_claimed = null, item_words_unread = null; "
	for table, write := range map[string]string{
		"pull_request_heads": "update pull_request_heads" + claims, "delivery_pull_requests": "update delivery_pull_requests" + claims,
		"pull_request_items": "delete from pull_request_items; ", "pull_request_item_heads": "delete from pull_request_item_heads; ",
	} {
		if _, err := pool.Exec(ctx, "alter table "+table+" disable trigger user; "+write+"alter table "+table+" enable trigger user"); err != nil {
			t.Fatalf("empty the stored claims: %v", err)
=======
//go:build testhooks

package delivery

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const keyedPullRequest = 3301

const rowsAboutPullRequest = `
insert into delivery_pull_requests (repo, number, title, url, author, issue_key) values ('acme/gadgets', <number>, 'x', 'x', 'x', 'GDGT-48') on conflict do nothing;
insert into merge_window_stack_lending (repo, lower_pr, lower_issue, lender_pr, lender_issue, stack_number, stack_trunk, pass_at)
	values ('acme/gadgets', <number>, 'GDGT-48', <number> + 1, 'GDGT-647', 1, 'main', now());
insert into events (issue_key, project_key, seq, type, actor, payload, notify)
select case when copied.on_issue then 'GDGT-48' end, case when not copied.on_issue then 'GDGT' end, 900 + copied.place, copied.type,
	'{"kind":"system","id":"test"}', '{"repo":"acme/gadgets"}'::jsonb || copied.payload, false
from (values
	(1, 'merge_window.stack_lending_changed', false, '{"lending":[{"lower":<number>,"lender":<number>}]}'::jsonb),
	(2, 'issue.deployed', true, '{"number":<number>}'),
	(3, 'issue.pull_request_attribution_changed', true, '{"number":<number>}'),
	(4, 'issue.pull_request_closed', true, '{"number":<number>}')
) copied(place, type, on_issue, payload);
`

func (m *everyMove) storeRowsAbout(number int) {
	m.t.Helper()
	if _, err := m.pool.Exec(m.ctx, strings.ReplaceAll(rowsAboutPullRequest, "<number>", strconv.Itoa(number))); err != nil {
		m.t.Fatalf("store the rows about #%d: %v", number, err)
	}
}

func sourceRuledTables() []string {
	return slices.DeleteFunc(slices.Sorted(maps.Keys(store.RowSecurityClasses)), func(name string) bool {
		return !store.RowSecurityClasses[name].SourceRule
	})
}

const movedToProject = "NEXT-1"

func staleKeys(t *testing.T, ctx context.Context, pool *store.Pool) map[string]int {
	t.Helper()
	stale := map[string]int{}
	for _, name := range sourceRuledTables() {
		keys, err := store.RowSecurityExpectedKeys(store.RowSecurityClasses, name)
		if err != nil {
			t.Fatal(err)
		}
		var stored, expected []string
		for _, column := range store.RowSecurityColumns(store.RowSecurityClasses, name) {
			stored, expected = append(stored, "t."+column.Name), append(expected, "k.key_"+column.Name)
		}
		var differ int
		if err := pool.QueryRow(ctx, `select count(*) filter (where row(`+strings.Join(stored, ", ")+`) is distinct from
				(select row(`+strings.Join(expected, ", ")+`) from (`+keys+`) k))
			from public.`+name+` t where `+cmp.Or(store.RowSecurityClasses[name].SourceRuleFor, "true")).Scan(&differ); err != nil {
			t.Fatalf("compare the keys of %s: %v", name, err)
		}
		if differ != 0 {
			stale[name] = differ
		}
	}
	return stale
}

func tablesWithout(t *testing.T, ctx context.Context, pool *store.Pool, project string) []string {
	t.Helper()
	var without []string
	for _, name := range sourceRuledTables() {
		if len(store.RowSecurityClasses[name].Targets) == 0 {
			continue
		}
		var holds bool
		if err := pool.QueryRow(ctx, `select count(*) = 0 or bool_or(target_project_keys @> array[$1::text]) from public.`+name, project).Scan(&holds); err != nil {
			t.Fatalf("read the projects of %s: %v", name, err)
		}
		if !holds {
			without = append(without, name)
		}
	}
	return without
}

func (m *everyMove) linkMoves(to string) {
	m.t.Helper()
	if _, err := m.pool.Exec(m.ctx, `update issue_external_links set issue_key = $1 where url = $2`, to, firstSourceURL(keyedPullRequest)); err != nil {
		m.t.Fatalf("link the pull request to %s: %v", to, err)
	}
}

var keyWrites = []struct {
	name   string
	merged bool
	write  func(m *everyMove, pull *firstSourcePull, to string)
}{
	{"a read of the head, which its delivery row follows", true, func(m *everyMove, _ *firstSourcePull, to string) {
		m.linkMoves(to)
		m.refresh(keyedPullRequest)
		m.credited(keyedPullRequest, "the read", to)
	}},
	{"a pass over the stored rows, which moves the head", true, func(m *everyMove, _ *firstSourcePull, to string) {
		m.linkMoves(to)
		m.stored()
		m.credited(keyedPullRequest, "the pass", to)
	}},
	{"a delivery row stored again", true, func(m *everyMove, pull *firstSourcePull, to string) {
		pull.title = to + ": the work"
		storeFirstSourceDelivery(m.t, m.ctx, m.pool, keyedPullRequest, *pull, &to)
	}},
	{"a read of the pull request's own words", false, func(m *everyMove, _ *firstSourcePull, to string) {
		if err := QueueObservedPullRequest(m.ctx, m.pool, gadgetsRepo, keyedPullRequest); err != nil {
			m.t.Fatalf("queue the pull request: %v", err)
		}
		reconcile := NewReconcile(m.pool, m.fake.newTestClient(), m.broker, NewAttributor())
		if err := reconcile.readObservedItemClaims(m.ctx, PullRequestKey{Repo: gadgetsRepo, Number: keyedPullRequest}, time.Now(), newCallBudget(attributionBackfillCalls)); err != nil {
			m.t.Fatalf("read the pull request's own words: %v", err)
		}
		var unread bool
		if err := m.pool.QueryRow(m.ctx, `select item_words_unread from pull_request_items where repo = $1 and number = $2`,
			gadgetsRepo, keyedPullRequest).Scan(&unread); err != nil || unread {
			m.t.Fatalf("after the read the words are unread: %t, %v", unread, err)
		}
	}},
}

func newKeyedPullRequest(t *testing.T, merged bool, named string) (*everyMove, *store.Store, *firstSourcePull) {
	t.Helper()
	database := storetest.Open(t)
	m := &everyMove{t: t, ctx: t.Context(), pool: database.Pool, broker: events.NewBroker(), fake: newFakeGitHub(t),
		issues: seedFirstSourceIssues(t, t.Context(), database.Pool)}
	if _, err := m.pool.Exec(m.ctx, `insert into projects (key, name, default_assignee) values ('NEXT', 'Next', 'alice');
		insert into issues (key, project_key, number, title, status, created_by, rank, repo)
		values ('NEXT-1', 'NEXT', 1, 'The next work', 'todo', '{"kind":"system","id":"test"}', 'NEXT-1', 'acme/gadgets')`); err != nil {
		t.Fatalf("seed an issue of another project in the same repository: %v", err)
	}
	seedProjectRepositoryID(t, m.ctx, m.pool, "NEXT", gadgetsRepo, testRepositoryID(gadgetsRepo))
	pull := &firstSourcePull{title: "feat: the work", branch: "topic", commits: []string{"Do the work"}}
	m.link(m.issues.own, firstSourceURL(keyedPullRequest))
	if merged {
		m.merge(keyedPullRequest, pull)
	} else {
		pull.commits = []string{"Do the work\n\nDispatch: " + named}
		serveFirstSourcePull(t, m.fake, keyedPullRequest, pull)
		m.refresh(keyedPullRequest)
	}
	m.storeRowsAbout(keyedPullRequest)
	if err := database.SettleItemClaimMarks(m.ctx, ""); err != nil {
		t.Fatalf("settle the claims of the stored delivery row: %v", err)
	}
	for _, name := range sourceRuledTables() {
		var holds bool
		if err := m.pool.QueryRow(m.ctx, `select exists (select from public.`+name+`)`).Scan(&holds); err != nil || !holds {
			t.Fatalf("%s holds a row: %t, %v; without one its keys prove nothing", name, holds, err)
		}
	}
	return m, database, pull
}

func TestEachWriteOfAPullRequestStampsEveryRowAboutIt(t *testing.T) {
	t.Parallel()
	for _, tc := range keyWrites {
		for _, move := range []struct{ name, project, to string }{
			{"within its project", "GDGT", "GDGT-647"},
			{"to another project", "NEXT", movedToProject},
		} {
			t.Run(tc.name+"/"+move.name, func(t *testing.T) {
				t.Parallel()
				m, _, pull := newKeyedPullRequest(t, tc.merged, move.to)
				if stale := staleKeys(t, m.ctx, m.pool); len(stale) != 0 {
					t.Fatalf("rows with stale keys before the write: %v", stale)
				}
				tc.write(m, pull, move.to)
				if stale := staleKeys(t, m.ctx, m.pool); len(stale) != 0 {
					t.Errorf("rows with stale keys after the write: %v", stale)
				}
				if without := tablesWithout(t, m.ctx, m.pool, move.project); len(without) != 0 {
					t.Errorf("no row of %v holds %s after the write", without, move.project)
				}
			})
		}
	}
	t.Run("a table whose stamp is off keeps its former keys", func(t *testing.T) {
		t.Parallel()
		m, _, pull := newKeyedPullRequest(t, true, "")
		if _, err := m.pool.Exec(m.ctx, `alter table merge_window_stack_lending disable trigger zz_row_security_stamp`); err != nil {
			t.Fatal(err)
		}
		keyWrites[0].write(m, pull, movedToProject)
		if stale := staleKeys(t, m.ctx, m.pool); !maps.Equal(stale, map[string]int{"merge_window_stack_lending": 1}) {
			t.Errorf("rows with stale keys after the write: %v, want the one of merge_window_stack_lending", stale)
		}
	})
}

func TestAWriteThatMovesNoClaimReadsNoRowBelowThePullRequest(t *testing.T) {
	t.Parallel()
	m, _, _ := newKeyedPullRequest(t, true, "")
	sources := []string{"pull_request_heads", "pull_request_items"}
	below := slices.DeleteFunc(sourceRuledTables(), func(name string) bool { return slices.Contains(sources, name) })
	touched := func(change string, args ...any) (reads, writes int) {
		t.Helper()
		tx, err := m.pool.Begin(m.ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(m.ctx) }()
		if err := LockPullRequestHead(m.ctx, tx, gadgetsRepo, keyedPullRequest); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(m.ctx, change, args...); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(m.ctx, `select pg_stat_force_next_flush()`); err != nil {
			t.Fatal(err)
		}
		if err := tx.QueryRow(m.ctx, `select coalesce(sum(seq_scan + coalesce(idx_scan, 0)), 0), coalesce(sum(n_tup_upd), 0)
			from pg_stat_xact_user_tables where relname = any($1)`, below).Scan(&reads, &writes); err != nil {
			t.Fatal(err)
		}
		return reads, writes
	}
	const move = `update pull_request_heads set issue_key = $1 where repo = 'acme/gadgets' and number = $2`
	if _, writes := touched(move, movedToProject, keyedPullRequest); writes == 0 {
		t.Error("a move to another project wrote no row below its pull request, so the count sees nothing")
	}
	at := time.Now()
	if _, writes := touched(`update pull_request_heads set checked_at = $1 where repo = 'acme/gadgets' and number = $2`, at, keyedPullRequest); writes != 0 {
		t.Errorf("a later check of the head wrote %d rows below its pull request, want none", writes)
	}
	if _, writes := touched(move, m.issues.bystander, keyedPullRequest); writes != 0 {
		t.Errorf("a move within the project wrote %d rows below its pull request, want none", writes)
	}
}

func stampsOf(t *testing.T, ctx context.Context, tx pgx.Tx) map[string]int {
	t.Helper()
	rows, err := tx.Query(ctx, `select relname, n_tup_upd from pg_stat_xact_user_tables where schemaname = 'public'`)
	if err != nil {
		t.Fatalf("count the stamps: %v", err)
	}
	counts, name, stamps := map[string]int{}, "", 0
	if _, err := pgx.ForEachRow(rows, []any{&name, &stamps}, func() error { counts[name] = stamps; return nil }); err != nil {
		t.Fatalf("count the stamps: %v", err)
	}
	return counts
}

func TestAWriteStampsEachRowAboutThePullRequestOnce(t *testing.T) {
	t.Parallel()
	m, _, _ := newKeyedPullRequest(t, true, "")
	sources := []string{"pull_request_heads", "pull_request_items"}
	for _, write := range []struct {
		name   string
		run    func(tx pgx.Tx) error
		stamps bool
	}{
		{"a move to another project", func(tx pgx.Tx) error {
			_, err := tx.Exec(m.ctx, `update pull_request_heads set issue_key = $1 where repo = $2 and number = $3`, movedToProject, gadgetsRepo, keyedPullRequest)
			return err
		}, true},
		{"a push that moves nothing", func(tx pgx.Tx) error {
			_, err := tx.Exec(m.ctx, `with replaced as (
					insert into pull_request_former_heads (repo, number, head_sha, event_at)
					select repo, number, head_sha, now() from pull_request_heads where repo = $1 and number = $2
					on conflict (repo, number, head_sha) do nothing)
				update pull_request_heads set head_before_sha = head_sha, head_sha = $3 where repo = $1 and number = $2`, gadgetsRepo, keyedPullRequest, pushedCommit)
			return err
		}, false},
	} {
		tx, err := m.pool.Begin(m.ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := LockPullRequestHead(m.ctx, tx, gadgetsRepo, keyedPullRequest); err != nil {
			t.Fatal(err)
		}
		before := stampsOf(t, m.ctx, tx)
		if err := write.run(tx); err != nil {
			t.Fatal(err)
		}
		after := stampsOf(t, m.ctx, tx)
		repeated, stamped := map[string]int{}, 0
		for _, name := range sourceRuledTables() {
			if slices.Contains(sources, name) {
				continue
			}
			var rows int
			if err := tx.QueryRow(m.ctx, `select count(*) from `+name).Scan(&rows); err != nil {
				t.Fatalf("count the rows of %s: %v", name, err)
			}
			stamps := after[name] - before[name]
			stamped += stamps
			if stamps > rows {
				repeated[name] = stamps / rows
			}
		}
		if err := tx.Rollback(m.ctx); err != nil {
			t.Fatal(err)
		}
		if len(repeated) != 0 {
			t.Errorf("%s stamps a row this often: %v, want each once", write.name, repeated)
		}
		if stamped != 0 != write.stamps {
			t.Errorf("%s stamps %d rows, want any: %t", write.name, stamped, write.stamps)
>>>>>>> 7d74987e09d8
		}
	}
}
