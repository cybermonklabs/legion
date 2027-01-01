package onesource_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	bursts int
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

func (k *keeper) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	fail := func(err error) {
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
		}
	}
	if err := k.tick(r.Context()); err != nil {
		fail(err)
		return
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if r.Method == http.MethodPost {
		if k.posts++; k.posts == k.bursts {
			if _, err := k.conn.Exec(r.Context(), `select count(filler) from notes`); err != nil {
				fail(err)
				return
			}
		}
		_, err := k.conn.Exec(r.Context(), `insert into `+strings.TrimPrefix(r.URL.Path, "/")+` values (1)`)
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
	item, err := bench.List(ctx, notes("notes"), first)
	if err != nil {
		t.Fatal(err)
	}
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

func TestTheRequestsPagesAreThoseOfAllItsStatements(t *testing.T) {
	t.Parallel()
	before := map[string]onesource.Use{"1": {Calls: 4, Pages: 10}, "2": {Calls: 1, Pages: 5}, "not asked": {Calls: 9, Pages: 90}, "a look": {Calls: 1, Pages: 1}}
	now := map[string]onesource.Use{"1": {Calls: 5, Pages: 30}, "2": {Calls: 3, Pages: 12}, "new": {Calls: 1, Pages: 3}, "not asked": {Calls: 9, Pages: 90}, "a look": {Calls: 2, Pages: 999}}
	if pages := onesource.PagesSince(before, now, map[string]onesource.Plan{"a look": {}}); pages != 30 {
		t.Errorf("the request read %v pages; want 20 and 7 and 3", pages)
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
	if err == nil || !strings.HasPrefix(err.Error(), "the notes: the server answered from its memory") {
		t.Errorf("the run ends with %v", err)
	}
	if _, err := bench.See(context.Background(), []onesource.Asked{notes("")}); err != nil {
		t.Errorf("a list that the server does not keep: %v", err)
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
	item, err := bench.List(ctx, one, seen["the notes by statement/#1"])
	if err != nil {
		t.Fatal(err)
	}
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

func TestAStatementThatTheServerSendsByItselfFindsTheSettingsOfItsTransaction(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	bench, server := opened(t, 0)
	const many = 6
	turns := func(whole bool) error {
		server.mu.Lock()
		defer server.mu.Unlock()
		return pgx.BeginFunc(ctx, server.conn, func(tx pgx.Tx) error {
			for n := range many {
				if _, err := tx.Exec(ctx, fmt.Sprintf(`select set_config('measured.before_%d', current_setting('statement_timeout'), true)`, n)); err != nil {
					return err
				}
				if !whole {
					break
				}
				if _, err := tx.Exec(ctx, fmt.Sprintf(`select set_config('statement_timeout', current_setting('measured.before_%d'), true)`, n)); err != nil {
					return err
				}
			}
			_, err := tx.Exec(ctx, `select count(*) from notes where id < 7`)
			return err
		})
	}
	if err := onesource.ListenWhile(bench, func() error { return errors.Join(turns(true), turns(false)) }); err != nil {
		t.Fatal(err)
	}
	quiet, err := onesource.QuietOf(ctx, bench)
	if err != nil || len(quiet) != 1 {
		t.Errorf("%d plans, %v; want the one of the count", len(quiet), err)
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
	server.bursts = 5
	mustExec(t, bench.DB, `create function read_once() returns trigger language plpgsql as $$ begin if (select count(*) from light) = 4 then perform count(filler) from notes; end if; return null; end $$`)
	mustExec(t, bench.DB, `create trigger the_first_that_counts after insert on light for each row execute function read_once()`)
	if err := onesource.ListenWhile(bench, func() error { return server.tick(ctx) }); err != nil {
		t.Fatal(err)
	}
	var pages float64
	if err := bench.DB.QueryRow(ctx, `select (pg_relation_size('notes') / current_setting('block_size')::int)::float8`).Scan(&pages); err != nil {
		t.Fatal(err)
	}
	into := func(table string) onesource.Write {
		return onesource.Write{Name: onesource.Word("a row for " + table), Make: func(_ context.Context, _ *onesource.Shop, n int) ([]onesource.Call, error) {
			calls := make([]onesource.Call, n)
			for i := range calls {
				calls[i] = onesource.Call{Method: http.MethodPost, Path: "/" + table}
			}
			return calls, nil
		}}
	}
	items, err := bench.Writes(ctx, &onesource.Shop{}, []onesource.Write{into("light"), into("heavy")}, "a place", true)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 || items[0].Pages > pages/10 || items[1].Pages < pages || items[1].Pages > pages*3/2 {
		t.Errorf("%v pages for a plain row and %v for one whose trigger reads the %v pages of the notes", items[0].Pages, items[1].Pages, pages)
	}
	for _, item := range items {
		if item.Runs != 3 || item.Limit != 500 || item.Median <= 0 || item.Median != item.Request || len(item.Plans) == 0 {
			t.Errorf("the item is %+v", item)
		}
	}
	var made int
	if err := bench.DB.QueryRow(ctx, `select count(*) from heavy`).Scan(&made); err != nil || made != 6 {
		t.Errorf("%d rows, %v; want one for each request and none by a plan", made, err)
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
	taken, err := bench.Takes(ctx, func(ctx context.Context) error {
		_, err := bench.Client.Do(ctx, onesource.Call{Method: http.MethodPost, Path: "/light"})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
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
		taken, err := bench.Takes(ctx, func(ctx context.Context) error {
			_, err := bench.Client.Do(ctx, onesource.Call{Method: http.MethodPost, Path: "/light"})
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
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
	if got := onesource.JudgeRuns(before, before)[0]; !got.Pass {
		t.Errorf("the same request against itself: %+v", got)
	}
	got := onesource.JudgeRuns(before, after)[0]
	if got.Pass || got.Open || len(got.Requests) != 1 || got.Requests[0].PagesHead-got.Requests[0].PagesOriginal < pages {
		t.Fatalf("a trigger that reads %v pages at the end: %+v; want a request that is dearer by them", pages, got)
	}
	var named []string
	for _, pair := range got.Requests[0].Differ {
		if pair.Head != nil && pair.Head.Pages >= pages {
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
