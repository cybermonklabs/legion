package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"math"
	mrand "math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAListIsFittedByThePlanItsCallsRun: a prepared statement's calls run its general plan, an
// index scan here that touches a block for each value, where a plan made for the values of a long
// list reads the whole table once and touches 500 blocks at any length. Each value returns a row, so
// where production's calls return a quarter as many, the list is a quarter as long. Where they return
// more, or a count returns its one row at any length, the blocks alone set it. A length that a trial
// ran is not fitted again, and stands where its probe fails.
func TestAListIsFittedByThePlanItsCallsRun(t *testing.T) {
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, shapeTestAdmin(t))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	for _, sql := range []string{
		"drop schema if exists neighbour_lists_test cascade", "create schema neighbour_lists_test", "set search_path = neighbour_lists_test",
		"create table entries as select id::bigint, repeat('n', 150) as note from generate_series(1, 20000) id order by md5(id::text)",
		"alter table entries add primary key (id)", "vacuum analyze entries", "set enable_bitmapscan = off",
	} {
		if _, err := conn.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	defer conn.Exec(ctx, "drop schema neighbour_lists_test cascade")
	ids := neighbourPool{columns: []string{"id"}}
	for id := range int64(neighbourPoolRows) {
		ids.rows = append(ids.rows, []any{10*id + 1})
	}
	for _, c := range []struct {
		returned     string
		rows, values float64
		trials       int
	}{{"note", 0, 1000, 0}, {"note", 250, 250, 0}, {"note", 4000, 1000, 0}, {"count(note)", 1, 1000, 0}, {"note", 250, 400, 400}, {"1/(id-id)", 250, 400, 400}} {
		s := &neighbourDrivenStatement{
			s: neighbourStatement{Hash: "list", Text: "select " + c.returned + " from entries where id = any($1)", MeanBlocks: 1000, MeanRows: c.rows, ListValues: c.trials},
			draw: neighbourDraw{list: neighbourArrayValues, pools: map[string]neighbourPool{"entries": ids},
				params: []neighbourParam{{N: 1, Kind: paramColumn, Table: "entries", Column: "id", Array: true, oid: pgtype.Int8ArrayOID}}},
		}
		if err := s.fitLists(ctx, conn, mrand.New(mrand.NewPCG(1, 1))); err != nil || (s.run.FirstError != "") != (c.returned == "1/(id-id)") {
			t.Fatal(err, s.run.FirstError)
		}
		if math.Abs(float64(s.draw.list)-c.values) > 0.2*c.values || c.values == 1000 && math.Abs(s.run.ProbedBlocks-1000) > 100 {
			t.Errorf("a list of %s whose production calls touch 1000 blocks and return %g rows takes %d values that touch %g, want about %g", c.returned, c.rows, s.draw.list, s.run.ProbedBlocks, c.values)
		}
	}
}

var errNeighbourTestProbe = errors.New("the probe failed")

// TestAListsLengthIsFitted: a call with a fixed cost and a list a tenth of the length that its first
// probe hints at both reach production's blocks; rows that grow with the list hold it to production's,
// and rows that do not leave it to the blocks; where no length has them all, or a probe fails, the
// nearest probed stands.
func TestAListsLengthIsFitted(t *testing.T) {
	type cost func(call, list int) (blocks, rows float64)
	for _, c := range []struct {
		what         string
		blocks, rows float64
		of           cost
		least, most  int
	}{
		{"blocks and rows a value", 1000, 200, func(_, n int) (float64, float64) { return 5 * float64(n), float64(n) }, 180, 220},
		{"a fixed part", 1000, 500, func(_, n int) (float64, float64) { return 500 + float64(n), float64(n) }, 400, 550},
		{"rows that hold it", 8000, 1100, func(_, n int) (float64, float64) { return 6 * float64(n), 1.7 * float64(n) }, 580, 715},
		{"a first probe of far more rows than the rest", 500, 100, func(call, n int) (float64, float64) {
			if call == 0 {
				return 300, 400
			}
			return 5 * float64(n), float64(n)
		}, 90, 110},
		{"rows of any length, over production's", 1000, 100, func(_, n int) (float64, float64) { return float64(n), 115 }, 900, 1100},
		{"one row of any length", 1000, 1, func(_, n int) (float64, float64) { return float64(n), 1 }, 900, 1100},
		{"a plan that changes past 400 values", 1000, 0, func(_, n int) (float64, float64) {
			if n > 400 {
				return 9000, 0
			}
			return 2 * float64(n), 0
		}, 200, 400},
		{"a last probe just over production's rows", 8000, 1100, func(call, n int) (float64, float64) {
			if call == 3 {
				return 6 * float64(n), 1.105 * 1100
			}
			return 6 * float64(n), 1.7 * float64(n)
		}, 580, 715},
		{"the same blocks at any length", 1000, 600, func(_, n int) (float64, float64) { return 500, float64(n) }, 540, 660},
		{"an error after good probes", 1000, 0, func(call, n int) (float64, float64) {
			if call == 3 {
				return -1, 0
			}
			return 2 * float64(n), 0
		}, 192, 192},
	} {
		call := 0
		got, err := fitListLength(neighbourArrayValues, neighbourPoolRows, c.blocks, c.rows, func(n int) (listProbe, error) {
			blocks, rows := c.of(call, n)
			call++
			if blocks < 0 {
				return listProbe{}, errNeighbourTestProbe
			}
			return listProbe{list: n, blocks: blocks, rows: rows}, nil
		})
		if errors.Is(err, errNeighbourTestProbe) != (c.what == "an error after good probes") || got.list < c.least || got.list > c.most {
			t.Errorf("%s: production's calls touch %g blocks and return %g rows, and the list takes %+v (%v) after %d probes, want %d to %d values", c.what, c.blocks, c.rows, got, err, call, c.least, c.most)
		}
	}
}

