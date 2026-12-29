package delivery

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const keyedPullRequest = 3301

// rowsAboutPullRequest stores a row in each table that takes the source rule, about pull request <number> of
// acme/gadgets or about its head <commit>. A merge group has a commit of its own, <queued>, and so has a batch, <staged>.
// Issue GDGT-48 is where each event of an issue stands.
const rowsAboutPullRequest = `
insert into delivery_pull_requests (repo, number, title, url, author, issue_key) values ('acme/gadgets', <number>, 'x', 'x', 'x', 'GDGT-48') on conflict do nothing;
insert into ci_check_maps (repo, commit_sha, blob_sha, apps) values ('acme/gadgets', '<commit>', 'x', '{}');
insert into ci_check_map_heads (repo, map_id, commit_sha, read_seq) select repo, id, commit_sha, 1 from ci_check_maps;
insert into ci_workflow_runs (run_id, run_attempt, repo, head_sha, first_stored_at, last_message_at, stream_seq, stream_epoch, delivery, stub)
	values (1, 1, 'acme/gadgets', '<commit>', now(), now(), 1, 1, 'x', true);
insert into ci_workflow_jobs (job_id, repo, head_sha, run_id, run_attempt, status, first_stored_at, last_message_at, stream_seq, stream_epoch, delivery)
	values (1, 'acme/gadgets', '<commit>', 1, 1, 'completed', now(), now(), 1, 1, 'x');
insert into ci_check_runs (check_run_id, repo, head_sha, first_stored_at, last_message_at, stream_seq, stream_epoch, delivery, stub)
	values (1, 'acme/gadgets', '<commit>', now(), now(), 1, 1, 'x', true);
insert into ci_check_suites (check_suite_id, repo, head_sha, first_stored_at, last_message_at, stream_seq, stream_epoch, delivery, stub)
	values (1, 'acme/gadgets', '<commit>', now(), now(), 1, 1, 'x', true);
insert into ci_commit_statuses (repo, repository_id, head_sha, context, body_omitted, first_stored_at, last_message_at, stream_seq, stream_epoch, delivery)
	values ('acme/gadgets', 1, '<commit>', 'x', true, now(), now(), 1, 1, 'x');
insert into ci_merged_head_runs (repo, head_sha, check_key, name, check_run_id, status, conclusion, url, app_id, observed_at, pull_request, source)
	values ('acme/gadgets', '<commit>', 'x', 'x', 1, 'completed', 'success', 'x', '1', 'x', <number>, 'x');
insert into branch_commits (repo, branch, sha, on_branch) values ('acme/gadgets', 'main', '<commit>', false) on conflict do nothing;
insert into commit_holds (repo, commit_sha, merge_sha, holds, checked_at) values ('acme/gadgets', '<commit>', '<commit>', false, now());
insert into commit_pull_reads (repo, sha, not_before) values ('acme/gadgets', '<commit>', now());
insert into delivery_runs (repo, run_id, kind, pr_number, head_sha, head_commit_at, started_at, url)
	values ('acme/gadgets', 1, 'pr_checks', <number>, '<commit>', now(), now(), 'x');
insert into delivery_run_jobs (repo, run_id, name) values ('acme/gadgets', 1, 'x');
insert into delivery_run_warnings (repo, run_id, job_names, apply_step) values ('acme/gadgets', 1, '{}', 'x');
insert into deploys (repo, program, commit_sha, deployed_at, source, run_id, recorded_by)
	values ('acme/gadgets', 'web', '<commit>', now(), 'delivery_run', 1, '{}');
insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at) values ('acme/gadgets', 'main', 'x', '{}', now());
insert into merge_window_merge_groups (repo, head_sha, head_ref, base_sha)
	values ('acme/gadgets', '<queued>', 'refs/heads/gh-readonly-queue/main/pr-<number>-aa', 'x');
insert into merge_bot_stagings (repo, id, group_id, base_sha, members, sha, commits)
	values ('acme/gadgets', '<staging>', '<group>', 'x', '[{"number":<number>,"lower":[]}]', '<staged>', '[]');
insert into merge_bot_merges (repo, staging, action, layers) values ('acme/gadgets', '<staging>', 'merge', '[{"number":<number>}]');
insert into merge_bot_outcomes (repo, number, head, kind, ended_at) values ('acme/gadgets', <number>, '<commit>', 'landed', now());
insert into merge_bot_pull_request_claims (repo, number, head_sha, body_issue_key, head_in_repo) values ('acme/gadgets', <number>, '<commit>', '', false);
insert into merge_bot_run_causes (repo, run, attempt, group_sha, at, verdict, named, tests, cancelled)
	values ('acme/gadgets', 1, 1, '<queued>', now(), 'leaves', '{<number>}', '{}', false);
insert into merge_bot_staging_cancels (repo, staging, n, run, work) values ('acme/gadgets', '<staging>', 1, 1, 'x');
insert into merge_bot_staging_left (repo, staging, number, head, issue_key, reason, run, test)
	values ('acme/gadgets', '<staging>', <number>, '<commit>', '', 'x', 1, 'x');
insert into merge_bot_staging_pushes (repo, staging, n, ref, reason) values ('acme/gadgets', '<staging>', 1, 'x', 'x');
insert into merge_bot_tells (repo, number, head, staging) values ('acme/gadgets', <number>, '<commit>', '<staging>');
insert into merge_bot_tree_checks (repo, id, kind, head_sha, head_ref, base_sha, members, state)
	values ('acme/gadgets', '<group>', 'x', '<staged>', 'x', 'x', '[{"number":<number>,"lower":[]}]', 'x');
insert into merge_window_code_owners (repo, base_sha, path, content, unread, read_at) values ('acme/gadgets', 'x', 'x', 'x', '', now());
insert into merge_window_events (repo, number, kind, source, event_at) values ('acme/gadgets', <number>, 'x', 'github', now());
insert into merge_window_label_writes (repo, number, head, action, outcome) values ('acme/gadgets', <number>, '<commit>', 'add', 'written');
insert into merge_window_stack_lending (repo, lower_pr, lower_issue, lender_pr, lender_issue, stack_number, stack_trunk, pass_at)
	values ('acme/gadgets', <number>, 'GDGT-48', <number> + 1, 'GDGT-647', 1, 'main', now());
insert into pull_request_attribution_moves (repo, number, from_key, to_key, source)
	values ('acme/gadgets', <number>, 'GDGT-48', 'GDGT-647', 'x') on conflict do nothing;
insert into pull_request_event_window_checks (repo, number, head_sha, settlement, failed_checks) values ('acme/gadgets', <number>, '<commit>', '{}', '{}');
insert into pull_request_former_heads (repo, number, head_sha) values ('acme/gadgets', <number>, '<commit>') on conflict do nothing;
insert into pull_request_link_reads (repo, number, generation, due_at) values ('acme/gadgets', <number>, 1, now()) on conflict do nothing;
insert into pull_request_reads_owed (repo, number, reason) values ('acme/gadgets', <number>, 'failure') on conflict do nothing;
insert into pull_request_reviews (repo, number, reviewer, review_id, state, commit_sha, submitted_at)
	values ('acme/gadgets', <number>, 'x', 1, 'APPROVED', '<commit>', now());
insert into pull_request_window_checks (repo, number, head_sha, settlement, failed_checks) values ('acme/gadgets', <number>, '<commit>', '{}', '{}');
insert into pull_request_window_facts (repo, number, head_sha) values ('acme/gadgets', <number>, '<commit>') on conflict do nothing;
insert into pull_request_window_files (repo, number, head_sha, base_ref, files, unread, read_at)
	values ('acme/gadgets', <number>, '<commit>', 'main', '{}', '', now()) on conflict do nothing;
insert into events (issue_key, project_key, seq, type, actor, payload, notify)
select case when copied.on_issue then 'GDGT-48' end, case when not copied.on_issue then 'GDGT' end, 900 + copied.place, copied.type,
	'{"kind":"system","id":"test"}', '{"repo":"acme/gadgets"}'::jsonb || copied.payload, false
from (values
	(1, 'deploy.written', false, (select jsonb_build_object('id', max(id)::text) from deploys)),
	(2, 'deploy.recorded', true, '{"program":"web","commit":"<commit>"}'),
	(3, 'merge_bot.group_recorded', false, '{"group":"<group>"}'),
	(4, 'merge_window.stack_lending_changed', false, '{"lending":[{"lower":<number>,"lender":<number>}]}'),
	(5, 'issue.deployed', true, '{"number":<number>}'),
	(6, 'issue.pull_request_attribution_changed', true, '{"number":<number>}'),
	(7, 'issue.pull_request_closed', true, '{"number":<number>}')
) copied(place, type, on_issue, payload);
`

