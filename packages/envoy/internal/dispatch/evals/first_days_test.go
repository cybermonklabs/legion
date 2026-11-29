package evals

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// first_days_test.go holds the stored first days (eval_days_firsts, migration 20261129025714) to
// the rows they stand for: each key's earliest day of its rows of all its project's repositories
// (repo the empty string), after every kind of write of the day rows, and FirstDaysIn's answer,
// read from them, to the answer the probe of eval_days it replaced gives (dispatch://INFRA-2918,
// T33).

// storedFirstDays is every row of eval_days_firsts, by its key, its day beside it.
func storedFirstDays(t *testing.T, pool *store.Pool) map[string]string {
	t.Helper()
	return firstDayLines(t, pool, `select project_key, eval_id, writer, deploy_repo, series, day from eval_days_firsts`)
}

// earliestDayRows is, for each key of eval_days less repo and day, the earliest day of its rows of
// all its project's repositories: what eval_days_firsts states.
func earliestDayRows(t *testing.T, pool *store.Pool) map[string]string {
	t.Helper()
	return firstDayLines(t, pool, `
		select project_key, eval_id, writer, deploy_repo, series, min(day) from eval_days where repo = ''
		group by project_key, eval_id, writer, deploy_repo, series`)
}

func firstDayLines(t *testing.T, pool *store.Pool, query string) map[string]string {
	t.Helper()
	rows, err := pool.Query(t.Context(), query)
	if err != nil {
		t.Fatalf("read the first days: %v", err)
	}
	lines := map[string]string{}
	var project, evalID, writer, deployRepo, series string
	var day time.Time
	if _, err := pgx.ForEachRow(rows, []any{&project, &evalID, &writer, &deployRepo, &series, &day}, func() error {
		lines[strings.Join([]string{project, evalID, writer, deployRepo, series}, " ")] = day.Format(time.DateOnly)
		return nil
	}); err != nil {
		t.Fatalf("read the first days: %v", err)
	}
	return lines
}

// probedFirstDaysIn is FirstDaysIn's read of the day rows as it stood before eval_days_firsts: one
// probe of eval_days' primary key for each series of each eval of entries (eval_series_current),
// each key its project reads (eval_project_owners) and each deploy repository its read reads.
func probedFirstDaysIn(ctx context.Context, q delivery.Querier, entries []Entry, deployRepos *DeployRepos) (map[string]map[string]time.Time, error) {
	firsts := map[string]map[string]time.Time{}
	var projects, evalIDs, writers, repos []string
	for _, entry := range entries {
		if isFailureMeasure(entry.Definition) {
			continue
		}
		for _, repo := range DeployRepoOf(entry.Definition, deployRepos) {
			projects, evalIDs = append(projects, entry.Definition.ProjectKey), append(evalIDs, entry.Definition.EvalID)
			writers, repos = append(writers, entry.Definition.writer()), append(repos, repo)
		}
	}
	rows, err := q.Query(ctx, `
		select given.eval_id, s.series, min(first.day)
		from unnest($1::text[], $2::text[], $3::text[], $4::text[]) as given(project_key, eval_id, writer, deploy_repo)
		cross join lateral (select series from eval_series_current s where s.eval_id = given.eval_id) s
		join eval_project_owners o on o.project_key = given.project_key
		cross join lateral (
			select d.day from eval_days d
			where d.project_key = o.owner and d.eval_id = `+evalIDAs("o.owner", "given.eval_id", "given.project_key")+`
			  and d.writer = given.writer and d.deploy_repo = given.deploy_repo and d.series = s.series and d.repo = ''
			order by d.day
			limit 1
		) first
		group by given.eval_id, s.series
	`, projects, evalIDs, writers, repos)
	if err != nil {
		return nil, err
	}
	var evalID, series string
	var day time.Time
	if _, err := pgx.ForEachRow(rows, []any{&evalID, &series, &day}, func() error {
		if firsts[evalID] == nil {
			firsts[evalID] = map[string]time.Time{}
		}
		firsts[evalID][series] = day.UTC()
		return nil
	}); err != nil {
		return nil, err
	}
	return firsts, nil
}

