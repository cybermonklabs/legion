package telemetrytest

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The hold of an InsertBarrier: barrierStages views of the test's own, each of which sleeps
// barrierStage while the barrier is closed. ClickHouse refuses a sleep of more than 3 s a block,
// so the hold is a chain of sleeps, one block each, and each view reads whether the barrier is open
// as it starts, so an insert held when Open runs leaves within one stage. The whole hold, 40 s, is
// under the shipped reader's read_timeout of 60 s (reader/redpanda-connect.yaml), so an insert the
// test leaves held ends by itself before the reader gives up on it, and it is long past the time
// the test takes to see the hold and kill what it kills.
const (
	barrierStages = 16
	barrierStage  = 2500 * time.Millisecond
	barrierHold   = barrierStages * barrierStage
)

// InsertBarrier holds the reader's insert of one message on whichever of the store's servers takes
// it, until the test opens the barrier on that server or barrierHold has passed, so a fault the
// test brings about (a server's kill, the reader's kill) meets an insert in progress, which the
// test names by its server, its query id and the messages it holds (Await).
//
// Its objects are in the control database of each server. barrier_seen, a MergeTree table, holds
// each row of events.bus that watch selects, with the id of the query that inserted it (queryID())
// and the row's key, written by the view barrier_watch on events.bus. barrier_0 is a Null table the
// view barrier_arm fills with the row of barrier_seen whose key is the trigger, so only the insert
// that holds that row reaches the stages: barrier_1 to barrier_16, Null tables, each filled by a
// view of the one before that sleeps barrierStage while barrier_open, which Open writes a row into,
// is empty. ClickHouse writes a table's part before it runs the views on that table, so the held
// insert's rows are in events.bus and in barrier_seen, where Await and Retried read them, while the
// stages hold it. A view runs on its own server's inserts alone, never on a part another replica
// fetches, so each server holds its own inserts. Every view runs as its definer, the
// administrator, since the reader's login reads nothing.
type InsertBarrier struct {
	store   *Store
	trigger uint64
}

// HeldInsert is an insert an InsertBarrier holds: the server that runs it, its query id, the keys
// of the rows of events.bus it inserted that the barrier watches, in order, and Began, a moment no
// later than the one the server began it: the moment Await asked for its time in
// system.processes, less that time. The server reads that time after the question leaves, so a
// slow answer moves Began earlier, never later.
type HeldInsert struct {
	Server  string
	QueryID string
	Keys    []uint64
	Began   time.Time
}

// HeldUntil is the earliest moment a held insert can leave a barrier the test has not opened on
// its server: barrierHold after the server began it, since it entered the barrier after that.
func (h HeldInsert) HeldUntil() time.Time { return h.Began.Add(barrierHold) }

// HoldInsert makes, on each of the store's servers, a barrier that holds the insert whose rows of
// events.bus that watch selects include one whose key is trigger. watch is a condition on a row
// of events.bus and key an expression of a row that gives a UInt64, both as ClickHouse reads them.
// Every server must run.
func (s *Store) HoldInsert(t testing.TB, watch, key string, trigger uint64) *InsertBarrier {
	t.Helper()
	s.CreateControlDatabase(t)
	statements := []string{
		"CREATE TABLE control.barrier_open (opened DateTime64(3, 'UTC') DEFAULT now64(3, 'UTC')) ENGINE = MergeTree ORDER BY opened",
		"CREATE TABLE control.barrier_seen (query_id String, key UInt64, subject String, body_md5 String) ENGINE = MergeTree ORDER BY tuple()",
		"CREATE MATERIALIZED VIEW control.barrier_watch TO control.barrier_seen DEFINER = CURRENT_USER SQL SECURITY DEFINER AS SELECT queryID() AS query_id, toUInt64(" + key + ") AS key, subject, hex(MD5(body)) AS body_md5 FROM events.bus WHERE " + watch,
		"CREATE TABLE control.barrier_0 (key UInt64, slept UInt8) ENGINE = Null",
		"CREATE MATERIALIZED VIEW control.barrier_arm TO control.barrier_0 DEFINER = CURRENT_USER SQL SECURITY DEFINER AS SELECT key, toUInt8(0) AS slept FROM control.barrier_seen WHERE key = " + strconv.FormatUint(trigger, 10),
	}
	for stage := 1; stage <= barrierStages; stage++ {
		statements = append(statements,
			fmt.Sprintf("CREATE TABLE control.barrier_%d (key UInt64, slept UInt8) ENGINE = Null", stage),
			fmt.Sprintf("CREATE MATERIALIZED VIEW control.barrier_hold_%d TO control.barrier_%d DEFINER = CURRENT_USER SQL SECURITY DEFINER AS SELECT key, sleep(if((SELECT count() FROM control.barrier_open) = 0, %g, 0)) AS slept FROM control.barrier_%d", stage, stage, barrierStage.Seconds(), stage-1))
	}
	for _, statement := range statements {
		s.execOnEach(t, statement)
	}
	return &InsertBarrier{store: s, trigger: trigger}
}

