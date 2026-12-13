//go:build unix

package wirerecord_test

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testnats/wirerecord"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

const cursorDDL = `create table outbox_kept_expiry_cursor (id boolean primary key default true check (id), sequence bigint not null, stream_id text not null)`

type cursorDatabase struct {
	ctx context.Context
	dsn string
}

func newCursorDatabase(t *testing.T) cursorDatabase {
	t.Helper()
	admin := os.Getenv("DISPATCH_TEST_DATABASE_URL")
	if admin == "" {
		testdb.SkipOutsideCI(t, "DISPATCH_TEST_DATABASE_URL names no PostgreSQL server")
	}
	return cursorDatabase{ctx: testwait.Context(t), dsn: testdb.DatabaseOn(t, admin, "", "wire_cursor_stats")}
}

func (db cursorDatabase) read(t *testing.T) wirerecord.CursorStatistics {
	t.Helper()
	statistics, err := wirerecord.ReadCursorStatistics(db.ctx, db.dsn)
	if err != nil {
		t.Fatal(err)
	}
	return statistics
}

func (db cursorDatabase) exec(t *testing.T, sql string) error {
	t.Helper()
	conn, err := pgx.Connect(db.ctx, testdb.WithConnectDeadline(t, db.dsn))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(db.ctx)
	_, err = conn.Exec(db.ctx, sql)
	return err
}

func (db cursorDatabase) settled(t *testing.T, what string, holds func(wirerecord.CursorStatistics) bool) wirerecord.CursorStatistics {
	t.Helper()
	return testwait.Until(t, what, func() (wirerecord.CursorStatistics, bool) {
		statistics := db.read(t)
		return statistics, statistics.OtherBackends == 0 && holds(statistics)
	})
}

func (db cursorDatabase) cursorQuery(t *testing.T) {
	t.Helper()
	conn, err := pgx.Connect(db.ctx, testdb.WithConnectDeadline(t, db.dsn))
	if err != nil {
		t.Fatal(err)
	}
	var sequence int64
	var stream string
	if err := conn.QueryRow(db.ctx, `select sequence, stream_id from outbox_kept_expiry_cursor`).Scan(&sequence, &stream); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("the empty cursor query returned %v", err)
	}
	if err := conn.Close(db.ctx); err != nil {
		t.Fatal(err)
	}
}

func scanCount(statistics wirerecord.CursorStatistics) int64 {
	return statistics.SeqScan + statistics.IdxScan
}

func TestCursorStatisticsCountsOneQueryAndNoStreamReads(t *testing.T) {
	db := newCursorDatabase(t)
	before := db.read(t)
	if !before.Available || before.Exists {
		t.Fatalf("an isolated empty database must observe the cursor as absent: %+v", before)
	}
	if err := db.exec(t, cursorDDL); err != nil {
		t.Fatal(err)
	}
	created := db.settled(t, "the cursor creation scan", func(statistics wirerecord.CursorStatistics) bool {
		return statistics.Exists && scanCount(statistics) >= 1
	})
	creation := wirerecord.CursorCreation{RunID: "real-proof", Commit: strings.Repeat("b", 40), Migration: cursorDDL, Before: before, After: created}
	if contribution, err := creation.Contribution("real-proof", strings.Repeat("b", 40)); err != nil || contribution != 1 {
		t.Fatalf("creating the cursor measured %d scans, %v; raw %+v", contribution, err, created)
	}
	db.cursorQuery(t)
	after := db.settled(t, "the exited cursor query's scan", func(statistics wirerecord.CursorStatistics) bool { return scanCount(statistics) >= 2 })
	observation := wirerecord.CursorObservation{RunID: creation.RunID, Commit: creation.Commit, Before: before, After: after, Creation: &creation, CreationApplied: 1}
	if scans, err := observation.Scans(); err != nil || scans != 1 {
		t.Fatalf("one cursor query counted as %d scans, %v; raw %+v", scans, err, after)
	}

	_, uri := testnats.Start(t)
	nc := testnats.Connect(t, uri)
	defer nc.Close()
	js, err := jetstream.New(nc, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.CreateStream(db.ctx, jetstream.StreamConfig{Name: "ENVOY_NOTIFICATIONS", Subjects: []string{"notifications.>"}}); err != nil {
		t.Fatal(err)
	}
	answer, err := nc.RequestWithContext(db.ctx, expiryAPI, []byte(expiryRequest))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(answer.Data), `"err_code":10037`) {
		t.Fatalf("the real stream read did not answer no message: %q", answer.Data)
	}
	if err := db.exec(t, `create table wire_cursor_flush (id int)`); err != nil {
		t.Fatal(err)
	}
	if err := db.exec(t, `select * from wire_cursor_flush`); err != nil {
		t.Fatal(err)
	}
	observation.After = db.settled(t, "a later PostgreSQL backend's statistics after the stream read", func(statistics wirerecord.CursorStatistics) bool { return true })
	if scans, err := observation.Scans(); err != nil || scans != 1 {
		t.Fatalf("an added NATS stream read changed the SQL cursor count to %d, %v; raw %+v", scans, err, observation.After)
	}
}

// This scenario needs a login allowed to reset table statistics: CI's and the builds route's
// PostgreSQL superuser is, and the issue pod's test login is not.
func TestCursorStatisticsRefusesAResetTable(t *testing.T) {
	db := newCursorDatabase(t)
	before := db.read(t)
	if err := db.exec(t, cursorDDL); err != nil {
		t.Fatal(err)
	}
	created := db.settled(t, "the cursor creation scan", func(statistics wirerecord.CursorStatistics) bool {
		return statistics.Exists && scanCount(statistics) >= 1
	})
	db.cursorQuery(t)
	db.settled(t, "the cursor query's scan", func(statistics wirerecord.CursorStatistics) bool { return scanCount(statistics) >= 2 })
	if err := db.exec(t, `select pg_stat_reset_single_table_counters('outbox_kept_expiry_cursor'::regclass)`); err != nil {
		t.Fatalf("reset the cursor table's statistics: %v", err)
	}
	after := db.settled(t, "the reset cursor statistics", func(statistics wirerecord.CursorStatistics) bool { return scanCount(statistics) == 0 })
	t.Logf("raw before %+v, created %+v, after reset %+v", before, created, after)
	creation := wirerecord.CursorCreation{RunID: "reset-proof", Commit: strings.Repeat("c", 40), Migration: cursorDDL, Before: before, After: created}
	observation := wirerecord.CursorObservation{RunID: creation.RunID, Commit: creation.Commit, Before: before, After: after, Creation: &creation, CreationApplied: 1}
	if scans, err := observation.Scans(); err == nil && scans == 1 {
		t.Fatalf("a reset after one cursor query still counted one scan: %+v", observation)
	}
}
