//go:build testhooks

package going_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	apiMoveGoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type barSeen struct {
	mu    sync.Mutex
	check string
	args  []any
	keep  bool
	plans []string
}

func (s *barSeen) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "newer.card_person") {
		s.mu.Lock()
		s.check, s.args = data.SQL, slices.Clone(data.Args)
		s.mu.Unlock()
	}
	return ctx
}
func (s *barSeen) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (s *barSeen) notice(_ *pgconn.PgConn, notice *pgconn.Notice) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.keep && strings.Contains(notice.Message, "Query Text:") && !strings.Contains(notice.Message, "pg_stat_statements") {
		s.plans = append(s.plans, notice.Message)
	}
}

func (s *barSeen) record(on bool) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	plans := s.plans
	s.keep, s.plans = on, nil
	return plans
}

type barAnswerer struct{ entered, release chan struct{} }

func (a *barAnswerer) Run(ctx context.Context, _ going.Request, emit func(going.Event) error) error {
	a.entered <- struct{}{}
	select {
	case <-a.release:
	case <-ctx.Done():
		return ctx.Err()
	}
	for _, frame := range []going.Event{going.Text("The pelicans "), going.Text("arrive "), going.Text("in spring."), going.End(4, 1)} {
		if err := emit(frame); err != nil {
			return err
		}
	}
	return nil
}

const barSeed = `
set session_replication_role = replica;
set synchronous_commit = off;
set statement_timeout = 0;
set lock_timeout = 0;
insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, project_key)
  select k.kind, md5('bar-' || k.kind || n)::uuid::text || k.tail, k.kind, 'project', 'live', now() - n * interval '1 minute', jsonb_build_object('kind', 'user', 'id', 'p' || n % 50), n, 'GOI'
  from (values ('comment', 120000, ''), ('ask', 25000, ''), ('artifact', 5000, ''), ('session', 30000, ''), ('block', 150000, '#b')) k (kind, many, tail), generate_series(1, k.many) n;
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
  select n.kind, n.id, f.kind, f.to_kind, f.to_id, n.made_at, '{}'::jsonb, n.source_event from graph_nodes n
  cross join lateral (values ('authored_by', 'person', n.made_by ->> 'id'), ('state', 'value', 'live'), ('visibility', 'value', 'project'), ('project', 'value', 'GOI'),
    ('owned_by', 'artifact', md5('bar-artifact' || n.source_event % 5000)::uuid::text)) f (kind, to_kind, to_id)
  where n.kind in ('comment', 'ask', 'artifact', 'session', 'block') and n.source_event > 0
  on conflict do nothing;
create temp table run as select n, md5('bar-run-' || n)::uuid as id, now() - n * interval '10 minutes' as at from generate_series(1, 30) n;
insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, attributes)
  select 'interaction', id::text, 'interaction', 'author', 'live', at, jsonb_build_object('kind', 'user', 'id', 'p' || n % 50), 0,
    jsonb_build_object('source', 'going_runs', 'conversation', id::text) from run;
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
  select 'interaction', id::text, f.kind, f.to_kind, f.to_id, at, '{}'::jsonb, 0 from run
  cross join lateral (values ('authored_by', 'person', 'p' || n % 50), ('source', 'value', 'going_runs'), ('conversation', 'value', id::text)) f (kind, to_kind, to_id)
  on conflict do nothing;
insert into going_runs (id, author_login, words, created_at, finished_at, conversation_id, state, shape, level, mode)
  select id, 'p' || n % 50, 'why ' || n, at, at + interval '1 minute', id, 'done', 1, 'standard', 'ask' from run;
`