// Await waits until an insert of the barrier's trigger is held on one of the store's servers that
// run, and answers it. It fails t where none is held by deadline, or where a server's insert of
// the trigger has already left the barrier, which then held nothing.
func (b *InsertBarrier) Await(t testing.TB, deadline time.Time) HeldInsert {
	t.Helper()
	type reading struct {
		held   HeldInsert
		passed string
	}
	last := testwait.Until(t, fmt.Sprintf("an insert of key %d to be held by the barrier", b.trigger), func() (reading, bool) {
		for _, server := range b.store.upServers() {
			ids := b.query(t, server, fmt.Sprintf("SELECT query_id FROM control.barrier_seen WHERE key = %d", b.trigger))
			if ids == "" {
				continue
			}
			id, _, _ := strings.Cut(ids, "\n")
			asked := time.Now()
			elapsed := b.query(t, server, "SELECT elapsed FROM system.processes WHERE query_id = "+quote(id))
			if elapsed == "" {
				return reading{passed: server + "'s insert " + id + " of key " + strconv.FormatUint(b.trigger, 10) + " is no longer running"}, true
			}
			seconds, err := strconv.ParseFloat(elapsed, 64)
			if err != nil {
				t.Fatalf("%s's system.processes answered the elapsed time %q for %s", server, elapsed, id)
			}
			held := HeldInsert{Server: server, QueryID: id, Began: asked.Add(-time.Duration(seconds * float64(time.Second)))}
			held.Keys = b.keys(t, server, "query_id = "+quote(id))
			return reading{held: held}, true
		}
		return reading{}, !time.Now().Before(deadline)
	})
	switch {
	case last.passed != "":
		t.Fatalf("the barrier held nothing: %s", last.passed)
	case last.held.QueryID == "":
		t.Fatalf("no insert of key %d reached the barrier by %s", b.trigger, deadline.Format(time.RFC3339))
	}
	return last.held
}

// Open lets every insert the barrier holds or will hold on server through.
func (b *InsertBarrier) Open(t testing.TB, server string) {
	t.Helper()
	if err := telemetry.NewClient(b.store.server(t, server).URL, Admin).Exec(t.Context(), "INSERT INTO control.barrier_open (opened) VALUES (now64(3, 'UTC'))"); err != nil {
		t.Fatalf("open the barrier on %s: %v", server, err)
	}
}

// OpenOthers opens the barrier on each server that runs but held's, so an insert held's fault
// makes the store try again is not held there.
func (b *InsertBarrier) OpenOthers(t testing.TB, held HeldInsert) {
	t.Helper()
	for _, server := range b.store.upServers() {
		if server != held.Server {
			b.Open(t, server)
		}
	}
}

