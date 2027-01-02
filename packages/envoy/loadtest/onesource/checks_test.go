package onesource_test

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"io"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/loadtest/onesource"
)

func TestACloneThatIsNoFairPlaceIsRefusedBeforeAServerStarts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := connected(t)
	var buffers float64
	logs := map[string]string{}
	for name := range onesource.SilentLogs {
		var setting string
		if err := conn.QueryRow(ctx, `select setting from pg_settings where name = $1`, name).Scan(&setting); errors.Is(err, pgx.ErrNoRows) {
			continue
		} else if err != nil {
			t.Fatal(err)
		}
		logs[name] = setting
	}
	if err := conn.QueryRow(ctx, `select setting::float8 from pg_settings where name = 'shared_buffers'`).Scan(&buffers); err != nil {
		t.Fatal(err)
	}
	other := maps.Clone(logs)
	other["log_error_verbosity"] = "another"
	const measurable = "track_io_timing|query id|the counts of the statements"
	for _, c := range []struct {
		name     string
		expected onesource.Expected
		says     string
	}{
		{"another setting of the log", onesource.Expected{Logs: other}, "another log_error_verbosity"},
		{"another machine", onesource.Expected{Logs: logs, Machine: "large", Given: "small"}, "another machine"},
		{"a smaller memory", onesource.Expected{Logs: logs, SharedBuffers: buffers/0.9 + 2}, "shared_buffers is below"},
		{"nine tenths of the memory", onesource.Expected{Logs: logs, Machine: "large", Given: "large", SharedBuffers: buffers / 0.9}, measurable},
	} {
		err := c.expected.Ready(ctx, onesource.NewLog(io.Discard, time.Now), conn)
		if err == nil && c.says == measurable {
			continue
		}
		if err == nil || !regexp.MustCompile(c.says).MatchString(err.Error()) {
			t.Errorf("%s: %v; want %q", c.name, err, c.says)
		}
	}
}

func TestAMaskedCopyIsRefusedWhileItsLogCouldHoldARow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := connected(t)
	set := func(name, value string) {
		if _, err := conn.Exec(ctx, `select set_config($1, $2, false)`, name, value); err != nil {
			t.Skip("the test may not set the log of the database: ", err)
		}
	}
	ready := func(logs map[string]string) string {
		if err := (onesource.Expected{Bare: true, Logs: logs}).Ready(ctx, onesource.NewLog(io.Discard, time.Now), conn); err != nil {
			return err.Error()
		}
		return ""
	}
	if _, err := conn.Exec(ctx, `load 'auto_explain'`); err != nil {
		t.Skip("the test may not load a module: ", err)
	}
	for _, of := range []struct {
		where string
		logs  map[string]string
		loud  map[string]string
	}{
		{"on Cloud SQL", onesource.SilentLogs, map[string]string{}},
		{"on a server of our own", onesource.SilentServer, map[string]string{"log_parameter_max_length": "-1", "log_parameter_max_length_on_error": "-1"}},
	} {
		for name, silent := range of.logs {
			if name != "pgaudit.log" {
				set(name, silent)
			}
		}
		if said := ready(of.logs); said != "" {
			t.Errorf("%s, a log that holds no row: %s", of.where, said)
		}
		maps.Copy(of.loud, map[string]string{
			"log_error_verbosity": "default", "log_min_error_statement": "error", "log_min_messages": "warning",
			"log_statement": "mod", "log_min_duration_statement": "1000", "log_min_duration_sample": "1000", "log_transaction_sample_rate": "0.1",
			"debug_print_parse": "on", "debug_print_rewritten": "on", "debug_print_plan": "on", "auto_explain.log_min_duration": "0",
		})
		for name, loud := range of.loud {
			set(name, loud)
			if said := ready(of.logs); said != "the database's log has another "+name+" than the terms for masked data ask" {
				t.Errorf("%s, with %s = %s: %q", of.where, name, loud, said)
			}
			set(name, of.logs[name])
		}
	}
}

func TestADatabaseThatCountsNoStatementsIsRefusedBeforeAServerStarts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := connected(t)
	for _, setting := range []string{"track_io_timing", "compute_query_id"} {
		if _, err := conn.Exec(ctx, `set `+setting+` = on`); err != nil {
			t.Skip("the test may not set what a measurement needs: ", err)
		}
	}
	ready := func() error {
		return onesource.Expected{}.Ready(ctx, onesource.NewLog(io.Discard, time.Now), conn)
	}
	mustExec(t, conn, `drop extension if exists pg_stat_statements`)
	if err := ready(); err == nil || !strings.Contains(err.Error(), "the counts of the statements") {
		t.Errorf("a database without the extension: %v; want a refusal for its counts", err)
	}
	mustExec(t, conn, `create extension pg_stat_statements`)
	if err := ready(); err != nil {
		t.Errorf("a database that counts its statements: %v; want no refusal", err)
	}
	mustExec(t, conn, `set session_replication_role = replica; insert into going_requests (id, author, project, words, created_at, ends_at, card_person) values (gen_random_uuid(), '{"kind": "session", "id": "s"}', 'ONE', 'a-planted-word', now(), now(), 'owner@one.example')`)
	if err := ready(); err == nil || !strings.Contains(err.Error(), "the copy holds short answers") {
		t.Errorf("a copy that came with short answers: %v; want a refusal", err)
	}
	if err := (onesource.Expected{Ours: true}).Ready(ctx, onesource.NewLog(io.Discard, time.Now), conn); err != nil {
		t.Errorf("a copy whose short answers an earlier run made: %v; want no refusal", err)
	}
	mustExec(t, conn, `delete from going_requests`)
	mustExec(t, conn, `set pg_stat_statements.track_utility = off`)
	if err := ready(); err == nil || !strings.Contains(err.Error(), "pg_stat_statements.track_utility is not on") {
		t.Errorf("a database that counts no commit: %v; want a refusal", err)
	}
}

func TestADatabaseWithAMissingIndexIsNotMeasured(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := connected(t)
	if err := onesource.Whole(ctx, conn); err != nil {
		t.Fatalf("a database that every migration has seen: %v", err)
	}
	mustExec(t, conn, `insert into index_build_declarations (version, schema, table_name, index_name, owed_since) values (1, 'public', 'comments', 'not_there', now())`)
	if err := onesource.Whole(ctx, conn); err == nil || !strings.Contains(err.Error(), "is not built") {
		t.Errorf("a declared index that is missing: %v", err)
	}
	if err := onesource.Whole(ctx, conn, "another", "not_there"); err != nil {
		t.Errorf("a declared index that the control dropped: %v", err)
	}
}

