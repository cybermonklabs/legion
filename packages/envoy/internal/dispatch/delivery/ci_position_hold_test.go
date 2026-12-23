package delivery

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The CI intake's writers of its durable's position wait for the durable's key outside their
// transactions: a writer of this build holds that key and the position's row together, for
// storetest.HeldWaitSpan once the call's backend queues behind it. Every sample of that backend
// shows it waiting on the key's statement with no transaction older than
// storetest.HeldWaitTransactionBound, the wait and the call's write of ci_event_positions run in
// different virtualtransactions, and once the holder lets go the call writes: the fetch's record
// its fetched sequence, and the watch, which reads the stream under the key and outside any
// transaction, the epoch of a stream created again.
//
//nolint:paralleltest // it holds HeldWaitTransactionBound, a wall-clock bound of 2.25 s, over a hold of 5.5 s.
func TestTheCIPositionsWritersWaitForTheDurableOutsideTheirTransactions(t *testing.T) {
	const durable = "dispatch-ci-held"
	const epoch int64 = 1_797_000_000_000_002
	key := cievents.DurableKey(durable)
	held := storetest.HeldWaitLock{
		Take: func(ctx context.Context, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, key.Xact, key.Args...); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `select 1 from ci_event_positions where durable = $1 and worker = 0 for update`, durable)
			return err
		},
		Statement: key.Session,
	}.Writing("ci_event_positions")
	for _, writer := range []struct {
		name  string
		write func(ctx context.Context, pool *store.Pool, at time.Time) error
		wrote string
		arg   int64
	}{
		{"fetch-record", func(ctx context.Context, pool *store.Pool, at time.Time) error {
			return recordCIFetch(ctx, pool, durable, epoch, 15, at, at)
		}, `select fetched_seq = $2 from ci_event_positions where durable = $1 and worker = 0`, 15},
		{"watch", func(ctx context.Context, pool *store.Pool, at time.Time) error {
			_, _, err := watchCIPosition(ctx, pool, durable, func(context.Context) (ciStreamReading, error) {
				return ciStreamReading{firstSeq: 1, lastSeq: 3, firstTime: at, lastTime: at, epoch: epoch + 1, delivered: 3}, nil
			}, time.Now())
			return err
		}, `select stream_epoch = $2 from ci_event_positions where durable = $1 and worker = 0`, epoch + 1},
	} {
		t.Run(writer.name, func(t *testing.T) {
			database := storetest.Open(t)
			at := time.Now().UTC().Truncate(time.Microsecond)
			if _, err := database.Pool.Exec(t.Context(), `insert into ci_event_positions
					(durable, worker, last_applied_seq, last_applied_published_at, last_commit_at, fetched_seq, stream_epoch)
				values ($1, 0, 10, $2, now(), 10, $3)`, durable, at, epoch); err != nil {
				t.Fatal(err)
			}
			err, samples := storetest.HoldPastTries(t, database, 0, held, func() error {
				return writer.write(context.Background(), database.Pool, at)
			})
			samples.RequireOutside(t, key.Session)
			if err != nil {
				t.Fatalf("the %s once the holder let go: %v", writer.name, err)
			}
			var wrote bool
			if err := database.Pool.QueryRow(t.Context(), writer.wrote, durable, writer.arg).Scan(&wrote); err != nil || !wrote {
				t.Fatalf("the %s left the position unwritten (%v): %s with %d", writer.name, err, writer.wrote, writer.arg)
			}
		})
	}
}
