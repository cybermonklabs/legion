package onesource_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/loadtest/onesource"
)

func TestEachOpenConnectionPlansWithTheStatisticsThatAreBroughtBack(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := connected(t)
	mustExec(t, conn, `create table public."Twins" (a int, b int, gone text, filler text) with (autovacuum_enabled = false);
		insert into public."Twins" select 1 + n % 200, 1 + n * 7 % 200, 'gone', repeat('x', 50) from generate_series(1, 20000) n`)
	mustExec(t, conn, `create index twins_a on public."Twins" (a)`)
	mustExec(t, conn, `create index twins_b on public."Twins" (b)`)
	mustExec(t, conn, `create index twins_lower on public."Twins" (lower(filler))`)
	mustExec(t, conn, `create table public.leaves as select n as id from generate_series(1, 50) n`)
	if err := onesource.KeepSets(ctx, conn); err != nil {
		t.Fatal(err)
	}
	mustExec(t, conn, `update kept_statistics.columns set n_distinct = case when (attribute = 'a') = (set = 2) then 20000 else 5 end, most_common_vals = null, most_common_freqs = null, histogram_bounds = null where relation = 'Twins' and attribute in ('a', 'b')`)
	server, err := pgx.ConnectConfig(ctx, conn.Config().Copy())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Close(context.Background()) })
	mustExec(t, server, `set plan_cache_mode = force_generic_plan`)
	mustExec(t, server, `prepare twins (int, int) as select filler from public."Twins" where a = $1 and b = $2`)
	scans := func() (index string) {
		lines, err := onesource.Column(ctx, server, `explain execute twins (7, 9)`)
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range lines {
			for _, one := range []string{"twins_a", "twins_b"} {
				if strings.Contains(line, one) {
					index += one
				}
			}
		}
		return index
	}
	var order []string
	for _, set := range []int{1, 2, 3, 2, 1} {
		if err := onesource.Bring(ctx, conn, set); err != nil {
			t.Fatal(err)
		}
		order = append(order, scans())
	}
	if want := []string{"twins_b", "twins_a", "twins_b", "twins_a", "twins_b"}; !slices.Equal(order, want) {
		t.Errorf("an open connection scans %q with the sets 1, 2, 3, 2 and 1; want %q", order, want)
	}
	mustExec(t, conn, `analyze public."Twins"`)
	if others, err := onesource.OtherThan(ctx, conn, 1); err != nil || !slices.Contains(others, "Twins.a") {
		t.Errorf("after statistics of its own the database differs from the set in %q, %v", others, err)
	}
	mustExec(t, conn, `alter table public."Twins" drop column gone; drop table public.leaves; drop index public.twins_lower; create index twins_both on public."Twins" (a, b)`)
	drift, err := onesource.DriftFrom(ctx, conn)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(drift.Gone, []string{"Twins.gone", "leaves", "twins_lower"}) || !slices.Equal(drift.Newer, []string{"twins_both"}) {
		t.Errorf("beside the kept statistics stands %+v", drift)
	}
	if err := onesource.Bring(ctx, conn, 2); err != nil {
		t.Errorf("the statistics do not come back after a deletion: %v", err)
	}
	kept := func() (rows int) {
		t.Helper()
		if err := conn.QueryRow(ctx, `select count(*) from kept_statistics.relations`).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		return rows
	}
	if err := onesource.KeepStart(ctx, conn); err != nil {
		t.Fatal(err)
	}
	before := kept()
	if err := errors.Join(onesource.KeepStart(ctx, conn), onesource.KeepSets(ctx, conn)); err != nil {
		t.Fatal(err)
	}
	if after := kept(); after != before {
		t.Errorf("a second call kept %d rows beside the %d of the first", after-before, before)
	}
	if again, err := onesource.DriftFrom(ctx, conn); err != nil || len(again.Gone) != 3 {
		t.Errorf("a second call kept other sets: %+v, %v", again, err)
	}
	mustExec(t, conn, `update kept_statistics.columns set most_common_vals = '{no number}', most_common_freqs = '{0.5}' where set = 3 and relation = 'Twins' and attribute = 'b'`)
	if err := onesource.Bring(ctx, conn, 3); err == nil || !strings.Contains(err.Error(), "Twins.b") {
		t.Errorf("a statistic that the database does not take ends with %v", err)
	}
}