func TestNothingIsMeasuredBeforeTheWorkerHasBuiltEachIndex(t *testing.T) {
	t.Parallel()
	conn := connected(t)
	waited := func() (string, error) {
		var log bytes.Buffer
		err := onesource.Built(context.Background(), onesource.NewLog(&log, time.Now), conn, 50*time.Millisecond, 10*time.Millisecond, nil)
		return log.String(), err
	}
	if said, err := waited(); err != nil || strings.Count(said, "\n") != 1 || !strings.Contains(said, `"missing":0`) {
		t.Errorf("a database that every migration has seen: %v, %q", err, said)
	}
	mustExec(t, conn, `create table public.owing (v int); insert into public.owing values (1), (1); create table public.another (v int); create index elsewhere on public.another (v);
		insert into index_build_declarations (version, schema, table_name, index_name, owed_since) values (1, 'public', 'owing', 'twice', now()), (1, 'public', 'owing', 'elsewhere', now())`)
	if _, err := conn.Exec(context.Background(), `create unique index concurrently twice on public.owing (v)`); err == nil {
		t.Fatal("an index of two equal rows is unique")
	}
	if said, err := waited(); err == nil || err.Error() != "no index build moves, and these indexes are still missing: elsewhere twice" || !strings.Contains(said, `"missing":2`) {
		t.Errorf("an index that is invalid and one of another table: %v, %q", err, said)
	}
	mustExec(t, conn, `drop index public.twice, public.elsewhere; create index twice on public.owing (v); create index elsewhere on public.owing (v)`)
	if said, err := waited(); err != nil || !strings.Contains(said, `"missing":0`) {
		t.Errorf("once both stand: %v, %q", err, said)
	}
}

func TestTheWaitForTheIndexesGoesOnWhileABuildMovesOrFewerAreMissing(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, moves, missing string
		ends                 bool
	}{
		{"a build that moves", `nextval('beside.polls')`, `select 'owed' as index_name where (select last_value from beside.polls) < 12`, true},
		{"a build that stands still", `nextval('beside.polls') * 0`, `select 'owed' as index_name where (select last_value from beside.polls) < 1000`, false},
		{"fewer are missing at each look", `nextval('beside.polls') * 0`, `select 'owed_' || n as index_name from generate_series((select last_value from beside.polls), 11) n`, true},
	} {
		conn := connected(t)
		mustExec(t, conn, `alter table public.index_build_declarations rename to gone; create schema beside; create sequence beside.polls;
			create view public.index_build_declarations as select 'public' as schema, 'owing' as table_name, x.index_name from (`+c.missing+`) x;
			create view beside.pg_stat_progress_create_index as select pg_backend_pid() as pid, (select oid from pg_database where datname = current_database()) as datid, 'public.comments'::regclass::oid as relid,
				'public.comments_pkey'::regclass::oid as index_relid, 'building index: loading tuples in tree'::text as phase, 0 as lockers_done, `+c.moves+` as blocks_done, 0 as tuples_done, 0 as partitions_done;
			set search_path = beside, pg_catalog, public`)
		var log bytes.Buffer
		err := onesource.Built(context.Background(), onesource.NewLog(&log, time.Now), conn, 2*time.Second, 250*time.Millisecond, nil)
		if ended := err == nil; ended != c.ends {
			t.Errorf("%s: %v, %q", c.name, err, log.String())
		}
		if want := `"what":"an index build goes on","index":"comments_pkey","table":"comments","phase":"building index: loading tuples in tree"`; !strings.Contains(log.String(), want) {
			t.Errorf("%s: the log lacks %s: %q", c.name, want, log.String())
		}
	}
}

func TestTheWaitForTheIndexesAsksTheWorkerForThoseOfTheSearch(t *testing.T) {
	t.Parallel()
	conn := connected(t)
	ctx := context.Background()
	wait := func(still time.Duration, owing func(context.Context) ([]string, error)) error {
		return onesource.Built(ctx, onesource.NewLog(&bytes.Buffer{}, time.Now), conn, still, 20*time.Millisecond, owing)
	}
	if err := wait(0, nil); err != nil {
		t.Fatal(err)
	}
	asked := 0
	if err := wait(time.Minute, func(context.Context) ([]string, error) {
		if asked++; asked < 3 {
			return []string{"owed"}, nil
		}
		return nil, nil
	}); err != nil || asked != 3 {
		t.Errorf("the worker was asked %d times: %v; want 3 times and an end", asked, err)
	}
	if err := wait(0, func(context.Context) ([]string, error) { return []string{"owed"}, nil }); err == nil || !strings.Contains(err.Error(), "owed") {
		t.Errorf("a worker that gets nowhere ends the wait with %v", err)
	}
	mustExec(t, conn, `create index search_items_author_next on public.search_items ((author ->> 'id'))`)
	if err := wait(0, nil); err == nil || !strings.Contains(err.Error(), "search_items_author_next") {
		t.Errorf("the successor of an index ends the wait with %v", err)
	}
}

