package onesource_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/loadtest/onesource"
	"github.com/sjawhar/envoy/loadtest/signin"
)

type keeper struct {
	mu     sync.Mutex
	conn   *pgx.Conn
	kept   map[string][]int
	starts int
	stale  int
	posts  int
	bursts []int
	beside *pgx.Conn
	tap    *onesource.Tap
	left   sync.WaitGroup
}

func (k *keeper) start(ctx context.Context) error {
	k.mu.Lock()
	k.starts++
	k.kept = map[string][]int{}
	if k.starts <= k.stale {
		k.kept["many"] = make([]int, 9999)
	}
	k.mu.Unlock()
	return k.warm(ctx)
}

func (k *keeper) warm(ctx context.Context) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	named, err := k.conn.Query(ctx, `select n.holder from (select holder, count(*) as comments from notes group by 1) counted join notes n using (holder) where counted.comments >= $1 group by 1`, 10)
	if err != nil {
		return err
	}
	holders, err := pgx.CollectRows(named, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, holder := range holders {
		if _, err := k.read(ctx, holder); err != nil {
			return err
		}
	}
	return nil
}

func (k *keeper) read(ctx context.Context, of string) ([]int, error) {
	found, err := k.conn.Query(ctx, `select id from notes where holder = $1`, of)
	if err != nil {
		return nil, err
	}
	k.kept[of], err = pgx.CollectRows(found, pgx.RowTo[int])
	return k.kept[of], err
}

func (k *keeper) tick(ctx context.Context) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	_, err := k.conn.Exec(ctx, `select count(*) from notes where id < 100`)
	return err
}

func (k *keeper) burst(ctx context.Context) error {
	_, err := k.conn.Exec(ctx, `select max(filler) from notes`)
	return err
}

func (k *keeper) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	fail := func(err error) {
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
		}
	}
	if k.beside != nil {
		onesource.HoldFor(k.tap, 20*time.Millisecond)
	}
	if r.URL.Path == "/silent" {
		fail(json.NewEncoder(w).Encode(map[string]string{}))
		return
	}
	if err := k.tick(r.Context()); err != nil {
		fail(err)
		return
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if r.Method == http.MethodPost {
		if k.posts++; slices.Contains(k.bursts, k.posts) {
			if err := k.burst(r.Context()); err != nil {
				fail(err)
				return
			}
		}
		_, err := k.conn.Exec(r.Context(), `insert into `+strings.TrimPrefix(r.URL.Path, "/")+` values (1)`)
		if k.beside != nil {
			k.left.Wait()
			onesource.HoldFor(k.tap, time.Minute)
			k.left.Go(func() { _, _ = k.beside.Exec(context.WithoutCancel(r.Context()), `select count(filler) from notes`) })
			time.Sleep(5 * time.Millisecond)
		}
		fail(err)
		return
	}
	of := r.URL.Query().Get("of")
	rows, known := k.kept[of]
	if _, err := k.conn.Exec(r.Context(), `select n from generate_series(1, 20000) n`); err != nil {
		fail(err)
		return
	}
	if !known {
		var err error
		if rows, err = k.read(r.Context(), of); err != nil {
			fail(err)
			return
		}
	} else if _, err := k.conn.Exec(r.Context(), `select max(id) from notes where holder = $1`, of); err != nil {
		fail(err)
		return
	}
	fail(json.NewEncoder(w).Encode(rows))
}

func opened(t *testing.T, stale int) (*onesource.Bench, *keeper) {
	t.Helper()
	ctx := context.Background()
	config := storetest.Open(t).Pool.Config().ConnConfig.Copy()
	owner, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, owner, `create table public.notes (id int primary key, holder text not null, filler text not null default repeat('x', 200))`)
	mustExec(t, owner, `insert into notes select n, case when n % 2 = 0 then 'many' else 'holder-' || n end from generate_series(1, 19998) n`)
	mustExec(t, owner, `create table public.light (id int)`)
	mustExec(t, owner, `create table public.heavy (id int)`)
	mustExec(t, owner, `create function public.read_all() returns trigger language plpgsql as $$ begin perform count(filler) from notes; return null; end $$`)
	mustExec(t, owner, `create constraint trigger at_the_end after insert on heavy deferrable initially deferred for each row execute function read_all()`)
	mustExec(t, owner, `vacuum (analyze) notes`)
	tap, err := onesource.OpenTap(ctx, config, onesource.Edit{Find: "counted.comments >= $1", Put: "counted.comments >= $1 and false"})
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(ctx, tap.DSN())
	if err != nil {
		t.Fatal(err)
	}
	server := &keeper{conn: conn, stale: stale}
	address := httptest.NewServer(server)
	t.Cleanup(func() {
		address.Close()
		_ = conn.Close(ctx)
		tap.Close()
		_ = owner.Close(ctx)
	})
	return &onesource.Bench{Client: onesource.NewClient(address.URL, "", &signin.People{}), Tap: tap, DB: owner, Runs: 3, Restart: server.start}, server
}