func rowsAbout(number int, commit string) string {
	return strings.NewReplacer("<number>", strconv.Itoa(number), "<commit>", commit, "<queued>", "9999"+commit[4:], "<staged>", "8888"+commit[4:],
		"<group>", "00000000-0000-4000-8000-0000000000aa", "<staging>", "00000000-0000-4000-8000-0000000000bb").Replace(rowsAboutPullRequest)
}

func (m *everyMove) storeRowsAbout(number int) {
	m.t.Helper()
	if _, err := m.pool.Exec(m.ctx, rowsAbout(number, firstSourceHead(number))); err != nil {
		m.t.Fatalf("store the rows about #%d: %v", number, err)
	}
}

func sourceRuledTables() []string {
	return slices.DeleteFunc(slices.Sorted(maps.Keys(store.RowSecurityClasses)), func(name string) bool {
		return !store.RowSecurityClasses[name].SourceRule
	})
}

// movedToProject is an issue of another project than GDGT, in the repository of the pull request, which lets a link choose it.
const movedToProject = "NEXT-1"

// staleKeys counts, by table, the rows whose stored keys are not those that their sources give them.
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

// tablesWithout are the tables with pull requests as sources whose rows all stand outside project.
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

// keyWrites are the writes that change whose pull request it is. Each finds the pull request linked by GDGT-48, with a
// merged row where merged says so, and leaves to among the issues that claim it.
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
	t.Run("a check stored before its commit is the head", func(t *testing.T) {
		t.Parallel()
		m, _, _ := newKeyedPullRequest(t, false, "GDGT-647")
		const pushed, fork = "9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a", "mirror/gadgets"
		if _, err := m.pool.Exec(m.ctx, `
			insert into ci_check_runs (check_run_id, repo, head_sha, first_stored_at, last_message_at, stream_seq, stream_epoch, delivery, stub)
			values (2, $1, $3, now(), now(), 1, 1, 'x', true), (3, $2, $3, now(), now(), 1, 1, 'x', true)`, gadgetsRepo, fork, pushed); err != nil {
			t.Fatal(err)
		}
		at := time.Now()
		head := PullRequestHead{Repo: gadgetsRepo, Number: keyedPullRequest, HeadSHA: pushed, HeadRef: "topic", BaseRef: "main", State: "open",
			IssueKey: &m.issues.own, AttributionSource: string(sourceExternalLink), AttributionReason: "the link", AttributionComplete: true,
			Title: "feat: the work", URL: firstSourceURL(keyedPullRequest), EventAt: &at, CheckedAt: &at}
		for _, step := range []struct {
			name, readVia string
			check         int
		}{{"the push", "", 2}, {"the read through a fork", fork, 3}} {
			later := at.Add(time.Duration(step.check) * time.Minute)
			head.ReadVia, head.EventAt, head.CheckedAt = step.readVia, &later, &later
			if err := UpsertPullRequestHead(m.ctx, m.pool, m.broker, head); err != nil {
				t.Fatalf("%s: %v", step.name, err)
			}
			var claimed bool
			if err := m.pool.QueryRow(m.ctx, `select target_project_keys @> array['GDGT'] from ci_check_runs where check_run_id = $1`, step.check).Scan(&claimed); err != nil || !claimed {
				t.Errorf("after %s the check that it reaches is under the project of its pull request: %t, %v", step.name, claimed, err)
			}
			if stale := staleKeys(t, m.ctx, m.pool); len(stale) != 0 {
				t.Errorf("rows with stale keys after %s: %v", step.name, stale)
			}
		}
	})
	t.Run("a table whose stamp is off keeps its former keys", func(t *testing.T) {
		t.Parallel()
		m, _, pull := newKeyedPullRequest(t, true, "")
		if _, err := m.pool.Exec(m.ctx, `alter table ci_check_runs disable trigger zz_row_security_stamp`); err != nil {
			t.Fatal(err)
		}
		keyWrites[0].write(m, pull, movedToProject)
		if stale := staleKeys(t, m.ctx, m.pool); !maps.Equal(stale, map[string]int{"ci_check_runs": 1}) {
			t.Errorf("rows with stale keys after the write: %v, want the one of ci_check_runs", stale)
		}
	})
}