// TestAMinutesUnnamedCallsKeepProductionsTransactions: 100 utility calls are 50 transactions, which hold
// the reads but for those of the 80 transactions that production has and no statement of the load is.
func TestAMinutesUnnamedCallsKeepProductionsTransactions(t *testing.T) {
	u := neighbourUnnamed{transactions: everyNeighbourMinute(50), inside: everyNeighbourMinute(275), alone: everyNeighbourMinute(30)}
	u.transactions[7], u.inside[7], u.alone[7] = 0, 0, 40
	for _, c := range []struct {
		measured                          bool
		m, units                          int
		transactions, inside, alone, most int
	}{{true, 3, 80, 50, 275, 30, 6}, {true, 7, 40, 0, 0, 40, 0}} {
		var transactions, inside, alone, most int
		for i := range c.units {
			reads, transaction := u.unit(c.measured, c.m, i)
			if transaction {
				transactions, inside, most = transactions+1, inside+reads, max(most, reads)
			} else {
				alone += reads
			}
		}
		if transactions != c.transactions || inside != c.inside || alone != c.alone || most != c.most {
			t.Errorf("minute %d sends %d transactions around %d reads, at most %d in one, and %d reads alone; want %d, %d, %d and %d", c.m, transactions, inside, most, alone, c.transactions, c.inside, c.most, c.alone)
		}
	}
}