func notes(kept string) onesource.Asked {
	return onesource.Asked{
		List: onesource.List{Name: "the notes", Kept: kept, Request: func(t onesource.Target, _ onesource.Times) onesource.Call {
			return onesource.Call{Method: http.MethodGet, Path: "/?of=" + t.ID}
		}},
		Target: onesource.Target{Place: "#1", ID: "many", Largest: true},
	}
}

func TestAListIsMeasuredByWhatItsFirstRequestReads(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	bench, server := opened(t, 2)
	if err := onesource.ListenWhile(bench, func() error { return errors.Join(server.tick(ctx), server.tick(ctx)) }); err != nil {
		t.Fatal(err)
	}
	seen, err := bench.See(ctx, []onesource.Asked{notes("notes")})
	if err != nil {
		t.Fatal(err)
	}
	first := seen["the notes/#1"]
	if server.starts != 3 || len(first.Sent) != 2 {
		t.Fatalf("%d starts, %d statements; want the third start, whose memory is empty, and the list's two statements alone", server.starts, len(first.Sent))
	}
	if bench.Tap.Edited() != 1 {
		t.Errorf("the tap edited %d statements; want the one query of the warm-up", bench.Tap.Edited())
	}
	item := measured(t, bench, bench.Lists([]onesource.Asked{notes("notes")}, seen))[0]
	if item.Rows != 9999 || item.Runs != 3 || item.Median <= 0 || item.Request <= 0 || item.Limit != 300 || !item.Largest || item.Item != "#1 many" {
		t.Errorf("the item is %+v", item)
	}
	whole := false
	for _, plan := range item.Plans {
		whole = whole || plan.Rows == 9999 && plan.Pages() > 0 && plan.Pages() <= item.Pages
	}
	if !whole {
		t.Errorf("no plan of the item gives the 9,999 rows of the first request: %+v", item)
	}
}

func TestEachStatementCountsWithTheMiddleOfItsRuns(t *testing.T) {
	t.Parallel()
	got := onesource.MiddleUse([]map[string]onesource.Use{
		{"its own": {Calls: 2, ExecMs: 4, ReadMs: 1, Pages: 20}, "once": {Calls: 1, Pages: 9999}},
		{"its own": {Calls: 2, ExecMs: 6, ReadMs: 3, Pages: 9999}, "twice": {Calls: 1, Pages: 7}},
		{"its own": {Calls: 9, ExecMs: 99, ReadMs: 2, Pages: 22}, "twice": {Calls: 3, Pages: 8}},
	})
	want := map[string]onesource.Use{"its own": {Calls: 2, ExecMs: 6, ReadMs: 2, Pages: 22}, "twice": {Calls: 1, Pages: 7}}
	if !maps.Equal(got, want) {
		t.Errorf("the middle of the runs is %+v; want %+v", got, want)
	}
}

func TestAStatementIsKnownByTheTextInWhichTheDatabaseCountsIt(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		sent, counted string
		same          bool
	}{
		{`select id from notes where holder = $1`, `select id from notes where holder = $1`, true},
		{"  -- a note\n/* and one more */ select 5, 'five' from notes ;\n", `select $1, $2 from notes`, true},
		{`select id from notes where id in (1, 2, 3) limit 4`, `select id from notes where id in ($1 /*, ... */) limit $2`, true},
		{`update t1 set at = now() - interval '1 hour', on_it = true where n = -2.5`, `update t1 set at = now() - interval $1, on_it = $2 where n = -$3`, true},
		{`select n from notes where n = -1 or n = 2.5e-3 or n = 5 - 1`, `select n from notes where n = $1 or n = $2 or n = $3 - $4`, true},
		{`commit`, `commit`, true},
		{`select id from notes where holder = $1 limit 1`, `select id from notes where holder = $1`, false},
		{`select id from notes where holder = 'a' order by id`, `select id from notes where holder = $1`, false},
		{`with n as (select 1) select id from notes`, `select id from notes`, false},
		{`select id from notes where id = 1 and holder = 'a'`, `select id from notes where id = $1 and n = $2 and holder = $3`, false},
		{`select count(filler) from notes`, `SELECT count(filler) from notes`, false},
	} {
		if same := onesource.SaysTheSame(c.sent, c.counted); same != c.same {
			t.Errorf("%q counted as %q: %v; want %v", c.sent, c.counted, same, c.same)
		}
	}
}