func TestTheRowOfALargeTableChangesWithEachSet(t *testing.T) {
	t.Parallel()
	ctx, conn := context.Background(), connected(t)
	mustExec(t, conn, `create table public.leaves as select n as id from generate_series(1, 50) n`)
	if err := onesource.KeepSets(ctx, conn); err != nil {
		t.Fatal(err)
	}
	mustExec(t, conn, `update kept_statistics.relations set reltuples = 20000000, relpages = 90000 where relation = 'leaves'`)
	places := func() string {
		all, err := onesource.Column(ctx, conn, `select ctid::text from pg_class where oid = 'public.leaves'::regclass`)
		if err != nil || len(all) != 1 {
			t.Fatal(all, err)
		}
		return all[0]
	}
	var had []string
	for range 3 {
		if err := onesource.Bring(ctx, conn, 1); err != nil {
			t.Fatal(err)
		}
		if now := places(); slices.Contains(had, now) {
			t.Errorf("the row of the table stays at %s, so no connection plans anew", now)
		} else {
			had = append(had, now)
		}
	}
}

func TestATableThatNobodyHadReadHasNoStatisticsAgain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := connected(t)
	mustExec(t, conn, `create table public.unread (id int, kind text); alter table public.unread set (autovacuum_enabled = false); insert into public.unread select n, 'one' from generate_series(1, 500) n; create table public.newer_part (id int); insert into public.newer_part values (1); analyze public.newer_part`)
	if err := onesource.KeepStart(ctx, conn); err != nil {
		t.Fatal(err)
	}
	mustExec(t, conn, `alter table public.newer_part add column later int default 3; analyze public.unread, public.newer_part`)
	if others, err := onesource.OtherThan(ctx, conn, 0); err != nil || !slices.Contains(others, "unread.id") || !slices.Contains(others, "unread.kind") {
		t.Errorf("a table that has been read since differs in %q, %v", others, err)
	}
	if err := onesource.Bring(ctx, conn, 0); err != nil {
		t.Fatal(err)
	}
	if left, err := onesource.Column(ctx, conn, `select tablename || '.' || attname from pg_stats where tablename in ('unread', 'newer_part') order by 1`); err != nil || !slices.Equal(left, []string{"newer_part.id", "newer_part.later"}) {
		t.Errorf("statistics stand for %q, %v; want those of the table that had some, with its later column", left, err)
	}
}

func TestALoginThatMayNotReadTheStatisticsIsRefused(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := connected(t)
	mustExec(t, conn, `do $$ begin execute format('grant create on database %I to pg_monitor', current_database()); end $$`)
	mustExec(t, conn, `set role pg_monitor`)
	if err := onesource.KeepStart(ctx, conn); err == nil || !strings.Contains(err.Error(), "may not read the statistics of a table: ") || !strings.Contains(err.Error(), "asks") {
		t.Errorf("statistics that the login does not see end with %v", err)
	}
}

