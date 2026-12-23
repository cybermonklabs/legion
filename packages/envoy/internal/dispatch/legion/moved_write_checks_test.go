package legion

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestMovedWritesKeepTheirChecks changes the state each write of a project's position checks while
// the write waits for INFRA's cursor row outside its transaction (writeObservations), and requires
// the answer the changed state calls for (storetest.RunCheckCase): the holder of the cursor row
// deletes INFRA's setting meanwhile, and each write reads the setting again as its next attempt
// takes the position, finds none, and writes nothing.
//
//nolint:paralleltest // each case holds storetest.HeldWaitTransactionBound, a wall-clock bound, across a lock try.
func TestMovedWritesKeepTheirChecks(t *testing.T) {
	for _, check := range []struct {
		row   string
		write func(t *testing.T, database *store.Store, setting Settings) (func(ctx context.Context) string, string)
	}{
		{"store/L1", applyBatchWrite},
		{"store/L2", judgeCrowdedWrite},
		{"store/L3", recordWholeWrite},
	} {
		t.Run(check.row, func(t *testing.T) {
			daemon := newFakeDaemon(t, stateOf("planning", "planner"))
			database, setting := configured(t, daemon.URL)
			readDaemon(t, database, setting)
			write, want := check.write(t, database, setting)
			storetest.RunCheckCase(t, database, storetest.CheckCase{
				Row:  check.row,
				Form: "writeObservations",
				Lock: storetest.HeldWaitLock{
					Take: func(ctx context.Context, tx pgx.Tx) error {
						_, err := tx.Exec(ctx, `select 1 from legion_event_cursors where project = 'INFRA' for update`)
						return err
					},
					Statement: positionReadiness[1],
				},
				Write: write,
				Change: func(ctx context.Context, tx pgx.Tx) error {
					_, err := tx.Exec(ctx, `delete from legion_settings where project = 'INFRA'`)
					return err
				},
				Want: want,
			})
		})
	}
}

// applyBatchWrite is the apply of INFRA's state message at sequence 2, which the deleted setting
// drops.
func applyBatchWrite(t *testing.T, database *store.Store, _ Settings) (func(context.Context) string, string) {
	message, size := heldStateMessage(t, 2, "reviewing")
	return func(ctx context.Context) string {
		result, _, err := newIntake(database.Pool, nil, StateReaders{}).applyBatch(ctx, &messageAttempt{message: message, bytes: size})
		return fmt.Sprintf("err=%s outcome=%v", storetest.CheckErr(err), result)
	}, fmt.Sprintf("err=nil outcome=%v", outcomeDropped)
}

// judgeCrowdedWrite is the judgement of INFRA's crowded message at sequence 2, which the deleted
// setting drops.
func judgeCrowdedWrite(t *testing.T, database *store.Store, _ Settings) (func(context.Context) string, string) {
	message, size := heldStateMessage(t, 2, "reviewing")
	return func(ctx context.Context) string {
		result, err := newIntake(database.Pool, nil, StateReaders{}).judgeCrowded(ctx, &messageAttempt{message: message, bytes: size, seq: 2})
		return fmt.Sprintf("err=%s outcome=%v", storetest.CheckErr(err), result)
	}, fmt.Sprintf("err=nil outcome=%v", outcomeDropped)
}

// recordWholeWrite is the record of a whole read of INFRA's daemon, which the deleted setting
// leaves unrecorded.
func recordWholeWrite(_ *testing.T, database *store.Store, setting Settings) (func(context.Context) string, string) {
	at := time.Date(2026, 11, 27, 9, 0, 0, 0, time.UTC)
	return func(ctx context.Context) string {
		read := &wholeRead{stateURL: setting.StateURL, observed: true, started: at, at: at, failure: ErrNoStateSeq,
			observations: []Observation{{IssueKey: "INFRA-1", Field: FieldPhase, Value: json.RawMessage(`"testing"`)}}}
		recorded, written, err := recordWhole(ctx, database.Pool, readOf(setting, ReadReasonStart), read)
		return fmt.Sprintf("err=%s recorded=%t written=%d", storetest.CheckErr(err), recorded, written)
	}, "err=nil recorded=false written=0"
}
