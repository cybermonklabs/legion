package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	dispatchapi "github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func planPhaseAsTheRunDoes(t *testing.T, database *store.Store, doc mixDocument, rec copyRecord, copies int) *mixSetup {
	t.Helper()
	ctx := context.Background()
	first, err := planMixSetup(mixReplayOptions{rate: 1, sessions: 1, hour: mixHourDay, rngSeed: 7, phaseCopies: copies}, doc, "", rec, "", mixPools{})
	if err != nil {
		t.Fatal(err)
	}
	st := &step{cfg: runConfig{mixReplay: first}, lg: log.New(io.Discard, "", 0)}
	st.cfg.ep.pg = isolatedTestDatabaseURL(t, ctx, database)
	if err := st.prepareMix(ctx); err != nil {
		t.Fatal(err)
	}
	return st.mix.setup
}

// TestThePhasesCopiesWriteTheReplicasOfOneItem: on a copy of the seed at multiple 10, whose items
// none of the day's recorded IDs name, the copies of one arrival of the phase write the replicas
// of one item: at 10 copies, copy k names replica k of the item whose replica 0 copy 1 names; at 1
// copy, every write names an item of replica 0. A plan and a step name their issue's replica, a
// claim its issue, an approval request the replica of its document, and an Inbox dismissal, whose
// body names its thread, the replica of its thread. A refused plan, drawn for the day's share of
// refusals, is one item's replica too.
func TestThePhasesCopiesWriteTheReplicasOfOneItem(t *testing.T) {
	t.Parallel()
	measureRowSecuritySeeds(t)
	if !t.Failed() {
		return
	}
	database, _, start, end := seedTestDatabase(t)
	ctx := context.Background()
	rec, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{Multiple: 10, PrivateProjects: []string{}, SkipMigrate: true,
		RecoveryPoint: start, WriteTargetsFrom: time.Unix(0, 0).UTC(), WriteTargetsTo: end.Add(time.Second)})
	if err != nil {
		t.Fatal(err)
	}
	const approvals, dismissals = "/api/v1/artifacts/{id}/approval-requests", "/api/v1/me/inbox/dismiss"
	issues := spreadOf("key", []string{"INFRA-101", "INFRA-202"})
	ids := spreadOf("id", []string{"5b1f6c1e-2a3d-4e5f-8a9b-0c1d2e3f4a5b"})
	write := func(mount string, keys ...mixKeySpread) mixRoute {
		method, pattern, _ := strings.Cut(mount, " ")
		r := readRoute(method, pattern, 2*mixRefuseAbove, keys...)
		r.Kind = kindWrite
		return r
	}
	plans := write("PUT /api/v1/issues/{key}/plans/{id}", issues, ids)
	plans.Statuses = map[string]float64{"2xx": 1, "4xx": 1}
	dismiss := write("POST " + dismissals)
	dismiss.CallerKinds = map[string]float64{mixPersonKind: dismiss.RequestsPerDay}
	doc := mixDocument{Schema: mixSchema, FamiliesVersion: familiesVersion, Routes: []mixRoute{
		plans, write("PUT /api/v1/issues/{key}/steps/{id}", issues, ids),
		write("POST /api/v1/issues/{key}/claim", issues), write("POST "+approvals, ids), dismiss}}
	spans := rec.projectSpans()
	sourceOf := func(key string) (string, int) {
		project, number, err := splitIssueKey(key)
		if err != nil || spans[project] == 0 {
			t.Fatalf("%q names no issue of the copy's projects %v", key, spans)
		}
		replica := (number - 1) / spans[project]
		return project + "-" + strconv.Itoa(number-replica*spans[project]), replica
	}
	for _, copies := range []int{1, 10} {
		s := planPhaseAsTheRunDoes(t, database, doc, *rec, copies)
		d := newMixDrawer(s, s.sessionIDs(), 1, func() int64 { return 1 })
		checked := map[string][]int{}
		check := func(name string, k int) {
			if checked[name] == nil {
				checked[name] = make([]int, copies)
			}
			checked[name][k]++
		}
		for seed := uint64(1); seed <= 60; seed++ {
			var item, document, thread string
			reqs, held := d.drawCopies(seed)
			if len(reqs) != copies || len(held) != copies {
				t.Fatalf("at %d copies, arrival %d drew %d copies (%d held flags)", copies, seed, len(reqs), len(held))
			}
			if !held[0] {
				continue
			}
			for k, req := range reqs {
				if !held[k] {
					t.Fatalf("at %d copies, copy %d of arrival %d (%s) holds no item, though copy 1 does", copies, k+1, seed, req.entry.Name)
				}
				if req.entry.Route == dismissals {
					threads, _ := req.body.(map[string]any)["threads"].([]string)
					if len(threads) != 1 {
						t.Fatalf("at %d copies, copy %d of arrival %d dismisses %v, want one thread", copies, k+1, seed, req.body)
					}
					named := strings.TrimPrefix(threads[0], "reply:")
					if k == 0 {
						thread = named
						var twins int
						if err := database.Pool.QueryRow(ctx, `select count(*) from user_threads where thread_id = $1::uuid`, copyReplicaID(thread, 1)).Scan(&twins); err != nil || twins == 0 {
							t.Fatalf("at %d copies, copy 1 of arrival %d dismisses the thread %s, which is no thread of replica 0 (%d rows of its replica 1, %v)", copies, seed, thread, twins, err)
						}
					} else if want := copyReplicaID(thread, k); named != want {
						t.Fatalf("at %d copies, copy %d of arrival %d dismisses the thread %s, want replica %d of copy 1's %s, %s", copies, k+1, seed, named, k, thread, want)
					}
					check(req.entry.Name, k)
					continue
				}
				key := strings.Split(req.path, "/")[4]
				if req.entry.Route == approvals {
					if k == 0 {
						document = key
					} else if want := copyReplicaID(document, k); key != want {
						t.Fatalf("at %d copies, copy %d of arrival %d names the document %s, want replica %d of copy 1's %s, %s", copies, k+1, seed, key, k, document, want)
					}
					if err := database.Pool.QueryRow(ctx, `select issue_key from artifacts where id = $1::uuid`, key).Scan(&key); err != nil {
						t.Fatalf("the document %s of %s: %v", key, req.path, err)
					}
				}
				source, replica := sourceOf(key)
				if k == 0 {
					item = source
				}
				if replica != k || source != item {
					t.Fatalf("at %d copies, copy %d of arrival %d (%s %v) names %s, replica %d of %s, want replica %d of %s", copies, k+1, seed, req.entry.Name, req.body, req.path, replica, source, k, item)
				}
				check(req.entry.Name, k)
				if body, _ := req.body.(map[string]any); req.entry.Route == plans.Route && body["generation"] == 0 {
					check("a refused plan", k)
				}
			}
		}
		names := []string{"a refused plan"}
		for _, e := range s.entries {
			names = append(names, e.Name)
		}
		for _, name := range names {
			for k := range copies {
				if checked[name] == nil || checked[name][k] == 0 {
					t.Errorf("at %d copies, no arrival's copy %d wrote %s", copies, k+1, name)
				}
			}
		}
		t.Logf("at %d copies each copy wrote %v", copies, checked)
	}
}

