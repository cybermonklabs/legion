package onesource_test

import (
	"context"
	"fmt"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/loadtest/onesource"
)

func TestAStatementOfARunIsSentForAnotherRunInTheSameForm(t *testing.T) {
	t.Parallel()
	was, id, other := uuid.New(), uuid.New(), uuid.New()
	for name, c := range map[string]struct {
		names        bool
		values, want [][]byte
	}{
		"as text":        {true, [][]byte{[]byte("5"), []byte(was.String())}, [][]byte{[]byte("5"), []byte(id.String())}},
		"as its bytes":   {true, [][]byte{was[:], nil}, [][]byte{id[:], nil}},
		"of another run": {false, [][]byte{other[:], []byte(other.String())}, [][]byte{other[:], []byte(other.String())}},
	} {
		names, got := onesource.OfAnother(was.String(), id.String(), c.values...)
		if names != c.names || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: names the run: %v, and the other one gets %q; want %v and %q", name, names, got, c.names, c.want)
		}
	}
}

func TestAStatementNamesOneShortAnswerInEitherForm(t *testing.T) {
	t.Parallel()
	id := uuid.New()
	for name, c := range map[string]struct {
		types  []uint32
		values [][]byte
		want   bool
	}{
		"as its bytes":                 {[]uint32{pgtype.Int8OID, pgtype.UUIDOID}, [][]byte{[]byte("5"), id[:]}, true},
		"as text":                      {[]uint32{pgtype.Int8OID, pgtype.TextOID}, [][]byte{[]byte("5"), []byte(id.String())}, true},
		"as text of an unknown type":   {nil, [][]byte{[]byte(id.String())}, true},
		"a word of the length of one":  {[]uint32{pgtype.TextOID}, [][]byte{[]byte(strings.Repeat("x", len(id.String())))}, false},
		"a number, and nothing beside": {[]uint32{pgtype.Int8OID, pgtype.TextOID}, [][]byte{[]byte("5"), nil}, false},
	} {
		if got := onesource.NamesOneRun(c.types, c.values...); got != c.want {
			t.Errorf("%s: %v; want %v", name, got, c.want)
		}
	}
}

func TestACapturedRequestReplaysWithItsValuesItsRoleAndItsSettings(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	config := storetest.Open(t).Pool.Config().ConnConfig.Copy()
	owner, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = owner.Close(ctx) }()
	mustExec(t, owner, `create table public.notes (id int primary key, viewer text not null, state text not null, word text not null)`)
	mustExec(t, owner, `insert into notes select n, 'viewer-' || n % 10, case when n % 100 = 0 then 'open' else 'closed' end, 'a-planted-word' from generate_series(1, 20000) n`)
	mustExec(t, owner, `create index notes_open on notes (viewer) where state = 'open'`)
	mustExec(t, owner, `alter table notes enable row level security`)
	mustExec(t, owner, `create policy own on notes using (viewer = current_setting('test.viewer', true))`)
	mustExec(t, owner, `create policy added on notes for insert with check (true)`)
	mustExec(t, owner, `grant select, insert on notes to dispatch_app`)
	mustExec(t, owner, `vacuum (analyze) notes`)

	tap, err := onesource.OpenTap(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer tap.Close()
	pool, err := pgxpool.New(ctx, tap.DSN())
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	read := func(viewer string, want int) {
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `set local role dispatch_app`); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `select set_config('test.viewer', $1, true)`, viewer); err != nil {
				return err
			}
			rows, err := tx.Query(ctx, `select id, word from notes where state = 'open' and word = $1 and id > $2`, "a-planted-word", 5)
			if err != nil {
				return err
			}
			found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (id int, err error) {
				var word string
				return id, row.Scan(&id, &word)
			})
			if err != nil || len(found) != want {
				return fmt.Errorf("the reader sees %d rows, %w", len(found), err)
			}
			_, err = tx.Exec(ctx, `insert into notes values ((random() * -1000000)::int, $1, 'open', 'a-planted-word')`, viewer)
			return err
		}); err != nil {
			t.Error(err)
		}
	}
	read("viewer-0", 200)
	if _, err := pool.Exec(ctx, `select 1`); err != nil {
		t.Fatal(err)
	}
	sent := tap.During(func() { read("viewer-0", 200) })
	if len(sent) == 0 {
		t.Fatal("the tap caught nothing")
	}

	plans, err := tap.Explain(ctx, sent)
	if err != nil {
		t.Fatal(err)
	}
	if len(plans) != 2 {
		t.Fatalf("%d plans for one read and one write: %+v", len(plans), plans)
	}
	seen, wrote := plans[0], plans[1]
	if !seen.Plan.Uses("notes_open") {
		t.Errorf("the replay's plan is %s; want the partial index, which only the statement's own text can use", seen.Plan.Shape())
	}
	if seen.Write || seen.Plan.Rows < 200 || seen.Plan.Pages() == 0 {
		t.Errorf("the replayed read is %+v; want the 200 rows and more that the viewer sees", seen)
	}
	if !wrote.Write || wrote.Plan.Kind != "ModifyTable" {
		t.Errorf("the replayed write is %+v; want its plan alone", wrote)
	}
	before := count(t, owner)
	if _, err := tap.Explain(ctx, sent); err != nil {
		t.Fatal(err)
	}
	if after := count(t, owner); after != before {
		t.Errorf("a replay changed the table: %d rows, then %d", before, after)
	}

	denied := tap.During(func() { read("viewer-1", 0) })
	if t.Failed() {
		return
	}
	plans, err = tap.Explain(ctx, denied)
	if err != nil {
		t.Fatal(err)
	}
	if plans[0].Plan.Rows != 0 {
		t.Errorf("another viewer's replay sees %v rows", plans[0].Plan.Rows)
	}
}