// emptyStoredKeys leaves the rows about pull requests as the release before stored them.
func emptyStoredKeys(t *testing.T, ctx context.Context, pool *store.Pool) {
	t.Helper()
	const claims = "item_claim_issue_keys = null, item_claims_unread = null, item_own_claimed = null, item_words_unread = null"
	var statements strings.Builder
	for _, name := range sourceRuledTables() {
		var columns []string
		for _, column := range store.RowSecurityColumns(store.RowSecurityClasses, name) {
			if name != "events" || column.Name == "source_rule_required" || column.Name == "words_unread" {
				columns = append(columns, column.Name+" = null")
			}
		}
		write := "update " + name + " set " + strings.Join(columns, ", ")
		switch name {
		case "pull_request_heads", "delivery_pull_requests":
			write += ", " + claims
		case "pull_request_items", "pull_request_item_heads":
			write = "delete from " + name
		}
		fmt.Fprintf(&statements, "alter table %[1]s disable trigger user; %s; alter table %[1]s enable trigger user;\n", name, write)
	}
	statements.WriteString("delete from key_fills;\n")
	if _, err := pool.Exec(ctx, statements.String()); err != nil {
		t.Fatalf("empty the stored keys: %v", err)
	}
}

func storedKeys(t *testing.T, ctx context.Context, pool *store.Pool) map[string]string {
	t.Helper()
	keys := map[string]string{}
	for _, name := range sourceRuledTables() {
		var columns []string
		for _, column := range store.RowSecurityColumns(store.RowSecurityClasses, name) {
			columns = append(columns, column.Name)
		}
		var held string
		if err := pool.QueryRow(ctx, `select coalesce(string_agg(row(`+strings.Join(columns, ", ")+`)::text, ' ' order by row(`+strings.Join(columns, ", ")+`)::text), '')
			from public.`+name).Scan(&held); err != nil {
			t.Fatalf("read the keys of %s: %v", name, err)
		}
		keys[name] = held
	}
	return keys
}