// TestTheNeighbourDriveSendsEachMinutesScheduleInItsMeasuredMinute: on seeded databases, each
// statement sends in minute m of the measured hour its calls of minute m, every call returning, so
// each minute's share sent is whole; its parameters are drawn from the columns its text compares
// them with; a statement on a column the schema lacks runs no call and is named with its share; a
// fitted database runs a read made from its largest table; each database's writes run their
// tables' shares of each operation, keeping every key, check and foreign key, a delete taking no
// claim a delivery refers to and the deliveries it inserts referring only to the half of claims
// its deletes do not take, and an update or a delete missing only a row that another write changed
// after it had begun to read and before it held the row; a write on a table the schema lacks is named with its share; the
// warm-up's calls count in no measured minute; the calls that production makes beyond those of its
// statements are sent, its utility calls as the start and the end of transactions, its other
// transactions as one read each; and each database stands beside production's sizes.
func TestTheNeighbourDriveSendsEachMinutesScheduleInItsMeasuredMinute(t *testing.T) {
	name := neighbourTestNames(t)
	profile := neighbourTestProfile(name)
	profile.Databases[0].Statements[0].Calls[5] = 40
	profile.Databases[0].Statements = append(profile.Databases[0].Statements,
		neighbourStatement{Hash: "list", Calls: everyNeighbourMinute(1), MeanBlocks: 90, Text: "select project from claims where token = any($1::text[])"},
		neighbourStatement{Hash: "constants", Calls: everyNeighbourMinute(1), Text: "select issue, (select json_build_object($2, c.state)) from claims c where c.project = $1"})
	target := &profile.Databases[0].Target
	target.Calls, target.Utility, target.Transactions = everyNeighbourMinute(120), everyNeighbourMinute(20), everyNeighbourMinute(75)
	target.Calls[5] = 150
	target.Utility[59], target.Transactions[59] = 0, 0
	_, admin, _ := seedNeighbourTestDatabases(t, profile, name)
	f := neighbourTestDrive(t, admin, profile, neighbourTestNoDrop, name("legion_infra"), name("ledger"))

	if f.ScheduleLowestMinuteShare < 1 || f.ScheduleSentShare < 1 || len(f.ScheduleMinutes) != 60 || f.ServerStatements || f.ServerNote == "" {
		t.Errorf("the schedule's lowest minute sent %g and the hour %g over %d minutes (server %t, %q); want every call of 60 minutes and the missing server read said",
			f.ScheduleLowestMinuteShare, f.ScheduleSentShare, len(f.ScheduleMinutes), f.ServerStatements, f.ServerNote)
	}
	if !f.WindowStart.Equal(f.DriveStart.Add(4*neighbourTestMinute)) || !f.WindowEnd.Equal(f.WindowStart.Add(60*neighbourTestMinute)) {
		t.Errorf("the measured hour runs from %s to %s after a drive from %s, want it from the warm-up's end for 60 minutes", f.WindowStart, f.WindowEnd, f.DriveStart)
	}
	if w := f.Warmup; w.EndedBy != warmupEndedByBound || !w.Start.Equal(f.DriveStart) || !w.End.Equal(f.WindowStart) || w.MaxS != (4*neighbourTestMinute).Seconds() {
		t.Errorf("neighbour.json's warmup is %+v, want -warmup's, ended by its bound at the measured hour's start", w)
	}
	infra := drivenDatabase(t, f, name("legion_infra"))
	s1 := drivenStatement(t, infra, "s1")
	for _, m := range []int{0, 5, 59} {
		want := int64(profile.Databases[0].Statements[0].Calls[m])
		if s1.Scheduled[m] != want || s1.Sent[m] != want || s1.Errors[m] != 0 {
			t.Errorf("s1 in minute %d: %d scheduled, %d sent, %d failed (%s); want its %d calls of that minute sent", m, s1.Scheduled[m], s1.Sent[m], s1.Errors[m], s1.FirstError, want)
		}
	}
	unnamed := drivenStatement(t, infra, "unnamed")
	for m, want := range map[int]struct{ calls, transactions int64 }{0: {120, 75}, 5: {150, 75}, 59: {120, 120}} {
		var sent, named int64
		for _, s := range infra.Statements {
			sent += s.Sent[m]
			if s.Hash != unnamed.Hash {
				named += s.Sent[m]
			}
		}
		if sent < want.calls-6 || sent > want.calls+6 || named+unnamed.Transactions[m] < want.transactions-3 || named+unnamed.Transactions[m] > want.transactions+3 || unnamed.Errors != [60]int64{} {
			t.Errorf("legion_infra sent %d calls in minute %d, %d of them its statements', and the others in %d transactions (%s); want production's %d calls in %d transactions", sent, m, named, unnamed.Transactions[m], unnamed.FirstError, want.calls, want.transactions)
		}
	}
	if list := drivenStatement(t, infra, "list"); list.ListValues <= neighbourArrayValues || list.ProbedBlocks < 60 || list.ProbedBlocks > 120 || list.Errors != [60]int64{} {
		t.Errorf("a list whose production calls touch 90 blocks takes %d values that touch %g, failing %v (%s); want as many as touch about 90", list.ListValues, list.ProbedBlocks, list.Errors, list.FirstError)
	}
	if c := drivenStatement(t, infra, "constants"); c.Errors != [60]int64{} || c.Sent[0] == 0 || c.Sent[0] != c.Scheduled[0] {
		t.Errorf("a statement with a constant of no type of its own sent %d of %d calls (%s), want each", c.Sent[0], c.Scheduled[0], c.FirstError)
	}
	var drawn []string
	for _, p := range s1.Params {
		drawn = append(drawn, p.Table+"."+p.Column)
	}
	if strings.Join(drawn, " ") != "claims.project claims.issue" {
		t.Errorf("s1's parameters are drawn from %v, want claims.project and claims.issue", drawn)
	}
	if len(infra.NotRun) != 1 || infra.NotRun[0].Hash != "s2" || !strings.Contains(infra.NotRun[0].Error, "working_repository") || !near(infra.NotRunShare, 0.3) {
		t.Errorf("the statements that do not run are %+v (%g of the time), want s2 alone, on a column the first commit's schema lacks, at its 0.3", infra.NotRun, infra.NotRunShare)
	}
	if infra.ProductionBytes != 4<<20 || infra.RunBytes <= 0 || len(infra.Relations) != 3 || infra.Relations[0].RunBytes == nil || *infra.Relations[0].RunBytes < 2<<20 ||
		infra.Relations[2].RunBytes != nil {
		t.Errorf("legion_infra's sizes are %d measured and %d run, relations %+v; want the measured claims beside the run's, and the retired table with none", infra.ProductionBytes, infra.RunBytes, infra.Relations)
	}
	ledger := drivenDatabase(t, f, name("ledger"))
	for _, hash := range []string{"fitted-read", "INSERT entries"} {
		s := drivenStatement(t, ledger, hash)
		var sent, scheduled int64
		for m := range s.Sent {
			sent += s.Sent[m]
			scheduled += s.Scheduled[m]
		}
		if scheduled == 0 || sent != scheduled {
			t.Errorf("ledger's %s sent %d of %d scheduled (%s)", hash, sent, scheduled, s.FirstError)
		}
	}
	for _, hash := range []string{"INSERT claims", "INSERT pending_task_deliveries", "UPDATE claims", "DELETE claims", "DELETE pending_task_deliveries"} {
		s := drivenStatement(t, infra, hash)
		var sent, scheduled, errors, asked, written int64
		for m := range s.Sent {
			sent, scheduled, errors = sent+s.Sent[m], scheduled+s.Scheduled[m], errors+s.Errors[m]
			asked, written = asked+s.Tuples[m], written+s.TuplesWritten[m]
		}
		least := asked
		if !strings.HasPrefix(hash, "INSERT") {
			least = int64(math.Ceil(neighbourWriteFloor * float64(asked)))
		}
		if scheduled == 0 || sent != scheduled || errors != 0 || asked == 0 || written < least || written > asked {
			t.Errorf("legion_infra's %s sent %d of %d scheduled with %d failed (%s), writing %d of the %d tuples it asked for; want every call, no failure and at least %d tuples written",
				hash, sent, scheduled, errors, s.FirstError, written, asked, least)
		}
		if *s.ProductionTuples != profileWriteShare(t, profile.Databases[0], hash) {
			t.Errorf("legion_infra's %s schedules tuples %v, want its share of its operation's", hash, s.ProductionTuples)
		}
	}
	if len(infra.Writes) != 3 {
		t.Errorf("legion_infra's write operations are %+v, want INSERT, UPDATE and DELETE", infra.Writes)
	}
	for _, w := range infra.Writes {
		var sent, written, tablesSent, tablesWritten int64
		for _, s := range infra.Statements {
			if op, _, _ := strings.Cut(s.Hash, " "); s.Origin == neighbourOriginWrites && op == w.Operation {
				for m := range s.Sent {
					tablesSent, tablesWritten = tablesSent+s.Sent[m], tablesWritten+s.TuplesWritten[m]
				}
			}
		}
		for m := range w.Sent {
			sent, written = sent+w.Sent[m], written+w.TuplesWritten[m]
		}
		want := profileWriteOp(t, profile.Databases[0], w.Operation)
		if sent == 0 || sent != tablesSent || written != tablesWritten || w.ProductionStatements != want.Statements || w.ProductionTuples != want.Tuples {
			t.Errorf("legion_infra's %s sent %d statements writing %d tuples beside production's %v and %v, want its tables' %d and %d beside its operation's every table's",
				w.Operation, sent, written, w.ProductionStatements, w.ProductionTuples, tablesSent, tablesWritten)
		}
	}
	if len(infra.WritesNotRun) != 1 || infra.WritesNotRun[0].Hash != "INSERT retired" || !near(infra.WritesNotRun[0].Share, 0.1) {
		t.Errorf("the writes not run are %+v, want the inserts into retired, which the schema lacks, at their 0.1", infra.WritesNotRun)
	}
	dsn, err := neighbourDSN(admin, neighbourTestDatabase(name("legion_infra")))
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	var inserted, otherHalf int64
	if err := conn.QueryRow(context.Background(), `select count(*), count(*) filter (where (hashtext(row(claim_token)::text) & 1) <> 0)
		from pending_task_deliveries where id >= 1000000000`).Scan(&inserted, &otherHalf); err != nil {
		t.Fatal(err)
	}
	var projects int64
	if err := conn.QueryRow(context.Background(), "select count(distinct project) from claims").Scan(&projects); err != nil || projects != 1 {
		t.Errorf("a daemon's claims are of %d projects (%v), want one, as each daemon's database holds", projects, err)
	}
	if inserted == 0 || otherHalf != 0 {
		t.Errorf("of the %d deliveries the drive inserted, %d refer to a claim of the half its deletes take, want none", inserted, otherHalf)
	}
}