func TestTheWorkersSayWhetherOneStillBuildsIndexesOfTheSearch(t *testing.T) {
	t.Parallel()
	const (
		missing = `{"message":"dispatch: the search indexes are missing; this process builds them in the background now that it is ready"}`
		large   = `{"message":"dispatch: search_items is too large to build the search indexes before serving; building them in the background while this process serves"}`
		gaveWay = `{"message":"dispatch: the search index build gave way to a migration run; the search indexes are built in the background"}`
		builds  = `{"message":"dispatch: building a search index","index":"search_items_author_next"}`
		one     = `{"message":"dispatch: built a search index","index":"search_items_author_next"}`
		waits   = `{"message":"dispatch: the background build of the search indexes waits; trying again later"}`
		done    = `{"message":"dispatch: built the search indexes in the background; a search of the present now reads them"}`
		other   = `{"message":"dispatch: another process built the search indexes; this one builds none"}`
		before  = `{"message":"dispatch: built the search indexes before serving"}`
		other2  = `{"message":"dispatch: serving"}`

		building, looking = "the indexes of search_items", "the first look of a worker for the indexes of search_items"
	)
	now := time.Now()
	said := func(lines ...string) string { return strings.Join(lines, "\n") }
	for _, c := range []struct {
		name string
		logs []string
		left time.Duration
		want string
	}{
		{"none has looked yet", []string{said(other2), ""}, time.Second, looking},
		{"none found anything missing", []string{said(other2), ""}, 0, ""},
		{"one has begun", []string{"", said(missing)}, time.Second, building},
		{"one has begun at a table that is too large", []string{said(large)}, 0, building},
		{"a build gave way", []string{said(gaveWay)}, 0, building},
		{"one of them is built", []string{said(missing, builds, one), ""}, 0, building},
		{"one waits for the build of another", []string{said(missing, builds, one, done), said(missing, waits)}, 0, building},
		{"all are built", []string{said(missing, builds, one, done), ""}, time.Second, ""},
		{"all are built, and another worker knows it", []string{said(missing, builds, one, done), said(missing, waits, other)}, time.Second, ""},
		{"all were built before it served", []string{said(builds, one, before)}, time.Second, ""},
	} {
		if owed := strings.Join(onesource.SearchesOwedIn(c.logs, now.Add(c.left), now), ", "); owed != c.want {
			t.Errorf("%s: owed is %q; want %q", c.name, owed, c.want)
		}
	}
}

func TestAnHourInWhichAnIndexChangedDoesNotCount(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ name, change, broken string }{
		{"no change", `select 1`, ""},
		{"a new index", `create index late on public.comments (id)`, "the indexes of a table changed while it ran: comments"},
		{"an index is gone", `drop index public.search_items_author`, "the indexes of a table changed while it ran: search_items"},
		{"a new table", `create table public.a_later_part (id int primary key)`, ""},
		{"a table is gone", `drop table public.index_build_declarations cascade`, ""},
	} {
		conn := connected(t)
		hour, err := onesource.WithSpeed(context.Background(), onesource.NewLog(&bytes.Buffer{}, time.Now), conn.Config(), func() (onesource.Hour, error) {
			mustExec(t, conn, c.change)
			return onesource.Hour{}, nil
		})
		if err != nil || hour.Broken != c.broken {
			t.Errorf("%s: the hour is broken by %q, %v; want %q", c.name, hour.Broken, err, c.broken)
		}
	}
}

func TestTheLogNamesEachIndexThatTheWorkerBuiltWithItsTime(t *testing.T) {
	t.Parallel()
	var log bytes.Buffer
	onesource.SayBuilt(onesource.NewLog(&log, time.Now), `{"message":"dispatch: building an owed index","index":"public.first","table":"public.graph_tuples"}
{"message":"dispatch: built an owed index","index":"public.first","table":"public.graph_tuples","took":"3m1.5s"}
{"message":"dispatch: built an owed index","index":"a planted word","table":"public.graph_tuples","took":"1s"}
{"message":"dispatch: built an owed index","index":"public.third","table":"public.graph_tuples","took":"a planted word"}
{"message":"dispatch: built an owed index","index":"public.fourth`)
	said := log.String()
	if strings.Count(said, "\n") != 4 || !strings.Contains(said, `"what":"an index that the worker built","index":"first","table":"graph_tuples","took":181500`) ||
		strings.Count(said, "nobody can read what the worker says of an index") != 3 || strings.Contains(said, "planted") {
		t.Errorf("the log says %q", said)
	}
}

func TestNothingIsMeasuredBeforeEachTextFileHasItsRowOfTheSearch(t *testing.T) {
	t.Parallel()
	conn := connected(t)
	mustExec(t, conn, `alter table public.artifacts rename to gone_1; alter table public.file_text rename to gone_2; alter table public.artifact_versions rename to gone_3; alter table public.search_items rename to gone_4;
		create table public.artifacts as select n as id, case when n = 5 then 'doc' else 'file' end as kind from generate_series(1, 5) n;
		create table public.file_text as select n as artifact_id, 1 as number, case when n = 4 then 'pending' else 'text' end as state from generate_series(1, 5) n;
		create table public.artifact_versions as select n as artifact_id, 1 as number from generate_series(1, 5) n;
		create table public.search_items as select 'document' as kind, '1' as id union all select 'comment', '2'`)
	writer, err := pgx.ConnectConfig(context.Background(), conn.Config().Copy())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = writer.Close(context.Background()) })
	waited := func(still time.Duration) string {
		var log bytes.Buffer
		if err := onesource.Searched(context.Background(), onesource.NewLog(&log, time.Now), conn, still, 20*time.Millisecond); err != nil {
			t.Error(err)
		}
		return log.String()
	}

	if said := waited(100 * time.Millisecond); !strings.Contains(said, `"missing":2`) {
		t.Errorf("with two files that get no row the log says %q", said)
	}
	written := make(chan error, 1)
	go func() {
		time.Sleep(200 * time.Millisecond)
		_, err := writer.Exec(context.Background(), `insert into public.search_items values ('document', '2'), ('document', '3')`)
		written <- err
	}()
	if said := waited(time.Minute); !strings.Contains(said, `"missing":0`) {
		t.Errorf("once each file has its row the log says %q", said)
	}
	if err := <-written; err != nil {
		t.Fatal(err)
	}
}

