package telemetrytest

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/telemetry"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const (
	barrierStages = 16
	barrierStage  = 2500 * time.Millisecond
	barrierHold   = barrierStages * barrierStage
)

type InsertBarrier struct {
	store   *Store
	trigger uint64
}

type HeldInsert struct {
	Server  string
	QueryID string
	Keys    []uint64
	Began   time.Time
}

func (h HeldInsert) HeldUntil() time.Time { return h.Began.Add(barrierHold) }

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

func (b *InsertBarrier) Open(t testing.TB, server string) {
	t.Helper()
	if err := telemetry.NewClient(b.store.server(t, server).URL, Admin).Exec(t.Context(), "INSERT INTO control.barrier_open (opened) VALUES (now64(3, 'UTC'))"); err != nil {
		t.Fatalf("open the barrier on %s: %v", server, err)
	}
}

func (b *InsertBarrier) OpenOthers(t testing.TB, held HeldInsert) {
	t.Helper()
	for _, server := range b.store.upServers() {
		if server != held.Server {
			b.Open(t, server)
		}
	}
}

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

func (s *Store) upServers() []string {
	var names []string
	for _, server := range s.servers {
		if !s.down[server.Name] {
			names = append(names, server.Name)
		}
	}
	return names
}