const barAnswers = `
drop table if exists answer;
create temp table answer as select n, md5('bar-answer-' || n)::uuid as id, now() - interval '5 minutes' - (n %% 2400) * interval '1 second' as at from generate_series(%d, %d) n;
insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, project_key, attributes)
  select 'interaction', id::text, 'interaction', 'author', '%s', at, jsonb_build_object('kind', 'user', 'id', 'p' || n %% 50), 0, 'GOI',
    jsonb_build_object('source', 'going_requests', 'words', 'why ' || n, 'ends_at', at + interval '1 minute') from answer;
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
  select 'interaction', id::text, f.kind, f.to_kind, f.to_id, at, '{}'::jsonb, 0 from answer
  cross join lateral (values (1, 'authored_by', 'person', 'p' || n %% 50), (2, 'source', 'value', 'going_requests'), (3, 'words', 'value', 'why ' || n), (4, 'state', 'value', 'live'),
    (5, 'frame', 'value', jsonb_build_object('sequence', 1, 'name', 'text', 'data', '{"text": "part 1"}'::jsonb)::text),
    (6, 'frame', 'value', jsonb_build_object('sequence', 2, 'name', 'text', 'data', '{"text": "part 2"}'::jsonb)::text),
    (7, 'frame', 'value', jsonb_build_object('sequence', 3, 'name', 'text', 'data', '{"text": "part 3"}'::jsonb)::text),
    (8, 'frame', 'value', jsonb_build_object('sequence', 4, 'name', 'end', 'data', '{"searches": 1}'::jsonb)::text)) f (place, kind, to_kind, to_id) order by n, f.place
  on conflict do nothing;
`

const barRows = `
insert into going_requests (id, author, project, words, created_at, ends_at, card_person)
  select id, jsonb_build_object('kind', 'user', 'id', 'p' || n % 50), 'GOI', 'why ' || n, at, at + interval '1 minute', 'p' || n % 50 from answer;
insert into going_events (request_id, sequence, name, data, created_at)
  select id, s, case s when 4 then 'end' else 'text' end, jsonb_build_object('text', 'part ' || s), at from answer, generate_series(1, 4) s;
`