const rowsecTriggers = `do $$
declare
  found record;
begin
  for found in
    select t.tgrelid::regclass as of, t.tgname as name from pg_catalog.pg_trigger t
    where not t.tgisinternal and t.tgparentid = 0
      and t.tgname in ('zz_row_security_stamp', 'zz_row_security_stamp_unfilled', 'zz_row_security_propagate')
  loop
    execute format('alter table %s STATE trigger %I', found.of, found.name);
  end loop;
end
$$`

func rowsecSay(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "ROWSEC "+format+"\n", args...)
}

func rowsecSet(t *testing.T, database *store.Store, on bool) {
	t.Helper()
	state := "disable"
	if on {
		state = "enable"
	}
	if _, err := database.Pool.Exec(t.Context(), strings.ReplaceAll(rowsecTriggers, "STATE", state)); err != nil {
		t.Fatal(err)
	}
}

func rowsecSeed(t *testing.T, on, tracked bool, name string) *store.Store {
	t.Helper()
	ctx := t.Context()
	database := storetest.Open(t)
	if !on {
		rowsecSet(t, database, false)
	}
	if tracked {
		if _, err := database.Pool.Exec(ctx, `do $$ begin execute format('alter database %I set track_functions = ''pl''', current_database()); end $$`); err != nil {
			rowsecSay("no function statistics: %v", err)
		}
	}
	database.Pool.Reset()
	handler, stop := newStoppableAgentTestServer(t, database, func(*dispatchapi.DepsInput) {})
	defer stop()
	srv := httptest.NewServer(handler)
	defer srv.Close()
	rowsecSay("seed begins %s on=%v tracked=%v", name, on, tracked)
	began := time.Now()
	if _, err := seed(ctx, newAPI(srv.URL, mixAgentToken, 4), seedTestProjects, 2, 2); err != nil {
		t.Fatal(err)
	}
	rowsecSay("seed ends %s on=%v tracked=%v ms=%d", name, on, tracked, time.Since(began).Milliseconds())
	return database
}

func rowsecRows(t *testing.T, database *store.Store, name, query string) {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), query)
	if err != nil {
		t.Fatal(err)
	}
	found, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range found {
		rowsecSay("%s %s", name, row)
	}
}

