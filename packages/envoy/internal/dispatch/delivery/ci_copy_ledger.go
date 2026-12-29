//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package delivery

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ciGapFetchedNotApplied is a copy the copy lane fetched and whose apply never committed, which
// the copy durable's acknowledgement floor then passed: the durable will not deliver it again.
const ciGapFetchedNotApplied = "fetched_not_applied"

// recordCopyFetches writes one row per copy the copy lane fetched, before any of them is applied
// or handed back. A stop that ends the fetch still writes them.
func (c *CIIntake) recordCopyFetches(ctx context.Context, messages []bus.CIMessage) error {
	if c.positionKey != bus.DispatchCICopiesPosition || len(messages) == 0 {
		return nil
	}
	bounded, cancel := context.WithTimeout(context.WithoutCancel(ctx), intakeHoldRenew)
	defer cancel()
	seqs := make([]int64, len(messages))
	guids := make([]string, len(messages))
	kinds := make([]string, len(messages))
	published := make([]time.Time, len(messages))
	for i, msg := range messages {
		decoded, _ := cievents.Decode(cievents.Raw{Stream: c.stream, Subject: msg.Subject, Data: msg.Data})
		seqs[i], guids[i], kinds[i], published[i] = int64(msg.StreamSeq), decoded.ID, decoded.Kind, msg.Published
	}
	_, err := c.pool.Exec(bounded, `insert into ci_copy_fetches (stream_epoch, stream_seq, delivery_guid, kind, published_at)
		select $1, f.seq, f.guid, f.kind, f.published
		from unnest($2::bigint[], $3::text[], $4::text[], $5::timestamptz[]) as f(seq, guid, kind, published)
		on conflict (stream_epoch, stream_seq) do nothing`, c.epoch.Load(), seqs, guids, kinds, published)
	return err
}

// lockCopyPosition takes the copy position's row, which the copy lane's watch holds from its
// position read to its commit. The apply takes it first, so the apply and the watch both take the
// copy position, then fetch rows, then owed marks, and an older holder's apply still in flight at a
// handover waits for the new holder's watch rather than deadlocking with it. The watch may rightly
// hold the row past the role's default statement_timeout, so the wait lifts it (store.ExecLockWait).
func lockCopyPosition(ctx context.Context, q store.LockWaiter, positionKey string) error {
	b := &pgx.Batch{}
	b.Queue(`select 1 from ci_event_positions where durable = $1 and worker = 0 for update`, positionKey)
	return q.SendBatch(ctx, b).Close()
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

// uncountedUnverifiedSpans returns, by id, the stream epochs of the unverified spans of the fetch
// record (cievents.CIGapFetchLedgerUnverified) that no watch has counted: whichever writer first took
// the lane after a release that keeps no fetch record wrote them (cievents.TakeCILaneAt), so the
// intake's watch counts and logs them under their own reason.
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

// judgeCopyFetches deletes the rows the copy durable's acknowledgement floor passed, and of the
// stream epoch's rows returns the copies neither applied (a claim of the delivery's kind with no
// hold pending) nor parked, as runs of consecutive sequences. The floor passes a copy only once it
// is acknowledged, its delivery limit is spent, or the stream removed it, so each such copy is
// lost, and each run is the durable's proof (proved), from its first copy's publish time to its
// last one's. A row of another epoch is deleted unjudged: the stream's recreation reports its loss.
// inHand is the batch the watch judges before the lane applies it: the lane may still apply a copy
// it holds though the stream removed it, so such a row stays, and a later watch judges it if the
// lane hands the copy back.
func judgeCopyFetches(ctx context.Context, tx pgx.Tx, epoch int64, floor uint64, inHand []uint64) ([]ciGap, error) {
	held := make([]int64, len(inHand))
	for i, seq := range inHand {
		held[i] = int64(seq)
	}
	rows, err := tx.Query(ctx, `with passed as (
			delete from ci_copy_fetches f where (f.stream_epoch <> $1 or f.stream_seq <= $2)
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
