package hostedci

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/topology"
)

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

func openPool(t *testing.T) *store.Pool {
	t.Helper()
	return storetest.Open(t).Pool
}

var morning = time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)

type seeded struct {
	data []byte
	at   time.Time
}

func at(data []byte, when time.Time) seeded { return seeded{data: data, at: when} }

func seed(t *testing.T, db DB, messages ...seeded) {
	t.Helper()
	for _, message := range messages {
		if err := applyMessage(t.Context(), db, message); err != nil {
			t.Fatal(err)
		}
	}
}

func applyMessage(ctx context.Context, db DB, message seeded) error {
	var last uint64
	if err := db.QueryRow(ctx, `select coalesce(max(stream_seq), 0) from (
		select stream_seq from hosted_ci_runs union all select stream_seq from hosted_ci_jobs) s`).Scan(&last); err != nil {
		return err
	}
	delivery, err := Decode(message.data)
	if err != nil {
		return fmt.Errorf("decode a seeded message: %w", err)
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	if err := apply(ctx, tx, delivery, received{seq: last + 1, published: message.at, at: message.at}); err != nil {
		_ = tx.Rollback(ctx)
		return fmt.Errorf("apply a seeded message: %w", err)
	}
	return tx.Commit(ctx)
}

func coverSince(t *testing.T, db DB, since time.Time) {
	t.Helper()
	if _, err := db.Exec(t.Context(), `insert into hosted_ci_coverage (durable, consumer_created, covered_since, applied_through, applied_seq, served, named, updated_at)
		values ($1, $2, $2, $2, 0, $3, $3, $2)`, topology.HostedCIDurable, since, []string{exampleRepo}); err != nil {
		t.Fatal(err)
	}
}

func addHole(t *testing.T, db DB, repo string, when time.Time, reason string, seq uint64) {
	t.Helper()
	if _, err := db.Exec(t.Context(), `insert into hosted_ci_holes (repo, at, reason, stream_seq) values ($1, $2, $3, $4)`,
		repo, when, reason, int64(seq)); err != nil {
		t.Fatal(err)
	}
}

type storedRow struct {
	Status, Conclusion, DeliveryID string
	FirstReceived, LastReceived    time.Time
	Conflict                       bool
}

func readRun(t *testing.T, db DB, repo string, id, attempt int64) (storedRow, bool) {
	t.Helper()
	var row storedRow
	err := db.QueryRow(t.Context(), `select status, conclusion, delivery_id, first_received_at, last_received_at, conflict
		from hosted_ci_runs where repo = $1 and run_id = $2 and run_attempt = $3`, repo, id, attempt).
		Scan(&row.Status, &row.Conclusion, &row.DeliveryID, &row.FirstReceived, &row.LastReceived, &row.Conflict)
	if err == pgx.ErrNoRows {
		return row, false
	}
	if err != nil {
		t.Fatal(err)
	}
	return row, true
}

func readJob(t *testing.T, db DB, repo string, runID, attempt, jobID int64) (storedRow, bool) {
	t.Helper()
	var row storedRow
	err := db.QueryRow(t.Context(), `select status, conclusion, delivery_id, first_received_at, last_received_at, conflict
		from hosted_ci_jobs where repo = $1 and run_id = $2 and run_attempt = $3 and job_id = $4`, repo, runID, attempt, jobID).
		Scan(&row.Status, &row.Conclusion, &row.DeliveryID, &row.FirstReceived, &row.LastReceived, &row.Conflict)
	if err == pgx.ErrNoRows {
		return row, false
	}
	if err != nil {
		t.Fatal(err)
	}
	return row, true
}

func countRows(t *testing.T, db DB, table string) int {
	t.Helper()
	var n int
	if err := db.QueryRow(t.Context(), "select count(*) from "+pgx.Identifier{table}.Sanitize()).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
