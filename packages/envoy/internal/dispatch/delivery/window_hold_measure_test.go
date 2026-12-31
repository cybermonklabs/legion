package delivery

import (
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestMeasureTheWindowHold(t *testing.T) {
	if os.Getenv("HELD_MEASURE") == "" {
		t.Skip("a measurement")
	}
	pool, ctx := deliveryTestPool(t)
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	exec := func(what, sql string, args ...any) {
		t.Helper()
		began := time.Now()
		tag, err := conn.Exec(ctx, sql, args...)
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		t.Logf("SEED %s: %d rows in %.1fs", what, tag.RowsAffected(), time.Since(began).Seconds())
	}
	exec("settings", `set statement_timeout = 0`)
	exec("settings", `set synchronous_commit = off`)
	exec("settings", `set session_replication_role = replica`)
	const repo = "octo-org/window"
	open, err := strconv.Atoi(os.Getenv("HELD_HEADS"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	exec("heads", `create temp table h as select g as n, $2::text as repo, md5('w' || g) || lpad(to_hex(g), 8, '0') as sha,
			$1::timestamptz - (g % 720) * interval '1 hour' as at, (array[8,8,8,40,40,50,50,60,92,137])[1 + g % 10] as runs, g <= $3 as open
		from generate_series(1, $3 + 20000) g`, now, repo, open)
	exec("pull requests", `insert into pull_request_heads (repo, number, head_sha, state, event_at, base_ref) select repo, n, sha, case when open then 'open' else 'merged' end, at, 'main' from h`)
	exec("facts", `insert into pull_request_window_facts (repo, number, head_sha, unread) select repo, n, sha, '{}' from h`)
	exec("repository", `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at) values ($1, 'main', 'base', '{}', now())`, repo)
	exec("attempts", `insert into ci_workflow_runs (run_id, run_attempt, check_suite_id, repo, head_sha, path, event, on_default_branch, status, conclusion,
			run_started_at, updated_at, first_stored_at, first_delivery_at, last_delivery_at, last_message_at, stream_seq, stream_epoch, delivery)
		select h.n * 10 + s, 1, h.n * 10 + s, h.repo, h.sha, '.github/workflows/w' || s || '.yaml', 'pull_request', false, 'completed', 'success', h.at, h.at + interval '20 minutes',
			h.at, h.at, h.at, h.at, h.n, 1, 'd' || h.n || '-' || s from h cross join generate_series(1, 4) s order by h.at`)
	exec("suites", `insert into ci_check_suites (check_suite_id, repository_id, repo, head_sha, app_id, app_slug, status, conclusion, latest_check_runs_count,
			lists_pull_request, updated_at, completed_attempt, first_stored_at, first_delivery_at, last_delivery_at, last_message_at, stream_seq, stream_epoch, delivery, created_at)
		select h.n * 10 + s, 1, h.repo, h.sha, case when s <= 4 then 15368 else 9000 + s end, 'app', 'completed', 'success', case when s <= 4 then h.runs / 4 else 0 end,
			true, h.at + interval '20 minutes', 1, h.at, h.at, h.at, h.at, h.n, 1, 's' || h.n || '-' || s, h.at from h cross join generate_series(1, 6) s order by h.at`)
	exec("check runs", `insert into ci_check_runs (check_run_id, repository_id, repo, head_sha, name, app_id, app_slug, check_suite_id, status, conclusion, started_at,
			completed_at, html_url, first_stored_at, first_delivery_at, last_delivery_at, last_message_at, stream_seq, stream_epoch, delivery, check_suite_created_at)
		select h.n * 1000 + r, 1, h.repo, h.sha, 'job number ' || r, 15368, 'github-actions', h.n * 10 + 1 + r % 4, 'completed', 'success', h.at, h.at + interval '9 minutes',
			'https://github.com/' || h.repo || '/runs/' || r, h.at, h.at, h.at, h.at, h.n * 1000 + r, 1, 'r' || h.n || '-' || r, h.at
		from h cross join lateral generate_series(1, h.runs) r order by h.at`)
	exec("generations", `insert into ci_head_evidence (repo, head_sha, generation) select case a when 0 then repo else 'id:1' end, sha, 3 from h cross join generate_series(0, 1) a`)
	exec("views", `insert into pull_request_event_window_checks (repo, number, head_sha, settlement, failed_checks)
		select h.repo, h.n, h.sha, jsonb_build_object('kind', 'checks', 'sha', h.sha, 'generation', 3, 'stream_epoch', 1, 'source', 'lane',
				'evidence', jsonb_build_object('generation', 6, 'repository_id', 1, 'lane_generation', 1, 'gap_to', $1::timestamptz),
				'passed', (select jsonb_object_agg('job number ' || r, 'success') from generate_series(1, h.runs) r), 'failed', '{}'::jsonb, 'running', '{}'::jsonb,
				'check_runs', (select jsonb_agg(jsonb_build_object('app_id', 15368, 'id', h.n * 1000 + r, 'name', 'job number ' || r, 'conclusion', 'success')) from generate_series(1, h.runs) r)), '{}'
		from h`, now)
	exec("lane", `insert into ci_lane_controls (generation, op, id, digest, recorded_at, stream_epoch, stream_seq, delivery, control, serving, backfill_completed_at)
		values (1, 'activate', 'a', 'a', '2000-01-01', 0, 0, 'a', '{}', true, '2000-01-02')`)
	exec("settings", `reset session_replication_role`)
	exec("vacuum", `vacuum (analyze) ci_check_runs, ci_check_suites, ci_workflow_runs, ci_commit_statuses, ci_head_evidence, pull_request_heads,
		pull_request_window_facts, pull_request_event_window_checks`)

	query := windowAttributor().windowQuery
	const join = `left join held on held.head_sha`
	if strings.Count(query, join) != 1 {
		t.Fatal("the window's query has another form")
	}
	without := strings.Replace(query, join, `left join held on false and held.head_sha`, 1)
	var function string
	if err := conn.QueryRow(ctx, `select pg_get_functiondef('ci_heads_unproved(text,text[])'::regprocedure)`).Scan(&function); err != nil {
		t.Fatal(err)
	}
	from := strings.Index(function, `coalesce(r.check_suite_created_at`)
	suiteTime := function[from : from+strings.Index(function[from:], `interval '5 minutes'`)+len(`interval '5 minutes'`)]
	const lacksIt = `r.check_suite_created_at <= lane.gap_to + interval '5 minutes') or exists (
		select 1 from ci_check_runs r
		where lower(r.repo) = lower(p_repo) and r.head_sha = h.sha and not r.stub and r.check_suite_created_at is null
			and coalesce((select s.created_at from ci_check_suites s where s.check_suite_id = r.check_suite_id and not s.stub), '-infinity') <= lane.gap_to + interval '5 minutes'`
	form := func(name string, pairs ...string) string {
		t.Helper()
		text := strings.Replace(function, "ci_heads_unproved(", name+"(", 1)
		for i := 0; i < len(pairs); i += 2 {
			if !strings.Contains(text, pairs[i]) {
				t.Fatalf("%s: the function lacks %q:\n%s", name, pairs[i], text)
			}
			text = strings.ReplaceAll(text, pairs[i], pairs[i+1])
		}
		exec("form "+name, text)
		return strings.Replace(query, "ci_heads_unproved(", name+"(", 1)
	}
	type measured struct{ name, function, query string }
	base := measured{"0 without the hold", "", without}
	exec("App index away", `drop index if exists ci_check_runs_other_apps`)
	stands := measured{"2 as it stands", "ci_heads_unproved", query}
	apart := measured{"6 the runs that lack it apart", "heads_apart", form("heads_apart", suiteTime, lacksIt)}
	const headIndex = `create index ci_check_runs_head on ci_check_runs (lower(repo), head_sha)`
	const wideIndex = `create index held_wide on ci_check_runs (lower(repo), head_sha, check_suite_created_at)`
	const probeIndex = `create index held_probe on ci_check_runs (lower(repo), head_sha, check_suite_created_at) where not stub`
	sizes := func(names ...string) {
		t.Helper()
		for _, name := range names {
			var size string
			if err := conn.QueryRow(ctx, `select pg_size_pretty(pg_relation_size($1::text::regclass))`, name).Scan(&size); err != nil {
				t.Fatal(err)
			}
			t.Logf("SIZE %s: %s", name, size)
		}
	}
	sizes("ci_check_runs", "ci_check_runs_head")

	config := conn.Conn().Config()
	config.OnNotice = func(_ *pgconn.PgConn, n *pgconn.Notice) {
		for line := range strings.SplitSeq(n.Message, "\n") {
			t.Logf("NESTED %s", line[:min(len(line), 260)])
		}
	}
	const alone = `select count(*) from %s($1, (select array_agg(head_sha) from pull_request_heads where repo = $1 and state = 'open'))`
	nested := func(state string, forms []measured) {
		t.Helper()
		own, err := pgx.ConnectConfig(ctx, config)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = own.Close(ctx) }()
		for _, form := range forms {
			if form.function == "" {
				continue
			}
			call := strings.Replace(alone, "%s", form.function, 1)
			var took []float64
			var heads int
			for range 15 {
				began := time.Now()
				if err := conn.QueryRow(ctx, call, pgx.QueryExecModeExec, repo).Scan(&heads); err != nil {
					t.Fatalf("%s: %v", form.name, err)
				}
				took = append(took, time.Since(began).Seconds()*1000)
			}
			slices.Sort(took)
			t.Logf("ALONE %s, form %s: median %.1f ms, least %.1f, most %.1f; heads %d", state, form.name, took[len(took)/2], took[0], took[len(took)-1], heads)
			for _, setting := range []string{`load 'auto_explain'`, `set statement_timeout = 0`, `set client_min_messages = log`, `set auto_explain.log_min_duration = 0`,
				`set auto_explain.log_nested_statements = on`, `set auto_explain.log_analyze = on`, `set auto_explain.log_buffers = on`} {
				if _, err := own.Exec(ctx, setting); err != nil {
					t.Fatalf("%s: %v", setting, err)
				}
			}
			t.Logf("NESTED ==== %s, form %s", state, form.name)
			if err := own.QueryRow(ctx, call, pgx.QueryExecModeExec, repo).Scan(&heads); err != nil {
				t.Fatalf("%s: %v", form.name, err)
			}
		}
	}
	measure := func(state string, forms ...measured) {
		t.Helper()
		took := make([][]float64, len(forms))
		held := make([]int, len(forms))
		for range 15 {
			for i, form := range forms {
				rows, err := conn.Query(ctx, "explain (analyze, timing off, summary on) "+form.query, pgx.QueryExecModeExec, repo, "queue", "CONFLICTING", "MERGEABLE", "")
				if err != nil {
					t.Fatalf("%s: %v", form.name, err)
				}
				lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
				if err != nil {
					t.Fatalf("%s: %v", form.name, err)
				}
				for _, line := range lines {
					if ms, found := strings.CutPrefix(line, "Execution Time: "); found {
						d, err := time.ParseDuration(strings.ReplaceAll(ms, " ", ""))
						if err != nil {
							t.Fatal(err)
						}
						took[i] = append(took[i], d.Seconds()*1000)
					}
				}
			}
		}
		plan, err := conn.Query(ctx, "explain (analyze, buffers) "+query, pgx.QueryExecModeExec, repo, "queue", "CONFLICTING", "MERGEABLE", "")
		if err != nil {
			t.Fatal(err)
		}
		lines, err := pgx.CollectRows(plan, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range lines {
			t.Logf("PLAN %s: %s", state, line[:min(len(line), 260)])
		}
		for i, form := range forms {
			rows, err := conn.Query(ctx, form.query, pgx.QueryExecModeExec, repo, "queue", "CONFLICTING", "MERGEABLE", "")
			if err != nil {
				t.Fatalf("%s: %v", form.name, err)
			}
			view, seen := -1, 0
			for column, field := range rows.FieldDescriptions() {
				if field.Name == "head_sha" {
					if seen++; seen == 3 {
						view = column
					}
				}
			}
			for rows.Next() {
				values, err := rows.Values()
				if err != nil {
					t.Fatalf("%s: %v", form.name, err)
				}
				if values[view] == nil {
					held[i]++
				}
			}
			if err := rows.Err(); err != nil {
				t.Fatalf("%s: %v", form.name, err)
			}
			slices.Sort(took[i])
			t.Logf("TIME %s, form %s: median %.1f ms, least %.1f, most %.1f, %+.1f%% of form 0; heads without a view %d", state, form.name, took[i][len(took[i])/2], took[i][0], took[i][len(took[i])-1],
				100*(took[i][len(took[i])/2]/took[0][len(took[0])/2]-1), held[i])
		}
	}
	each := func(state string, plans bool) {
		t.Helper()
		in := func(index string, forms ...measured) {
			t.Helper()
			measure(state+", "+index, append([]measured{base}, forms...)...)
			if plans {
				nested(state+", "+index, forms)
			}
		}
		in("today's index", stands)
		exec("further index", probeIndex)
		in("a further partial index", apart)
		exec("further index", `drop index held_probe`)
		exec("wide index", wideIndex)
		exec("today's index", `drop index ci_check_runs_head`)
		sizes("held_wide")
		in("the widened index alone", stands, apart)
		exec("today's index", headIndex)
		exec("wide index", `drop index held_wide`)
	}
	each("no gap", false)
	exec("a gap", `insert into ci_event_gaps (id, stream_epoch, first_seq, last_seq, gap_from, gap_to, closed_at) overriding system value values (1, 1, 1, 9, $1::timestamptz - interval '2 hours', $1::timestamptz - interval '1 hour', now())`, now)
	each("a gap one hour ago, nothing proved", false)
	exec("proved", `update ci_head_evidence set proved_at = $1`, now)
	exec("vacuum", `vacuum (analyze) ci_head_evidence`)
	each("a gap one hour ago, each head proved", false)
	exec("an old gap", `update ci_head_evidence set proved_at = null`)
	exec("an old gap", `update ci_event_gaps set gap_to = $1::timestamptz - interval '31 days'`, now)
	exec("vacuum", `vacuum (analyze) ci_head_evidence`)
	each("a gap before each fact, nothing proved", true)
}
