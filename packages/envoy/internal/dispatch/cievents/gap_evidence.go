//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package cievents

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// CILaneGeneration is the writer generation of this code for the copy lane: an ordered number each
// release that changes what a writer of ci_event_gaps, ci_loss_recovery or the copy position means
// raises by one. A writer records it in ci_lane_writers when it takes the lane (TakeCILane).
// Generation 1 wrote no durable proof; generation 2 writes the copy durable's delivery proofs;
// generation 3 keeps the copy lane's fetch record (ci_copy_fetches) and proves lost the copies it
// fetched that the durable's floor passed unapplied.
const CILaneGeneration int64 = 3

// The writers of the copy lane, as ci_lane_writers.writer names them.
const (
	CILaneIntake = "intake"
	CILanePurge  = "purge"
	CILaneRepair = "repair"
)

// ErrCILaneHeldByNewerWriter is TakeCILane's refusal: a writer of a newer generation holds the copy
// lane on a live hold, so this writer writes nothing.
var ErrCILaneHeldByNewerWriter = errors.New("a writer of a newer Dispatch release holds the CI copy lane")

// CILaneWriter is one writer's take of the copy lane. Holder and HoldName name the duty hold
// (duty_holds) the writer holds the lane under while it runs; a writer that holds the lane only
// under the lane lock, for its own transaction, leaves them zero.
type CILaneWriter struct {
	Writer     string
	Generation int64
	Holder     uuid.UUID
	HoldName   string
}

// LockCILane takes the lane lock: every transaction that inserts into ci_event_gaps or counts or
// closes its rows takes it before any other lock of the lane's tables, so the not-exists check of
// InsertCIGap and the counting statement read every row an earlier holder committed. It waits past
// the role's default statement_timeout, bounded by ctx (store.ExecLockWait).
func LockCILane(ctx context.Context, tx pgx.Tx) error {
	return store.ExecLockWait(ctx, tx, `select pg_advisory_xact_lock(hashtextextended('ci-lane:' || $1, 0))`, bus.DispatchCICopiesPosition)
}

// TakeCILane takes the lane lock and records w's generation for the copy lane in tx, before the
// writer reads a copy or writes the lane. It refuses with ErrCILaneHeldByNewerWriter, writing
// nothing, while the record names a newer generation whose duty hold is live and not w's own.
// Otherwise it records w, keeping the record as it is when it already names w's own hold at w's
// generation (the intake's watch takes the lane at each check), and when it names a live hold of
// w's generation and w holds the lane under the lane lock alone. It returns the generation
// recorded before this take, 0 when there was none. When that is older than w's generation, an
// older release held the lane since w's generation last wrote, and it clears the copy position's
// publish provenance (2.8 of the design), so the next watch treats the stored publish time as
// unknown until an apply. It also replaces the saved delivery pair (delivered_*) with a fence
// start: the position's fetched copy, consumer sequence -1 and no publish time. No delivery
// follows a fence start, so the first delivery after it proves nothing, and a jump from the fetched
// copy to it is held as an unattributable jump and then recorded unproved, so a copy an older
// release may have lost inside it is still recorded. When the generation before this take keeps no
// fetch record and w's does, it fences the fetch record (fenceCIFetchLedger), with the database's
// clock as the cutoff of the spans it writes.
func TakeCILane(ctx context.Context, tx pgx.Tx, w CILaneWriter) (int64, error) {
	return TakeCILaneAt(ctx, tx, w, time.Time{})
}

// CIFetchLedgerGeneration is the first writer generation of the copy lane that keeps the fetch
// record (ci_copy_fetches): a writer of a lower generation fetches and applies copies without fetch
// rows and never clears the rows a later one left. It stays 3 when CILaneGeneration rises, so a
// roll forward from a generation that keeps the record keeps its rows.
const CIFetchLedgerGeneration int64 = 3