func TestBarReadsScratch(t *testing.T) {
	seen := &barSeen{}
	database := storetest.Reopened(t, storetest.Open(t), func(config *pgxpool.Config) {
		config.ConnConfig.Tracer = seen
		config.ConnConfig.OnNotice = seen.notice
	})
	answerer := &barAnswerer{entered: make(chan struct{}, 64), release: make(chan struct{})}
	handler, _, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: database, Answerer: answerer, Clock: clocktest.Held()})
	rig := testserver.GoingRoutesRig{Handler: handler, Server: testserver.DirectServer(deps), Database: database}
	testserver.SeedGoingProject(t, handler, "GOI")
	pool := database.Pool
	seed, err := pgx.ConnectConfig(t.Context(), pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatal(err)
	}
	defer seed.Close(context.Background())
	began := time.Now()
	say := func(format string, args ...any) { fmt.Printf("BAR "+format+"\n", args...) }
	script := func(sql string) {
		t.Helper()
		if _, err := seed.PgConn().Exec(t.Context(), sql).ReadAll(); err != nil {
			t.Fatalf("%.120s: %v", strings.TrimSpace(sql), err)
		}
		say("after %s: %.60s", time.Since(began).Round(time.Second), strings.Join(strings.Fields(sql), " "))
	}
	script(`create extension if not exists pg_stat_statements`)
	var name string
	if err := seed.QueryRow(t.Context(), `select quote_ident(current_database())`).Scan(&name); err != nil {
		t.Fatal(err)
	}
	for _, setting := range []string{"pg_stat_statements.track = 'all'", "session_preload_libraries = 'auto_explain'", "auto_explain.log_min_duration = 0", "auto_explain.log_nested_statements = on",
		"auto_explain.log_analyze = on", "auto_explain.log_buffers = on", "auto_explain.log_timing = off", "auto_explain.log_level = notice"} {
		script(`alter database ` + name + ` set ` + setting)
	}
	rows, err := seed.Query(t.Context(), `select 'drop trigger ' || quote_ident(tgname) || ' on ' || tgrelid::regclass::text
		from pg_trigger where tgname like 'hand\_written\_%' and not tgisinternal and tgparentid = 0`)
	if err != nil {
		t.Fatal(err)
	}
	drops, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	for _, drop := range drops {
		script(drop)
	}
	script(barSeed)
	script(fmt.Sprintf(barAnswers, 900001, 900007, "gone"))

	type use struct {
		Text         string
		Top          bool
		Calls, Pages float64
	}
	counted := func() map[string]use {
		rows, err := seed.Query(t.Context(), `select toplevel::text || '/' || queryid::text, max(query), bool_and(toplevel), sum(calls)::float8, sum(shared_blks_hit + shared_blks_read)::float8
			from pg_stat_statements where queryid is not null and dbid = (select oid from pg_database where datname = current_database())
			and query not like '%pg_stat_%' group by 1`)
		if err != nil {
			t.Fatal(err)
		}
		all := map[string]use{}
		var id string
		var one use
		if _, err := pgx.ForEachRow(rows, []any{&id, &one.Text, &one.Top, &one.Calls, &one.Pages}, func() error { all[id] = one; return nil }); err != nil {
			t.Fatal(err)
		}
		return all
	}
	median := func(values []float64) float64 {
		slices.Sort(values)
		return values[len(values)/2]
	}
	id := func(what string, status int, response interface{ Result() *http.Response }) string {
		t.Helper()
		answer := response.Result()
		if answer.StatusCode != status {
			t.Fatalf("%s: status %d", what, answer.StatusCode)
		}
		var made struct {
			ID string `json:"id"`
		}
		if err := json.NewDecoder(answer.Body).Decode(&made); err != nil {
			t.Fatal(err)
		}
		return made.ID
	}
	ask := func() string {
		run := id("ask", http.StatusCreated, rig.Ask(t, "alice", map[string]any{"words": "when do the pelicans arrive?"}))
		select {
		case <-answerer.entered:
		case <-time.After(30 * time.Second):
			t.Fatalf("the answer of run %s does not begin", run)
		}
		return run
	}
	finish := func(run string) {
		select {
		case answerer.release <- struct{}{}:
		case <-time.After(30 * time.Second):
			t.Fatalf("the answer of run %s does not go on", run)
		}
		rig.AwaitTerminal(t, run)
		time.Sleep(20 * time.Millisecond)
	}
	queue := func() string {
		return id("queue", http.StatusCreated, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/going-runs", map[string]any{"words": "Look at it."}, "alice"))
	}
	stop := func(run string) {
		id("stop", http.StatusOK, apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/going-runs/"+run+"/state", map[string]any{"state": "stopped"}, "alice"))
	}
	var run string
	items := []struct {
		name               string
		before, run, after func()
		each               bool
	}{
		{"check", func() { run = ask() }, func() {
			seen.mu.Lock()
			sql, args := seen.check, slices.Clone(seen.args)
			seen.mu.Unlock()
			args[0] = run
			var reason string
			if err := pool.QueryRow(t.Context(), sql, args...).Scan(&reason); err != nil || reason != "" {
				t.Fatalf("the check answers %q, %v", reason, err)
			}
		}, func() { finish(run) }, true},
		{"stream", func() { run = ask(); finish(run) }, func() {
			if response := rig.Stream(t, run, "alice", ""); response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "event: end") {
				t.Fatalf("the stream answers %d %.200s", response.Code, response.Body.String())
			}
		}, func() {}, false},
		{"ask", func() {}, func() { run = ask() }, func() { finish(run) }, false},
		{"queue", func() {}, func() { run = queue() }, func() { stop(run) }, false},
		{"stop", func() { run = queue() }, func() { stop(run) }, func() {}, false},
	}
	texts := map[string]bool{}
	measure := func(state string, plans bool) {
		pool.Reset()
		var live, all, nodes, facts int
		if err := seed.QueryRow(t.Context(), `select (select count(*) from graph_nodes where kind = 'interaction' and state <> 'gone' and attributes ->> 'source' = 'going_requests'),
			(select count(*) from graph_nodes where kind = 'interaction'), (select count(*) from graph_nodes), (select count(*) from graph_tuples)`).Scan(&live, &all, &nodes, &facts); err != nil {
			t.Fatal(err)
		}
		say("STATE|%s|live %d of %d interactions|nodes %d|facts %d", state, live, all, nodes, facts)
		for _, item := range items {
			const warm, runs = 8, 11
			of := map[string][]use{}
			var sums []float64
			for turn := range warm + runs {
				item.before()
				last := turn == warm+runs-1
				if last {
					seen.record(true)
				}
				was := counted()
				item.run()
				now := counted()
				kept := seen.record(false)
				item.after()
				if turn < warm {
					continue
				}
				sum := 0.0
				for id, one := range now {
					one.Calls, one.Pages = one.Calls-was[id].Calls, one.Pages-was[id].Pages
					if one.Calls == 0 {
						continue
					}
					if item.each {
						one.Pages /= one.Calls
					}
					of[id] = append(of[id], one)
					if one.Top {
						sum += one.Pages
					}
				}
				sums = append(sums, sum)
				if last && (plans || item.name == "check") {
					for _, plan := range kept {
						fmt.Printf("PLAN|%s|%s|\nPLANTEXT %s\n", state, item.name, strings.ReplaceAll(plan, "\n", "\nPLANTEXT "))
					}
				}
			}
			say("ITEM|%s|%s|all statements of the top %.0f", state, item.name, median(sums))
			for id, all := range of {
				if 2*len(all) < runs {
					continue
				}
				calls, pages := make([]float64, runs), make([]float64, runs)
				for i, one := range all {
					calls[i], pages[i] = one.Calls, one.Pages
				}
				fmt.Printf("STMT|%s|%s|%s|%.0f|%.1f|%.300s\n", state, item.name, id, median(calls), median(pages), strings.Join(strings.Fields(all[0].Text), " "))
				if !texts[id] {
					texts[id] = true
					fmt.Printf("TEXT|%s|%s\n", id, strings.Join(strings.Fields(all[0].Text), " "))
				}
			}
		}
	}
	answers := func(from, to int) { script(fmt.Sprintf(barAnswers, from, to, "live") + barRows) }

	script(`vacuum analyze`)
	answers(1, 50)
	measure("old statistics, 50", true)
	script(`vacuum analyze`)
	measure("fresh, 50", true)
	answers(51, 1000)
	measure("old statistics, 1000", false)
	answers(1001, 13000)
	measure("old statistics, 13000", false)
	script(`vacuum analyze`)
	measure("fresh, 13000", true)
	script(`
		create temp table over as select md5('bar-answer-' || n)::uuid as id from generate_series(1001, 13000) n;
		delete from going_events where request_id in (select id from over);
		delete from going_requests where id in (select id from over);
		delete from graph_tuples where from_kind = 'interaction' and from_id in (select id::text from over);
		delete from graph_nodes where kind = 'interaction' and id in (select id::text from over);
		drop table over;`)
	script(`reindex index graph_nodes_interaction_live`)
	script(`vacuum analyze`)
	measure("fresh, 1000", false)
}

