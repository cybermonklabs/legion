package cievents

import (
	"fmt"
	"os"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

func TestMeasureTheWritesWithEachIndex(t *testing.T) {
	if os.Getenv("HELD_MEASURE") == "" {
		t.Skip("a measurement")
	}
	rows, err := strconv.Atoi(os.Getenv("HELD_ROWS"))
	if err != nil {
		t.Fatal(err)
	}
	pool, ctx := testPool(t)
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	exec := func(what, sql string, args ...any) time.Duration {
		t.Helper()
		began := time.Now()
		tag, err := conn.Exec(ctx, sql, args...)
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		took := time.Since(began)
		t.Logf("SEED %s: %d rows in %.1fs", what, tag.RowsAffected(), took.Seconds())
		return took
	}
	number := func(sql string, args ...any) (n int64) {
		t.Helper()
		if err := conn.QueryRow(ctx, sql, args...).Scan(&n); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		return n
	}
	for _, setting := range []string{`set statement_timeout = 0`, `set session_replication_role = replica`, `set maintenance_work_mem = '1GB'`, `set jit = off`} {
		exec("settings", setting)
	}
	found, err := conn.Query(ctx, `select indexname, indexdef from pg_indexes where tablename = 'ci_check_runs' and schemaname = 'public'`)
	if err != nil {
		t.Fatal(err)
	}
	stands := map[string]string{}
	var name, definition string
	for found.Next() {
		if err := found.Scan(&name, &definition); err != nil {
			t.Fatal(err)
		}
		if name != "ci_check_runs_pkey" {
			stands[name] = definition
		}
	}
	if err := found.Err(); err != nil {
		t.Fatal(err)
	}
	for name := range stands {
		exec("drop "+name, `drop index `+name)
	}
	const perCommit = 14
	now := time.Now().UTC().Truncate(time.Second)
	exec("check runs", `insert into ci_check_runs (check_run_id, repository_id, repo, head_sha, name, app_id, app_slug, check_suite_id, status, conclusion, started_at,
			completed_at, html_url, first_stored_at, first_delivery_at, last_delivery_at, last_message_at, stream_seq, stream_epoch, delivery, check_suite_created_at)
		select g, c.n % 40 + 1, 'octo-org/repo-' || c.n % 40, md5('old' || c.n) || lpad(to_hex(c.n), 8, '0'), 'job number ' || g % $2, case when g % 15 = 0 then 9001 else 15368 end,
			case when g % 15 = 0 then 'app' else 'github-actions' end, c.n * 10 + (g % 15 = 0)::integer, 'completed', 'success', c.at - interval '15 minutes', c.at,
			'https://github.com/octo-org/repo-' || c.n % 40 || '/actions/runs/' || c.n || '/job/' || g, c.at, c.at, c.at, c.at, g, 1, 'r' || g, c.at - interval '20 minutes'
		from generate_series(1, $1::bigint) g cross join lateral (select g / $2 as n, $3::timestamptz - interval '30 days' + g * (interval '30 days' / $1::bigint) as at) c`, rows, perCommit, now)
	forms := map[string][]string{
		"today": {"ci_check_runs_head"}, "wide": {"held_wide", "ci_check_runs_other_apps"}, "further": {"ci_check_runs_head", "held_probe", "ci_check_runs_other_apps"},
	}
	compared := map[string]string{
		"ci_check_runs_head": `on ci_check_runs (lower(repo), head_sha)`, "held_wide": `on ci_check_runs (lower(repo), head_sha, check_suite_created_at)`,
		"held_probe":               `on ci_check_runs (lower(repo), head_sha, check_suite_created_at) where not stub`,
		"ci_check_runs_other_apps": `on ci_check_runs (app_id, repository_id, lower(repo)) where app_id <> 15368`,
	}
	for name, definition := range stands {
		if _, changes := compared[name]; !changes {
			exec("build "+name, definition)
		}
	}
	exec("vacuum", `vacuum (analyze) ci_check_runs`)
	for _, name := range []string{"ci_check_runs_head", "held_wide", "ci_check_runs_other_apps", "held_probe"} {
		took := exec("build "+name, `create index concurrently `+name+` `+compared[name])
		t.Logf("BUILD %s concurrently, %d rows in the table: %.1fs, %d MB", name, rows, took.Seconds(), number(`select pg_relation_size($1::text::regclass) / 1048576`, name))
	}
	t.Logf("BUILD the table: %d MB", number(`select pg_relation_size('ci_check_runs') / 1048576`))

	const runs, chunk, stubEvery = 20_000, 200, 10
	registry := Default()
	seq, id := uint64(1), int64(1_000_000_000)
	message := func(run int64, status string) Raw {
		commit, app, slug := run/perCommit, 15368, "github-actions"
		if run%15 == 0 {
			app, slug = 9001, "app"
		}
		repo := commit % 40
		object := map[string]any{"id": run, "head_sha": fmt.Sprintf("%040x", commit), "name": fmt.Sprintf("job number %d", run%perCommit), "status": status, "conclusion": nil,
			"started_at": now, "completed_at": nil, "html_url": fmt.Sprintf("https://github.com/octo-org/repo-%d/actions/runs/%d/job/%d", repo, commit, run),
			"app": map[string]any{"id": app, "slug": slug}, "output": map[string]any{"title": nil, "summary": nil},
			"check_suite": map[string]any{"id": commit*10 + int64(app%2), "created_at": now}}
		if status == "completed" {
			object["conclusion"], object["completed_at"] = "success", now.Add(time.Minute)
		}
		seq++
		return deliveryRaw(t, contracts.GithubCheckRun, applyEpoch, seq, fmt.Sprintf("d-%d-%s", run, status),
			gitHubJSON(map[string]any{"check_run": object, "repository": map[string]any{"id": repo + 1, "full_name": fmt.Sprintf("octo-org/repo-%d", repo)}}))
	}
	hot := `select coalesce(n_tup_hot_upd, 0) from pg_stat_user_tables where relname = 'ci_check_runs'`
	measure := func(round int, form string) (perMessage float64, wal float64) {
		t.Helper()
		for name := range compared {
			exec("drop "+name, `drop index if exists `+name)
		}
		for _, name := range forms[form] {
			exec("build "+name, `create index `+name+` `+compared[name])
		}
		var batches [][]Raw
		var stubs [][]Message
		first := id
		for at := first; at < first+runs+chunk; at += chunk {
			var batch []Raw
			for run := at - chunk; run < at && run >= first; run++ {
				batch = append(batch, message(run, "completed"))
			}
			var read []Message
			for run := at; run < at+chunk && run < first+runs; run++ {
				batch = append(batch, message(run, "in_progress"))
				if next := run + chunk; run%stubEvery == 0 && next < first+runs {
					commit := next / perCommit
					seq++
					read = append(read, Message{StreamSeq: seq, StreamEpoch: applyEpoch, ID: fmt.Sprintf("read-%d", next), PublishedAt: now,
						Repair: &contracts.CIRepair{Kind: contracts.GithubCheckRun, ObjectID: next, Repo: fmt.Sprintf("octo-org/repo-%d", commit%40), HeadSHA: fmt.Sprintf("%040x", commit), ReadAt: now}})
				}
			}
			batches, stubs = append(batches, batch), append(stubs, read)
		}
		id += runs + perCommit*chunk
		exec("checkpoint", `checkpoint`)
		before := number(`select pg_wal_lsn_diff(pg_current_wal_insert_lsn(), '0/0')::bigint`)
		updated := number(hot)
		messages, took := 0, time.Duration(0)
		for i, batch := range batches {
			began := time.Now()
			tx, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			results, err := ApplyBatch(ctx, tx, registry, batch)
			if err != nil {
				t.Fatal(err)
			}
			var applied []Applied
			for _, result := range results {
				if result.Err != nil || result.Parked != "" || result.Refused != "" {
					t.Fatalf("a message was not applied: %+v", result)
				}
				applied = append(applied, result.Applied...)
			}
			for _, read := range stubs[i] {
				if err := RecordParkedRead(ctx, tx, read); err != nil {
					t.Fatal(err)
				}
			}
			if err := MarkOwed(ctx, tx, applied); err != nil {
				t.Fatal(err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			took += time.Since(began)
			messages += len(batch) + len(stubs[i])
		}
		perMessage = took.Seconds() * 1e6 / float64(messages)
		wal = float64(number(`select pg_wal_lsn_diff(pg_current_wal_insert_lsn(), '0/0')::bigint`)-before) / float64(messages)
		if _, err := pool.Exec(ctx, `select pg_stat_force_next_flush()`); err != nil {
			t.Fatal(err)
		}
		t.Logf("WRITES round %d, %s: %d messages in %.2fs, %.1f us and %.0f bytes of WAL each, %d updates in place", round, form, messages, took.Seconds(), perMessage, wal, number(hot)-updated)
		return perMessage, wal
	}
	measure(0, "today")
	times, wals := map[string][]float64{}, map[string][]float64{}
	for round := 1; round <= 6; round++ {
		order := []string{"today", "wide", "further"}
		if round%2 == 0 {
			slices.Reverse(order)
		}
		for _, form := range order {
			took, wal := measure(round, form)
			times[form], wals[form] = append(times[form], took), append(wals[form], wal)
		}
	}
	middle := func(all []float64) float64 {
		all = slices.Sorted(slices.Values(all))
		return (all[(len(all)-1)/2] + all[len(all)/2]) / 2
	}
	for _, form := range []string{"wide", "further"} {
		var slower, more []float64
		for i := range times[form] {
			slower, more = append(slower, 100*(times[form][i]/times["today"][i]-1)), append(more, 100*(wals[form][i]/wals["today"][i]-1))
		}
		t.Logf("PAIRS %s against today: time %+.2f%% at the middle, from %+.2f to %+.2f; WAL %+.2f%% at the middle", form, middle(slower), slices.Min(slower), slices.Max(slower), middle(more))
	}
	today := times["today"]
	t.Logf("PAIRS today: %.1f us at the middle, scatter from %+.2f%% to %+.2f%%", middle(today), 100*(slices.Min(today)/middle(today)-1), 100*(slices.Max(today)/middle(today)-1))

	exec("build", `create index if not exists ci_check_runs_other_apps `+compared["ci_check_runs_other_apps"])
	exec("vacuum", `vacuum (analyze) ci_check_runs`)
	step := &RepairStep{Pool: pool}
	var asked []float64
	for range 21 {
		var pairs []appIn
		for repo := range 40 {
			for _, app := range []int64{9001, 9002, 9003} {
				pairs = append(pairs, appIn{fmt.Sprintf("octo-org/repo-%d", repo), app})
			}
		}
		w, began := &silentWork{}, time.Now()
		if err := step.askReported(ctx, w, pairs); err != nil {
			t.Fatal(err)
		}
		asked = append(asked, time.Since(began).Seconds()*1000)
		never := 0
		for _, p := range pairs {
			if reported, _ := w.reported.Load(p); reported == false {
				never++
			}
		}
		if never != 80 {
			t.Fatalf("%d of 120 pairs never reported, want 80", never)
		}
	}
	t.Logf("APPS 120 pairs of a repository and an App: %.2f ms at the middle, %.2f at most", middle(asked), slices.Max(asked))
}