func unfilledTables(t *testing.T, ctx context.Context, pool *store.Pool) []string {
	t.Helper()
	var unfilled []string
	for _, name := range sourceRuledTables() {
		var holds bool
		if err := pool.QueryRow(ctx, `select exists (select from public.`+name+` t where `+cmp.Or(store.RowSecurityClasses[name].SourceRuleFor, "true")+`
			and (source_rule_required is null or words_unread is null))`).Scan(&holds); err != nil {
			t.Fatalf("read the unfilled rows of %s: %v", name, err)
		}
		if holds {
			unfilled = append(unfilled, name)
		}
	}
	return unfilled
}

func TestTheFillGivesARowThatAWritePassedOverTheSameKeys(t *testing.T) {
	t.Parallel()
	fill := func(m *everyMove, database *store.Store) {
		t.Helper()
		if err := database.FillKeys(m.ctx, slog.New(slog.DiscardHandler)); err != nil {
			t.Fatalf("fill the keys: %v", err)
		}
	}
	first, filledAfter, pull := newKeyedPullRequest(t, true, "")
	emptyStoredKeys(t, first.ctx, first.pool)
	// Of the writes, only this one leaves the head as it was, and so passes over the rows that are found by their commit.
	write := keyWrites[2].write
	write(first, pull, movedToProject)
	left := unfilledTables(t, first.ctx, first.pool)
	for _, name := range []string{"ci_check_runs", "ci_workflow_jobs", "deploys", "events"} {
		if !slices.Contains(left, name) {
			t.Errorf("the write filled %s, whose fill has not started: unfilled are %v", name, left)
		}
	}
	fill(first, filledAfter)

	second, filledBefore, pull := newKeyedPullRequest(t, true, "")
	emptyStoredKeys(t, second.ctx, second.pool)
	fill(second, filledBefore)
	write(second, pull, movedToProject)

	after, before := storedKeys(t, first.ctx, first.pool), storedKeys(t, second.ctx, second.pool)
	for _, name := range sourceRuledTables() {
		if after[name] != before[name] {
			t.Errorf("%s holds other keys where the fill came after the write\nafter: %s\nbefore: %s", name, after[name], before[name])
		}
	}
	if stale := staleKeys(t, first.ctx, first.pool); len(stale) != 0 {
		t.Errorf("rows with stale keys after the write and the fill: %v", stale)
	}
}