// TestAWriteTakesOtherRowsThanAnotherInFlight: two calls whose keys are the same, as most are in a table
// that is filled and emptied, run at once. The second writes as many rows as it asks for and waits for
// none of the first's, which it would find gone or in a new version.
func TestAWriteTakesOtherRowsThanAnotherInFlight(t *testing.T) {
	ctx := context.Background()
	admin := shapeTestAdmin(t)
	var conns [2]*pgx.Conn
	for i := range conns {
		conn, err := pgx.Connect(ctx, admin)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close(ctx)
		conns[i] = conn
	}
	if _, err := conns[0].Exec(ctx, `drop schema if exists neighbour_writes_test cascade; create schema neighbour_writes_test;
		create table neighbour_writes_test.queue (id text primary key, state text not null)`); err != nil {
		t.Fatal(err)
	}
	defer conns[0].Exec(ctx, "drop schema neighbour_writes_test cascade")
	queue := &fillTable{schema: "neighbour_writes_test", name: "queue", ident: `"neighbour_writes_test"."queue"`,
		cols: []*fillColumn{{name: "id", unique: true}, {name: "state"}}}
	const key, asked = "row-04", int64(3)
	for _, op := range []string{"UPDATE", "DELETE"} {
		text, why, err := neighbourWriteByKey(op, []*fillTable{queue}, queue, nil, "id", &neighbourWrite{}, func(*fillTable, []string) (neighbourPool, error) {
			return neighbourPool{columns: []string{"id"}, rows: [][]any{{key}}}, nil
		})
		if err != nil || why != "" {
			t.Fatal(err, why)
		}
		if _, err := conns[0].Exec(ctx, `truncate neighbour_writes_test.queue;
			insert into neighbour_writes_test.queue select 'row-' || lpad(g::text, 2, '0'), 'new' from generate_series(1, 9) g`); err != nil {
			t.Fatal(err)
		}
		tx, err := conns[0].Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if tag, err := tx.Exec(ctx, text, key, asked); err != nil || tag.RowsAffected() != asked {
			t.Fatalf("the first %s writes %d rows (%v), want %d", op, tag.RowsAffected(), err, asked)
		}
		type answer struct {
			rows int64
			err  error
		}
		answered := make(chan answer, 1)
		go func() {
			tag, err := conns[1].Exec(ctx, text, key, asked)
			answered <- answer{tag.RowsAffected(), err}
		}()
		waits := testwait.Until(t, "the second write's answer, or its wait for the first", func() (bool, bool) {
			var blocked bool
			if err := tx.QueryRow(ctx, "select cardinality(pg_blocking_pids($1)) > 0", int32(conns[1].PgConn().PID())).Scan(&blocked); err != nil {
				t.Fatal(err)
			}
			return blocked, blocked || len(answered) > 0
		})
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		if got := testwait.Receive(t, "the second write's answer", answered); got.err != nil || got.rows != asked || waits {
			t.Errorf("the second %s of the same rows waits for the first %t and writes %d rows (%v), want %d of the other rows without a wait",
				op, waits, got.rows, got.err, asked)
		}
	}
}