func TestNothingIsReadBeforeTheIndexOfTheBlocksIsIdle(t *testing.T) {
	t.Parallel()
	conn := connected(t)
	mustExec(t, conn, `drop table if exists public.embedding_window_membership_repair, public.embedding_window_membership_owed cascade; alter table public.ask_block_state rename to gone_1;
		alter table public.comment_block_state rename to gone_2; alter table public.message_block_state rename to gone_3;
		create table public.ask_block_state (owed_at timestamptz); create table public.comment_block_state (owed_at timestamptz); create table public.message_block_state (owed_at timestamptz);
		insert into public.ask_block_state values (null)`)
	writer, err := pgx.ConnectConfig(context.Background(), conn.Config().Copy())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = writer.Close(context.Background()) })
	waited := func(wait onesource.IndexWait) (string, error) {
		var log bytes.Buffer
		wait.Every = 20 * time.Millisecond
		err := onesource.Indexed(context.Background(), onesource.NewLog(&log, time.Now), conn, wait)
		return log.String(), err
	}
	const soon = 50 * time.Millisecond
	later := func(wait onesource.IndexWait, change string) (string, error) {
		written := make(chan error, 1)
		go func() {
			time.Sleep(100 * time.Millisecond)
			_, err := writer.Exec(context.Background(), change)
			written <- err
		}()
		said, err := waited(wait)
		if err := <-written; err != nil {
			t.Fatal(err)
		}
		return said, err
	}
	if said, err := waited(onesource.IndexWait{Repair: soon}); err != nil || !strings.Contains(said, `"idle":true`) {
		t.Errorf("a build without the work of one release: %v, %q", err, said)
	}
	for _, table := range []string{"ask_block_state", "comment_block_state", "message_block_state"} {
		mustExec(t, conn, `insert into public.`+table+` select now() from generate_series(1, 2)`)
		if said, err := waited(onesource.IndexWait{Still: soon}); err == nil || err.Error() != "the rows that wait for the index of their blocks no longer fall: "+table || strings.Count(said, "\n") != 1 || !strings.Contains(said, `"repaired":true,"windows":0,"owed":2`) {
			t.Errorf("two rows of %s that stay: %v, %q", table, err, said)
		}
		if _, err := waited(onesource.IndexWait{Still: time.Minute, Most: soon}); err == nil || err.Error() != "rows still waited for the index of their blocks when the time was over: "+table {
			t.Errorf("two rows of %s that stay until the time is over: %v", table, err)
		}
		if said, err := later(onesource.IndexWait{Still: time.Minute}, `update public.`+table+` set owed_at = null`); err != nil || strings.Count(said, `"idle":true`) != 1 {
			t.Errorf("once no row of %s waits: %v, %q", table, err, said)
		}
	}
	mustExec(t, conn, `create table public.embedding_window_membership_repair (completed_at timestamptz); insert into public.embedding_window_membership_repair values (null);
		create table public.embedding_window_membership_owed (reason text); insert into public.embedding_window_membership_owed values (null), (null), ('it never can be')`)
	if said, err := waited(onesource.IndexWait{Repair: soon}); err == nil || err.Error() != "the build still wrote the windows of the meanings again when the time was over" || !strings.Contains(said, `"idle":false,"repaired":false,"windows":2,"owed":0`) {
		t.Errorf("windows that the build still writes again, before a measurement: %v, %q", err, said)
	}
	if said, err := waited(onesource.IndexWait{}); err != nil || !strings.Contains(said, `"idle":true,"repaired":false,"windows":2,"owed":0`) || !strings.Contains(said, "are in no comparison: the build still writes them again") {
		t.Errorf("windows that the build still writes again, before a comparison: %v, %q", err, said)
	}
	if said, err := later(onesource.IndexWait{Repair: time.Minute}, `update public.embedding_window_membership_repair set completed_at = now()`); err != nil || strings.Count(said, `"idle":true`) != 1 || strings.Contains(said, "in no comparison") {
		t.Errorf("once the build has written each window again: %v, %q", err, said)
	}
}

func TestTheWaitForTheIndexOfTheBlocksGoesOnWhileFewerRowsWait(t *testing.T) {
	t.Parallel()
	conn := connected(t)
	mustExec(t, conn, `drop table if exists public.embedding_window_membership_repair cascade; alter table public.comment_block_state rename to gone;
		update public.ask_block_state set owed_at = null; update public.message_block_state set owed_at = null;
		create table public.waiting as select now() as owed_at from generate_series(1, 8);
		create function public.one_fewer() returns setof timestamptz language plpgsql as $$ begin
			delete from public.waiting where ctid = (select min(ctid) from public.waiting); return query select w.owed_at from public.waiting w; end $$;
		create view public.comment_block_state as select owed_at from public.one_fewer() as owed_at`)
	var log bytes.Buffer
	if err := onesource.Indexed(context.Background(), onesource.NewLog(&log, time.Now), conn, onesource.IndexWait{Still: time.Second, Every: 250 * time.Millisecond}); err != nil {
		t.Errorf("rows that go one after the other: %v, %q", err, log.String())
	}
}

func TestTheRepairOfTheWindowsIsClosedInsteadOfWaitedFor(t *testing.T) {
	t.Parallel()
	conn := connected(t)
	mustExec(t, conn, `drop table if exists public.embedding_window_membership_repair, public.embedding_window_membership_owed cascade;
		create table public.embedding_window_membership_repair (id boolean primary key default true, writers_drained_at timestamptz, seed_kind bigint not null default 0, after_id uuid, completed_at timestamptz,
			check (completed_at is null or (writers_drained_at is not null and seed_kind = 4)));
		insert into public.embedding_window_membership_repair (id) values (true);
		create table public.embedding_window_membership_owed (kind text not null, id uuid not null, reason text, primary key (kind, id));
		update public.ask_block_state set owed_at = null; update public.comment_block_state set owed_at = null; update public.message_block_state set owed_at = null;
		insert into public.embedding_window_membership_owed (kind, id) values ('comment', gen_random_uuid()), ('ask', gen_random_uuid())`)
	wait := func(closing bool) (string, error) {
		var log bytes.Buffer
		err := onesource.Indexed(context.Background(), onesource.NewLog(&log, time.Now), conn, onesource.IndexWait{Repair: 50 * time.Millisecond, Every: 10 * time.Millisecond, Close: closing})
		return log.String(), err
	}
	if said, err := wait(false); err == nil || strings.Contains(said, "is closed by this program") {
		t.Errorf("without the word to close it: %v, %q", err, said)
	}
	const closed = `"what":"the repair of the windows is closed by this program, since production has ended it","windows":2`
	if said, err := wait(true); err != nil || !strings.Contains(said, closed) || !strings.Contains(said, `"repaired":true,"windows":0`) {
		t.Errorf("with it: %v, %q", err, said)
	}
	var done bool
	var owed int
	if err := conn.QueryRow(context.Background(), `select completed_at is not null and writers_drained_at is not null and seed_kind = 4, (select count(*) from embedding_window_membership_owed) from embedding_window_membership_repair`).Scan(&done, &owed); err != nil || !done || owed != 0 {
		t.Errorf("the repair is done %v, and owes %d, %v", done, owed, err)
	}
	if said, err := wait(true); err != nil || strings.Contains(said, "is closed by this program") {
		t.Errorf("a repair that has ended: %v, %q", err, said)
	}
}