func TestAWriteThatMovesNoClaimReadsNoRowBelowThePullRequest(t *testing.T) {
	t.Parallel()
	m, _, _ := newKeyedPullRequest(t, true, "")
	sources := []string{"pull_request_heads", "pull_request_items", "pull_request_item_heads", "delivery_pull_requests"}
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
		// PostgreSQL counts here too what the connection's last transaction did, until it has flushed that.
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

// A row about a pull request reads its item or its commit alone. So a statement stamps it once, whatever else of the pull
// request changes with it. Only a row with several sources that change is stamped once for each: by number, by commit, and
// through the batch, the run (stored in two tables) and the merge group that change with the pull request.
// stampsOf counts the updates of each table that the session has not reported yet. PostgreSQL reports at most once a second,
// so the count can hold those of earlier transactions.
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
	sources := []string{"pull_request_heads", "pull_request_items", "pull_request_item_heads", "delivery_pull_requests"}
	for _, write := range []struct {
		name     string
		run      func(tx pgx.Tx) error
		repeated map[string]int
		stamps   bool
	}{
		{"a move to another project", func(tx pgx.Tx) error {
			_, err := tx.Exec(m.ctx, `update pull_request_heads set issue_key = $1 where repo = $2 and number = $3`, movedToProject, gadgetsRepo, keyedPullRequest)
			return err
		}, map[string]int{"deploys": 2, "merge_bot_merges": 2, "merge_bot_run_causes": 2, "merge_bot_staging_cancels": 3}, true},
		// No row is about the pushed commit yet, and the rows about the replaced one keep their keys.
		{"a push that moves nothing", func(tx pgx.Tx) error {
			_, err := tx.Exec(m.ctx, `with replaced as (
					insert into pull_request_former_heads (repo, number, head_sha, event_at)
					select repo, number, head_sha, now() from pull_request_heads where repo = $1 and number = $2
					on conflict (repo, number, head_sha) do nothing)
				update pull_request_heads set head_before_sha = head_sha, head_sha = $3 where repo = $1 and number = $2`, gadgetsRepo, keyedPullRequest, pushedCommit)
			return err
		}, map[string]int{}, false},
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
		if !maps.Equal(repeated, write.repeated) {
			t.Errorf("%s stamps a row this often: %v, want %v and every other row once", write.name, repeated, write.repeated)
		}
		if stamped != 0 != write.stamps {
			t.Errorf("%s stamps %d rows, want any: %t", write.name, stamped, write.stamps)
		}
	}
}

const formerCommit, pushedCommit = "0987654321098765432109876543210987654321", "1234567890123456789012345678901234567890"

func executing(sql string, args ...any) func(m *everyMove) {
	return func(m *everyMove) {
		m.t.Helper()
		if _, err := m.pool.Exec(m.ctx, sql, args...); err != nil {
			m.t.Fatalf("%s: %v", sql, err)
		}
	}
}

var (
	closing   = executing(`update pull_request_heads set state = 'closed', event_at = now() where repo = $1 and number = $2`, gadgetsRepo, keyedPullRequest)
	settling  = executing(`select settle_pull_request_item_claim_marks($1, $2)`, gadgetsRepo, keyedPullRequest)
	startFill = executing(`insert into key_fills (table_name, started_at) values ('pull_request_heads_item_claims', now())`)
	queueing  = func(m *everyMove) {
		m.t.Helper()
		if err := QueueObservedPullRequest(m.ctx, m.pool, gadgetsRepo, keyedPullRequest); err != nil {
			m.t.Fatalf("queue the pull request for a read of its words: %v", err)
		}
	}
	fillClaims = executing(`select fill_pull_request_item_claims(repo, number) from pull_request_heads where item_claim_issue_keys is null`)
)

// recordingPart is one part of what records the commits of a pull request, which runs under condition in function.
type recordingPart struct{ function, condition string }

var (
	storedCommits     = recordingPart{"pull_request_items_item_heads()", "stored.head_sha <> ''"}
	forkedCommits     = recordingPart{"settle_pull_request_item_claim_marks(text,integer,jsonb)", "h.read_via <> ''"}
	replacedHead      = recordingPart{"pull_request_heads_item_claims()", "o.head_sha <> ''"}
	deletedFormerHead = recordingPart{"pull_request_former_heads_item_heads()", "f.head_sha <> '' and not exists"}
)

const forkOfGadgets = "acme/gadgets-fork"

func committing(sql string, _ []any) bool { return sql == "commit" }