func measureRowSecuritySeeds(t *testing.T) {
	t.Helper()
	for round := range 3 {
		rowsecSeed(t, round%2 == 0, false, fmt.Sprint(round, "a"))
		rowsecSeed(t, round%2 == 1, false, fmt.Sprint(round, "b"))
	}
	database := rowsecSeed(t, true, true, "tracked")
	if _, err := database.Pool.Exec(t.Context(), `select pg_sleep(1.5)`); err != nil {
		t.Fatal(err)
	}
	rowsecRows(t, database, "functions", `select format('rowsec=%s functions=%s calls=%s self_ms=%s', funcname like '%row_security%', count(*), sum(calls), round(sum(self_time)::numeric, 1))
		from pg_catalog.pg_stat_user_functions group by funcname like '%row_security%'`)
	rowsecRows(t, database, "function", `select format('%s calls=%s self_ms=%s total_ms=%s', funcname, calls, round(self_time::numeric, 1), round(total_time::numeric, 1))
		from pg_catalog.pg_stat_user_functions order by self_time desc limit 25`)
	rowsecRows(t, database, "written", `select format('%s inserts=%s updates=%s', relname, n_tup_ins, n_tup_upd)
		from pg_catalog.pg_stat_user_tables order by n_tup_ins + n_tup_upd desc limit 20`)
}

type rowsecStatement struct{ table, name, sql string }

type rowsecPlan struct {
	Execution float64 `json:"Execution Time"`
	Triggers  []struct {
		Name  string  `json:"Trigger Name"`
		Time  float64 `json:"Time"`
		Calls float64 `json:"Calls"`
	} `json:"Triggers"`
}

const rowsecInsert = `with
	of as (select $1::text::regclass as rel),
	fks as (select distinct unnest(conkey) as attnum from pg_catalog.pg_constraint, of where conrelid = of.rel and contype = 'f'),
	cols as (
		select a.attnum, a.attname, format_type(a.atttypid, null) as typ, fks.attnum is not null as fk
		from pg_catalog.pg_attribute a join of on a.attrelid = of.rel left join fks on fks.attnum = a.attnum
		where a.attnum > 0 and not a.attisdropped and a.attgenerated = ''),
	keys as (select indexrelid, unnest(indkey::int2[]) as attnum from pg_catalog.pg_index, of where indrelid = of.rel and indisunique),
	fresh as (
		select distinct on (keys.indexrelid) cols.attnum from keys join cols using (attnum)
		where cols.typ in ('uuid', 'bigint', 'integer', 'text')
		order by keys.indexrelid, cols.fk, array_position(array['uuid', 'bigint', 'integer', 'text'], cols.typ), cols.attnum)
	select format('insert into %s (%s) overriding system value select %s from (select * from %s limit 1) was', $1::text,
		string_agg(quote_ident(attname), ', ' order by attnum),
		string_agg(case when attnum not in (select attnum from fresh) then 'was.' || quote_ident(attname)
			when typ = 'uuid' then 'gen_random_uuid()'
			when typ = 'text' then 'was.' || quote_ident(attname) || ' || gen_random_uuid()::text'
			else 'was.' || quote_ident(attname) || ' + 1000000 + (random() * 1000000)::int' end, ', ' order by attnum), $1::text)
	from cols`

const rowsecUpdate = `with
	of as (select $1::text::regclass as rel),
	keys as (select unnest(indkey::int2[]) as attnum from pg_catalog.pg_index, of where indrelid = of.rel and indisprimary),
	named as (select distinct unnest(tgattr::int2[]) as attnum from pg_catalog.pg_trigger, of where tgrelid = of.rel and tgname = 'zz_row_security_stamp'),
	cols as (
		select a.attnum, a.attname, named.attnum is not null as stamped
		from pg_catalog.pg_attribute a join of on a.attrelid = of.rel left join named on named.attnum = a.attnum
		where a.attnum > 0 and not a.attisdropped and a.attgenerated = '' and a.attidentity = '' and a.attnum not in (select attnum from keys)),
	pick as (
		select attname from cols where stamped = $2::bool
		order by array_position(array['body', 'title', 'text', 'payload', 'updated_at', 'project_key'], attname::text) nulls last, attnum limit 1),
	id as (select string_agg(quote_ident(attname), ', ' order by a.attnum) as list from pg_catalog.pg_attribute a join of on a.attrelid = of.rel join keys on keys.attnum = a.attnum)
	select format('update %s set %I = %I where (%s) = (select %s from %s limit 1)', $1::text, pick.attname, pick.attname, id.list, id.list, $1::text) from pick, id where id.list is not null`

func rowsecMedian(of []float64) float64 {
	if len(of) == 0 {
		return -1
	}
	sorted := slices.Sorted(slices.Values(of))
	return sorted[len(sorted)/2]
}