// TestACallOnAnUpsertedTableWritesItsOneRow: a table that production upserts takes its own calls of one row,
// and the operation's other tables share the rest. Each call updates the row of its key and inserts none, as
// Postgres counts production's.
func TestACallOnAnUpsertedTableWritesItsOneRow(t *testing.T) {
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, shapeTestAdmin(t))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, `drop schema if exists neighbour_upserts_test cascade; create schema neighbour_upserts_test;
		create table neighbour_upserts_test.events (id bigint primary key, note text);
		create table neighbour_upserts_test.positions (consumer text primary key, seq bigint not null, twice bigint generated always as (seq * 2) stored);
		insert into neighbour_upserts_test.positions values ('one', 1)`); err != nil {
		t.Fatal(err)
	}
	defer conn.Exec(ctx, "drop schema neighbour_upserts_test cascade")
	statements, notRun, err := neighbourWriteStatements(ctx, conn, neighbourDatabase{Distribution: neighbourDefaultDistribution,
		Writes: &neighbourWrites{Operations: []neighbourWriteOp{{Operation: "INSERT", Statements: neighbourMinutes{0: 100}, Tuples: neighbourMinutes{0: 130},
			Tables: []neighbourTableShare{{Table: "neighbour_upserts_test.events", Share: 1}, {Table: "neighbour_upserts_test.positions", Upserts: &neighbourMinutes{0: 60}}}}}}}, 1)
	if err != nil || len(notRun) != 0 || len(statements) != 2 {
		t.Fatalf("the writes are %d statements with %+v not run (%v), want both tables'", len(statements), notRun, err)
	}
	events, positions := statements[0], statements[1]
	if events.calls[0] != 40 || events.run.ProductionTuples[0] != 70 || positions.calls[0] != 60 || positions.run.ProductionTuples[0] != 60 {
		t.Errorf("minute 0 gives the inserted table %g calls of %g tuples and the upserted %g of %g, want 40 of 70 and 60 of 60",
			events.calls[0], events.run.ProductionTuples[0], positions.calls[0], positions.run.ProductionTuples[0])
	}
	args, asked := positions.write.args(mrand.New(mrand.NewPCG(7, 0)), true, 0)
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	counted := func() (inserted, updated int64) {
		t.Helper()
		if err := tx.QueryRow(ctx, "select n_tup_ins, n_tup_upd from pg_stat_xact_user_tables where relid = 'neighbour_upserts_test.positions'::regclass").Scan(&inserted, &updated); err != nil {
			t.Fatal(err)
		}
		return inserted, updated
	}
	wasInserted, wasUpdated := counted()
	if tag, err := tx.Exec(ctx, positions.s.Text, args...); err != nil || asked != 1 || tag.RowsAffected() != 1 {
		t.Fatalf("a call asks for %d rows and writes %d (%v), want 1 of 1", asked, tag.RowsAffected(), err)
	}
	if inserted, updated := counted(); inserted != wasInserted || updated != wasUpdated+1 {
		t.Errorf("Postgres counts %d rows inserted and %d updated by a call, want 0 and 1", inserted-wasInserted, updated-wasUpdated)
	}
}