// TakeCILaneAt is TakeCILane with at, the writer's own clock for the cutoff of the unverified spans
// a fence of the fetch record writes; a zero at reads the database's clock instead.
func TakeCILaneAt(ctx context.Context, tx pgx.Tx, w CILaneWriter, at time.Time) (int64, error) {
	if err := LockCILane(ctx, tx); err != nil {
		return 0, err
	}
	var prior int64
	var holder *uuid.UUID
	var holdName *string
	var held bool
	err := tx.QueryRow(ctx, `select w.generation, w.holder, w.hold_name, w.hold_name is not null and exists (
			select from duty_holds h where h.name = w.hold_name and h.holder = w.holder and h.expires_at > clock_timestamp())
		from ci_lane_writers w where w.lane = $1`, bus.DispatchCICopiesPosition).Scan(&prior, &holder, &holdName, &held)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return 0, fmt.Errorf("read the CI lane's writer record: %w", err)
	}
	found := err == nil
	own := holder != nil && w.Holder != uuid.Nil && *holder == w.Holder
	if found && held && !own && prior > w.Generation {
		return prior, fmt.Errorf("%w: generation %d, this writer's is %d", ErrCILaneHeldByNewerWriter, prior, w.Generation)
	}
	keep := found && prior == w.Generation &&
		((held && !own && w.Holder == uuid.Nil) || (own && holdName != nil && *holdName == w.HoldName))
	if !keep {
		var holderArg *uuid.UUID
		var holdName *string
		if w.Holder != uuid.Nil && w.HoldName != "" {
			holderArg, holdName = &w.Holder, &w.HoldName
		}
		if _, err := tx.Exec(ctx, `insert into ci_lane_writers (lane, generation, writer, holder, hold_name, taken_at)
			values ($1, $2, $3, $4, $5, now())
			on conflict (lane) do update set generation = excluded.generation, writer = excluded.writer,
				holder = excluded.holder, hold_name = excluded.hold_name, taken_at = excluded.taken_at`,
			bus.DispatchCICopiesPosition, w.Generation, w.Writer, holderArg, holdName); err != nil {
			return 0, fmt.Errorf("record the CI lane's writer: %w", err)
		}
	}
	if prior < w.Generation {
		if _, err := tx.Exec(ctx, `update ci_event_positions set last_applied_published_epoch = null,
				last_applied_published_bound = null,
				delivered_seq = greatest(coalesce(fetched_seq, last_applied_seq), last_applied_seq), delivered_consumer_seq = -1,
				delivered_at = null, delivered_epoch = stream_epoch, delivered_consumer_created = consumer_created
			where durable = $1 and worker = 0`,
			bus.DispatchCICopiesPosition); err != nil {
			return 0, fmt.Errorf("clear the copy position's publish provenance and fence its saved delivery: %w", err)
		}
	}
	if prior < CIFetchLedgerGeneration && w.Generation >= CIFetchLedgerGeneration {
		if err := fenceCIFetchLedger(ctx, tx, at); err != nil {
			return 0, err
		}
	}
	return prior, nil
}

// fenceCIFetchLedger runs at the first take of the copy lane, by any of its writers, that keeps the
// fetch record after a writer that keeps none held the lane (POLL ruling C). That writer may have
// applied a row's copy and PruneAppliedDeliveries may since have removed its claim, so no row left
// from before it proves its copy lost. It deletes every row unjudged and records, for each stream
// epoch the rows named, one row over their span that is unmeasured and never a proof
// (CIGapFetchLedgerUnverified), from the epoch's creation, a bound no copy of the epoch precedes, to
// at, or where at is zero to the database's clock at the delete, after every fetch the rows
// record. The intake's next watch counts it. It holds the lane until a backfill covers the head,
// and a later fence of the same span keeps its own cutoff (InsertCIGap).
func fenceCIFetchLedger(ctx context.Context, tx pgx.Tx, at time.Time) error {
	rows, err := tx.Query(ctx, `with dropped as (delete from ci_copy_fetches returning stream_epoch, stream_seq)
		select stream_epoch, min(stream_seq), max(stream_seq), clock_timestamp() from dropped group by stream_epoch order by stream_epoch`)
	if err != nil {
		return fmt.Errorf("delete the fetch record a writer that keeps none left: %w", err)
	}
	type span struct {
		epoch, first, last int64
		clock              time.Time
	}
	var spans []span
	for rows.Next() {
		var s span
		if err := rows.Scan(&s.epoch, &s.first, &s.last, &s.clock); err != nil {
			rows.Close()
			return fmt.Errorf("read the fetch record a writer that keeps none left: %w", err)
		}
		spans = append(spans, s)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("delete the fetch record a writer that keeps none left: %w", err)
	}
	for _, s := range spans {
		cutoff := at
		if cutoff.IsZero() {
			cutoff = s.clock
		}
		if _, _, err := InsertCIGap(ctx, tx, CIGapRow{Epoch: s.epoch, First: uint64(s.first), Last: uint64(s.last),
			From: time.UnixMicro(s.epoch), To: cutoff, Unmeasured: true, Reason: CIGapFetchLedgerUnverified}); err != nil {
			return err
		}
	}
	return nil
}