func measureRowSecurityStatements(t *testing.T) {
	t.Helper()
	ctx := t.Context()
	database := rowsecSeed(t, true, false, "statements")
	var tables []string
	rows, err := database.Pool.Query(ctx, `select format('public.%I', c.relname) from pg_catalog.pg_class c join pg_catalog.pg_namespace n on n.oid = c.relnamespace
		left join pg_catalog.pg_stat_user_tables s on s.relid = c.oid
		where n.nspname = 'public' and (c.relname in ('comments', 'events', 'graph_tuples', 'graph_nodes', 'issues', 'artifact_versions', 'artifacts', 'refs', 'search_items_queue', 'request_keys')
			or c.relname in (select relname from pg_catalog.pg_stat_user_tables order by n_tup_ins + n_tup_upd desc limit 8))
			and c.relkind in ('r', 'p') order by 1`)
	if err == nil {
		tables, err = pgx.CollectRows(rows, pgx.RowTo[string])
	}
	if err != nil {
		t.Fatal(err)
	}
	dsn := isolatedTestDatabaseURL(t, ctx, database)
	var statements []rowsecStatement
	for _, table := range tables {
		var triggers string
		if err := database.Pool.QueryRow(ctx, `select coalesce(string_agg(tgname, ', ' order by tgname), 'none') from pg_catalog.pg_trigger where tgrelid = $1::text::regclass and not tgisinternal`, table).Scan(&triggers); err != nil {
			t.Fatal(err)
		}
		rowsecSay("triggers %s: %s", table, triggers)
		for _, made := range []struct {
			name, query string
			args        []any
		}{{"insert", rowsecInsert, []any{table}}, {"update", rowsecUpdate, []any{table, false}}, {"update-stamped", rowsecUpdate, []any{table, true}}} {
			var sql string
			if err := database.Pool.QueryRow(ctx, made.query, made.args...).Scan(&sql); err != nil {
				rowsecSay("leaves out %s %s: %v", table, made.name, err)
				continue
			}
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			_, failed := tx.Exec(ctx, sql)
			if err := tx.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			if failed != nil {
				rowsecSay("leaves out %s %s: %v", table, made.name, failed)
				continue
			}
			rowsecSay("statement %s %s: %s", table, made.name, sql)
			statements = append(statements, rowsecStatement{table, made.name, sql})
		}
	}
	const connections, each, plain = 3, 12, 12
	for block, on := range []bool{true, false, true, false} {
		rowsecSet(t, database, on)
		for _, s := range statements {
			var first, second, warm, triggers, firstTriggers, bare []float64
			calls := map[string]float64{}
			for range connections {
				conn, err := pgx.Connect(ctx, dsn)
				if err != nil {
					t.Fatal(err)
				}
				for i := range each + plain {
					tx, err := conn.Begin(ctx)
					if err != nil {
						t.Fatal(err)
					}
					if i >= each {
						began := time.Now()
						if _, err := tx.Exec(ctx, s.sql); err != nil {
							t.Fatal(err)
						}
						bare = append(bare, float64(time.Since(began).Microseconds())/1000)
					} else {
						var raw []byte
						if err := tx.QueryRow(ctx, "explain (analyze, timing, format json) "+s.sql).Scan(&raw); err != nil {
							t.Fatal(err)
						}
						var plans []rowsecPlan
						if err := json.Unmarshal(raw, &plans); err != nil {
							t.Fatal(err)
						}
						var zz float64
						for _, trigger := range plans[0].Triggers {
							if strings.HasPrefix(trigger.Name, "zz_row_security") {
								zz += trigger.Time
								calls[trigger.Name] += trigger.Calls
							}
						}
						switch {
						case i == 0:
							first, firstTriggers = append(first, plans[0].Execution), append(firstTriggers, zz)
						case i < 6:
							second = append(second, plans[0].Execution)
						default:
							warm, triggers = append(warm, plans[0].Execution), append(triggers, zz)
						}
					}
					if err := tx.Rollback(ctx); err != nil {
						t.Fatal(err)
					}
				}
				if err := conn.Close(ctx); err != nil {
					t.Fatal(err)
				}
			}
			rowsecSay("cost block=%d on=%v %s %s first_ms=%.3f of_it_zz=%.3f n=%d | 2nd_to_6th_ms=%.3f n=%d | warm_ms=%.3f of_it_zz=%.3f n=%d | without_explain_ms=%.3f n=%d | zz_calls=%v",
				block, on, s.table, s.name, rowsecMedian(first), rowsecMedian(firstTriggers), len(first), rowsecMedian(second), len(second), rowsecMedian(warm), rowsecMedian(triggers), len(warm), rowsecMedian(bare), len(bare), calls)
		}
	}
}
