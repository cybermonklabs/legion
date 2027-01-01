package hostedci

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	exampleRepo  = "example-org/example-repo"
	sessionsRepo = "example-org/example-sessions"
	otherRepo    = "example-org/other-repo"
)

// copyEpoch is the CI copy stream's epoch in these tests.
const copyEpoch = 1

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

// seed applies messages, copies on the CI copy stream, to db's CI record as the CI copy lane does.
func seed(t *testing.T, db *store.Pool, messages ...seeded) {
	t.Helper()
	if err := applyCopies(t.Context(), db, messages...); err != nil {
		t.Fatal(err)
	}
}

// applyCopies applies messages as the CI copy lane applies a batch it took off ENVOY_CI_COPIES: by
// the build's handlers (cievents.Default, cievents.ApplyBatch), each at the stream's next sequence,
// published at its time, in one transaction. A message the handlers park or refuse is an error.
func applyCopies(ctx context.Context, db *store.Pool, messages ...seeded) error {
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var last int64
	if err := tx.QueryRow(ctx, `select coalesce(max(stream_seq), 0) from (
		select stream_seq from ci_workflow_runs union all select stream_seq from ci_workflow_jobs
		union all select stream_seq from ci_event_parked) s`).Scan(&last); err != nil {
		return err
	}
	raws := make([]cievents.Raw, 0, len(messages))
	for i, message := range messages {
		var envelope struct {
			Topic string `json:"topic"`
		}
		if err := json.Unmarshal(message.data, &envelope); err != nil {
			return fmt.Errorf("read a seeded copy's subject: %w", err)
		}
		raws = append(raws, cievents.Raw{Stream: cievidence.CopiesStream, Subject: envelope.Topic, Data: message.data,
			StreamEpoch: copyEpoch, StreamSeq: uint64(last) + uint64(i) + 1, PublishedAt: message.at})
	}
	results, err := cievents.ApplyBatch(ctx, tx, cievents.Default(), raws)
	if err != nil {
		return fmt.Errorf("apply the seeded copies: %w", err)
	}
	for i, result := range results {
		if result.Err != nil || result.Parked != "" || result.Refused != "" {
			return fmt.Errorf("the seeded copy %d on %s was not applied: %+v", i, raws[i].Subject, result)
		}
	}
	return tx.Commit(ctx)
}

// cover stores the CI copy lane's position with its coverage starting at since.
func cover(t *testing.T, db *store.Pool, since time.Time) {
	t.Helper()
	if _, err := db.Exec(t.Context(), `insert into ci_event_positions (durable, worker, last_applied_seq,
			last_applied_published_at, last_commit_at, fetched_seq, stream_epoch, coverage_since, coverage_commit_at)
		values ($1, 0, 0, $2, $2, 0, $3, $4, $2)`, bus.DispatchCICopiesPosition, morning.Add(time.Hour), copyEpoch, since); err != nil {
		t.Fatal(err)
	}
}

// breakCoverage moves the CI copy lane's position as an older release does when it applies a
// batch: it sets last_commit_at and leaves coverage_commit_at.
func breakCoverage(t *testing.T, db *store.Pool) {
	t.Helper()
	if _, err := db.Exec(t.Context(), `update ci_event_positions set last_applied_seq = last_applied_seq + 1,
			last_commit_at = last_commit_at + interval '1 second' where durable = $1 and worker = 0`, bus.DispatchCICopiesPosition); err != nil {
		t.Fatal(err)
	}
}

// uncover takes the CI copy lane's coverage start away, as before this release's first batch.
func uncover(t *testing.T, db *store.Pool) {
	t.Helper()
	if _, err := db.Exec(t.Context(), `update ci_event_positions set coverage_since = null where durable = $1 and worker = 0`,
		bus.DispatchCICopiesPosition); err != nil {
		t.Fatal(err)
	}
}

// addGap stores a stretch of the CI copy stream that the lane lost, from from to to, closed or not.
func addGap(t *testing.T, db *store.Pool, from, to time.Time, closed bool) {
	t.Helper()
	var closedAt *time.Time
	if closed {
		closedAt = &to
	}
	if _, err := db.Exec(t.Context(), `insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, closed_at)
		values ($1, 9000, 9000, $2, $3, $4)`, copyEpoch, from, to, closedAt); err != nil {
		t.Fatal(err)
	}
}

// parked is a ci_event_parked row that a test stores itself.
type parked struct {
	reason, kind, subject, payload string
	at                             time.Time
}

func park(t *testing.T, db *store.Pool, row parked, seq uint64) {
	t.Helper()
	if _, err := db.Exec(t.Context(), `insert into ci_event_parked (stream_epoch, stream_seq, kind, subject, delivery, reason, payload, published_at)
		values ($1, $2, $3, $4, $5, $6, $7, $8)`, copyEpoch, int64(seq), row.kind, row.subject, fmt.Sprintf("parked-%d", seq),
		row.reason, row.payload, row.at); err != nil {
		t.Fatal(err)
	}
}

// copySubject is the CI copy stream's subject of a delivery of event in repository.
func copySubject(repository, event string) string {
	owner, name, _ := strings.Cut(repository, "/")
	return cievidence.CopiesSubjectPrefix + owner + "." + name + "." + event + ".completed"
}

func countRows(t *testing.T, db DB, table string) int {
	t.Helper()
	var n int
	if err := db.QueryRow(t.Context(), "select count(*) from "+pgx.Identifier{table}.Sanitize()).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