func TestAReplaySettlesOnThePlanThatTheServerSettlesOn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	config := storetest.Open(t).Pool.Config().ConnConfig.Copy()
	owner, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = owner.Close(ctx) }()
	mustExec(t, owner, `create table public.uneven (id int primary key, holder text not null)`)
	mustExec(t, owner, `insert into uneven select n, case when n % 2 = 0 then 'the \largest''s' else 'holder-' || n end from generate_series(1, 20000) n`)
	mustExec(t, owner, `create index uneven_holder on uneven (holder)`)
	mustExec(t, owner, `vacuum (analyze) uneven`)
	tap, err := onesource.OpenTap(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer tap.Close()
	server, err := pgx.Connect(ctx, tap.DSN())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = server.Close(ctx) }()
	sent := tap.During(func() {
		mustExec(t, server, `select id from uneven where holder = $1 and id <> all($2::int[]) and $3::text is null`, "the \\largest's", []int{1, 2}, nil)
	})
	replay, err := tap.Replay(ctx, sent)
	if err != nil {
		t.Fatal(err)
	}
	defer replay.Close(ctx)
	var used []bool
	for range 7 {
		plans, err := replay.Run(ctx, true)
		if err != nil {
			t.Fatal(err)
		}
		if len(plans) != 1 || plans[0].Plan.Rows != 9999 {
			t.Fatalf("a run gives %+v; want the 9,999 rows of the captured values", plans)
		}
		used = append(used, plans[0].Plan.Uses("uneven_holder"))
	}
	if used[0] || !used[6] {
		t.Errorf("the index stands in the plans %v; want the plan for this value first, and the one for every value after five runs", used)
	}
	only, err := replay.Run(ctx, false)
	if err != nil || len(only) != 1 || only[0].Plan.ExecutionMs != 0 || !only[0].Plan.Uses("uneven_holder") {
		t.Errorf("without reading: %+v, %v; want the plan alone", only, err)
	}
}