func TestTheRowsThatWaitForABuildsOwnWorkAreNamedBeforeAnHourOfTheLoad(t *testing.T) {
	t.Parallel()
	conn := connected(t)
	named := func() []onesource.Waiting {
		all, err := onesource.Behind(context.Background(), conn)
		if err != nil {
			t.Fatal(err)
		}
		return all
	}
	mustExec(t, conn, `do $$ declare one text; begin
		for one in select relname from pg_class where relnamespace = 'public'::regnamespace and relkind = 'r' and relname ~ '_(owed|repair|block_state)$' loop
			execute format('drop table public.%I cascade', one);
		end loop; end $$`)
	if said := named(); len(said) != 0 {
		t.Errorf("where nothing waits: %+v", said)
	}
	mustExec(t, conn, `create table public.a_repair (completed_at timestamptz); insert into public.a_repair values (null), (now());
		create table public.an_old_repair (note text); insert into public.an_old_repair values ('a planted word');
		create table public.b_owed (id int); insert into public.b_owed values (1), (2); create table public.an_empty_owed (id int);
		create table public.c_block_state (owed_at timestamptz); insert into public.c_block_state values (null), (now()), (now()), (now())`)
	if said, want := named(), []onesource.Waiting{{Table: "a_repair", Rows: 1}, {Table: "b_owed", Rows: 2}, {Table: "c_block_state", Rows: 3}}; !slices.Equal(said, want) {
		t.Errorf("%+v wait; want %+v", said, want)
	}
}

func TestTheQueueThatOnlyALaterBuildEmptiesIsCounted(t *testing.T) {
	t.Parallel()
	conn := connected(t)
	for _, c := range []struct{ change, want string }{
		{`alter table public.meaning_vectors_repeat_queue rename to gone; create table public.meaning_vectors_repeat_queue as select generate_series(1, 7)`, `"rows":7`},
		{`drop table public.meaning_vectors_repeat_queue`, ""},
	} {
		mustExec(t, conn, c.change)
		var log bytes.Buffer
		if err := onesource.Untaken(context.Background(), onesource.NewLog(&log, time.Now), conn); err != nil {
			t.Fatal(err)
		}
		if said := log.String(); (said == "") != (c.want == "") || !strings.Contains(said, c.want) {
			t.Errorf("after %q the log says %q; want %s", c.change, said, c.want)
		}
	}
}

func TestTheStatisticsAreReadAnewForEveryTable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := connected(t)
	mustExec(t, conn, `create table public.in_parts (id int) partition by range (id)`)
	mustExec(t, conn, `create table public.in_parts_1 partition of public.in_parts for values from (0) to (9)`)
	for _, vacuum := range []bool{true, false} {
		if err := onesource.Freshen(ctx, conn, vacuum); err != nil {
			t.Errorf("vacuum %v: %v", vacuum, err)
		}
	}
}

func TestATableThatTheVacuumLeavesOutIsNoticed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := connected(t)
	var stranger string
	if err := conn.QueryRow(ctx, `select 'stranger_' || pg_backend_pid() || '_' || floor(extract(epoch from now()))`).Scan(&stranger); err != nil {
		t.Fatal(err)
	}
	mustExec(t, conn, `create role `+stranger)
	mustExec(t, conn, `grant `+stranger+` to current_user with set true`)
	mustExec(t, conn, `set role `+stranger)
	defer func() {
		mustExec(t, conn, `reset role`)
		mustExec(t, conn, `drop role `+stranger)
	}()
	for _, vacuum := range []bool{true, false} {
		if err := onesource.Freshen(ctx, conn, vacuum); err == nil || !strings.Contains(err.Error(), "left out") {
			t.Errorf("vacuum %v by a login that owns no table: %v", vacuum, err)
		}
	}
}

func TestAMigrationThatTheBuildDoesNotKnowStopsTheRun(t *testing.T) {
	t.Parallel()
	const whole = "versions: schema_migrations records 3 versions: 3 record what this build records of their file, 0 refuse\n"
	const unknown = "versions: NO FILE version 1767139200: this build has no migration of that version; the database ran one this build does not hold\n"
	for _, c := range []struct {
		name, said string
		allowed    []int64
		says       string
	}{
		{"all known", whole + "versions: ok\n", nil, ""},
		{"one unknown", whole + unknown, []int64{1767139201}, "version 1767139200"},
		{"one unknown that may be there", whole + unknown, []int64{1767139200}, ""},
		{"a changed file", whole + "versions: REFUSED a-planted-word\n", nil, "refuses"},
		{"one still to come", whole + "versions: pending, applied at the next boot: a-planted-word\n", nil, "still to come"},
		{"no answer", "versions: connect: a-planted-word\n", nil, "did not read"},
	} {
		var log bytes.Buffer
		err := onesource.Known(onesource.NewLog(&log, time.Now), c.said, c.allowed)
		if c.says == "" && err != nil || c.says != "" && (err == nil || !strings.Contains(err.Error(), c.says)) || err != nil && strings.Contains(err.Error()+log.String(), "planted") {
			t.Errorf("%s: %v; want %q", c.name, err, c.says)
		}
	}
}

