//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package cievents

// This file stands in, in the red commit only, for the API of the CI lane evidence model: every
// name the tests call exists, and each keeps the behaviour of the release before, so the tests
// compile and fail where the evidence model changes behaviour. The next commit replaces it.

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/bus"
)

const CILaneGeneration int64 = 1

const (
	CILaneIntake = "intake"
	CILanePurge  = "purge"
	CILaneRepair = "repair"
)

var ErrCILaneHeldByNewerWriter = errors.New("a writer of a newer Dispatch release holds the CI copy lane")

type CILaneWriter struct {
	Writer     string
	Generation int64
	Holder     uuid.UUID
	HoldName   string
}

func LockCILane(context.Context, pgx.Tx) error { return nil }

func TakeCILane(context.Context, pgx.Tx, CILaneWriter) (int64, error) { return 0, nil }

const (
	CIGapMetadataPrefix             = "metadata_prefix"
	CIGapConsumerRecreated          = "consumer_recreated"
	CIGapConsumerRecreatedUnguarded = "consumer_recreated_unguarded"
	CIGapStreamRecreated            = "stream_recreated"
	CIGapOldestUncommitted          = "oldest_uncommitted"
	CIGapOperatorPurge              = "operator_purge"
)

type CIGapRow struct {
	Epoch         int64
	First, Last   uint64
	From, To      time.Time
	ClosedAt      *time.Time
	Unmeasured    bool
	UnappliedFrom uint64
	OperatorPurge bool
	Reason        string
	DurableProved bool
}

// InsertCIGap inserts the row as the release before stores one: no reason, no proof.
func InsertCIGap(ctx context.Context, tx pgx.Tx, gap CIGapRow) (int64, bool, error) {
	var anchor *int64
	if gap.UnappliedFrom != 0 {
		from := int64(gap.UnappliedFrom)
		anchor = &from
	}
	var id int64
	err := tx.QueryRow(ctx, `insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, closed_at,
			unmeasured, unapplied_from, operator_purge)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9) returning id`,
		gap.Epoch, int64(gap.First), int64(gap.Last), gap.From, gap.To, gap.ClosedAt, gap.Unmeasured, anchor,
		gap.OperatorPurge).Scan(&id)
	if err != nil {
		return 0, false, err
	}
	return id, true, nil
}

const CIPublishBoundUnknown = "publish_bound_unknown"

type CILossObservation struct {
	Epoch           int64
	First, Last     uint64
	RetainedThrough uint64
	Earliest        time.Time
	BoundUnknown    bool
	Observed, Now   time.Time
}

// CaptureCILossRange captures the range as the release before's single capture does.
func CaptureCILossRange(ctx context.Context, tx pgx.Tx, o CILossObservation) (string, error) {
	if o.First == 0 || o.Last < o.First {
		return "", nil
	}
	return CaptureCILoss(ctx, tx, bus.DispatchCIDurable, o.Epoch, o.First-1, o.Earliest, bus.NotificationStreamState{
		Epoch: o.Epoch, FirstSeq: o.Last + 1, LastSeq: max(o.RetainedThrough, o.Last), Now: o.Now,
	})
}

func CaptureCILossBound(ctx context.Context, tx pgx.Tx, durable string, epoch int64, applied uint64, appliedAt time.Time,
	_ bool, stream bus.NotificationStreamState) (string, error) {
	return CaptureCILoss(ctx, tx, durable, epoch, applied, appliedAt, stream)
}

type lossAuthority struct {
	id       int64
	earliest time.Time
}

func (s *RepairStep) takeCILane(context.Context) error { return nil }

func (s *RepairStep) rearmLossBounds(context.Context) error { return nil }