var pushingCommit = crossingWriter{"the push", func(ctx context.Context, pool *store.Pool) error {
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if err := LockPullRequestHead(ctx, tx, gadgetsRepo, keyedPullRequest); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update pull_request_heads set head_sha = $3, event_at = now() where repo = $1 and number = $2`,
			gadgetsRepo, keyedPullRequest, pushedCommit)
		return err
	})
}}

// crossing pushes to the pull request and queues it for a read of its words in two transactions at once. A push that comes
// second waits until the queued read has committed. A queued read that comes second gives up while the push is open, and is
// asked for again once the push has ended.
func crossing(queuedFirst bool) func(m *everyMove) {
	return func(m *everyMove) {
		m.t.Helper()
		queue := func(ctx context.Context, pool *store.Pool) error {
			return QueueObservedPullRequest(ctx, pool, gadgetsRepo, keyedPullRequest)
		}
		if queuedFirst {
			runCrossing(m.t, m.pool, crossingWriter{"the queued read", queue}, committing, pushingCommit)
			return
		}
		var besideThePush error
		runCrossing(m.t, m.pool, pushingCommit, committing, crossingWriter{"the queued read", func(ctx context.Context, pool *store.Pool) error {
			besideThePush = queue(ctx, pool)
			return nil
		}})
		if !store.ReadSQLState(besideThePush).Is(pgerrcode.LockNotAvailable) {
			m.t.Fatalf("a queued read beside an open push ends with %v, want it refused", besideThePush)
		}
		if err := queue(m.ctx, m.pool); err != nil {
			m.t.Fatalf("the queued read once the push has ended: %v", err)
		}
	}
}

// headItHad stands in firstWrites for the commit that the pull request had as its head.
const headItHad = "the head"

// firstWrites are the ways in which a pull request of the release before is written first. Without the parts in needs, the
// write loses the commits lost.
var firstWrites = []struct {
	name  string
	run   func(m *everyMove)
	needs []recordingPart
	lost  []string
}{
	{
		"its delivery row", executing(`update delivery_pull_requests set url = url || '/files' where repo = $1 and number = $2`, gadgetsRepo, keyedPullRequest),
		[]recordingPart{storedCommits}, []string{headItHad, formerCommit},
	},
	{"its link", func(m *everyMove) { m.linkMoves(m.issues.bystander) }, []recordingPart{storedCommits}, []string{headItHad, formerCommit}},
	{"a queued read of its words", queueing, []recordingPart{storedCommits}, []string{headItHad, formerCommit}},
	{"a push while the queued read commits", crossing(true), []recordingPart{storedCommits}, []string{headItHad, formerCommit}},
	{"a queued read while a push commits", crossing(false), []recordingPart{storedCommits}, []string{formerCommit}},
	{"a fork that its head is read through later", func(m *everyMove) {
		fillClaims(m)
		executing(`update pull_request_heads set read_via = $3 where repo = $1 and number = $2`, gadgetsRepo, keyedPullRequest, forkOfGadgets)(m)
		executing(`update ci_check_runs set repo = $1`, forkOfGadgets)(m)
		executing(`update ci_workflow_jobs set repo = $1`, forkOfGadgets)(m)
	}, []recordingPart{forkedCommits}, []string{formerCommit}},
	{
		"the end of its head row after a rename", executing(`delete from pull_request_heads where repo = $1 and number = $2`, gadgetsRepo, keyedPullRequest),
		[]recordingPart{deletedFormerHead}, []string{formerCommit},
	},
	{
		"a push that no former head records", executing(`update pull_request_heads set head_sha = $3, event_at = now() where repo = $1 and number = $2`, gadgetsRepo, keyedPullRequest, pushedCommit),
		[]recordingPart{replacedHead}, []string{headItHad},
	},
	{"its closing", closing, []recordingPart{deletedFormerHead}, []string{formerCommit}},
}

// commitsAnOutsiderReads runs steps on a pull request of the release before, whose commits no item holds yet, closes it,
// and returns its first head, and which of its commits have a check or a job that an outsider to a project that claims the
// pull request reads. A closed pull request keeps its former commits in its item alone.
func commitsAnOutsiderReads(t *testing.T, steps ...func(m *everyMove)) (head string, read []string) {
	t.Helper()
	m, database, _ := newKeyedPullRequest(t, false, movedToProject)
	executing(`update projects set visibility = 'private', owner = 'alice' where key = 'NEXT'`)(m)
	executing(`update pull_request_former_heads set head_sha = $3 where repo = $1 and number = $2`, gadgetsRepo, keyedPullRequest, formerCommit)(m)
	settling(m)
	emptyStoredKeys(t, m.ctx, m.pool)
	head = readHead(t, m.ctx, m.pool, gadgetsRepo, keyedPullRequest).HeadSHA
	// A stored commit that no record holds hides its rows too, and so does a commit that nothing names. So each commit is
	// read as one of the default branch, which only the pull request that holds it can hide.
	readUnrecordedCommits(t, m.ctx, m.pool, "ci_check_runs", "ci_workflow_jobs")
	for _, step := range append(steps, closing, settling) {
		step(m)
	}
	requests := storetest.Request(t, database).Pool
	outsider := store.WithOwnerRules(store.WithViewer(m.ctx, store.Viewer{Person: "reader@example.com", Sees: []string{deliveryProject, "GDGT"}, Open: true}), "a stored delivery read", nil)
	reads := func(commit string) bool {
		t.Helper()
		executing(`insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
			select distinct lower(repo), 'main', '', '{}'::text[], now() from ci_check_runs on conflict do nothing`)(m)
		executing(`insert into branch_commits (repo, branch, sha, on_branch) select distinct lower(repo), 'main', $1, true from ci_check_runs on conflict do nothing`, commit)(m)
		executing(`update ci_check_runs set head_sha = $1`, commit)(m)
		executing(`update ci_workflow_jobs set head_sha = $1`, commit)(m)
		var role string
		var checks, jobs int
		if err := requests.QueryRow(outsider, `select current_user::text, (select count(*) from ci_check_runs where head_sha = $1), (select count(*) from ci_workflow_jobs where head_sha = $1)`,
			commit).Scan(&role, &checks, &jobs); err != nil || role != store.RequestRole || (checks == 0) != (jobs == 0) {
			t.Fatalf("read the rows of commit %s as %q: %d checks, %d jobs, %v; want both or neither, read as %q", commit, role, checks, jobs, err, store.RequestRole)
		}
		return checks != 0
	}
	if !reads("a commit of no pull request") {
		t.Fatal("an outsider reads no row of a commit that no pull request names, so the reads show nothing")
	}
	// The write may have moved the head row to another repository, or ended it.
	var pushed []string
	if err := m.pool.QueryRow(m.ctx, `select coalesce(array_agg(head_sha order by head_sha), '{}') from pull_request_heads where number = $1 and head_sha <> $2`,
		keyedPullRequest, head).Scan(&pushed); err != nil {
		t.Fatal(err)
	}
	for _, commit := range append([]string{head, formerCommit}, pushed...) {
		if reads(commit) {
			read = append(read, commit)
		}
	}
	return head, read
}

func TestNoCommitIsLostWhileTheFillRuns(t *testing.T) {
	t.Parallel()
	for _, write := range firstWrites {
		for order, steps := range map[string][]func(m *everyMove){
			"before the fill":     {write.run, settling, startFill, fillClaims},
			"between two batches": {startFill, write.run, settling, fillClaims},
			"after the fill":      {startFill, fillClaims, write.run, settling},
		} {
			t.Run(write.name+" "+order, func(t *testing.T) {
				t.Parallel()
				if _, read := commitsAnOutsiderReads(t, steps...); len(read) != 0 {
					t.Errorf("an outsider to the hidden project reads the rows of the commits %v, want none", read)
				}
			})
		}
		t.Run(write.name+" without what it needs", func(t *testing.T) {
			t.Parallel()
			without := func(m *everyMove) {
				for _, part := range write.needs {
					var held string
					if err := m.pool.QueryRow(m.ctx, `select pg_get_functiondef($1::regprocedure)`, "public."+part.function).Scan(&held); err != nil || strings.Count(held, part.condition) != 1 {
						m.t.Fatalf("%s holds the condition %q %d times, %v; want it once", part.function, part.condition, strings.Count(held, part.condition), err)
					}
					executing(strings.Replace(held, part.condition, "false and "+part.condition, 1))(m)
				}
			}
			head, read := commitsAnOutsiderReads(t, without, write.run, settling, startFill, fillClaims)
			want := slices.Clone(write.lost)
			if at := slices.Index(want, headItHad); at >= 0 {
				want[at] = head
			}
			if !slices.Equal(read, want) {
				t.Errorf("without what the write needs, an outsider reads the rows of the commits %v, want those of %v alone", read, want)
			}
		})
	}
}
