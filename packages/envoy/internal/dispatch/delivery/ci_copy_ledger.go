//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package delivery

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const ciGapFetchedNotApplied = cievents.CIGapFetchedNotApplied

func (c *CIIntake) readCopyFetchEpoch(ctx context.Context) (int64, error) {
	conn := c.nats.ConnectedConn()
	if conn == nil {
		return 0, fmt.Errorf("no broker connection to read the CI copy stream epoch")
	}
	bounded, cancel := context.WithTimeout(ctx, intakeHoldRenew)
	defer cancel()
	epoch, _, err := bus.StreamEpochFromLeader(bounded, conn, c.stream)
	if err == nil && epoch == 0 {
		err = fmt.Errorf("the broker has no CI copy stream epoch")
	}
	return epoch, err
}

func (c *CIIntake) keepCopyFetches(ctx context.Context, before int64, messages []bus.CIMessage) (int64, error) {
	// A canceled pull can have received copies. Preserve them before answering the broker.
	ctx = context.WithoutCancel(ctx)
	after, readErr := c.readCopyFetchEpoch(ctx)
	bounded, cancel := context.WithTimeout(ctx, intakeHoldRenew)
	defer cancel()
	tx, err := c.pool.Begin(bounded)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(bounded) }()
	// A lost duty hold fences apply. The observed copies still need durable evidence.
	if err := cievents.LockCILane(bounded, tx); err != nil {
		return 0, err
	}
	epoch := before
	if readErr != nil || before != after {
		if after > 0 {
			epoch = after
		}
		if err := recordUnverifiedCopyFetches(bounded, tx, epoch, messages); err != nil {
			return 0, err
		}
		if err := tx.Commit(bounded); err != nil {
			return 0, err
		}
		c.tuning.log.Warn("dispatch ci intake: fetched copies have an unverified stream epoch",
			"reason", cievents.CIGapFetchLedgerUnverified, "before", before, "after", after, "messages", len(messages), "error", readErr)
		return 0, nil
	}
	if err := recordCopyFetches(bounded, tx, epoch, c.stream, messages); err != nil {
		return 0, err
	}
	return epoch, tx.Commit(bounded)
}

func recordCopyFetches(ctx context.Context, tx pgx.Tx, epoch int64, stream string, messages []bus.CIMessage) error {
	seqs := make([]int64, len(messages))
	guids := make([]string, len(messages))
	kinds := make([]string, len(messages))
	published := make([]time.Time, len(messages))
	for i, msg := range messages {
		decoded, _ := cievents.Decode(cievents.Raw{Stream: stream, Subject: msg.Subject, Data: msg.Data})
		seqs[i], guids[i], kinds[i], published[i] = int64(msg.StreamSeq), decoded.ID, decoded.Kind, msg.Published
	}
	_, err := tx.Exec(ctx, `insert into ci_copy_fetches (stream_epoch, stream_seq, delivery_guid, kind, published_at)
		select $1, f.seq, f.guid, f.kind, f.published
		from unnest($2::bigint[], $3::text[], $4::text[], $5::timestamptz[]) as f(seq, guid, kind, published)
		on conflict (stream_epoch, stream_seq) do nothing`, epoch, seqs, guids, kinds, published)
	return err
}

func recordUnverifiedCopyFetches(ctx context.Context, tx pgx.Tx, epoch int64, messages []bus.CIMessage) error {
	first, last := messages[0].StreamSeq, messages[0].StreamSeq
	from, to := messages[0].Published, messages[0].Published
	for _, msg := range messages[1:] {
		first, last = min(first, msg.StreamSeq), max(last, msg.StreamSeq)
		from, to = earlierTime(from, msg.Published), laterTime(to, msg.Published)
	}
	var at time.Time
	if err := tx.QueryRow(ctx, `select clock_timestamp()`).Scan(&at); err != nil {
		return err
	}
	_, _, err := cievents.InsertCIGap(ctx, tx, cievents.CIGapRow{
		Epoch: epoch, First: first, Last: last, From: from, To: laterTime(at, to),
		Unmeasured: true, Reason: cievents.CIGapFetchLedgerUnverified,
	})
	return err
}

func (c *CIIntake) ciLaneWriter() cievents.CILaneWriter {
	return cievents.CILaneWriter{Writer: cievents.CILaneIntake, Generation: cievents.CILaneGeneration,
		Holder: c.holder, HoldName: intakeHoldName(c.positionKey)}
}

func lockCopyWriter(ctx context.Context, tx pgx.Tx, writer cievents.CILaneWriter) error {
	if err := cievents.LockCILane(ctx, tx); err != nil {
		return err
	}
	var live bool
	if err := tx.QueryRow(ctx, `select exists (select from ci_lane_writers w join duty_holds h on h.name = w.hold_name
		where w.lane = $1 and w.generation = $2 and w.writer = $3 and w.holder = $4 and w.hold_name = $5
			and h.holder = w.holder and h.expires_at > clock_timestamp())`,
		bus.DispatchCICopiesPosition, writer.Generation, writer.Writer, writer.Holder, writer.HoldName).Scan(&live); err != nil {
		return err
	}
	if !live {
		return errCIHoldLost
	}
	return nil
}