func TestARecordInAFileOutlivesTheProgram(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	name := filepath.Join(t.TempDir(), "record")
	file := onesource.InFile(name)
	record, err := file.Read(ctx)
	if err != nil || record != (onesource.Record{}) {
		t.Fatalf("no file yet: %+v, %v", record, err)
	}
	half := func(copied string) *onesource.Half {
		return &onesource.Half{Clone: onesource.Cloned{Copy: copied}, Steps: map[string]float64{"a step": 2.5}}
	}
	if err := file.Write(ctx, onesource.Record{half("one"), nil}); err != nil {
		t.Fatal(err)
	}
	if err := file.Write(ctx, onesource.Record{nil, half("two")}); err != nil {
		t.Fatal(err)
	}
	if record, err = file.Read(ctx); err != nil || record[0] == nil || record[0].Clone.Copy != "one" || record[0].Steps["a step"] != 2.5 || record[1] == nil || record[1].Clone.Copy != "two" {
		t.Errorf("each half in a file of its own, read again: %+v, %v", record, err)
	}
	if err := file.Aside(ctx, 1, "one"); err != nil {
		t.Fatal(err)
	}
	if record, err = file.Read(ctx); err != nil || record[0] != nil || record[1] == nil {
		t.Errorf("after the first half went aside: %+v, %v", record, err)
	}
	if names, err := filepath.Glob(name + "-1*"); err != nil || len(names) != 1 || names[0] == name+"-1" {
		t.Errorf("the half that went aside is in %q, %v; want one file of another name", names, err)
	}
	if err := os.WriteFile(name+"-2", []byte("a-planted-word"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := file.Read(ctx); err == nil || strings.Contains(err.Error(), "planted") {
		t.Errorf("a broken file: %v", err)
	}
}

func TestTheCommandOfTheValuesRefusesInputsThatCannotRun(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	file := func(name, text string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	copied := []string{"-database-file", file("copy", "postgres://a-planted-word@127.0.0.1:1/nowhere?sslmode=disable")}
	perhaps := []string{"-database-file", file("perhaps", "postgres://a-planted-word@127.0.0.1:1/nowhere?sslmode=prefer")}
	hidden := []string{"-database-file", file("hidden", "postgres://a-planted-word@127.0.0.1:1/nowhere?sslmode=require")}
	ours := []string{"-our-migration", "20270101000100_items"}
	servers := []string{"-server", "older=/a", "-server", "head=/b"}
	common := []string{"-dir", dir, "-environment-file", file("environment", "DISPATCH_AGENT_TOKEN=a-planted-word\nDISPATCH_FILE_SEARCH=off")}
	for _, c := range []struct {
		name string
		args []string
		says string
	}{
		{"no directory", slices.Concat(copied, servers), "-dir is required"},
		{"one server", slices.Concat(copied, common, servers[:2]), "-server is required two times or more"},
		{"a server two times", slices.Concat(copied, common, servers, servers[:2]), "-server is <build>=<file>"},
		{"no copy", slices.Concat(common, servers), "-database-file is required"},
		{"no address in the file", slices.Concat(common, servers, []string{"-database-file", file("none", "a-planted-word")}), "holds no address"},
		{"two short answers", slices.Concat(copied, common, servers, []string{"-short-answers", "2"}), "-short-answers is 0 or at least 3"},
		{"no word on the search for files", slices.Concat(copied, servers, []string{"-dir", dir, "-environment-file", file("unsaid", "DISPATCH_AGENT_TOKEN=a-planted-word")}), "-environment-file says DISPATCH_FILE_SEARCH=all or"},
		{"two words on the search for files", slices.Concat(copied, servers, []string{"-dir", dir, "-environment-file", file("both", "DISPATCH_AGENT_TOKEN=a-planted-word\nDISPATCH_FILE_SEARCH=off\nDISPATCH_FILE_SEARCH=all")}), "-environment-file says DISPATCH_FILE_SEARCH=all or"},
		{"no word on the search for files before the stops", slices.Concat(servers, []string{"-dir", dir, "-environment-file", file("unsaid", "DISPATCH_AGENT_TOKEN=a-planted-word"), "-stops-on", dir, "-stop", "a"}), "-environment-file says DISPATCH_FILE_SEARCH=all or"},
		{"a deletion of main without our migrations", slices.Concat(copied, common, servers, []string{"-main-deletes", "others=20270101010001_planted"}), "are given together"},
		{"our migrations without a deletion of main", slices.Concat(copied, common, servers, []string{"-our-migration", "20270101010001_planted"}), "are given together"},
		{"a migration of ours by its number alone", slices.Concat(copied, common, servers, []string{"-our-migration", "20270101010001", "-main-deletes", "others=20270101010001_planted"}), "-our-migration is the file name"},
		{"a deletion of main by the number alone", slices.Concat(copied, common, servers, ours, []string{"-main-deletes", "others=20270101010001"}), "-main-deletes is <table>"},
		{"a deletion of ours", slices.Concat(copied, common, servers, ours, []string{"-main-deletes", "others=20270101000100_items"}), "names a migration that this run is to judge"},
		{"a deleted table of questions", slices.Concat(copied, common, servers, ours, []string{"-main-deletes", "asks=20270101010001_planted"}), "names a table that this run compares"},
		{"a deleted column of comments", slices.Concat(copied, common, servers, ours, []string{"-main-deletes", "comments.body=20270101010001_planted"}), "names a table that this run compares"},
		{"deleted followers", slices.Concat(copied, common, servers, ours, []string{"-main-deletes", "ask_followers=20270101010001_planted"}), "names a table that this run compares"},
		{"deleted requests of the command bar", slices.Concat(copied, common, servers, ours, []string{"-main-deletes", "going_requests=20270101010001_planted"}), "names a table that this run compares"},
		{"deleted events of the command bar", slices.Concat(copied, common, servers, ours, []string{"-main-deletes", "going_events=20270101010001_planted"}), "names a table that this run compares"},
		{"deleted runs of the command bar", slices.Concat(copied, common, servers, ours, []string{"-main-deletes", "going_runs=20270101010001_planted"}), "names a table that this run compares"},
		{"deleted nodes", slices.Concat(copied, common, servers, ours, []string{"-main-deletes", "graph_nodes=20270101010001_planted"}), "names a table that this run compares"},
		{"deleted facts", slices.Concat(copied, common, servers, ours, []string{"-main-deletes", "graph_tuples=20270101010001_planted"}), "names a table that this run compares"},
		{"a deletion of main that may be left out", slices.Concat(copied, common, servers, ours, []string{"-main-deletes", "others.words=20270101010001_planted"}), "connecting to the"},
		{"a long wait on a masked copy", slices.Concat(hidden, common, servers, []string{"-masked", "-longest", "2001ms"}), "-longest is at most 2s"},
		{"a masked copy that is read in the open", slices.Concat(copied, common, servers, []string{"-masked"}), "a masked copy is read over an encrypted connection alone"},
		{"a masked copy that may be read in the open", slices.Concat(perhaps, common, servers, []string{"-masked"}), "a masked copy is read over an encrypted connection alone"},
		{"a copy that does not answer", slices.Concat(copied, common, servers), "connecting to the"},
		{"a masked copy that does not answer", slices.Concat(hidden, common, servers, []string{"-masked"}), "connecting to the"},
	} {
		fs := flag.NewFlagSet("values-kept", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		var out bytes.Buffer
		err := onesource.RunKept(context.Background(), fs, func(fs *flag.FlagSet, args []string) error { return fs.Parse(args) }, nil, c.args, &out)
		if err == nil || !strings.Contains(err.Error(), c.says) || strings.Contains(err.Error()+out.String(), "planted") {
			t.Errorf("%s: %v; want %q and no value of a file", c.name, err, c.says)
		}
	}
}

func TestTheListsCommandRefusesInputsThatCannotRun(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	file := func(name, text string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	clone, environment, token := file("clone", "postgres://a-planted-word@127.0.0.1:1/nowhere"), file("environment", "A=b\nDISPATCH_FILE_SEARCH=all"), file("token", "a-planted-word")
	whole := []string{"-clone-file", clone, "-environment-file", environment, "-agent-token-file", token, "-dir", dir, "-record", filepath.Join(dir, "record")}
	program := file("program", "a-planted-word")
	servers := []string{"-server", "original=" + program, "-server", "before=" + program, "-server", "fill=" + program, "-server", "graph=" + program}
	for _, c := range []struct {
		name string
		args []string
		says string
	}{
		{"no directory", nil, "-dir is required"},
		{"no clone", whole[2:], "-clone-file is required"},
		{"no record", whole[:8], "-record is required"},
		{"no server that deletes", append(whole, servers...), "missing for the build deletes"},
		{"an unknown build", append(whole, "-server", "other=/a"), "-server is <build>=<file>"},
		{"an unknown step", append(whole, "-step-hours", "i=1"), "-step-hours is"},
		{"a first half that counts beside a run of both", append(append(whole, servers...), "-skip-deletion", "-first-counts"), "-first-counts needs -half 2"},
		{"part 3 alone with a load", append(append(whole, servers...), "-part-three-alone", "builds", "-load-file", program), "-part-three-alone takes no cluster, no load"},
		{"part 3 alone of no kind", append(append(whole, servers...), "-part-three-alone", "a-planted-word"), "-part-three-alone is deletion or builds"},
		{"part 3 alone without the later build", append(append(whole, servers...), "-part-three-alone", "builds"), "missing for the build deletes"},
		{"part 3 alone with its two builds", append(append(whole, "-part-three-alone", "builds"), "-server", "graph="+program, "-server", "deletes="+program), "reaching the clone"},
		{"own short answers in a whole run", append(append(whole, servers...), "-skip-deletion", "-own-short-answers"), "-own-short-answers needs -part-three-alone"},
		{"open items in a whole run", append(append(whole, servers...), "-skip-deletion", "-only", "comment", "-rounds", "12"), "-only needs -part-three-alone"},
		{"open items in too few rounds", append(append(whole, servers...), "-part-three-alone", "builds", "-only", "a queued run", "-rounds", "11"), "-rounds of 12 or more"},
		{"open items with fewer runs than rounds", append(append(whole, servers...), "-part-three-alone", "builds", "-only", "a queued run", "-rounds", "31"), "at least as many -runs"},
		{"an open item that nobody knows", append(append(whole, servers...), "-part-three-alone", "builds", "-only", "a queued run", "-only", "no such list", "-rounds", "12"), "no list and no write of this program: no such list"},
		{"more rounds of every item", append(append(whole, servers...), "-part-three-alone", "builds", "-rounds", "12"), "-rounds needs -only"},
		{"one hour is enough and nobody can say so", append(append(whole, servers...), "-skip-deletion", "-enough-within", "15m"), "-enough-within needs -answers"},
		{"both halves beside another run", append(append(whole, servers...), "-skip-deletion", "-other-half-beside"), "-other-half-beside needs -half"},
		{"nobody says which half is given up", append(append(whole, servers...), "-skip-deletion", "-give-up"), "-give-up needs -half"},
		{"a moment that is none", append(append(whole, servers...), "-skip-deletion", "-copy-ready", "a-planted-word"), "-copy-ready"},
		{"an hour of the first clone that is none", append(append(whole, servers...), "-skip-deletion", "-first-clone-at", "a-planted-word"), "-first-clone-at"},
		{"an hour of the second clone that is none", append(append(whole, servers...), "-skip-deletion", "-second-clone-by", "a-planted-word"), "-second-clone-by"},
		{"a last hour of the second clone that is none", append(append(whole, servers...), "-skip-deletion", "-second-clone-until", "a-planted-word"), "-second-clone-until"},
		{"a load without a judge", append(append(whole, servers...), "-skip-deletion", "-load-file", file("load", `{"load": ["a-planted-word"], "window": "w"}`)), "-load-file names no"},
		{"no address in the file", append(append([]string{"-clone-file", token, "-skip-deletion"}, whole[2:]...), servers...), "holds no address"},
		{"a cluster without a script", append(whole, "-cluster-file", file("cluster", `{"namespace": "a-planted-word"}`)), "-cluster-file lacks script"},
		{"masked clones in the cluster whose size nobody checks", append(whole, "-masked", "-expect-shared-buffers", "9", "-expect-effective-cache-size", "9", "-expect-machine", "a-planted-word", "-cluster-file", file("sized", `{}`)), "masked clones need"},
		{"masked clones of unknown size", append(whole, "-masked", "-expect-shared-buffers", "9", "-expect-machine", "a-planted-word", "-cluster-file", file("keyed", `{"machine_key": "tier"}`)), "masked clones need"},
		{"masked clones of known size", append(whole, "-masked", "-expect-shared-buffers", "9", "-expect-effective-cache-size", "9", "-expect-machine", "a-planted-word", "-cluster-file", file("all", `{"machine_key": "tier", "sslmode": "require"}`)), "-cluster-file lacks script"},
		{"masked clones that are read in the open", append(whole, append(servers, "-masked", "-half", "1")...), "a masked copy is read over an encrypted connection alone"},
		{"masked clones in the cluster that are read in the open", append(whole, "-masked", "-expect-shared-buffers", "9", "-expect-effective-cache-size", "9", "-expect-machine", "a-planted-word", "-cluster-file", file("open", `{"machine_key": "tier", "sslmode": "prefer"}`)), "a masked copy is read over an encrypted connection alone"},
		{"too few runs of each item on masked clones", append(whole, "-masked", "-runs", "29"), "-runs is at least 30"},
		{"a cluster with a word that nobody knows", append(whole, "-cluster-file", file("other", `{"a-planted-word": 1}`)), "the file of -cluster-file"},
		{"an attendant without a token", []string{"-dir", dir, "-attend", dir, "-environment-file", environment}, "holds no token of the agents"},
		{"the token of the environment, and a clone that does not answer", append(append(slices.Concat(whole[:2], []string{"-environment-file", file("with", "DISPATCH_FILE_SEARCH=off\nDISPATCH_AGENT_TOKEN=a-planted-word")}, whole[6:]), servers...), "-skip-deletion"), "reaching the clone"},
		{"no word on the search for files", append(append(slices.Concat(whole[:2], []string{"-environment-file", file("unsaid", "A=b")}, whole[4:]), servers...), "-skip-deletion"), "-environment-file says DISPATCH_FILE_SEARCH=all or"},
		{"a server that is not there", append(append(slices.Clone(whole), "-server", "original=/a-planted-word", "-server", "before=/b", "-server", "fill=/c", "-server", "graph=/d"), "-skip-deletion"), "the server of the build original"},
		{"a server of the build in the middle that is not there", append(append(whole, servers...), "-skip-deletion", "-server", "middle=/b"), "the server of the build middle"},
		{"a clone that does not answer", append(append(whole, servers...), "-skip-deletion"), "reaching the clone"},
	} {
		fs := flag.NewFlagSet("one-source-lists", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		var out bytes.Buffer
		err := onesource.RunLists(context.Background(), fs, func(fs *flag.FlagSet, args []string) error { return fs.Parse(args) }, onesource.Also{}, c.args, &out)
		if err == nil || !strings.Contains(err.Error(), c.says) || strings.Contains(err.Error()+out.String(), "planted") {
			t.Errorf("%s: %v; want %q and no value of a file", c.name, err, c.says)
		}
	}
}

func TestTheCommandHandsItsInputsToTheRun(t *testing.T) {
	t.Parallel()
	got, err := onesource.OptionsOf("-dir", "x", "-half", "2", "-line", "i10253-1", "-warm", "10m", "-hour", "50m", "-skip-deletion", "-head", "fill", "-step-hours", "b=2",
		"-judge-control-by-pages", "-every-limit-missed", "-first-counts", "-second-clone-by", "2027-01-15T00:00:00Z", "-faults-go-on", "-lists-may-lack-rows", "-give-up")
	if err != nil {
		t.Fatal(err)
	}
	want := onesource.Options{
		Runs: [2]onesource.Word{"i10253-11", "i10253-12"}, Half: 2, LoadHours: 1, SkipDeletion: true, Head: onesource.Fill, JudgeByPages: true, NoLimits: true,
		FirstCounts: true, SecondBy: time.Date(2027, 1, 15, 0, 0, 0, 0, time.UTC), FaultsGoOn: true, GiveUp: true, Beat: got.Beat,
		OfATrial: []string{"-faults-go-on", "-lists-may-lack-rows", "-every-limit-missed", "-judge-control-by-pages", "-head fill", "-hour under 1h"},
	}
	if hours := got.Expected["b"]; hours != 2 || got.Beat <= 0 {
		t.Errorf("step b takes %v hours, and the run shows each %s that it lives", hours, got.Beat)
	}
	if got.Expected = nil; !reflect.DeepEqual(got, want) {
		t.Errorf("the run gets %+v; want %+v", got, want)
	}
}

func TestTheCommandHandsItsInputsToTheMeasuring(t *testing.T) {
	t.Parallel()
	environment := filepath.Join(t.TempDir(), "environment")
	if err := os.WriteFile(environment, []byte("DISPATCH_AGENT_TOKEN=a-token\nDISPATCH_FILE_SEARCH=off"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := onesource.StationOf("-environment-file", environment, "-server", "original=a-file", "-runs", "31", "-idle", "66s", "-calm-within", "16m", "-answers-stay", "14h", "-lists-may-lack-rows")
	if err != nil {
		t.Fatal(err)
	}
	if got.Runs != 31 || got.Idle != 66*time.Second || got.Calm != 16*time.Minute || got.Stay != 14*time.Hour || !got.Lacking || got.Agent != "a-token" || got.Program(onesource.Original) != "a-file" {
		t.Errorf("the measuring runs each item %d times, watches the server for %v, waits %v for a calm machine, lets the answers stay %v, and leaves out a list without a row: %v", got.Runs, got.Idle, got.Calm, got.Stay, got.Lacking)
	}
}

func TestOnMaskedClonesOnlyATrialTakesWhatATrialNeeds(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		{}, {"-hour", "59m"}, {"-warm", "9m"}, {"-judge-control-by-pages"}, {"-every-limit-missed"}, {"-faults-go-on"}, {"-lists-may-lack-rows"}, {"-head", "fill"}, {"-write-every", "11s"}, {"-list-every", "3s"},
	} {
		whole, err := onesource.OptionsOf(append([]string{"-masked", "-dir", "x"}, args...)...)
		if (err == nil) != (len(args) == 0) || err != nil && !strings.Contains(err.Error(), args[0]) || whole.Trial || !whole.WholeLoad {
			t.Errorf("masked clones with %q: %v", args, err)
		}
		trial, err := onesource.OptionsOf(append([]string{"-masked", "-trial", "-dir", "x"}, args...)...)
		if err != nil || !trial.Trial || trial.WholeLoad || len(trial.OfATrial) != min(1, len(args)) {
			t.Errorf("a trial on masked clones with %q: %v, and it names %q", args, err, trial.OfATrial)
		}
	}
	for option, want := range map[string]bool{"-masked": true, "-trial": false} {
		if got, err := onesource.ExpectedOf("-masked", option, "-dir", "x"); err != nil || got.Follows != want {
			t.Errorf("with %s the clones have to hold follows: %v (%v)", option, got.Follows, err)
		}
	}
	if _, err := onesource.OptionsOf("-trial", "-dir", "x"); err == nil {
		t.Error("-trial says nothing without -masked, and nobody refuses it")
	}
	if _, err := onesource.OptionsOf("-masked", "-trial", "-dir", "x", "-runs", "29"); err == nil {
		t.Error("a trial on masked clones runs each item 29 times")
	}
}

func TestALengthOfTheLoadIsInWholeSeconds(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		args    []string
		refuses bool
	}{
		"whole seconds":                     {[]string{"-warm", "90s", "-hour", "50m"}, false},
		"a warm-up with a part of a second": {[]string{"-warm", "90500ms"}, true},
		"an hour with a part of a second":   {[]string{"-hour", "500ms"}, true},
	} {
		_, err := onesource.OptionsOf(append([]string{"-dir", "x"}, c.args...)...)
		if said := err != nil && strings.Contains(err.Error(), "-warm and -hour are in whole seconds"); said != c.refuses {
			t.Errorf("%s: %v", name, err)
		}
	}
}