// TestTheNeighbourDriveWritesTupleOnlyMinutesWithOneStatementPerAllocatedTable: an operation's
// tuples in a minute with no measured statement are written whole, one statement on each table
// their shares give tuples, a table of no share none, and a single tuple goes to one table in its
// own minute; production's statement count stays zero.
func TestTheNeighbourDriveWritesTupleOnlyMinutesWithOneStatementPerAllocatedTable(t *testing.T) {
	name := neighbourTestNames(t)
	profile := neighbourTestProfile(name)
	tables := []neighbourTableShare{{Table: "write_major", Share: 0.75}, {Table: "write_minor", Share: 0.25}, {Table: "write_idle", Share: 0}}
	profile.Databases[3].Fitted = nil
	profile.Databases[3].Writes = &neighbourWrites{Operations: []neighbourWriteOp{
		{Operation: "INSERT", Tuples: neighbourMinutes{0: 8, 1: 1}, Tables: tables},
		{Operation: "UPDATE", Tuples: neighbourMinutes{7: 8, 8: 1}, Tables: tables},
		{Operation: "DELETE", Tuples: neighbourMinutes{58: 1, 59: 8}, Tables: tables},
	}}
	_, admin, _ := seedNeighbourTestDatabases(t, profile, name)
	dsn, err := neighbourDSN(admin, neighbourTestDatabase(name("ledger")))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, `create table write_major (id bigint primary key, value bigint not null) with (autovacuum_enabled = false);
		create table write_minor (like write_major including all) with (autovacuum_enabled = false);
		create table write_idle (like write_major including all) with (autovacuum_enabled = false);
		insert into write_major select g, 0 from generate_series(1, 4000) g;
		insert into write_minor select g, 0 from generate_series(1, 4000) g;
		insert into write_idle select g, 0 from generate_series(1, 4000) g;
		create table changed_rows (relation text not null, operation text not null);
		create function record_changed_row() returns trigger language plpgsql as $$
		begin
			insert into changed_rows values (TG_TABLE_NAME, TG_OP);
			return null;
		end $$;
		create trigger record_change after insert or update or delete on write_major for each row execute function record_changed_row();
		create trigger record_change after insert or update or delete on write_minor for each row execute function record_changed_row();
		create trigger record_change after insert or update or delete on write_idle for each row execute function record_changed_row();`); err != nil {
		t.Fatal(err)
	}
	f, err := driveNeighbours(ctx, neighbourDriveOptions{dsn: admin, profile: profile, profileSHA256: "sha",
		only: []string{name("ledger")}, duration: 64 * neighbourTestMinute, minute: neighbourTestMinute,
		conns: 4, inFlight: neighbourTestNoDrop, seed: 7, logger: log.New(io.Discard, "", 0)})
	if err != nil {
		t.Fatalf("drive: %v", err)
	}
	d := drivenDatabase(t, f, name("ledger"))
	b, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	var record struct {
		Writes []struct {
			Operation           string    `json:"operation"`
			SyntheticStatements [60]int64 `json:"synthetic_statements"`
		} `json:"writes"`
		Statements []struct {
			Hash                string    `json:"hash"`
			SyntheticStatements [60]int64 `json:"synthetic_statements"`
		} `json:"statements"`
	}
	if err := json.Unmarshal(b, &record); err != nil {
		t.Fatal(err)
	}
	if len(d.WritesNotRun) != 0 {
		t.Errorf("tuple-only writes could not run: %+v", d.WritesNotRun)
	}
	for _, target := range []struct {
		op                  string
		minute, smallMinute int
	}{{"INSERT", 0, 1}, {"UPDATE", 7, 8}, {"DELETE", 59, 58}} {
		found := false
		for _, w := range d.Writes {
			if w.Operation != target.op {
				continue
			}
			found = true
			for m := range 60 {
				wantCalls, wantTuples := int64(0), int64(0)
				if m == target.minute {
					wantCalls, wantTuples = 2, 8
				}
				if m == target.smallMinute {
					wantCalls, wantTuples = 1, 1
				}
				if w.ProductionStatements[m] != 0 || w.Sent[m] != wantCalls || w.TuplesWritten[m] != wantTuples {
					t.Errorf("%s minute %d: production %g statements, sent %d, wrote %d tuples; want 0, %d, %d",
						target.op, m, w.ProductionStatements[m], w.Sent[m], w.TuplesWritten[m], wantCalls, wantTuples)
				}
			}
		}
		if !found {
			t.Errorf("the drive reports no %s operation", target.op)
		}
		for _, w := range record.Writes {
			if w.Operation == target.op && (w.SyntheticStatements[target.minute] != 2 || w.SyntheticStatements[target.smallMinute] != 1) {
				t.Errorf("%s plans %d synthetic statements in minute %d and %d in minute %d, want 2 and 1",
					target.op, w.SyntheticStatements[target.minute], target.minute, w.SyntheticStatements[target.smallMinute], target.smallMinute)
			}
		}
		for _, table := range []struct {
			name   string
			tuples int64
		}{{"write_major", 6}, {"write_minor", 2}, {"write_idle", 0}} {
			hash := target.op + " " + table.name
			var changed int64
			if err := conn.QueryRow(ctx, "select count(*) from changed_rows where relation = $1 and operation = $2", table.name, target.op).Scan(&changed); err != nil {
				t.Fatal(err)
			}
			wantChanged := table.tuples
			if table.name == "write_major" {
				wantChanged++
			}
			if changed != wantChanged {
				t.Errorf("%s changed %d real rows, want %d", hash, changed, wantChanged)
			}
			found = false
			for _, s := range d.Statements {
				if s.Hash != hash {
					continue
				}
				found = true
				for m := range 60 {
					wantCalls, wantTuples := int64(0), int64(0)
					if m == target.minute {
						wantTuples = table.tuples
						if wantTuples > 0 {
							wantCalls = 1
						}
					}
					if m == target.smallMinute && table.name == "write_major" {
						wantCalls, wantTuples = 1, 1
					}
					if s.ProfileCalls[m] != 0 || s.Scheduled[m] != wantCalls || s.Sent[m] != wantCalls || s.Errors[m] != 0 ||
						s.Tuples == nil || s.TuplesWritten == nil || s.Tuples[m] != wantTuples || s.TuplesWritten[m] != wantTuples {
						t.Errorf("%s minute %d: measured %g, scheduled %d, sent %d, errors %d (%s), asked %v, wrote %v; want measured 0, calls %d and tuples %d",
							hash, m, s.ProfileCalls[m], s.Scheduled[m], s.Sent[m], s.Errors[m], s.FirstError, s.Tuples, s.TuplesWritten, wantCalls, wantTuples)
					}
				}
			}
			if table.tuples > 0 && !found {
				t.Errorf("%s has tuples but no driven statement", hash)
			}
			for _, s := range record.Statements {
				if s.Hash == hash {
					want := int64(0)
					if table.tuples > 0 {
						want = 1
					}
					if s.SyntheticStatements[target.minute] != want {
						t.Errorf("%s minute %d plans %d synthetic statements, want %d", hash, target.minute, s.SyntheticStatements[target.minute], want)
					}
					wantSmall := int64(0)
					if table.name == "write_major" {
						wantSmall = 1
					}
					if s.SyntheticStatements[target.smallMinute] != wantSmall {
						t.Errorf("%s minute %d plans %d synthetic statements, want %d", hash, target.smallMinute, s.SyntheticStatements[target.smallMinute], wantSmall)
					}
				}
			}
		}
	}
}