// expectFirstDays fails the test where eval_days_firsts holds another row than the earliest day of
// each key's rows of all repositories (earliestDayRows), or where FirstDaysIn answers, for every project's
// evals but the failure measures, whose first day is their project's setting, and
// legion-phase-time, whose bars of a role take their cut's no-role bar's first day after the read
// (stepBarFirstDays), another first day than the probe of the day rows (probedFirstDaysIn). It
// answers the stored rows.
func expectFirstDays(t *testing.T, r *refresherRig, what string) map[string]string {
	t.Helper()
	ctx, pool := t.Context(), r.database.Pool
	stored, earliest := storedFirstDays(t, pool), earliestDayRows(t, pool)
	if !maps.Equal(stored, earliest) {
		var differ []string
		for key := range earliest {
			if stored[key] != earliest[key] {
				differ = append(differ, fmt.Sprintf("%s: stored %q, rows %s", key, stored[key], earliest[key]))
			}
		}
		for key := range stored {
			if _, held := earliest[key]; !held {
				differ = append(differ, fmt.Sprintf("%s: stored %s, no row", key, stored[key]))
			}
		}
		slices.Sort(differ)
		t.Fatalf("%s: eval_days_firsts holds %d keys, the rows %d; they differ at:\n  %s", what, len(stored), len(earliest), strings.Join(differ, "\n  "))
	}
	projects, err := ProjectsIn(ctx, pool)
	if err != nil {
		t.Fatalf("%s: read the projects: %v", what, err)
	}
	page, err := r.registry.Current(ctx, projects, "", 200*len(projects), 0)
	if err != nil {
		t.Fatalf("%s: read the evals: %v", what, err)
	}
	entries := slices.DeleteFunc(page.Items, func(entry Entry) bool {
		return isFailureMeasure(entry.Definition) || entry.Definition.Slug == SlugLegionPhaseTime
	})
	deployRepos, err := DeployReposIn(ctx, pool)
	if err != nil {
		t.Fatalf("%s: read the deploy repositories: %v", what, err)
	}
	read, err := FirstDaysIn(ctx, pool, entries, deployRepos)
	if err != nil {
		t.Fatalf("%s: read the first days: %v", what, err)
	}
	probed, err := probedFirstDaysIn(ctx, pool, entries, deployRepos)
	if err != nil {
		t.Fatalf("%s: probe the first days: %v", what, err)
	}
	if !maps.EqualFunc(read, probed, func(a, b map[string]time.Time) bool { return maps.EqualFunc(a, b, time.Time.Equal) }) {
		t.Fatalf("%s: FirstDaysIn answers %v, the probe of the day rows %v", what, read, probed)
	}
	series := 0
	for _, days := range read {
		series += len(days)
	}
	t.Logf("%s: %d stored first days equal the rows'; FirstDaysIn answers the probe's first days of %d series of %d evals", what, len(stored), series, len(entries))
	return stored
}