// The stored reasons of ci_event_gaps rows that this release writes (ci_event_gaps.reason). A row
// stored before this release has none.
const (
	CIGapMetadataPrefix             = "metadata_prefix"
	CIGapConsumerRecreated          = "consumer_recreated"
	CIGapConsumerRecreatedUnguarded = "consumer_recreated_unguarded"
	CIGapStreamRecreated            = "stream_recreated"
	CIGapOldestUncommitted          = "oldest_uncommitted"
	CIGapOperatorPurge              = "operator_purge"
)

// CIGapFetchedNotApplied names copies that were fetched, never applied, and passed by the copy durable.
const CIGapFetchedNotApplied = "fetched_not_applied"

// The stored reasons of the rows the copy durable's own deliveries produce, from generation 2. A
// delivery proof (CIGapRetentionPrefix) names the copies the durable passed between two deliveries
// whose consumer sequences follow each other, and is the only one of them with durable_proved. The
// other three name their copies exactly and prove nothing: a quiet tail the stream's first sequence
// passed (CIGapRetentionTail), a jump this process cannot attribute to deliveries it saw
// (CIGapUnattributedJump), and a jump of a durable whose filter is narrower than the stream
// (CIGapFilterNarrowed).
const (
	CIGapRetentionPrefix  = "retention_prefix"
	CIGapRetentionTail    = "retention_tail_unproved"
	CIGapUnattributedJump = "unattributed_delivery_jump"
	CIGapFilterNarrowed   = "consumer_filter_not_the_whole_stream"
)

// CIGapFetchLedgerUnverified is the reason of the row a later release writes, once, for each
// discontinuity of its fetch ledger. The row is opaque, so its gap_to is a cutoff of the lane hold,
// and InsertCIGap stores a row of a later discontinuity of the same extent and gap_from.
const CIGapFetchLedgerUnverified = "fetch_ledger_unverified"

// CIGapRow is one observation of the copy lane as ci_event_gaps stores it. ClosedAt is nil for an
// open row. UnappliedFrom is 0 for a row with no anchor.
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

// InsertCIGap inserts one observation, in one statement, unless a stored row of the same epoch
// already records it: for a measured row or a guarded replacement, a row of the same kind and
// extent whose bounds are at least as tight; for an age alarm, a row of the same episode (onset
// gap_from and anchor, compared null-safe; a row stored before this release with no reason matches
// only when anchored); for a fetch_ledger_unverified row, an identical observation with the same
// gap_to, the cutoff of its discontinuity; for any other unmeasured row, an identical observation.
// It changes no stored row. The caller holds the lane lock (LockCILane), which makes the check
// exact.
func InsertCIGap(ctx context.Context, tx pgx.Tx, gap CIGapRow) (id int64, inserted bool, err error) {
	var anchor *int64
	if gap.UnappliedFrom != 0 {
		from := int64(gap.UnappliedFrom)
		anchor = &from
	}
	var reason *string
	if gap.Reason != "" {
		reason = &gap.Reason
	}
	err = tx.QueryRow(ctx, `insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, closed_at,
			unmeasured, unapplied_from, operator_purge, reason, durable_proved)
		select $1::bigint, $2::bigint, $3::bigint, $4::timestamptz, $5::timestamptz, $6::timestamptz, $7::boolean, $8::bigint,
			$9::boolean, $10::text, $11::boolean
		where not exists (select from ci_event_gaps g where g.stream_epoch = $1 and (
			((not $7 or $10::text = 'consumer_recreated')
				and g.first_seq = $2 and g.last_seq = $3 and g.unmeasured = $7
				and g.reason is not distinct from $10::text and g.durable_proved = $11
				and g.gap_from >= $4 and g.gap_to <= $5)
			or ($10::text = 'oldest_uncommitted' and g.unmeasured and g.gap_from = $4
				and g.unapplied_from is not distinct from $8::bigint
				and (g.reason = 'oldest_uncommitted' or ($8::bigint is not null and g.reason is null and g.unapplied_from = $8::bigint)))
			or ($7 and $10::text is distinct from 'oldest_uncommitted' and $10::text is distinct from 'consumer_recreated'
				and g.first_seq = $2 and g.last_seq = $3 and g.gap_from = $4 and g.reason is not distinct from $10::text
				and ($10::text is distinct from 'fetch_ledger_unverified' or g.gap_to = $5))))
		returning id`,
		gap.Epoch, int64(gap.First), int64(gap.Last), gap.From, gap.To, gap.ClosedAt, gap.Unmeasured, anchor,
		gap.OperatorPurge, reason, gap.DurableProved).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("record the CI gap %d..%d of epoch %d: %w", gap.First, gap.Last, gap.Epoch, err)
	}
	return id, true, nil
}