func TestADatabaseWhosePlansHaveNoQueryIDIsRefused(t *testing.T) {
	t.Parallel()
	conn := connected(t)
	var named bool
	if err := conn.QueryRow(context.Background(), `select current_setting('compute_query_id') = 'on' or current_setting('compute_query_id') = 'auto' and current_setting('shared_preload_libraries') like '%pg_stat_statements%'`).Scan(&named); err != nil {
		t.Fatal(err)
	}
	if err := onesource.Named(context.Background(), conn); (err == nil) != named {
		t.Errorf("plans have a query id here: %v, and the check says %v", named, err)
	}
	for _, c := range []struct {
		raw   string
		named bool
	}{{`[{"Plan": {"Node Type": "Result"}, "Query Identifier": 77}]`, true}, {`[{"Plan": {"Node Type": "Result"}}]`, false}} {
		if plan, err := onesource.ReadPlan([]byte(c.raw)); err != nil || (plan.QueryID != 0) != c.named {
			t.Errorf("%s has the query id %d, %v", c.raw, plan.QueryID, err)
		}
	}
}

func TestAListThatNeverLeavesTheMemoryEndsTheRun(t *testing.T) {
	t.Parallel()
	bench, _ := opened(t, 1000)
	_, err := bench.See(context.Background(), []onesource.Asked{notes("notes")})
	if err == nil || err.Error() != "the notes: #1: a plan reads at most 99 of the 9999 rows of the answer: the server answered from its memory after each restart" {
		t.Errorf("the run ends with %v", err)
	}
	if _, err := bench.See(context.Background(), []onesource.Asked{notes("")}); err != nil {
		t.Errorf("a list that the server does not keep: %v", err)
	}
}

func TestAPlanWithWorkersReadsAsManyRowsAsItsAnswerHas(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		rows, loops float64
		answer      float64
		whole       bool
	}{{638.33, 3, 1915, true}, {638, 3, 1915, false}, {1915, 1, 1915, true}, {1914, 1, 1915, false}, {1914, 0, 1915, false}} {
		raw := fmt.Sprintf(`[{"Query Identifier": 7, "Plan": {"Node Type": "Gather", "Actual Rows": 1915.00, "Actual Loops": 1, "Plans": [{"Node Type": "Seq Scan", "Relation Name": "comments", "Actual Rows": %.2f, "Actual Loops": %.0f}]}}]`, c.rows, c.loops)
		plan, err := onesource.ReadPlan([]byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		if most := onesource.MostRows(plan, "comments"); (most >= c.answer) != c.whole {
			t.Errorf("%.2f rows in %.0f loops count as %.2f; want all %.0f of the answer: %v", c.rows, c.loops, most, c.answer, c.whole)
		}
	}
}

func TestARouteThatSendsTheDatabaseNothingIsKnownAndNoFailure(t *testing.T) {
	t.Parallel()
	bench, _ := opened(t, 0)
	silent := onesource.Asked{
		List: onesource.List{Name: "the silent one", Rows: "one", Request: func(onesource.Target, onesource.Times) onesource.Call {
			return onesource.Call{Method: http.MethodGet, Path: "/silent"}
		}},
		Target: onesource.Target{Place: "#1", Largest: true},
	}
	refused := silent
	refused.List.Request = func(onesource.Target, onesource.Times) onesource.Call {
		return onesource.Call{Method: http.MethodGet, Path: "/silent", Wants: []int{http.StatusNoContent}}
	}
	later := silent
	times := 0
	later.List.Name, later.List.Request = "the one that is refused later", func(onesource.Target, onesource.Times) onesource.Call {
		call := onesource.Call{Method: http.MethodGet, Path: "/silent"}
		if times++; times > onesource.Restarts {
			call.Wants = []int{http.StatusNoContent}
		}
		return call
	}
	for name, c := range map[string]struct {
		asked        []onesource.Asked
		seen, silent int
		fails        bool
	}{
		"one that the server refuses after a time": {[]onesource.Asked{silent, later}, 0, 0, true},
		"it alone":                    {[]onesource.Asked{silent}, 0, 1, false},
		"one that reads beside it":    {[]onesource.Asked{notes(""), silent}, 1, 1, false},
		"one that reads":              {[]onesource.Asked{notes("")}, 1, 0, false},
		"one that the server refuses": {[]onesource.Asked{refused}, 0, 0, true},
		"none at all":                 {nil, 0, 0, true},
	} {
		seen, silent, err := onesource.SeeOthers(t.Context(), bench, c.asked)
		if (err != nil) != c.fails || len(seen) != c.seen || silent != c.silent {
			t.Errorf("%s: %d seen, %d silent, %v; want %d and %d", name, len(seen), silent, err, c.seen, c.silent)
		}
	}
}