// TestTheStoredFirstDaysAreTheEarliestRowsAfterAWriteADeleteARebuildAndARename: eval_days_firsts
// holds each key's earliest day of its rows of all repositories, and FirstDaysIn, which reads it, answers
// what the probe of the day rows it replaced answers (expectFirstDays), over the settled delivery
// history and after each kind of statement that moves a first day: a write of a row earlier than a
// series' first day and of a series no row held, and of a repository's row, which moves none; a
// delete of a series' first rows and of every row of another; a release's rebuild, whose flip writes
// the deleted rows back and deletes a row its input does not build; and the boot's rename pass,
// which moves the rows of the deploy repository and of its owner keys to the new name. Red before
// eval_days_firsts: there is no such table to read.
func TestTheStoredFirstDaysAreTheEarliestRowsAfterAWriteADeleteARebuildAndARename(t *testing.T) {
	t.Parallel()
	r, deliveries := newSettingsRig(t, walkBatch)
	ctx, pool := t.Context(), r.database.Pool
	walked := expectFirstDays(t, r, "the settled walk")

	// Two keys of the computation's rows that hold rows of three days or more, in the byte order of
	// their keys: the first has its first rows deleted, the second a row written before its first.
	type dayKey struct {
		project, evalID, deployRepo, series string
		first                               time.Time
	}
	rows, err := pool.Query(ctx, `
		select project_key, eval_id, deploy_repo, series, min(day) from eval_days where writer = 'computation' and repo = ''
		group by project_key, eval_id, deploy_repo, series having count(distinct day) >= 3
		order by project_key collate "C", eval_id collate "C", deploy_repo collate "C", series collate "C" limit 2`)
	if err != nil {
		t.Fatalf("read two keys of the walked rows: %v", err)
	}
	keys, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (dayKey, error) {
		var key dayKey
		return key, row.Scan(&key.project, &key.evalID, &key.deployRepo, &key.series, &key.first)
	})
	if err != nil || len(keys) != 2 {
		t.Fatalf("read two keys of the walked rows: %v, %v; want two", keys, err)
	}
	cut, lowered := keys[0], keys[1]
	keyOf := func(key dayKey, series string) string {
		return strings.Join([]string{key.project, key.evalID, writerComputation, key.deployRepo, series}, " ")
	}

	r.exec(t, "write rows before and beside a first day", `
		insert into eval_days (project_key, eval_id, writer, deploy_repo, series, repo, day, listed, n, built_by) values
			($1, $2, 'computation', $3, $4, '', $5::date - 3, true, 0, 'test'),
			($1, $2, 'computation', $3, 'unbuilt', '', $5::date + 1, true, 1, 'test'),
			($1, $2, 'computation', $3, $4, 'acme/elsewhere', $5::date - 9, true, 1, 'test')
	`, lowered.project, lowered.evalID, lowered.deployRepo, lowered.series, lowered.first)
	written := expectFirstDays(t, r, "a write")
	if want := lowered.first.AddDate(0, 0, -3).Format(time.DateOnly); written[keyOf(lowered, lowered.series)] != want {
		t.Fatalf("after the write the first day of %s is %q, want %s", keyOf(lowered, lowered.series), written[keyOf(lowered, lowered.series)], want)
	}
	if want := lowered.first.AddDate(0, 0, 1).Format(time.DateOnly); written[keyOf(lowered, "unbuilt")] != want {
		t.Fatalf("after the write the first day of %s is %q, want %s", keyOf(lowered, "unbuilt"), written[keyOf(lowered, "unbuilt")], want)
	}

	r.exec(t, "delete the first rows of one series and every row of another", `
		delete from eval_days where writer = 'computation' and repo = ''
			and (project_key = $1 and eval_id = $2 and deploy_repo = $3 and series = $4 and day <= $5::date + 1
			  or project_key = $6 and eval_id = $7 and deploy_repo = $8 and series = 'unbuilt')
	`, cut.project, cut.evalID, cut.deployRepo, cut.series, cut.first, lowered.project, lowered.evalID, lowered.deployRepo)
	deleted := expectFirstDays(t, r, "a delete")
	if got, after := deleted[keyOf(cut, cut.series)], cut.first.AddDate(0, 0, 1).Format(time.DateOnly); got <= after {
		t.Fatalf("after the delete the first day of %s is %q, want a day after %s", keyOf(cut, cut.series), got, after)
	}
	if day, held := deleted[keyOf(lowered, "unbuilt")]; held {
		t.Fatalf("after the delete of every row of %s eval_days_firsts still holds its first day %s", keyOf(lowered, "unbuilt"), day)
	}

	r.exec(t, "write a row of a series the input does not build", `
		insert into eval_days (project_key, eval_id, writer, deploy_repo, series, repo, day, listed, n, built_by)
		values ($1, $2, 'computation', $3, 'unbuilt', '', $4::date + 1, true, 1, 'test')
	`, lowered.project, lowered.evalID, lowered.deployRepo, lowered.first)
	r.release("release-build")
	r.settle(t)
	rebuilt := expectFirstDays(t, r, "a release's rebuild")
	if got, want := rebuilt[keyOf(cut, cut.series)], walked[keyOf(cut, cut.series)]; got != want {
		t.Errorf("after the rebuild the first day of %s is %q, want the walk's %s, which the rebuild writes back", keyOf(cut, cut.series), got, want)
	}
	if day, held := rebuilt[keyOf(lowered, "unbuilt")]; held {
		t.Errorf("after the rebuild eval_days_firsts holds %s's first day %s, a row the rebuild deletes", keyOf(lowered, "unbuilt"), day)
	}

	renamed := deliveries.DeployRepo + "-renamed"
	r.exec(t, "declare the rename of "+deliveries.DeployRepo, `insert into repo_projects (repo, project, created_by, renamed_to)
		values ($1, $2, '{"kind":"user","id":"alice"}', $3)`, deliveries.DeployRepo, deliveries.Project, renamed)
	pairs, err := store.ReadRepoRenames(ctx, pool)
	if err != nil {
		t.Fatalf("read the rename pairs: %v", err)
	}
	if pass := store.RewriteRenamedRepositories(ctx, pool, pairs); pass.Err() != nil || pass.Failures != 0 || pass.Rows == 0 {
		t.Fatalf("the boot's rename pass = %+v (%v), want rows written and no failure", pass, pass.Err())
	}
	moved := expectFirstDays(t, r, "the rename pass")
	var old, now int
	for key := range moved {
		if strings.Contains(key, deliveries.DeployRepo+" ") || strings.Contains(key, ":"+deliveries.DeployRepo+"|") {
			old++
		}
		if strings.Contains(key, renamed) {
			now++
		}
	}
	if old != 0 || now == 0 {
		t.Errorf("after the rename pass eval_days_firsts holds %d keys of the old name and %d of the new one, want none and some", old, now)
	}
}