func TestEachRoundOfBothBuildsHasItsKeptStatistics(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	bench, _ := opened(t, 0)
	mustExec(t, bench.DB, `alter table public.notes set (autovacuum_enabled = false)`)
	if err := onesource.KeepSets(ctx, bench.DB); err != nil {
		t.Fatal(err)
	}
	mustExec(t, bench.DB, `update kept_statistics.relations set reltuples = 1000 * set where relation = 'notes'`)
	bench.Runs = 3
	var met []int
	turn := func(change string) *onesource.Turn {
		return onesource.NewTurn("a list", onesource.OfReads, func(int) (float64, float64) {
			var rows int
			if err := bench.DB.QueryRow(ctx, `select reltuples::int from pg_class where oid = 'public.notes'::regclass`).Scan(&rows); err != nil {
				t.Error(err)
			}
			met = append(met, rows)
			mustExec(t, bench.DB, change)
			return 10, float64(rows)
		})
	}
	before := []onesource.Item{{Subject: "a list", Item: "#1", Runs: 3, Pages: 2000, Median: 10, Sets: map[int]onesource.Item{1: {Runs: 1, Pages: 1000}, 2: {Runs: 1, Pages: 2000}, 3: {Runs: 1, Pages: 2000}}}}
	items, err := bench.Measure(ctx, []*onesource.Turn{turn(`select 1`)}, onesource.Pass{Sets: true, Against: before}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(met, []int{1000, 2000, 3000, 1000, 2000, 3000}) {
		t.Errorf("the rounds met %v rows in the statistics; want each set in its round, and once more in the added ones", met)
	}
	for set, one := range items[0].Sets {
		if one.Runs != 2 || one.Pages != float64(1000*set) {
			t.Errorf("with set %d the item is %+v", set, one)
		}
	}
	for i, round := range items[0].Rounds {
		if round.Set != i%3+1 || round.Changed {
			t.Errorf("round %d is %+v", i+1, round)
		}
	}
	if items, err = bench.Measure(ctx, []*onesource.Turn{turn(`analyze public.notes`)}, onesource.Pass{Sets: true}, nil); err != nil {
		t.Fatal(err)
	}
	if rounds := items[0].Rounds; len(rounds) != 3 || !rounds[0].Changed || !rounds[1].Changed || !rounds[2].Changed {
		t.Errorf("somebody read the statistics anew in each round, and the rounds are %+v", rounds)
	}
}

func TestAWriteHasItsPlansWithEachSetOfStatistics(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	bench, _ := opened(t, 0)
	mustExec(t, bench.DB, `create extension if not exists pg_stat_statements; create index notes_by_holder on public.notes (holder)`)
	if err := onesource.KeepSets(ctx, bench.DB); err != nil {
		t.Fatal(err)
	}
	asked := []onesource.Asked{notes("notes")}
	seen, err := bench.See(ctx, asked)
	if err != nil {
		t.Fatal(err)
	}
	write := onesource.AsWrite(bench.Lists(asked, seen)[0], 5)
	for _, one := range seen {
		onesource.KnownBy(write, one.Plans)
	}
	mustExec(t, bench.DB, `update kept_statistics.columns set most_common_vals = null, most_common_freqs = null, histogram_bounds = null, n_distinct = -1 where set = 2 and relation = 'notes' and attribute = 'holder'`)
	bench.Runs = 3
	items, err := bench.Measure(ctx, []*onesource.Turn{write}, onesource.Pass{Sets: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for set := 1; set <= 3; set++ {
		byHolder := false
		for _, plan := range items[0].Sets[set].Plans {
			byHolder = byHolder || plan.Uses("notes_by_holder")
		}
		if byHolder != (set == 2) {
			t.Errorf("with set %d the write uses the index for the one list: %v", set, byHolder)
		}
	}
}

func TestAutovacuumLeavesTheTablesAloneOnlyWhileTheItemsRun(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := connected(t)
	mustExec(t, conn, `create table public.kept_on (id int) with (autovacuum_enabled = true); create table public."A Table" (id int) with (fillfactor = 70)`)
	if err := onesource.KeepStart(ctx, conn); err != nil {
		t.Fatal(err)
	}
	options := func() (said string) {
		if err := conn.QueryRow(ctx, `select string_agg(relname || ' ' || array_to_string(reloptions, ','), '; ' order by relname) || ' of ' || (select count(*) from pg_class where relnamespace = 'public'::regnamespace and relkind in ('r', 'm') and 'autovacuum_enabled=false' = any(reloptions))
			from pg_class where relname in ('kept_on', 'A Table')`).Scan(&said); err != nil {
			t.Fatal(err)
		}
		return said
	}
	var tables int
	if err := conn.QueryRow(ctx, `select count(*) from pg_class where relnamespace = 'public'::regnamespace and relkind in ('r', 'm')`).Scan(&tables); err != nil {
		t.Fatal(err)
	}
	before := options()
	var during string
	failed := fmt.Errorf("the items failed")
	if err := onesource.WithoutAutovacuum(ctx, conn, func() error { during = options(); return failed }); !strings.Contains(fmt.Sprint(err), failed.Error()) {
		t.Errorf("the error of the items is %v", err)
	}
	if want := fmt.Sprintf("A Table fillfactor=70,autovacuum_enabled=false; kept_on autovacuum_enabled=true of %d", tables-1); during != want {
		t.Errorf("while the items run the tables have %q; want %q", during, want)
	}
	if after := options(); after != before {
		t.Errorf("afterwards the tables have %q; want %q", after, before)
	}
	if err := onesource.WithoutAutovacuum(ctx, conn, func() error {
		mustExec(t, conn, `create table kept_statistics.left_by_a_pod as table kept_statistics.without_autovacuum`)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	mustExec(t, conn, `insert into kept_statistics.without_autovacuum table kept_statistics.left_by_a_pod; alter table public."A Table" set (autovacuum_enabled = false)`)
	if err := onesource.WithoutAutovacuum(ctx, conn, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if after := options(); after != before {
		t.Errorf("after a pod that ended in the middle the tables have %q; want %q", after, before)
	}
}

func TestAPlanIsAskedForWithTheStatisticsOfTheStart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	bench, _ := opened(t, 0)
	mustExec(t, bench.DB, `alter table public.notes set (autovacuum_enabled = off)`)
	mustExec(t, bench.DB, `create extension if not exists pg_stat_statements; create index notes_by_holder on public.notes (holder)`)
	if err := onesource.KeepStart(ctx, bench.DB); err != nil {
		t.Fatal(err)
	}
	asked := []onesource.Asked{notes("notes")}
	otherwise := func() map[string]string {
		seen, err := bench.See(ctx, asked)
		if err != nil {
			t.Fatal(err)
		}
		items, err := bench.Measure(ctx, bench.Lists(asked, seen), onesource.Pass{AtStart: true}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if items[0].Otherwise == nil {
			t.Fatal("nobody asked for a plan")
		}
		return items[0].Otherwise
	}
	if same := otherwise(); len(same) != 0 {
		t.Errorf("with the same statistics the plans are %v", same)
	}
	mustExec(t, bench.DB, `update kept_statistics.columns set most_common_vals = null, most_common_freqs = null, histogram_bounds = null, n_distinct = -1 where set = 0 and relation = 'notes' and attribute = 'holder'`)
	other := otherwise()
	if len(other) != 1 || !strings.Contains(strings.Join(slices.Collect(maps.Values(other)), ""), "notes_by_holder") {
		t.Errorf("with the statistics of the start the plans are %v; want the index for the one list", other)
	}
	if others, err := onesource.OtherThan(ctx, bench.DB, 0); err != nil || !slices.Equal(others, []string{"notes.holder"}) {
		t.Errorf("the statistics of the start stayed in the database: %q, %v", others, err)
	}
}

func TestTheResultSaysWhatAnotherPlanWasWithTheStatisticsOfTheStart(t *testing.T) {
	t.Parallel()
	sends := func(plan string) *onesource.Sends { return &onesource.Sends{Calls: 1, Plans: []string{plan}} }
	plans := func(ids ...string) map[string]onesource.Plan {
		all := map[string]onesource.Plan{}
		for _, id := range ids {
			all[id] = onesource.Plan{}
		}
		return all
	}
	pairs := []onesource.Pair{
		{ID: "1", Why: "it runs another plan", Original: sends("old"), Head: sends("new")},
		{ID: "2", Why: "it runs another plan, and its calls of one request take over a tenth more together", Original: sends("old"), Head: sends("new")},
		{ID: "3", Why: "it runs another plan", Original: sends("old"), Head: sends("new")},
		{ID: "4", Why: "it runs another plan", Original: sends("old"), Head: sends("new")},
		{ID: "5", Why: "one call of it takes over a tenth more", Original: sends("old"), Head: sends("old")},
	}
	verdicts := []onesource.Verdict{{Requests: []onesource.Request{{Differ: pairs}}}}
	onesource.AtStart(verdicts, []onesource.Item{
		{Plans: plans("1", "2", "3", "5"), Otherwise: map[string]string{"1": "old", "2": "third", "5": "third"}},
		{Plans: plans("4")},
	})
	var said []string
	for _, pair := range verdicts[0].Requests[0].Differ {
		said = append(said, string(pair.AtStart))
	}
	const with = "with the statistics that the original build began with it runs "
	want := []string{with + "the plan of the original build", with + "a third plan", with + "the plan that it runs now", "nobody asked for its plan with the statistics that the original build began with", ""}
	if !slices.Equal(said, want) {
		t.Errorf("the result says %q; want %q", said, want)
	}
}