func TestAListThatIsNoRouteIsReadAsTheServerReads(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	bench, server := opened(t, 0)
	sent := bench.Tap.During(func() {
		if err := server.tick(ctx); err != nil {
			t.Error(err)
		}
	})
	if len(sent) != 1 {
		t.Fatalf("%d statements", len(sent))
	}
	direct, err := bench.Tap.Direct(ctx, sent[0])
	if err != nil {
		t.Fatal(err)
	}
	defer direct.Close(ctx)
	bench.Direct = direct
	one := onesource.Asked{
		List:   onesource.List{Name: "the notes by statement", Statement: `select id::text from notes where holder = $1`},
		Target: onesource.Target{Place: "#1", ID: "many"},
	}
	seen, err := bench.See(ctx, []onesource.Asked{one})
	if err != nil {
		t.Fatal(err)
	}
	item := measured(t, bench, bench.Lists([]onesource.Asked{one}, seen))[0]
	if item.Rows != 9999 || item.Pages == 0 || item.Median == 0 || len(item.Plans) != 1 {
		t.Errorf("the item is %+v", item)
	}
	all, few := direct.Sent(`select id from notes`), direct.Sent(`select id from notes where holder = $1 limit 2`, "many")
	for _, turn := range []struct {
		sent onesource.Sent
		most int64
	}{{few, 2}, {all, 1 << 40}, {few, 2}, {few, 2}, {all, 1 << 40}} {
		if rows, _, err := direct.Ask(ctx, turn.sent); err != nil || rows == 0 || rows > turn.most || turn.most > 2 && rows < 9999 {
			t.Errorf("two statements in turn on one connection: %d rows, %v; want at most %d", rows, err, turn.most)
		}
	}
}