func TestAReplayDoesWithoutTheSnapshotThatTwoConnectionsShared(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	config := storetest.Open(t).Pool.Config().ConnConfig.Copy()
	owner, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = owner.Close(ctx) }()
	mustExec(t, owner, `create table public.halves (id int primary key, side text not null)`)
	mustExec(t, owner, `insert into halves select n, case when n % 2 = 0 then 'even' else 'odd' end from generate_series(1, 1000) n`)
	mustExec(t, owner, `create index halves_side on halves (side)`)
	mustExec(t, owner, `vacuum (analyze) halves`)
	tap, err := onesource.OpenTap(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer tap.Close()
	var servers []*pgx.Conn
	for range 3 {
		server, err := pgx.Connect(ctx, tap.DSN())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = server.Close(ctx) }()
		servers = append(servers, server)
	}
	const read = `select id from halves where side = $1`
	sent := tap.During(func() {
		mustExec(t, servers[0], `begin isolation level repeatable read read only`)
		var snapshot string
		if err := servers[0].QueryRow(ctx, `select pg_export_snapshot()`).Scan(&snapshot); err != nil {
			t.Fatal(err)
		}
		mustExec(t, servers[1], `begin isolation level repeatable read read only`)
		mustExec(t, servers[1], `set transaction snapshot '`+snapshot+`'`)
		mustExec(t, servers[1], `set local enable_indexscan = off; set local enable_bitmapscan = off`)
		mustExec(t, servers[1], read, "even")
		mustExec(t, servers[2], `begin isolation level repeatable read read only; set transaction snapshot '`+snapshot+`'; set local enable_seqscan = off; set local enable_bitmapscan = off`)
		mustExec(t, servers[2], read, "odd")
		for _, server := range servers {
			mustExec(t, server, `commit`)
		}
	})
	plans, err := tap.Explain(ctx, sent)
	if err != nil {
		t.Fatal(err)
	}
	if len(plans) != 2 || plans[0].Plan.Rows != 500 || plans[1].Plan.Rows != 500 {
		t.Fatalf("the replay gives %+v; want the two reads of 500 rows and nothing for the snapshot", plans)
	}
	if plans[0].Plan.Uses("halves_side") || !plans[1].Plan.Uses("halves_side") {
		t.Errorf("the plans are %s and %s; want the index only where the server's own begin turned the other scans off", plans[0].Plan.Shape(), plans[1].Plan.Shape())
	}
}

func TestASettingOfOnePipelineHoldsForThatPipelineAlone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	config := storetest.Open(t).Pool.Config().ConnConfig.Copy()
	owner, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = owner.Close(ctx) }()
	mustExec(t, owner, `create table public.watched (id int primary key, viewer text not null)`)
	mustExec(t, owner, `insert into watched select n, 'viewer-' || n % 10 from generate_series(1, 1000) n`)
	mustExec(t, owner, `create function public.seen_by(text) returns boolean language sql stable as $$ select $1 = current_setting('test.viewer', true) $$`)
	mustExec(t, owner, `vacuum (analyze) watched`)
	tap, err := onesource.OpenTap(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer tap.Close()
	server, err := pgx.Connect(ctx, tap.DSN())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = server.Close(ctx) }()
	mustExec(t, server, `select set_config('test.lasting', 'yes', false)`)
	const read = `select id from watched where seen_by(viewer) and current_setting('test.lasting', true) = 'yes'`
	sent := tap.During(func() {
		batch := &pgx.Batch{}
		batch.Queue(`select set_config('test.before', current_setting('statement_timeout'), true)`)
		batch.Queue(`select set_config('test.viewer', $1, true), set_config('statement_timeout', '1min', true)`, "viewer-3")
		batch.Queue(`select id from watched where current_setting('statement_timeout') = '0'`)
		batch.Queue(`select set_config('statement_timeout', current_setting('test.before'), true)`)
		batch.Queue(read)
		if err := server.SendBatch(ctx, batch).Close(); err != nil {
			t.Fatal(err)
		}
		mustExec(t, server, read)
	})
	plans, err := tap.Explain(ctx, sent)
	if err != nil {
		t.Fatal(err)
	}
	if len(plans) != 3 || plans[0].Plan.Rows != 1000 || plans[1].Plan.Rows != 100 || plans[2].Plan.Rows != 0 {
		t.Errorf("the replay gives %+v; want 1000 rows where the server's limit is off, the viewer's 100 rows in its pipeline, and none after it", plans)
	}
}

func count(t *testing.T, conn *pgx.Conn) (n int) {
	t.Helper()
	if err := conn.QueryRow(context.Background(), `select count(*) from notes`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestTheTapsAddressHoldsTheLoginAndNoOtherHost(t *testing.T) {
	t.Parallel()
	config, err := pgx.ParseConfig("postgres://some:p%40ss@10.1.2.3:5432/dispatch?sslmode=require")
	if err != nil {
		t.Fatal(err)
	}
	tap, err := onesource.OpenTap(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}
	defer tap.Close()
	at, err := url.Parse(tap.DSN())
	if err != nil {
		t.Fatal(err)
	}
	if password, _ := at.User.Password(); at.User.Username() != "some" || password != "p@ss" || at.Hostname() != "127.0.0.1" || at.Path != "/dispatch" || at.RawQuery != "sslmode=disable&synchronous_commit=off" {
		t.Error("the tap's address does not name its own port with the login of the database")
	}
}