// TestADeleteOfAFirstDayRowWaitsForAnInsertThatReliesOnTheStoredDay: a statement that deletes a
// key's first-day row reads the rows left only once every transaction that inserted a row of the
// key on the stored day's word has committed, so the day it stores holds that row. A transaction
// inserts a row of the key on the day after its first, which leaves the stored day as it is, and
// stays open; another deletes the first-day row and waits for it, on the stored row's lock; once
// the insert commits, the delete stores the inserted row's day, the earliest left. Red where the
// insert takes no lock of the stored row: the delete then stores the earliest of the rows committed
// before it, a day after the inserted row's.
func TestADeleteOfAFirstDayRowWaitsForAnInsertThatReliesOnTheStoredDay(t *testing.T) {
	t.Parallel()
	r := newRefresherRig(t)
	ctx, pool := t.Context(), r.database.Pool
	evalID := EvalID(r.project, "firsts")
	r.exec(t, "write a series' rows", `
		insert into eval_days (project_key, eval_id, writer, series, repo, day, listed, n, built_by)
		select $1, $2, 'readings', 'value', '', day::date, true, 1, 'test'
		from generate_series('2026-11-01'::date, '2026-11-05'::date, interval '1 day') as day
		where day <> '2026-11-02'
	`, r.project, evalID)
	expectFirstDays(t, r, "the rows written")

	inserter, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the insert: %v", err)
	}
	defer inserter.Rollback(ctx)
	if _, err := inserter.Exec(ctx, `
		insert into eval_days (project_key, eval_id, writer, series, repo, day, listed, n, built_by)
		values ($1, $2, 'readings', 'value', '', '2026-11-02', true, 1, 'test')
	`, r.project, evalID); err != nil {
		t.Fatalf("insert the row of the day after the first: %v", err)
	}
	insertPID := inserter.Conn().PgConn().PID()

	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire the delete's connection: %v", err)
	}
	deletePID := conn.Conn().PgConn().PID()
	deleted := make(chan error, 1)
	go func() {
		_, err := conn.Exec(ctx, `delete from eval_days where project_key = $1 and eval_id = $2 and day = '2026-11-01'`, r.project, evalID)
		conn.Release()
		deleted <- err
	}()
	testwait.Until(t, "the delete to wait for the insert's lock of the stored first day", func() (bool, bool) {
		select {
		case err := <-deleted:
			t.Fatalf("the delete of the first-day row ended (%v) beside the open insert, want it to wait for the insert", err)
		default:
		}
		var waits bool
		if err := pool.QueryRow(ctx, `select $2 = any(pg_blocking_pids($1))`, deletePID, insertPID).Scan(&waits); err != nil {
			t.Fatalf("read the delete's waits: %v", err)
		}
		return waits, waits
	})
	if err := inserter.Commit(ctx); err != nil {
		t.Fatalf("commit the insert: %v", err)
	}
	if err := testwait.Receive(t, "the delete of the first-day row", deleted); err != nil {
		t.Fatalf("delete the first-day row: %v", err)
	}
	stored := expectFirstDays(t, r, "the delete after the insert")
	if got := stored[strings.Join([]string{r.project, evalID, writerReadings, "", "value"}, " ")]; got != "2026-11-02" {
		t.Errorf("the stored first day is %q, want 2026-11-02, the inserted row's", got)
	}
}