func measured(t *testing.T, bench *onesource.Bench, turns []*onesource.Turn) []onesource.Item {
	t.Helper()
	items, err := bench.Measure(context.Background(), turns, onesource.Pass{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return items
}

func written(t *testing.T, bench *onesource.Bench, shop *onesource.Shop, writes ...onesource.Write) []onesource.Item {
	t.Helper()
	turns, err := bench.Writes(context.Background(), shop, writes, onesource.Item{Item: "a place", Largest: true}, 0)
	if err != nil {
		t.Fatal(err)
	}
	return measured(t, bench, turns)
}

func rowFor(table string) onesource.Write {
	return onesource.Write{Name: onesource.Word("a row for " + table), Make: func(_ context.Context, _ *onesource.Shop, n int) ([]onesource.Call, error) {
		return slices.Repeat([]onesource.Call{{Method: http.MethodPost, Path: "/" + table}}, n), nil
	}}
}

func lightRow(t *testing.T, bench *onesource.Bench) onesource.Taken {
	t.Helper()
	return rowTaken(t, bench, "light")
}

func rowTaken(t *testing.T, bench *onesource.Bench, table string) onesource.Taken {
	t.Helper()
	ctx := context.Background()
	write := rowFor(table)
	calls, err := write.Make(ctx, nil, 3)
	if err != nil {
		t.Fatal(err)
	}
	_, explained, err := bench.SeeWrite(ctx, &onesource.Shop{}, write, calls)
	if err != nil {
		t.Fatal(err)
	}
	plans := map[string]onesource.Plan{}
	for _, one := range explained {
		plans[onesource.IDOf(one.Plan)] = one.Plan
	}
	taken, err := bench.Takes(ctx, plans, func(ctx context.Context) error {
		_, err := bench.Client.Do(ctx, calls[0])
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return taken
}

func TestWhatTheServerDoesBesideItsAnswerIsNoPartOfTheWrite(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	bench, server := opened(t, 0)
	if err := onesource.Named(ctx, bench.DB); err != nil {
		t.Skip("PostgreSQL counts no statements here: ", err)
	}
	mustExec(t, bench.DB, `create extension if not exists pg_stat_statements`)
	mustExec(t, bench.DB, `alter table notes drop constraint notes_pkey`)
	if err := onesource.ListenWhile(bench, func() error { return server.tick(ctx) }); err != nil {
		t.Fatal(err)
	}
	beside, err := pgx.Connect(ctx, bench.Tap.DSN())
	if err != nil {
		t.Fatal(err)
	}
	server.beside, server.tap = beside, bench.Tap
	t.Cleanup(func() { server.left.Wait(); _ = beside.Close(ctx) })
	items := written(t, bench, &onesource.Shop{}, rowFor("light"))
	server.left.Wait()
	var pages, bursts float64
	if err := bench.DB.QueryRow(ctx, `select (pg_relation_size('notes') / current_setting('block_size')::int)::float8,
		(select sum(calls) from pg_stat_statements where query = 'select count(filler) from notes' and dbid = (select oid from pg_database where datname = current_database()))::float8`).Scan(&pages, &bursts); err != nil {
		t.Fatal(err)
	}
	if bursts != 6 {
		t.Fatalf("the server worked beside %v answers; want all six", bursts)
	}
	if items[0].Pages > pages/10 {
		t.Errorf("a plain row takes %v pages, where the server reads the %v pages of the notes beside each answer", items[0].Pages, pages)
	}
	if !slices.ContainsFunc(slices.Collect(maps.Values(items[0].Takes.Aside)), func(one onesource.Sends) bool { return one.Calls == 1 && one.Pages >= pages }) {
		t.Errorf("the record does not keep what the server sends beside the answer: %+v", items[0].Takes.Aside)
	}
}

func TestARequestCountsWhatItSendsItsCommitsAndWhatNobodySends(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	bench, _ := opened(t, 0)
	if err := onesource.Named(ctx, bench.DB); err != nil {
		t.Skip("PostgreSQL counts no statements here: ", err)
	}
	mustExec(t, bench.DB, `create extension if not exists pg_stat_statements`)
	server, err := pgx.Connect(ctx, bench.Tap.DSN())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = server.Close(ctx) }()
	nobody, err := pgx.ConnectConfig(ctx, bench.DB.Config().Copy())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = nobody.Close(ctx) }()
	const own, late, unsent = `insert into light values ($1)`, `select min(id) from notes where id > $1`, `select max(id) from notes where id > $1`
	request := func(ctx context.Context) error {
		mustExec(t, server, `begin`)
		mustExec(t, server, own, 1)
		mustExec(t, server, `commit`)
		mustExec(t, server, late, 1)
		mustExec(t, nobody, unsent, 1)
		return nil
	}
	if err := request(ctx); err != nil {
		t.Fatal(err)
	}
	texts := map[string]string{}
	rows, err := bench.DB.Query(ctx, `select queryid::text, query from pg_stat_statements where toplevel and dbid = (select oid from pg_database where datname = current_database())`)
	if err != nil {
		t.Fatal(err)
	}
	var id, text string
	plans := map[string]onesource.Plan{}
	if _, err := pgx.ForEachRow(rows, []any{&id, &text}, func() error {
		if texts[id] = text; text == own {
			plans[id] = onesource.Plan{}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	taken, err := bench.Takes(ctx, plans, request)
	if err != nil {
		t.Fatal(err)
	}
	var counted, commits []string
	for id, calls := range taken.Calls {
		if counted = append(counted, texts[id]); calls != 1 {
			t.Errorf("%q counts %v times for one request", texts[id], calls)
		}
	}
	for _, id := range taken.Commits {
		commits = append(commits, texts[id])
	}
	slices.Sort(counted)
	if want := []string{"commit", own, unsent}; !slices.Equal(counted, want) || !slices.Equal(commits, want[:1]) {
		t.Errorf("a request counts %q with the commits %q; want %q", counted, commits, want)
	}
}

func TestAStatementOfATriggerCountsAlsoWhereTheServerSendsIt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	bench, _ := opened(t, 0)
	if err := onesource.Named(ctx, bench.DB); err != nil {
		t.Skip("PostgreSQL counts no statements here: ", err)
	}
	mustExec(t, bench.DB, `create extension if not exists pg_stat_statements`)
	server, err := pgx.Connect(ctx, bench.Tap.DSN())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = server.Close(ctx) }()
	const both = `select min(id) from notes where id > $1`
	takes := func() (calls float64, aside onesource.Sends) {
		t.Helper()
		taken, err := bench.Takes(ctx, nil, func(context.Context) error {
			mustExec(t, server, both, 1)
			mustExec(t, server, `insert into light values ($1)`, 1)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		found, err := onesource.Column(ctx, bench.DB, `select distinct queryid::text from pg_stat_statements where query = '`+both+`' and dbid = (select oid from pg_database where datname = current_database())`)
		if err != nil || len(found) != 1 {
			t.Fatal(found, err)
		}
		return taken.Calls[found[0]], taken.Aside[found[0]]
	}
	if calls, aside := takes(); calls != 0 || aside.Calls != 1 {
		t.Errorf("without a trigger it counts %v times, and %v stand aside", calls, aside.Calls)
	}
	mustExec(t, bench.DB, `create function looks() returns trigger language plpgsql as $$ begin execute 'select min(id) from notes where id > $1' using 1; return null; end $$;
		create constraint trigger looks after insert on light deferrable initially deferred for each row execute function looks()`)
	if calls, aside := takes(); calls != 1 || aside.Calls != 0 {
		t.Errorf("the statement of the trigger counts %v times, and %v stand aside", calls, aside.Calls)
	}
}

func TestALaterRequestOfAListSaysWhatItsStatementsTake(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	bench, server := opened(t, 0)
	if err := onesource.Named(ctx, bench.DB); err != nil {
		t.Skip("PostgreSQL counts no statements here: ", err)
	}
	mustExec(t, bench.DB, `create extension if not exists pg_stat_statements`)
	if err := onesource.ListenWhile(bench, func() error { return server.tick(ctx) }); err != nil {
		t.Fatal(err)
	}
	seen, err := bench.See(ctx, []onesource.Asked{notes("notes")})
	if err != nil {
		t.Fatal(err)
	}
	const planned = 1 << 20
	one := seen["the notes/#1"]
	for id, plan := range one.Plans {
		plan.Written = planned
		one.Plans[id] = plan
	}
	taken, err := bench.TakesRead(ctx, notes("notes"), one)
	if err != nil {
		t.Fatal(err)
	}
	byPlan := 0
	for _, cost := range taken.Alone {
		if cost.Pages >= planned {
			byPlan++
		}
	}
	if len(taken.Alone) != 2 || byPlan != 1 {
		t.Errorf("%d of the %d statements take what their plan says; want only the one that the first request alone sends: %+v", byPlan, len(taken.Alone), taken)
	}
}

func TestAWriteIsLookedAtOnceTheServerIsSilent(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	bench, _ := opened(t, 0)
	busy, err := pgx.Connect(ctx, bench.Tap.DSN())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = busy.Close(ctx) }()
	const other = `select 'something else'`
	mustExec(t, busy, other)
	write := rowFor("light")
	calls, err := write.Make(ctx, nil, 1)
	if err != nil {
		t.Fatal(err)
	}
	for range 20 {
		var silent time.Duration
		ended := make(chan error, 1)
		go func() {
			for began, last := time.Now(), time.Now(); time.Since(began) < 3*onesource.CalmFor; last = time.Now() {
				if _, err := busy.Exec(ctx, other); err != nil {
					ended <- err
					return
				}
				silent = max(silent, time.Since(last))
			}
			ended <- nil
		}()
		sent, _, err := bench.SeeWrite(ctx, &onesource.Shop{}, write, calls)
		if err := errors.Join(err, <-ended); err != nil {
			t.Fatal(err)
		}
		if silent >= onesource.CalmFor/2 {
			continue
		}
		if texts := onesource.TextsOf(sent); len(texts) == 0 || slices.Contains(texts, other) {
			t.Errorf("the look at a write holds %q", texts)
		}
		return
	}
	t.Error("the busy connection was silent for too long in each of 20 tries")
}

func TestWorkThatTheAnswerDoesNotNeedIsNoPartOfTheRequest(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	conn := connected(t)
	tap, err := onesource.OpenTap(ctx, conn.Config().Copy())
	if err != nil {
		t.Fatal(err)
	}
	defer tap.Close()
	var lines [2]*pgx.Conn
	for i := range lines {
		if lines[i], err = pgx.Connect(ctx, tap.DSN()); err != nil {
			t.Fatal(err)
		}
		defer func() { _ = lines[i].Close(ctx) }()
	}
	const held = 20 * time.Millisecond
	onesource.HoldFor(tap, held)
	began := time.Now()
	sent := tap.Needed(func() {
		mustExec(t, lines[0], `select 1`)
		mustExec(t, lines[1], `select 2 where $1`, true)
	})
	if took := time.Since(began); took < 2*held || !slices.Equal(onesource.TextsOf(sent), []string{"select 1", "select 2 where $1"}) {
		t.Errorf("a request of two statements needed %q and took %v", onesource.TextsOf(sent), took)
	}
	var left sync.WaitGroup
	sent = tap.Needed(func() {
		mustExec(t, lines[0], `select 1`)
		onesource.HoldFor(tap, time.Minute)
		left.Go(func() {
			if _, err := lines[1].Exec(ctx, `select 2 where $1`, true); err != nil {
				t.Error(err)
			}
		})
	})
	left.Wait()
	if !slices.Equal(onesource.TextsOf(sent), []string{"select 1"}) {
		t.Errorf("the request needed %q, with work that began as its answer came", onesource.TextsOf(sent))
	}
	began = time.Now()
	sent = tap.During(func() { mustExec(t, lines[0], `select 3`) })
	if took := time.Since(began); len(sent) != 1 || took >= 30*time.Second {
		t.Errorf("after it the proxy keeps %q, and one statement took %v", onesource.TextsOf(sent), took)
	}
}

func TestAWriteCountsThePagesThatATriggerReadsAtItsEnd(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	bench, server := opened(t, 0)
	if err := onesource.Named(ctx, bench.DB); err != nil {
		t.Skip("PostgreSQL counts no statements here: ", err)
	}
	mustExec(t, bench.DB, `create extension if not exists pg_stat_statements`)
	mustExec(t, bench.DB, `alter table notes drop constraint notes_pkey`)
	server.bursts = []int{3, 7, 8}
	mustExec(t, bench.DB, `create function read_once() returns trigger language plpgsql as $$ begin if (select count(*) from light) = 4 then perform count(filler) from notes; end if; return null; end $$`)
	mustExec(t, bench.DB, `create trigger the_first_that_counts after insert on light for each row execute function read_once()`)
	if err := onesource.ListenWhile(bench, func() error { return server.tick(ctx) }); err != nil {
		t.Fatal(err)
	}
	var pages float64
	if err := bench.DB.QueryRow(ctx, `select (pg_relation_size('notes') / current_setting('block_size')::int)::float8`).Scan(&pages); err != nil {
		t.Fatal(err)
	}
	var agents []string
	writes := []onesource.Write{rowFor("light"), rowFor("heavy")}
	for i, write := range writes {
		writes[i].Make = func(ctx context.Context, shop *onesource.Shop, n int) ([]onesource.Call, error) {
			agents = append(agents, shop.Session)
			return write.Make(ctx, shop, n)
		}
	}
	items := written(t, bench, &onesource.Shop{Session: "s"}, writes...)
	if !slices.Equal(agents, []string{"s-1", "s-2"}) {
		t.Errorf("the agents of the two writes are %q; want one for each", agents)
	}
	if len(items) != 2 || items[0].Pages > pages/10 || items[1].Pages < pages || items[1].Pages > pages*3/2 {
		t.Errorf("%v pages for a plain row and %v for one whose trigger reads the %v pages of the notes", items[0].Pages, items[1].Pages, pages)
	}
	for _, item := range items {
		if item.Runs != 3 || item.Limit != 500 || item.Median <= 0 || item.Median >= item.Request || item.Item != "a place" || !item.Largest || !item.Write || len(item.Plans) == 0 || item.Takes == nil {
			t.Fatalf("the item is %+v", item)
		}
		var pages float64
		for id, calls := range item.Takes.Calls {
			pages += calls * item.Takes.Alone[id].Pages
		}
		if pages != item.Pages {
			t.Errorf("the statements that the record keeps read %v pages of the %v of the item", pages, item.Pages)
		}
	}
	var made int
	if err := bench.DB.QueryRow(ctx, `select count(*) from heavy`).Scan(&made); err != nil || made != 6 {
		t.Errorf("%d rows, %v; want one for each request and none by a plan", made, err)
	}
}

func TestAWriteNamesTheStatementThatReadsWithinItsTrigger(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	bench, server := opened(t, 0)
	if err := onesource.Named(ctx, bench.DB); err != nil {
		t.Skip("PostgreSQL counts no statements here: ", err)
	}
	mustExec(t, bench.DB, `create extension if not exists pg_stat_statements`)
	mustExec(t, server.conn, `set pg_stat_statements.track = 'all'`)
	var pages float64
	if err := bench.DB.QueryRow(ctx, `select (pg_relation_size('notes') / current_setting('block_size')::int)::float8`).Scan(&pages); err != nil {
		t.Fatal(err)
	}
	mustExec(t, bench.DB, `create table public.inner_read (id int); create table public.small (id int); insert into small values (1)`)
	mustExec(t, bench.DB, `create function public.read_at_once() returns trigger language plpgsql as $$ begin perform max(filler) from notes; perform max(id) from small; return null; end $$`)
	mustExec(t, bench.DB, `create trigger at_once after insert on inner_read for each row execute function read_at_once()`)
	if err := onesource.KeepSets(ctx, bench.DB); err != nil {
		t.Fatal(err)
	}
	turns, err := bench.Writes(ctx, &onesource.Shop{Session: "s"}, []onesource.Write{rowFor("light"), rowFor("heavy"), rowFor("inner_read")}, onesource.Item{Item: "a place", Largest: true}, 0)
	if err != nil {
		t.Fatal(err)
	}
	items, err := bench.Measure(ctx, turns, onesource.Pass{Sets: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 3 || len(items[0].Takes.Within) != 0 || len(items[1].Takes.Within) != 0 || len(items[2].Sets) != 3 {
		t.Fatalf("within a plain row run %v, within one whose trigger waits for the end %v; with %d sets", items[0].Takes.Within, items[1].Takes.Within, len(items[2].Sets))
	}
	for name, one := range map[string]struct {
		taken *onesource.Taken
		said  onesource.Word
		whole float64
	}{
		"all runs":         {items[2].Takes, "select notes", items[2].Pages},
		"the first set":    {items[2].Sets[1].Takes, "select notes", items[2].Sets[1].Pages},
		"the third set":    {items[2].Sets[3].Takes, "select notes", items[2].Sets[3].Pages},
		"runs in one pass": {new(rowTaken(t, bench, "inner_read")), "", 1.5 * pages},
	} {
		if len(one.taken.Within) != 1 {
			t.Errorf("%s: within the row whose trigger reads two tables at once run %v; want the one that reads much", name, one.taken.Within)
		}
		for id, inner := range one.taken.Within {
			if _, sent := one.taken.Calls[id]; sent || inner.Said != one.said || inner.Pages < pages || inner.Pages > one.whole {
				t.Errorf("%s: the statement of the trigger is %+v, sent by the server: %v; want %q with the %v pages of the notes and no more than %v", name, inner, sent, one.said, pages, one.whole)
			}
		}
	}
}

func TestWhatTheServerSendsWhileNobodyAsksIsNoPartOfARequest(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	bench, server := opened(t, 0)
	if err := onesource.Named(ctx, bench.DB); err != nil {
		t.Skip("PostgreSQL counts no statements here: ", err)
	}
	mustExec(t, bench.DB, `create extension if not exists pg_stat_statements`)
	if err := onesource.ListenWhile(bench, func() error { return server.tick(ctx) }); err != nil {
		t.Fatal(err)
	}
	taken := lightRow(t, bench)
	var ticks, writes string
	if err := bench.DB.QueryRow(ctx, `select max(queryid::text) filter (where query like 'select count(*) from notes where id < %'), max(queryid::text) filter (where query like 'insert into light %')
		from pg_stat_statements where toplevel and dbid = (select oid from pg_database where datname = current_database())`).Scan(&ticks, &writes); err != nil {
		t.Fatal(err)
	}
	if _, counts := taken.Calls[ticks]; counts || taken.Calls[writes] != 1 {
		t.Errorf("one request sends %v; want the write %s once, and not %s, which the server sends by itself", taken.Calls, writes, ticks)
	}
}

func TestATriggerAtTheEndOfATransactionMakesARequestDearer(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	bench, _ := opened(t, 0)
	if err := onesource.Named(ctx, bench.DB); err != nil {
		t.Skip("PostgreSQL counts no statements here: ", err)
	}
	mustExec(t, bench.DB, `create extension if not exists pg_stat_statements`)
	mustExec(t, bench.DB, `alter table notes drop constraint notes_pkey`)
	if err := bench.Listen(ctx, time.Millisecond); err != nil {
		t.Fatal(err)
	}
	hours := func() []onesource.Hour {
		taken := lightRow(t, bench)
		if taken.RequestMs <= 0 {
			t.Errorf("one request took %v ms", taken.RequestMs)
		}
		hour := onesource.Hour{Numbers: []onesource.Number{{Name: number, Subject: subject, Value: 1}}, Requests: map[string]onesource.Taken{subject: taken}}
		return []onesource.Hour{hour, hour, hour}
	}
	before := hours()
	mustExec(t, bench.DB, `create constraint trigger at_the_end after insert on light deferrable initially deferred for each row execute function read_all()`)
	after := hours()
	var pages float64
	if err := bench.DB.QueryRow(ctx, `select (pg_relation_size('notes') / current_setting('block_size')::int)::float8`).Scan(&pages); err != nil {
		t.Fatal(err)
	}
	if got := onesource.JudgeRuns(before, before, nil)[0]; !got.Pass {
		t.Errorf("the same request against itself: %+v", got)
	}
	got := onesource.JudgeRuns(before, after, nil)[0]
	if got.Pass || got.Open || len(got.Requests) != 1 || got.Requests[0].PagesHead-got.Requests[0].PagesOriginal < pages {
		t.Fatalf("a trigger that reads %v pages at the end: %+v; want a request that is dearer by them", pages, got)
	}
	var named []string
	for _, pair := range got.Requests[0].Differ {
		var original float64
		if pair.Original != nil {
			original = pair.Original.Pages
		}
		if pair.Head != nil && pair.Head.Pages-original >= pages {
			named = append(named, string(pair.Why))
		}
	}
	if !slices.Equal(named, []string{"only the head sends it"}) {
		t.Errorf("the statement of the trigger is named by %q in %+v", named, got.Requests[0].Differ)
	}
}

func TestAListWhoseLargestItemIsEmptyEndsTheRun(t *testing.T) {
	t.Parallel()
	bench, _ := opened(t, 1000)
	empty := notes("")
	empty.Target.ID = "nobody"
	if _, err := bench.See(context.Background(), []onesource.Asked{empty}); err == nil || !strings.Contains(err.Error(), "no row for its largest item") {
		t.Errorf("the run ends with %v", err)
	}
	empty.Target.Largest = false
	if _, err := bench.See(context.Background(), []onesource.Asked{empty}); err != nil {
		t.Errorf("a smaller item without a row: %v", err)
	}
}