// TestTheNeighbourDriveNamesAMinuteItCouldNotSend: a statement that takes longer than its calls'
// spacing on a database whose in-flight bound is one drops the arrivals past it, and the minutes it
// dropped them in fall under the share a run needs.
func TestTheNeighbourDriveNamesAMinuteItCouldNotSend(t *testing.T) {
	name := neighbourTestNames(t)
	profile := neighbourTestProfile(name)
	profile.Databases[2].Statements[0].Text = "select r.id, pg_sleep(0.01) from requests r where r.enrollment_id = $1 and r.state = $2"
	_, admin, _ := seedNeighbourTestDatabases(t, profile, name)
	f := neighbourTestDrive(t, admin, profile, 1, name("broker"))
	b1 := drivenStatement(t, drivenDatabase(t, f, name("broker")), "b1")
	var dropped int64
	for _, d := range b1.Dropped {
		dropped += d
	}
	if dropped == 0 || f.ScheduleLowestMinuteShare >= neighbourMinuteSentFloor {
		t.Errorf("a statement of 10 ms at 20 calls a 50 ms minute with one call in flight dropped %d and its lowest minute sent %g, want drops and a minute under %g",
			dropped, f.ScheduleLowestMinuteShare, neighbourMinuteSentFloor)
	}
}