func lockCopyPosition(ctx context.Context, tx pgx.Tx, epoch int64) error {
	tag, err := store.ExecLockWaitTag(ctx, tx, `select 1 from ci_event_positions where durable = $1 and worker = 0
		and stream_epoch = $2 for update`, bus.DispatchCICopiesPosition, epoch)
	if err == nil && tag.RowsAffected() != 1 {
		return fmt.Errorf("the CI copy position no longer names stream epoch %d", epoch)
	}
	return err
}

// clearCopyFetches deletes, in the transaction that commits their apply, the rows of the copies
// the intake acknowledges once it commits. A held copy or one handed back keeps its row.
func clearCopyFetches(ctx context.Context, tx pgx.Tx, epoch int64, raws []cievents.Raw, results []cievents.Result) error {
	var seqs []int64
	for i, result := range results {
		if result.Outcome == cievents.Acknowledge {
			seqs = append(seqs, int64(raws[i].StreamSeq))
		}
	}
	if len(seqs) == 0 {
		return nil
	}
	_, err := tx.Exec(ctx, `delete from ci_copy_fetches where stream_epoch = $1 and stream_seq = any($2)`, epoch, seqs)
	return err
}

func uncountedUnverifiedSpans(ctx context.Context, tx pgx.Tx) (map[int64]int64, error) {
	rows, err := tx.Query(ctx, `select id, stream_epoch from ci_event_gaps where counted_at is null and reason = $1`,
		cievents.CIGapFetchLedgerUnverified)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	spans := map[int64]int64{}
	for rows.Next() {
		var id, epoch int64
		if err := rows.Scan(&id, &epoch); err != nil {
			return nil, err
		}
		spans[id] = epoch
	}
	return spans, rows.Err()
}

// judgeCopyFetches finds the copies the durable passed without an apply or a parked row.
// It discards fetch rows of older epochs, whose loss is covered by stream recreation.
// A copy still in hand stays for a later watch because its apply can still commit.
func judgeCopyFetches(ctx context.Context, tx pgx.Tx, epoch int64, floor uint64, inHand []uint64) ([]ciGap, error) {
	held := make([]int64, len(inHand))
	for i, seq := range inHand {
		held[i] = int64(seq)
	}
	rows, err := tx.Query(ctx, `with passed as (
			delete from ci_copy_fetches f where (f.stream_epoch < $1 or (f.stream_epoch = $1 and f.stream_seq <= $2))
				and not (f.stream_epoch = $1 and f.stream_seq = any($3::bigint[]))
			returning f.stream_epoch, f.stream_seq, f.delivery_guid, f.kind, f.published_at
		)
		select p.stream_seq, p.published_at from passed p
		where p.stream_epoch = $1
			and not exists (select 1 from applied_deliveries a where a.delivery_id = p.delivery_guid and a.effect = 'ci_' || p.kind
				and not exists (select 1 from ci_event_held h where h.delivery_id = a.delivery_id and h.effect = a.effect))
			and not exists (select 1 from ci_event_parked x where x.stream_epoch = p.stream_epoch and x.stream_seq = p.stream_seq)
		order by p.stream_seq`, epoch, int64(floor), held)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var gaps []ciGap
	for rows.Next() {
		var seq int64
		var published time.Time
		if err := rows.Scan(&seq, &published); err != nil {
			return nil, err
		}
		if n := len(gaps); n > 0 && gaps[n-1].lastSeq+1 == uint64(seq) {
			last := &gaps[n-1]
			last.lastSeq, last.count = uint64(seq), last.count+1
			last.from, last.to = earlierTime(last.from, published), laterTime(last.to, published)
			continue
		}
		gaps = append(gaps, ciGap{epoch: epoch, firstSeq: uint64(seq), lastSeq: uint64(seq), count: 1,
			from: published, to: published, reason: ciGapFetchedNotApplied, proved: true})
	}
	return gaps, rows.Err()
}

func authorizeExpiredCopyFetches(ctx context.Context, tx pgx.Tx, epoch int64, first, through uint64) error {
	const rangesPerWatch = 8
	_, err := tx.Exec(ctx, `with expired as materialized (
		select l.id, witness.gap_from
		from ci_loss_recovery l
		cross join lateral (
			select g.gap_from from ci_event_gaps g
			where (g.stream_epoch, g.first_seq, g.last_seq) = (l.stream_epoch, l.first_seq, l.last_seq)
				and g.reason=$4 and g.durable_proved and not g.unmeasured
			order by g.id limit 1
		) witness
		where l.stream_epoch=$1 and l.last_seq < $2
			and l.request_phase in ('waiting','ready')
			and l.request_retained_through is null and l.request_earliest_at is null
		order by l.id limit $5 for update of l skip locked
	)
	update ci_loss_recovery l
	set request_retained_through=$3, request_earliest_at=expired.gap_from
	from expired where l.id=expired.id`, epoch, int64(first), int64(through), ciGapFetchedNotApplied, rangesPerWatch)
	if err != nil {
		return fmt.Errorf("authorize repair of expired CI copy fetches: %w", err)
	}
	return nil
}

func earlierTime(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

func laterTime(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}