// Retried is what the store inserted again of held's rows, read from each server that runs: for
// each of held's keys that another insert also holds, those inserts, as server/query id.
func (b *InsertBarrier) Retried(t testing.TB, held HeldInsert) map[uint64][]string {
	t.Helper()
	keys := make([]string, 0, len(held.Keys))
	for _, key := range held.Keys {
		keys = append(keys, strconv.FormatUint(key, 10))
	}
	again := map[uint64][]string{}
	for _, server := range b.store.upServers() {
		answer := b.query(t, server, "SELECT key, query_id FROM control.barrier_seen WHERE query_id != "+quote(held.QueryID)+" AND key IN ("+strings.Join(keys, ", ")+") ORDER BY key, query_id")
		for line := range strings.Lines(answer) {
			key, id, _ := strings.Cut(strings.TrimSuffix(line, "\n"), "\t")
			n, err := strconv.ParseUint(key, 10, 64)
			if err != nil {
				t.Fatalf("%s's barrier_seen answered the key %q", server, key)
			}
			again[n] = append(again[n], server+"/"+id)
		}
	}
	return again
}

// Ended waits, until deadline, for held to end on its server, which must run, and answers how it
// ended as the server's query log says: its type, exception code and exception.
func (b *InsertBarrier) Ended(t testing.TB, held HeldInsert, deadline time.Time) string {
	t.Helper()
	running := testwait.Until(t, "the insert "+held.QueryID+" to end on "+held.Server, func() (string, bool) {
		elapsed := b.query(t, held.Server, "SELECT elapsed FROM system.processes WHERE query_id = "+quote(held.QueryID))
		return elapsed, elapsed == "" || !time.Now().Before(deadline)
	})
	if running != "" {
		t.Fatalf("the insert %s still ran on %s at %s, %s s after it began", held.QueryID, held.Server, deadline.Format(time.RFC3339), running)
	}
	b.query(t, held.Server, "SYSTEM FLUSH LOGS")
	return b.query(t, held.Server, "SELECT concat(toString(type), ' ', toString(exception_code), ' ', exception) FROM system.query_log WHERE query_id = "+quote(held.QueryID)+" AND type != 'QueryStart'")
}

// Remove drops the barrier's objects on each of the store's servers, every one of which must run.
func (b *InsertBarrier) Remove(t testing.TB) {
	t.Helper()
	statements := []string{"DROP VIEW control.barrier_watch SYNC", "DROP VIEW control.barrier_arm SYNC"}
	for stage := 1; stage <= barrierStages; stage++ {
		statements = append(statements, fmt.Sprintf("DROP VIEW control.barrier_hold_%d SYNC", stage))
	}
	for stage := 0; stage <= barrierStages; stage++ {
		statements = append(statements, fmt.Sprintf("DROP TABLE control.barrier_%d SYNC", stage))
	}
	statements = append(statements, "DROP TABLE control.barrier_seen SYNC", "DROP TABLE control.barrier_open SYNC")
	for _, statement := range statements {
		b.store.execOnEach(t, statement)
	}
}

// keys are the keys barrier_seen holds on server of the rows where says, in order.
func (b *InsertBarrier) keys(t testing.TB, server, where string) []uint64 {
	t.Helper()
	var keys []uint64
	for line := range strings.Lines(b.query(t, server, "SELECT key FROM control.barrier_seen WHERE "+where+" ORDER BY key")) {
		key, err := strconv.ParseUint(strings.TrimSuffix(line, "\n"), 10, 64)
		if err != nil {
			t.Fatalf("%s's barrier_seen answered the key %q", server, line)
		}
		keys = append(keys, key)
	}
	return keys
}

// query answers statement on server as the administrator, in TabSeparated, with its last newline
// cut.
func (b *InsertBarrier) query(t testing.TB, server, statement string) string {
	t.Helper()
	format := " FORMAT TabSeparated"
	if strings.HasPrefix(statement, "SYSTEM ") {
		format = ""
	}
	answer, err := telemetry.NewClient(b.store.server(t, server).URL, Admin).Query(t.Context(), statement+format)
	if err != nil {
		t.Fatalf("%s on %s: %v", statement, server, err)
	}
	return strings.TrimSuffix(answer, "\n")
}

// upServers names the store's servers that run, in order.
func (s *Store) upServers() []string {
	var names []string
	for _, server := range s.servers {
		if !s.down[server.Name] {
			names = append(names, server.Name)
		}
	}
	return names
}
