package legionfacts

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// legionProjectsMainQuery is main's legionProjects statement at 6fe28d84be, frozen verbatim as
// the oracle for legionProjectsQuery's answers and the control the plan check must reject.
const legionProjectsMainQuery = `
		select project.key,
		       mark.project_key is null,
		       mark.computed_build is not distinct from $1,
		       coalesce(mark.computed_at < $2, false),
		       coalesce(mark.computed_rows > 0, false)
		           and not exists (select 1 from issue_facts where project_key = project.key),
		       coalesce(mark.computed_build, ''),
		       coalesce(mark.computed_at <= $3, false),
		       coalesce(mark.computed_at <= $4, false)
		from projects project
		left join issue_facts_computed mark on mark.project_key = project.key
		where exists (select 1 from legion_settings where project = project.key)
		   or exists (select 1 from legion_observations where project = project.key)
		   or exists (select 1 from issue_facts where project_key = project.key)
	`

// legionProjectRow holds all eight columns legionProjectsQuery and legionProjectsMainQuery return
// for one project.
type legionProjectRow struct {
	key        string
	unrecorded bool
	ours       bool
	before     bool
	emptied    bool
	recorded   string
	aged       bool
	rolledOver bool
}

func readLegionProjectsRows(t *testing.T, ctx context.Context, pool *store.Pool, query, build string, started, agedCutoff, rollAt time.Time) []legionProjectRow {
	t.Helper()
	rows, err := pool.Query(ctx, query, build, started, agedCutoff, rollAt)
	if err != nil {
		t.Fatalf("query legion projects: %v", err)
	}
	defer rows.Close()
	var result []legionProjectRow
	for rows.Next() {
		var row legionProjectRow
		if err := rows.Scan(&row.key, &row.unrecorded, &row.ours, &row.before, &row.emptied, &row.recorded, &row.aged, &row.rolledOver); err != nil {
			t.Fatalf("scan legion project row: %v", err)
		}
		result = append(result, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate legion project rows: %v", err)
	}
	slices.SortFunc(result, func(a, b legionProjectRow) int { return cmp.Compare(a.key, b.key) })
	return result
}

func rowKeys(rows []legionProjectRow) []string {
	keys := make([]string, len(rows))
	for i, row := range rows {
		keys[i] = row.key
	}
	return keys
}

// TestLegionProjectsQueryMatchesMain holds legionProjectsQuery to returning the exact same rows
// and all eight column values as main's statement at 6fe28d84be across empty tables and every
// combination of membership in legion_settings, legion_observations and issue_facts (none, each
// one, each pair, all three), and across issue_facts_computed marks (absent, emptied with
// computed_rows > 0 and no stored rows, stored rows present, computed_rows = 0), computed_build
// values (matching $1, other, NULL) and computed_at timestamps on both sides of $2, $3 and $4.
func TestLegionProjectsQueryMatchesMain(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := factsDatabase(t)

	const (
		build      = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		otherBuild = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	)
	agedCutoff := time.Date(2026, 11, 13, 10, 0, 0, 0, time.UTC) // $3
	started := time.Date(2026, 11, 13, 12, 0, 0, 0, time.UTC)    // $2
	rollAt := time.Date(2026, 11, 13, 14, 0, 0, 0, time.UTC)     // $4

	emptyGot := readLegionProjectsRows(t, ctx, pool, legionProjectsQuery, build, started, agedCutoff, rollAt)
	emptyWant := readLegionProjectsRows(t, ctx, pool, legionProjectsMainQuery, build, started, agedCutoff, rollAt)
	if len(emptyGot) != 0 || len(emptyWant) != 0 {
		t.Fatalf("on empty tables, got %v and main answered %v; want both empty", emptyGot, emptyWant)
	}

	allProjects := []string{
		"NONE",
		"NONEMARK",
		"SETNOMARK",
		"SETEMPTIED",
		"SETZERO",
		"OBSNOMARK",
		"OBSEMPTIED",
		"FACTSONLY",
		"FACTSNULL",
		"ALLTHREE",
		"SETOBS",
		"SETFACTS",
		"OBSFACTS",
	}
	if _, err := pool.Exec(ctx, `
		insert into projects (key, name, default_assignee)
		select key, key, 'alice' from unnest($1::text[]) as key
	`, allProjects); err != nil {
		t.Fatalf("seed projects: %v", err)
	}

	if _, err := pool.Exec(ctx, `
		insert into legion_settings (project, state_url, created_by)
		select project, 'https://example.test/' || project, '{"kind":"user","id":"alice"}'::jsonb
		from unnest(array['SETNOMARK', 'SETEMPTIED', 'SETZERO', 'ALLTHREE', 'SETOBS', 'SETFACTS']) as project
	`); err != nil {
		t.Fatalf("seed legion_settings: %v", err)
	}

	// legion_observations rows (several per project so limit 1 is exercised).
	if _, err := pool.Exec(ctx, `
		insert into legion_observations (project, issue_key, field, value, observed_at)
		select project, project || '-' || n, 'status', '"working"'::jsonb,
		       $1::timestamptz - make_interval(mins => n)
		from unnest(array['OBSNOMARK', 'OBSEMPTIED', 'ALLTHREE', 'SETOBS', 'OBSFACTS']) as project,
		     generate_series(1, 3) as n
	`, started); err != nil {
		t.Fatalf("seed legion_observations: %v", err)
	}

	// issue_facts rows (several per project so limit 1 is exercised).
	if _, err := pool.Exec(ctx, `
		insert into issue_facts (project_key, issue_key, opened_at)
		select project, project || '-' || n, $1::timestamptz - make_interval(hours => n)
		from unnest(array['FACTSONLY', 'FACTSNULL', 'ALLTHREE', 'SETFACTS', 'OBSFACTS']) as project,
		     generate_series(1, 3) as n
	`, started); err != nil {
		t.Fatalf("seed issue_facts: %v", err)
	}

	// issue_facts_computed marks on both sides of $2 (12:00), $3 (10:00) and $4 (14:00), with
	// computed_rows > 0 (both emptied and non-emptied), computed_rows = 0, and computed_build
	// equal to $1, another build and NULL.
	type markSeed struct {
		project string
		at      time.Time
		rows    int
		build   *string
	}
	marks := []markSeed{
		// In none of the three tables, even with a mark: must remain absent.
		{project: "NONEMARK", at: agedCutoff.Add(-time.Hour), rows: 5, build: new(build)},
		// Settings-only, emptied (computed_rows > 0, no issue_facts), before $3/$2/$4, our build.
		{project: "SETEMPTIED", at: agedCutoff.Add(-time.Hour), rows: 10, build: new(build)},
		// Settings-only, computed_rows = 0 (not emptied), between $3 and $2, other build.
		{project: "SETZERO", at: agedCutoff.Add(time.Hour), rows: 0, build: new(otherBuild)},
		// Observations-only, emptied, equal to $2 (not < $2, > $3, <= $4), our build.
		{project: "OBSEMPTIED", at: started, rows: 3, build: new(build)},
		// Facts-only, stored rows present (not emptied), after $4, our build.
		{project: "FACTSONLY", at: rollAt.Add(time.Hour), rows: 7, build: new(build)},
		// Facts-only, NULL computed_build, equal to $3 (<= $3, < $2, <= $4).
		{project: "FACTSNULL", at: agedCutoff, rows: 1, build: nil},
		// All three tables, stored rows present (not emptied), equal to $4, other build.
		{project: "ALLTHREE", at: rollAt, rows: 4, build: new(otherBuild)},
		// Settings + observations without facts (emptied), between $2 and $4, our build.
		{project: "SETOBS", at: started.Add(time.Hour), rows: 2, build: new(build)},
		// Settings + facts, stored rows present (not emptied), before $3/$2/$4, our build.
		{project: "SETFACTS", at: agedCutoff.Add(-2 * time.Hour), rows: 6, build: new(build)},
		// Observations + facts, stored rows present (not emptied), between $2 and $4, other build.
		{project: "OBSFACTS", at: rollAt.Add(-30 * time.Minute), rows: 8, build: new(otherBuild)},
	}
	for _, m := range marks {
		if _, err := pool.Exec(ctx, `
			insert into issue_facts_computed (project_key, computed_at, computed_rows, computed_build)
			values ($1, $2, $3, $4)
		`, m.project, m.at, m.rows, m.build); err != nil {
			t.Fatalf("seed mark for %s: %v", m.project, err)
		}
	}

	got := readLegionProjectsRows(t, ctx, pool, legionProjectsQuery, build, started, agedCutoff, rollAt)
	want := readLegionProjectsRows(t, ctx, pool, legionProjectsMainQuery, build, started, agedCutoff, rollAt)

	wantKeys := []string{
		"ALLTHREE",
		"FACTSNULL",
		"FACTSONLY",
		"OBSEMPTIED",
		"OBSFACTS",
		"OBSNOMARK",
		"SETEMPTIED",
		"SETFACTS",
		"SETNOMARK",
		"SETOBS",
		"SETZERO",
	}
	if gotKeys := rowKeys(got); !slices.Equal(gotKeys, wantKeys) {
		t.Fatalf("legionProjectsQuery returned keys %v, want %v", gotKeys, wantKeys)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("legionProjectsQuery differs from main's statement:\ngot:  %+v\nwant: %+v", got, want)
	}

	// Confirm the emptied column actually exercised both true and false branches.
	byKey := map[string]legionProjectRow{}
	for _, row := range got {
		byKey[row.key] = row
	}
	for _, key := range []string{"SETEMPTIED", "OBSEMPTIED", "SETOBS"} {
		if !byKey[key].emptied {
			t.Errorf("%s has emptied=false, want true", key)
		}
	}
	for _, key := range []string{"FACTSONLY", "ALLTHREE", "SETZERO", "SETNOMARK", "SETFACTS", "OBSFACTS"} {
		if byKey[key].emptied {
			t.Errorf("%s has emptied=true, want false", key)
		}
	}
}

// TestLegionProjectsQueryReadsEveryGrowingTableThroughAnIndex pins legionProjectsQuery's plan on
// an analyzed fixture where most projects hold no Legion rows (60 projects, 200,000 observations
// over 3 of them, 20,000 issue_facts over 2 of them, 3 legion_settings rows, and a cursor that
// follows the bus with a store for each of the 2 projects with rows and no setting, so the daemon
// probe reads legion_event_cursors rows), under both the custom plan with its values and the
// generic plan pgx's cached statement settles on, each with the planner's own settings. Every scan
// of legion_observations and issue_facts must read through an index keyed on its project column,
// each of the four probed tables (the daemon probe's legion_settings and legion_event_cursors
// among them) must be scanned at most once per project, and main's statement at 6fe28d84be must
// fail the same check.
func TestLegionProjectsQueryReadsEveryGrowingTableThroughAnIndex(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := factsDatabase(t)

	const (
		projectCount = 60
		build        = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	)
	now := time.Date(2026, 11, 13, 12, 0, 0, 0, time.UTC)
	started := now.Add(-time.Hour)
	agedCutoff := now.Add(-2 * time.Hour)
	rollAt := now.Add(-30 * time.Minute)

	if _, err := pool.Exec(ctx, `
		insert into projects (key, name, default_assignee)
		select 'P' || lpad(n::text, 2, '0'), 'Project ' || lpad(n::text, 2, '0'), 'alice'
		from generate_series(1, $1) as n
	`, projectCount); err != nil {
		t.Fatalf("seed projects: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		insert into legion_settings (project, state_url, created_by)
		select project, 'https://example.test/' || project, '{"kind":"user","id":"alice"}'::jsonb
		from unnest(array['P01', 'P02', 'P03']) as project
	`); err != nil {
		t.Fatalf("seed legion_settings: %v", err)
	}
	// 200,000 observations spread over 3 of the 60 projects (100 distinct issues per project so the
	// legion_observations_current trigger maintains 300 current rows while history holds 200,000).
	if _, err := pool.Exec(ctx, `
		insert into legion_observations (project, issue_key, field, value, observed_at)
		select project, project || '-' || (1 + (n % 100)), 'status', '"working"'::jsonb,
		       $1::timestamptz - make_interval(secs => n)
		from generate_series(1, 200000) as n,
		     lateral (select (array['P02', 'P03', 'P04'])[1 + (n % 3)] as project) p
	`, now); err != nil {
		t.Fatalf("seed legion_observations: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		insert into issue_facts (project_key, issue_key, opened_at)
		select project, project || '-' || n, $1::timestamptz - make_interval(mins => n)
		from unnest(array['P04', 'P05']) as project,
		     generate_series(1, 10000) as n
	`, now); err != nil {
		t.Fatalf("seed issue_facts: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		insert into issue_facts_computed (project_key, computed_at, computed_rows, computed_build)
		select project, $1, 10000, $2
		from unnest(array['P01', 'P02', 'P03', 'P04', 'P05']) as project
	`, now, build); err != nil {
		t.Fatalf("seed issue_facts_computed: %v", err)
	}
	// P04 and P05, which hold rows and no setting, are recorded from a snapshot: the daemon probe
	// reads their cursors, and the answer stays main's, since each is a member by its rows already.
	if _, err := pool.Exec(ctx, `
		insert into legion_event_cursors (project, state_url, state_id)
		select project, $1, 'store-' || project
		from unnest(array['P04', 'P05']) as project
	`, legion.BusIdentity); err != nil {
		t.Fatalf("seed legion_event_cursors: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		analyze projects;
		analyze issue_facts_computed;
		analyze legion_settings;
		analyze legion_event_cursors;
		analyze legion_observations;
		analyze issue_facts;
	`); err != nil {
		t.Fatalf("analyze: %v", err)
	}

	got := readLegionProjectsRows(t, ctx, pool, legionProjectsQuery, build, started, agedCutoff, rollAt)
	want := readLegionProjectsRows(t, ctx, pool, legionProjectsMainQuery, build, started, agedCutoff, rollAt)
	if gotKeys, wantKeys := rowKeys(got), []string{"P01", "P02", "P03", "P04", "P05"}; !slices.Equal(gotKeys, wantKeys) {
		t.Fatalf("legionProjectsQuery answered %v, want %v", gotKeys, wantKeys)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("legionProjectsQuery differs from main on the plan fixture:\ngot:  %+v\nwant: %+v", got, want)
	}

	parameters, literals := benchtime.PreparedArguments(t, "legionProjectsQuery", build, started, agedCutoff, rollAt)

	connection, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for the generic plans: %v", err)
	}
	defer connection.Release()

	newValued := explaintest.AnalyzedPlanUnder(t, ctx, pool, legionProjectsQuery, nil, build, started, agedCutoff, rollAt)
	newGeneric := explaintest.AnalyzedGenericPlan(t, ctx, connection, "legion_projects_new", legionProjectsQuery, parameters, literals)
	mainValued := explaintest.AnalyzedPlanUnder(t, ctx, pool, legionProjectsMainQuery, nil, build, started, agedCutoff, rollAt)
	mainGeneric := explaintest.AnalyzedGenericPlan(t, ctx, connection, "legion_projects_main", legionProjectsMainQuery, parameters, literals)

	explaintest.LogPlan(t, "new (with values)", newValued)
	explaintest.LogPlan(t, "new (generic plan)", newGeneric)
	explaintest.LogPlan(t, "main at 6fe28d84be (with values)", mainValued)
	explaintest.LogPlan(t, "main at 6fe28d84be (generic plan)", mainGeneric)

	keys := explaintest.NewIndexKeys(pool)
	tables := indexTables(t, ctx, pool)

	requireLegionProjectsPlanBounded(t, keys, tables, newValued, "legionProjectsQuery with values", projectCount)
	requireLegionProjectsPlanBounded(t, keys, tables, newGeneric, "legionProjectsQuery under the generic plan", projectCount)

	explaintest.RequireControlFails(t, "main's statement at 6fe28d84be with values", "the control",
		"sequential scans of legion_observations or issue_facts from indexed per-project probes", mainValued,
		func(tb testing.TB) {
			requireLegionProjectsPlanBounded(tb, keys, tables, mainValued, "main's statement at 6fe28d84be with values", projectCount)
		})
	explaintest.RequireControlFails(t, "main's statement at 6fe28d84be under the generic plan", "the control",
		"sequential scans of legion_observations or issue_facts from indexed per-project probes", mainGeneric,
		func(tb testing.TB) {
			requireLegionProjectsPlanBounded(tb, keys, tables, mainGeneric, "main's statement at 6fe28d84be under the generic plan", projectCount)
		})
}

// indexTables is every index of the database's public schema, with the table it is on.
func indexTables(t *testing.T, ctx context.Context, pool *store.Pool) map[string]string {
	t.Helper()
	rows, err := pool.Query(ctx, `select indexname, tablename from pg_indexes where schemaname = 'public'`)
	if err != nil {
		t.Fatalf("read the indexes: %v", err)
	}
	defer rows.Close()
	tables := map[string]string{}
	for rows.Next() {
		var index, table string
		if err := rows.Scan(&index, &table); err != nil {
			t.Fatalf("read an index: %v", err)
		}
		tables[index] = table
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the indexes: %v", err)
	}
	return tables
}

// requireLegionProjectsPlanBounded holds plan to reading every growing table through an index
// keyed on its project column and scanning each probed table at most once per project. tables is
// each index of the database with the table it is on (indexTables), which names the relation a
// Bitmap Index Scan reads, since that scan names its index alone. Every failure is reported
// through t.Errorf so explaintest.RequireControlFails can run this same check against main's
// statement.
func requireLegionProjectsPlanBounded(t testing.TB, keys *explaintest.IndexKeys, tables map[string]string, plan json.RawMessage, subject string, projectCount int) {
	t.Helper()

	for _, relation := range []string{"legion_observations", "issue_facts"} {
		if explaintest.SeqScansRelation(t, plan, relation) {
			t.Errorf("%s sequentially scans %s:\n%s", subject, relation, explaintest.Outline(t, plan))
		}
	}

	// projects and issue_facts_computed hold at most one row per project and the statement answers
	// every project, so whole-table sequential scans of those two are expected. legion_settings
	// and legion_event_cursors hold at most one row per project (growing with projects, not with
	// Dispatch's data), so under the planner's own settings a sequential scan of their single page
	// is also allowed; every other scan must carry an index condition.
	allowedUnkeyed := map[string]bool{
		"Seq Scan on projects":             true,
		"Seq Scan on issue_facts_computed": true,
		"Seq Scan on legion_settings":      true,
		"Seq Scan on legion_event_cursors": true,
	}
	for _, scan := range explaintest.ScansWithoutIndexCond(t, plan) {
		if !allowedUnkeyed[scan] {
			t.Errorf("%s reads %s with no index condition:\n%s", subject, scan, explaintest.Outline(t, plan))
		}
	}

	projectColumn := map[string]string{
		"legion_observations":  "project",
		"issue_facts":          "project_key",
		"legion_settings":      "project",
		"legion_event_cursors": "project",
	}
	seenIndex := map[string]bool{}
	for _, scan := range explaintest.IndexScans(t, plan) {
		relation := cmp.Or(scan.Relation, tables[scan.Index])
		wantCol, tracked := projectColumn[relation]
		if !tracked {
			continue
		}
		seenIndex[relation] = true
		if scan.Cond == "" {
			t.Errorf("%s reads %s on %s with no index condition:\n%s", subject, scan, relation, explaintest.Outline(t, plan))
			continue
		}
		firstKey := keys.FirstKey(t, scan.Index)
		if firstKey != wantCol || !explaintest.CondNamesFirstKey(scan.Cond, firstKey) {
			t.Errorf("%s reads %s on %q (index first key %q); want an index condition on %q:\n%s",
				subject, scan, scan.Cond, firstKey, wantCol, explaintest.Outline(t, plan))
		}
	}
	for _, relation := range []string{"legion_observations", "issue_facts"} {
		if !seenIndex[relation] {
			t.Errorf("%s has no index scan of %s:\n%s", subject, relation, explaintest.Outline(t, plan))
		}
	}

	// Each of the four probed tables must be scanned at most once per project, and answer at most
	// one row per project (keeping the lateral from being pulled up and probing issue_facts twice).
	loopsByRelation := map[string]float64{}
	rowsByRelation := map[string]float64{}
	for _, scan := range explaintest.Scans(t, plan) {
		if _, tracked := projectColumn[scan.Relation]; !tracked {
			continue
		}
		loopsByRelation[scan.Relation] += scan.Loops
		rowsByRelation[scan.Relation] += scan.Loops * scan.Rows
	}
	for _, relation := range []string{"legion_observations", "issue_facts", "legion_settings", "legion_event_cursors"} {
		if loops := loopsByRelation[relation]; loops > float64(projectCount) {
			t.Errorf("%s scans %s %.0f times across %d projects (want <= %d):\n%s",
				subject, relation, loops, projectCount, projectCount, explaintest.Outline(t, plan))
		}
		if rows := rowsByRelation[relation]; rows > float64(projectCount) {
			t.Errorf("%s reads %.0f rows from %s across %d projects (want <= %d):\n%s",
				subject, rows, relation, projectCount, projectCount, explaintest.Outline(t, plan))
		}
	}
}