// TestTheNeighbourHourStartsWhereTheWarmUpEnded: a warm-up whose -warmup-end-file is there from the
// start ends at its minimum, not at -warmup, and neighbour.json records it ended by the file. The
// measured hour and the read at each of its minute edges start there, so a drive whose -duration
// holds an hour from the latest warm-up end the test takes, and two minutes more, sends every
// minute whole, which an hour from -warmup would cut.
func TestTheNeighbourHourStartsWhereTheWarmUpEnded(t *testing.T) {
	const minute = neighbourTestMinute
	const latest = 14 * minute
	name := neighbourTestNames(t)
	profile := neighbourTestProfile(name)
	_, admin, _ := seedNeighbourTestDatabases(t, profile, name)
	file := filepath.Join(t.TempDir(), "warm")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var reads []time.Time
	f, err := driveNeighbours(context.Background(), neighbourDriveOptions{dsn: admin, profile: profile, profileSHA256: "sha", only: []string{name("legion_infra")},
		warmup: 40 * minute, warmupMin: 4 * minute, warmupEndFile: file, warmupPoll: minute / 5, duration: latest + 62*minute,
		minute: minute, conns: 4, inFlight: neighbourTestNoDrop, seed: 7, logger: log.New(io.Discard, "", 0),
		readings: func(context.Context, *pgx.Conn) (neighbourReadings, error) {
			mu.Lock()
			defer mu.Unlock()
			reads = append(reads, time.Now())
			return neighbourReadings{}, nil
		}})
	if err != nil {
		t.Fatalf("drive: %v", err)
	}

	w := f.Warmup
	if took := w.End.Sub(w.Start); w.EndedBy != endedByFile || !w.Start.Equal(f.DriveStart) || took < 4*minute || took > latest ||
		w.MinS != (4*minute).Seconds() || w.MaxS != (40*minute).Seconds() {
		t.Fatalf("neighbour.json's warmup is %+v, %s long; want it ended by the file at its minimum, %s", w, took, 4*minute)
	}
	if !f.WindowStart.Equal(w.End) || !f.WindowEnd.Equal(w.End.Add(60*minute)) {
		t.Errorf("the measured hour runs from %s to %s, want it from the warm-up's end at %s for 60 minutes", f.WindowStart, f.WindowEnd, w.End)
	}
	if f.ScheduleLowestMinuteShare < 1 || f.ScheduleSentShare < 1 {
		t.Errorf("the lowest minute sent %g of its schedule and the hour %g, want every minute whole", f.ScheduleLowestMinuteShare, f.ScheduleSentShare)
	}
	if len(reads) != 62 {
		t.Fatalf("pg_stat_statements was read %d times, want once before the schedule and at the hour's 61 minute edges", len(reads))
	}
	for m, at := range reads[1:] {
		if edge := w.End.Add(time.Duration(m) * minute); at.Before(edge) || (m == 0 && at.After(edge.Add(10*minute))) {
			t.Errorf("minute edge %d was read at %s, want it at the warm-up's end plus %d minutes, %s", m, at, m, edge)
		}
	}
}

// TestTheNeighbourDriveRefusesAWarmUpMinimumPastItsBound: a -warmup-min past -warmup is refused
// before the drive reads its inputs; one within it is not.
func TestTheNeighbourDriveRefusesAWarmUpMinimumPastItsBound(t *testing.T) {
	dir := t.TempDir()
	args := func(minimum string) []string {
		return []string{"-dsn-file", filepath.Join(dir, "pg-url"), "-profile", filepath.Join(dir, "profile.json"), "-duration", "2h",
			"-warmup", "30m", "-warmup-min", minimum, "-warmup-end-file", filepath.Join(dir, "warm"), "-out", filepath.Join(dir, "neighbour.json")}
	}
	want := "-warmup-min 40m0s is more than -warmup 30m0s"
	if err := runNeighbourDrive(args("40m")); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("a minimum past the bound: %v, want a refusal naming %q", err, want)
	}
	if err := runNeighbourDrive(args("20m")); err == nil || strings.Contains(err.Error(), "-warmup") {
		t.Errorf("a warm-up of 20 to 30 minutes was refused by its flags: %v", err)
	}
}

// Production deletes a plan's steps and writes them again, and the pair's hour is another than the
// replayed: shared out by the pair's counts, 240 of an hour's 1,000 deletes would take a table of 100
// rows that 50 inserts fill. The largest table takes what the others cannot lose.
func TestAnHoursDeletesLeaveATableItsRows(t *testing.T) {
	tw := &neighbourTableWrites{rows: map[string]int64{"events": 1_000_000, "steps": 100, "slots": 1000}}
	inserts := neighbourWriteOp{Tuples: neighbourMinutes{0: 500}, Tables: []neighbourTableShare{{Table: "events", Share: 0.9}, {Table: "steps", Share: 0.1}}}
	deletes := neighbourWriteOp{Tuples: neighbourMinutes{0: 1000}, Tables: []neighbourTableShare{{Table: "events", Share: 0.72}, {Table: "slots", Share: 0.04}, {Table: "steps", Share: 0.24}}}
	tw.keepRows(&inserts, &deletes)
	want := map[string]float64{"events": 0.905, "slots": 0.04, "steps": 0.055}
	for _, table := range deletes.Tables {
		if !nearRel(table.Share, want[table.Table]) {
			t.Errorf("%s takes %g of the deletes, want %g", table.Table, table.Share, want[table.Table])
		}
	}
}