// TestBarPlansScratch prints the plan and the pages of the check and of the overdue list under several sets of statistics.
func TestBarPlansScratch(t *testing.T) {
	seen := &barSeen{}
	overdue := &barOverdue{}
	database := storetest.Reopened(t, storetest.Open(t), func(config *pgxpool.Config) {
		config.ConnConfig.Tracer = barTracers{seen, overdue}
	})
	answerer := &barAnswerer{entered: make(chan struct{}, 64), release: make(chan struct{})}
	handler, _, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: database, Answerer: answerer, Clock: clocktest.Held()})
	rig := testserver.GoingRoutesRig{Handler: handler, Server: testserver.DirectServer(deps), Database: database}
	testserver.SeedGoingProject(t, handler, "GOI")
	var asked struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(rig.Ask(t, "alice", map[string]any{"words": "when do the pelicans arrive?"}).Result().Body).Decode(&asked); err != nil {
		t.Fatal(err)
	}
	<-answerer.entered
	time.Sleep(300 * time.Millisecond)
	answerer.release <- struct{}{}
	rig.AwaitTerminal(t, asked.ID)
	if err := apiMoveGoing.SweepGoingRequestsForTest(t.Context(), database.Pool, nil); err != nil {
		t.Fatal(err)
	}
	seen.mu.Lock()
	check := seen.check
	seen.mu.Unlock()
	list := overdue.sql.Load().(string)
	seed, err := pgx.ConnectConfig(t.Context(), database.Pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatal(err)
	}
	defer seed.Close(context.Background())
	script := func(sql string) {
		t.Helper()
		if _, err := seed.PgConn().Exec(t.Context(), sql).ReadAll(); err != nil {
			t.Fatalf("%.120s: %v", strings.TrimSpace(sql), err)
		}
	}
	rows, err := seed.Query(t.Context(), `select 'drop trigger ' || quote_ident(tgname) || ' on ' || tgrelid::regclass::text
		from pg_trigger where tgname like 'hand\_written\_%' and not tgisinternal and tgparentid = 0`)
	if err != nil {
		t.Fatal(err)
	}
	drops, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	for _, drop := range drops {
		script(drop)
	}
	script(barSeed)
	script(fmt.Sprintf(barAnswers, 900001, 900060, "gone"))
	texts := []struct{ name, sql, args string }{{"check", check, "('%s', 'S', 'N')"}, {"overdue", list, "(null, 500)"}}
	const byPerson = `(select 1 from (select newer.state from going_request_nodes newer where newer.card_person = r.card_person
    and newer.created_at >= r.created_at and (newer.created_at, newer.id::uuid) > (r.created_at, r.id::uuid) offset 0) asked
    where asked.state <> 'gone')`
	const byTime = `(select 1 from going_request_facts newer where newer.card_person = r.card_person
    and newer.created_at >= r.created_at and (newer.created_at, newer.id::uuid) > (r.created_at, r.id::uuid))`
	if strings.Contains(check, byPerson) {
		check = strings.Replace(check, byPerson, byTime, 1)
		texts = append(texts, struct{ name, sql, args string }{"check of e01368691ebb", check, "('%s', 'S', 'N')"})
	}
	const fenced = `(select * from (select * from going_request_nodes where id = ($1::uuid)::text offset 0) node where state <> 'gone') r`
	if strings.Contains(check, fenced) {
		texts = append(texts, struct{ name, sql, args string }{"check before repair 1", strings.Replace(check, fenced, `going_request_facts r where r.id = $1::uuid::text`, 1), "('%s', 'S', 'N')"})
	}
	value := func(sql string) string {
		t.Helper()
		results, err := seed.PgConn().Exec(t.Context(), sql).ReadAll()
		if err != nil {
			t.Fatal(err)
		}
		return string(results[0].Rows[0][0])
	}
	newest := `select id from graph_nodes where kind = 'interaction' and state <> 'gone' and attributes ->> 'source' = 'going_requests' order by made_at desc limit 1`
	explain := func(state string, whole bool) {
		checked := value(newest)
		for _, mode := range []string{"custom", "generic"} {
			script(`deallocate all; set plan_cache_mode = force_` + mode + `_plan`)
			for at, text := range texts {
				name := fmt.Sprintf("p%d", at)
				args := text.args
				if strings.Contains(args, "%s") {
					args = fmt.Sprintf(args, checked)
				}
				script(`prepare ` + name + ` as ` + text.sql)
				var plan []string
				for range 3 {
					results, err := seed.PgConn().Exec(t.Context(), `explain (analyze, buffers, timing off) execute `+name+args).ReadAll()
					if err != nil {
						t.Fatal(err)
					}
					plan = plan[:0]
					for _, row := range results[0].Rows {
						plan = append(plan, string(row[0]))
					}
				}
				pages := ""
				var scans []string
				for _, line := range plan {
					if pages == "" && strings.Contains(line, "Buffers: ") {
						pages = strings.TrimSpace(line)
					}
					if at := strings.Index(line, " using "); at > 0 {
						scans = append(scans, strings.Fields(line[at+7:])[0])
					}
				}
				fmt.Printf("CHK|%s|%s|%s|%s|%.60s|%s\n", state, mode, text.name, pages, plan[0], strings.Join(scans, ", "))
				if whole || text.name == "overdue" && mode == "custom" {
					for _, line := range plan {
						fmt.Printf("CHKPLAN|%s|%s|%s|%.330s\n", state, mode, text.name, line)
					}
				}
			}
		}
	}
	answers := func(from, to int) {
		script(fmt.Sprintf(strings.ReplaceAll(barAnswers, "n %% 50", "n %% 60"), from, to, "live") + strings.ReplaceAll(barRows, "n % 50", "n % 60"))
	}
	clear := func() {
		script(`delete from going_events where request_id in (select id from going_requests);
			delete from graph_tuples where from_kind = 'interaction' and from_id in (select id::text from going_requests);
			delete from graph_nodes where kind = 'interaction' and id in (select id::text from going_requests);
			delete from going_requests`)
	}
	unended := func() {
		script(`delete from going_events where name = 'end';
			delete from graph_tuples where from_kind = 'interaction' and kind = 'frame' and to_id::jsonb ->> 'name' = 'end' and from_id in (select id::text from going_requests)`)
	}
	clear()
	script(`vacuum analyze`)
	answers(1, 118)
	explain("118 live, analyzed with 0", true)
	const byLast = `(select last.sequence from (select part.sequence, part.name from going_request_parts part where part.request_id = (r.id)::text order by part.seq desc limit 1) last where last.name in ('end', 'error'))`
	if strings.Contains(list, byLast) {
		script(`create index graph_tuples_answer_endings on graph_tuples (from_id) where from_kind = 'interaction' and kind = 'frame' and to_kind = 'value' and asserted and (to_id::jsonb ->> 'name') in ('end', 'error')`)
		texts = append(texts, struct{ name, sql, args string }{"overdue by an index of endings", strings.Replace(list, byLast, `(select part.sequence from going_request_parts part where part.request_id = r.id and part.name in ('end', 'error') limit 1)`, 1), "(null, 500)"})
		explain("118 live, analyzed with 0, an index of endings", true)
	} else {
		fmt.Printf("CHK|the overdue list has another text: %s\n", strings.Join(strings.Fields(list), " "))
	}
	unended()
	explain("118 live without an ending, analyzed with 0", false)
	script(`vacuum analyze`)
	explain("118 live without an ending, fresh", true)
	clear()
	script(`vacuum analyze`)
	script(strings.ReplaceAll(fmt.Sprintf(strings.ReplaceAll(barAnswers, "n %% 50", "n %% 60"), 401, 518, "live"), "- (n % 2400) * interval '1 second' as at", "as at") + strings.ReplaceAll(barRows, "n % 50", "n % 60"))
	explain("118 live of one moment, analyzed with 0", true)
	clear()
	script(`vacuum analyze`)
	answers(601, 718)
	holder, err := pgx.ConnectConfig(t.Context(), database.Pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close(context.Background())
	if _, err := holder.PgConn().Exec(t.Context(), `begin isolation level repeatable read; select count(*) from graph_nodes where kind = 'interaction'`).ReadAll(); err != nil {
		t.Fatal(err)
	}
	script(strings.ReplaceAll(fmt.Sprintf(strings.ReplaceAll(barAnswers, "n %% 50", "n %% 60"), 801, 900, "live"), "interval '5 minutes'", "interval '0 minutes'"))
	script(`delete from graph_tuples where from_kind = 'interaction' and from_id in (select id::text from answer); delete from graph_nodes where kind = 'interaction' and id in (select id::text from answer)`)
	explain("118 live and 100 newer ones removed under an old snapshot, analyzed with 0", true)
	if _, err := holder.PgConn().Exec(t.Context(), `rollback`).ReadAll(); err != nil {
		t.Fatal(err)
	}
	clear()
	answers(201, 205)
	script(`vacuum analyze`)
	answers(206, 318)
	explain("118 live, analyzed with 5", false)
	script(`delete from pg_statistic where starelid = 'graph_nodes'::regclass`)
	explain("118 live, no statistics of graph_nodes", false)
	answers(1001, 3000)
	explain("2118 live, no statistics of graph_nodes", false)
	script(`vacuum analyze`)
	explain("2118 live, fresh", false)
	clear()
	script(`vacuum analyze`)
	answers(4001, 4118)
	others := func(from, to int) {
		script(strings.ReplaceAll(fmt.Sprintf(strings.ReplaceAll(barAnswers, "n %% 50", "1000 + n %% 60"), from, to, "live"), "interval '5 minutes'", "interval '0 minutes'") + strings.ReplaceAll(barRows, "n % 50", "1000 + n % 60"))
	}
	newest = `select md5('bar-answer-4001')::uuid::text`
	again := func(of string, times int) {
		for turn := range times {
			script(fmt.Sprintf(`update graph_nodes set state = '%s' where kind = 'interaction' and id in (select id::text from answer) and %s`, []string{"proposed", "live"}[turn%2], of))
		}
	}
	explain("118 live, analyzed with 0, no newer one", true)
	again(`id = md5('bar-answer-4001')::uuid::text`, 50)
	explain("the same, 50 versions of its own node", false)
	again(`id = md5('bar-answer-4001')::uuid::text`, 50)
	explain("the same, 100 versions of its own node", false)
	others(3001, 3020)
	explain("the same, 20 newer ones of other people", true)
	again(`true`, 4)
	explain("the same, each with 4 more versions", false)
	others(3101, 3200)
	explain("the same, 120 newer ones of other people", true)
	script(`vacuum analyze`)
	explain("the same, fresh", false)
	script(`delete from pg_statistic where starelid = 'graph_nodes'::regclass`)
	explain("the same, no statistics of graph_nodes", false)
	hot := func(what string) {
		script(`vacuum graph_nodes; begin`)
		script(`update graph_nodes set source_event = source_event + 1 where kind = 'interaction' and attributes ->> 'source' = 'going_requests'`)
		counts := value(`select n_tup_upd || ' updates of source_event, ' || n_tup_hot_upd || ' of them heap-only' from pg_stat_xact_user_tables where relname = 'graph_nodes'`)
		script(`rollback`)
		fmt.Printf("CHK|%s|%s\n", what, counts)
	}
	hot("as it is")
	script(`drop index if exists graph_nodes_short_answer_person`)
	hot("without the index by person")
}

type barOverdue struct{ sql atomic.Value }

func (o *barOverdue) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "order by r.ends_at, r.id") {
		o.sql.Store(data.SQL)
	}
	return ctx
}
func (o *barOverdue) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

type barTracers []pgx.QueryTracer

func (all barTracers) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	for _, one := range all {
		ctx = one.TraceQueryStart(ctx, conn, data)
	}
	return ctx
}
func (all barTracers) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	for _, one := range all {
		one.TraceQueryEnd(ctx, conn, data)
	}
}
