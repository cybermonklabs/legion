package delivery

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// recordingWaiter records what a batch carries, so a test can read whether the lock went through
// the lock-wait helper without a database behind it.
type recordingWaiter struct{ sent []string }

func (r *recordingWaiter) SendBatch(_ context.Context, b *pgx.Batch) pgx.BatchResults {
	for _, queued := range b.QueuedQueries {
		r.sent = append(r.sent, queued.SQL)
	}
	return failedResults{}
}

// failedResults answers every read of the batch with one error, which is all this test needs: it
// reads what was sent, not what came back.
type failedResults struct{}

var errNoDatabase = errors.New("this test sends no batch to a database")

func (failedResults) Exec() (pgconn.CommandTag, error) { return pgconn.CommandTag{}, errNoDatabase }
func (failedResults) Query() (pgx.Rows, error)         { return nil, errNoDatabase }
func (failedResults) QueryRow() pgx.Row                { return errorRow{} }
func (failedResults) Close() error                     { return errNoDatabase }
func (failedResults) Tx() pgx.Tx                       { return nil }

type errorRow struct{}

func (errorRow) Scan(...any) error { return errNoDatabase }

// TestTheKeptHeadLockGoesThroughTheLockWaitHelper holds the rule the lockwaits analyser reports:
// a statement whose only work is to take a lock lifts the session's default statement_timeout for
// that statement alone and keeps any bound its transaction set of its own. Before this repair the
// read ran as a plain QueryRow, which carried no lift at all; the control below is that reading.
func TestTheKeptHeadLockGoesThroughTheLockWaitHelper(t *testing.T) {
	t.Parallel()
	waiter := &recordingWaiter{}
	_, _ = readKeptHead(context.Background(), waiter, "acme/widgets", 7, "head", "main", keptRead{})
	if len(waiter.sent) != 4 {
		t.Fatalf("the batch carries %d statements (%v), want the save, the lift, the lock and the restore",
			len(waiter.sent), waiter.sent)
	}
	if !strings.Contains(waiter.sent[2], "for no key update") {
		t.Errorf("the third statement is %q, want the row lock", waiter.sent[2])
	}
	// The lift comes before the lock and the restore after it, so the statements that follow in
	// the transaction run under the bound in force before it.
	for at, want := range map[int]string{0: "statement_timeout", 1: "statement_timeout", 3: "statement_timeout"} {
		if !strings.Contains(waiter.sent[at], want) {
			t.Errorf("statement %d is %q, want it to set %s around the lock", at, waiter.sent[at], want)
		}
	}
}

// The control: the reading above must tell the repair from what stood before it. A plain query
// carries one statement and no lift, which is what the analyser reported.
func TestAPlainQueryOfTheKeptHeadCarriesNoLift(t *testing.T) {
	t.Parallel()
	waiter := &recordingWaiter{}
	batch := &pgx.Batch{}
	batch.Queue(keptHeadRead, "acme/widgets", 7, "head", "main", AttributionRuleVersion, "", false)
	waiter.SendBatch(context.Background(), batch)
	if len(waiter.sent) != 1 {
		t.Fatalf("a plain query carries %d statements, want the one", len(waiter.sent))
	}
	if strings.Contains(waiter.sent[0], "statement_timeout") {
		t.Error("a plain query carries a lift, so the test above could not tell the repair from it")
	}
	// And the helper's own queueing is what adds the two, which is the difference the repair made.
	lifted := &pgx.Batch{}
	store.QueueLockWait(lifted, "", keptHeadRead)
	if len(lifted.QueuedQueries) != 4 {
		t.Errorf("the helper queues %d statements, want the save, the lift, the lock and the restore",
			len(lifted.QueuedQueries))
	}
}
