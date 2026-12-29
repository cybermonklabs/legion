//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package delivery

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const ciGapsLost = cievents.CIIntakeGapAlertMessage

const (
	ciGapOldestUncommitted = "oldest_uncommitted"
	ciGapConsumerRecreated = "consumer_recreated"
	ciGapStreamRecreated   = "stream_recreated"
	ciGapRetentionPrefix   = "retention_prefix"
)

type ciStreamReading struct {
	firstSeq, lastSeq   uint64
	firstTime, lastTime time.Time
	epoch               int64
	delivered           uint64
	ackFloor            uint64
	metadataOnly        bool
	consumerCreated     int64
	now                 time.Time
	ruleNow             time.Time
	maxAge              time.Duration
	quiet               bool
	oldest              time.Time
	oldestFound         bool
	// startsAtFirst says the durable delivers from the stream's first copy (deliver policy all), so a
	// replacement durable delivers every copy stored after it existed.
	startsAtFirst bool
	// Red-commit stubs, replaced by the implementation: PR-α's code never sets or reads these.
	deliveries                             []ciDelivery
	proveLoss, filterCovers, othersPending bool
	lostFrom                               uint64
	lostFromPublished                      time.Time
}

type ciPosition struct {
	stored                 bool
	epoch                  int64
	fetchedSeq             uint64
	lastAppliedSeq         uint64
	lastAppliedPublishedAt time.Time
	consumerCreated        int64
	behindSince            time.Time
	// publishedKnown says an apply of the stored epoch wrote lastAppliedPublishedAt, and no writer
	// changed it since (the position's publish provenance). Only then is it a lower bound for the
	// copies after the position.
	publishedKnown bool
	// Red-commit stubs, replaced by the implementation: PR-α's code never sets or reads these.
	deliveredSeq, deliveredConsumerSeq                     uint64
	deliveredEpoch, deliveredCreated                       int64
	deliveredKnown, deliveredAtUnknown, deliveredUnchained bool
}

// ciGap is one observation of a watch, and, once counted, what its count added. reason is the wire
// value the ERROR line logs (the constants above); stored is the reason the row stores
// (cievents.CIGapMetadataPrefix and the rest), derived from reason when a caller leaves it empty.
// boundUnknown says from is the stream epoch's creation time, standing for a publish bound the
// watch does not know.
type ciGap struct {
	epoch             int64
	firstSeq, lastSeq uint64
	// count is the copies the row's count newly named; unknownExtent and proved are the row's
	// observation category and its durable proof.
	count         uint64
	from, to      time.Time
	reason        string
	stored        string
	unappliedFrom uint64
	boundUnknown  bool
	unknownExtent bool
	proved        bool
}

// storedReason is the reason the row stores: stored, or the one reason implies.
func (g ciGap) storedReason() string {
	if g.stored != "" {
		return g.stored
	}
	switch g.reason {
	case ciGapRetentionPrefix:
		return cievents.CIGapMetadataPrefix
	case ciGapOldestUncommitted:
		return cievents.CIGapOldestUncommitted
	case ciGapStreamRecreated:
		return cievents.CIGapStreamRecreated
	case ciGapConsumerRecreated:
		return cievents.CIGapConsumerRecreatedUnguarded
	}
	return g.reason
}

// measured says the row names the copies it lost: only a metadata prefix does.
func (g ciGap) measured() bool { return g.storedReason() == cievents.CIGapMetadataPrefix }

// recoverable says the observation names copies the repair can work: a measured row, or a guarded
// replacement whose span holds a copy.
func (g ciGap) recoverable() bool {
	return g.firstSeq > 0 && g.firstSeq <= g.lastSeq &&
		(g.measured() || g.storedReason() == cievents.CIGapConsumerRecreated)
}

func (g ciGap) row() cievents.CIGapRow {
	return cievents.CIGapRow{Epoch: g.epoch, First: g.firstSeq, Last: g.lastSeq, From: g.from, To: g.to,
		Unmeasured: !g.measured(), UnappliedFrom: g.unappliedFrom, Reason: g.storedReason()}
}

// ciLossWindow is a work range a watch captured whose receipt window is incomplete, which the
// intake reports once (cievents.LogCIReceiptWindowIncomplete).
type ciLossWindow struct {
	epoch       int64
	first, last uint64
}

type ciGapFinding struct {
	position        ciPosition
	first           bool
	recreated       bool
	gaps            []ciGap
	recoveryUnknown string
	incomplete      []ciLossWindow
	// Red-commit stubs, replaced by the implementation: PR-α's code never sets or reads these.
	frontier           ciDeliveryFrontier
	unattributed       int
	unattributedReason string
}

// publishBound is the lower publish bound the position gives the copies after it: the stored
// publish time while an apply of the epoch wrote it, else unknown, which a row stores as the
// epoch's creation time.
func (p ciPosition) publishBound() (time.Time, bool) {
	if p.publishedKnown {
		return p.lastAppliedPublishedAt, false
	}
	return time.UnixMicro(p.epoch), true
}

// replacedFrom is a replacement's lower bound: the earlier of the stored publish time and the
// oldest pending copy's time, while the stored publish time is known.
func (p ciPosition) replacedFrom() (time.Time, bool) {
	from, unknown := p.publishBound()
	if !unknown && !p.behindSince.IsZero() && p.behindSince.Before(from) {
		from = p.behindSince
	}
	return from, unknown
}

func findCIGaps(stored ciPosition, reading ciStreamReading, now time.Time) ciGapFinding {
	if !reading.now.IsZero() {
		now = reading.now
	}
	if !stored.stored {
		start := ciPositionStart(reading)
		return ciGapFinding{first: true, position: ciPosition{
			stored: true, epoch: reading.epoch, fetchedSeq: start, lastAppliedSeq: start,
			lastAppliedPublishedAt: now, consumerCreated: reading.consumerCreated, behindSince: now,
		}}
	}
	if stored.epoch != reading.epoch || reading.lastSeq < stored.fetchedSeq {
		start := reading.lastSeq
		if reading.metadataOnly {
			start = ciPositionStart(reading)
		}
		from, unknown := stored.publishBound()
		return ciGapFinding{
			recreated: true,
			gaps: []ciGap{{epoch: stored.epoch, firstSeq: stored.fetchedSeq + 1, lastSeq: stored.fetchedSeq + 1,
				from: from, to: now, reason: ciGapStreamRecreated, stored: cievents.CIGapStreamRecreated, boundUnknown: unknown}},
			position: ciPosition{stored: true, epoch: reading.epoch, fetchedSeq: start,
				lastAppliedSeq: start, lastAppliedPublishedAt: now, consumerCreated: reading.consumerCreated, behindSince: now},
		}
	}
	finding := ciGapFinding{position: stored}
	ruleNow := now
	if !reading.ruleNow.IsZero() {
		ruleNow = reading.ruleNow
	}
	createdChanged := stored.consumerCreated != 0 && stored.consumerCreated != reading.consumerCreated
	tooOld := reading.maxAge > 0 && !stored.behindSince.IsZero() && ruleNow.Sub(stored.behindSince) >= reading.maxAge
	if reading.metadataOnly && reading.lastSeq <= stored.lastAppliedSeq {
		tooOld = false
	}
	// A lost prefix is its own observation whether or not the durable changed.
	prefix := reading.metadataOnly && reading.firstSeq > stored.lastAppliedSeq+1
	if prefix {
		from, unknown := stored.publishBound()
		finding.gaps = append(finding.gaps, ciGap{
			epoch: stored.epoch, firstSeq: stored.lastAppliedSeq + 1, lastSeq: reading.firstSeq - 1,
			from: from, to: now, reason: ciGapRetentionPrefix, stored: cievents.CIGapMetadataPrefix, boundUnknown: unknown,
		})
	}
	if createdChanged {
		finding.gaps = append(finding.gaps, replacementGap(stored, reading, now, ruleNow))
	} else if !prefix && tooOld {
		var unappliedFrom uint64
		if reading.metadataOnly {
			unappliedFrom = reading.ackFloor + 1
		}
		seq := stored.fetchedSeq + 1
		finding.gaps = append(finding.gaps, ciGap{epoch: stored.epoch, firstSeq: seq, lastSeq: seq,
			from: stored.behindSince, to: ruleNow.Add(-reading.maxAge), reason: ciGapOldestUncommitted,
			stored: cievents.CIGapOldestUncommitted, unappliedFrom: unappliedFrom})
	}
	finding.position.consumerCreated = reading.consumerCreated
	if reading.quiet {
		finding.position.behindSince = now
	} else if reading.oldestFound {
		finding.position.behindSince = reading.oldest
	}
	return finding
}

// replacementGap is the observation of a replaced durable (design r8 2.9). The reading reads the
// stream, then the durable, then the stream again (ruleNow), so a copy above reading.lastSeq was
// stored after the replacement existed, and a replacement that delivers from the stream's first
// copy delivers it. Such a replacement guards the copies after the fetched position through
// reading.lastSeq (a guarded span, held until covered), or none (an empty span). A replacement that
// does not start at the first copy guards nothing: its row names only the first copy after the
// fetched position and is opaque.
func replacementGap(stored ciPosition, reading ciStreamReading, now, ruleNow time.Time) ciGap {
	fetched := stored.fetchedSeq
	from, unknown := stored.replacedFrom()
	gap := ciGap{epoch: stored.epoch, firstSeq: fetched + 1, from: from, reason: ciGapConsumerRecreated, boundUnknown: unknown}
	switch {
	case reading.startsAtFirst && reading.lastSeq > fetched:
		gap.lastSeq, gap.to, gap.stored = reading.lastSeq, ruleNow, cievents.CIGapConsumerRecreated
	case reading.startsAtFirst:
		gap.lastSeq, gap.to, gap.stored = fetched, ruleNow, cievents.CIGapConsumerRecreated
	default:
		gap.lastSeq, gap.to, gap.stored = fetched+1, now, cievents.CIGapConsumerRecreatedUnguarded
	}
	return gap
}

func ciPositionStart(reading ciStreamReading) uint64 {
	if reading.metadataOnly {
		// Delivered includes unacknowledged messages from the previous holder. The ACK floor
		// does not advance past an earlier unacknowledged delivery.
		return reading.ackFloor
	}
	if reading.firstSeq > 0 {
		return max(reading.delivered, reading.firstSeq-1)
	}
	return reading.delivered
}

var errCIDurableGone = errors.New("the durable is no longer on the hub")

// watchCIPosition is watchCIPositionAs for a copy-lane writer of this generation that holds the
// lane only under the lane lock, as a test's watch does.
func watchCIPosition(ctx context.Context, pool *store.Pool, positionKey string, read func(context.Context) (ciStreamReading, error),
	now time.Time) (ciGapFinding, []ciGap, error) {
	return watchCIPositionAs(ctx, pool, positionKey, cievents.CILaneWriter{Writer: cievents.CILaneIntake, Generation: cievents.CILaneGeneration},
		ciLaneMemory{}, read, now)
}

// watchCIPositionAs reads the stream against the stored position in one transaction and records
// what it observed. A watch of a lane that records loss takes the lane lock first (the copy lane
// through TakeCILane, which records writer's generation and refuses while a newer writer holds the
// lane), then the position row, then the rows it writes: work rows, one gap row per observation,
// the open heads' owed marks, the count and close of its own epochs' rows, and the position. memory
// is a red-commit stub that PR-α's watch ignores; the implementation replaces it.
func watchCIPositionAs(ctx context.Context, pool *store.Pool, positionKey string, writer cievents.CILaneWriter,
	memory ciLaneMemory, read func(context.Context) (ciStreamReading, error), now time.Time) (ciGapFinding, []ciGap, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return ciGapFinding{}, nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	watchLoss := positionKey == bus.DispatchCIDurable || positionKey == bus.DispatchCICopiesPosition
	copyLane := positionKey == bus.DispatchCICopiesPosition
	switch {
	case copyLane:
		if _, err := cievents.TakeCILane(ctx, tx, writer); err != nil {
			return ciGapFinding{}, nil, err
		}
	case watchLoss:
		if err := cievents.LockCILane(ctx, tx); err != nil {
			return ciGapFinding{}, nil, err
		}
	}
	stored, err := readCIPosition(ctx, tx, positionKey, true)
	if err != nil {
		return ciGapFinding{}, nil, err
	}
	reading, err := read(ctx)
	if err != nil {
		return ciGapFinding{}, nil, err
	}
	finding := findCIGaps(stored, reading, now)
	if !watchLoss {
		finding.gaps = nil
	}
	receiptFloor := positionKey == cievidence.ReceiptsDurable
	restart := false
	if receiptFloor {
		var ledgerFrom *int64
		if stored.stored {
			if err := tx.QueryRow(ctx, `select ledger_from from ci_event_positions where durable = $1 and worker = 0`, positionKey).Scan(&ledgerFrom); err != nil {
				return ciGapFinding{}, nil, err
			}
		}
		replaced := stored.stored && !finding.recreated && stored.consumerCreated != reading.consumerCreated
		if replaced {
			finding.position.lastAppliedSeq, finding.position.fetchedSeq = reading.ackFloor, reading.ackFloor
		}
		restart = finding.first || finding.recreated || replaced || ledgerFrom == nil
	}
	ackAdvance := !watchLoss && reading.ackFloor > finding.position.lastAppliedSeq
	floorUnproved := false
	if ackAdvance && receiptFloor && !restart {
		if from := max(finding.position.lastAppliedSeq+1, reading.firstSeq); from <= reading.ackFloor {
			if err := tx.QueryRow(ctx, `select exists (select 1 from generate_series($2::bigint, $3::bigint) s
				where not exists (select 1 from ci_receipt_commits c where c.stream_epoch = $1 and c.seq = s))`,
				reading.epoch, int64(from), int64(reading.ackFloor)).Scan(&floorUnproved); err != nil {
				return ciGapFinding{}, nil, err
			}
		}
	}
	if ackAdvance {
		finding.position.lastAppliedSeq = reading.ackFloor
		finding.position.fetchedSeq = max(finding.position.fetchedSeq, reading.ackFloor)
		finding.position.lastAppliedPublishedAt = reading.now
	}
	if watchLoss && stored.stored {
		if copyLane {
			observed := reading.now
			if observed.IsZero() {
				observed = now
			}
			if stored.epoch != reading.epoch {
				finding.recoveryUnknown = "stream_identity_changed"
			}
			// Each observation that names copies the repair can work gets its own work row, of its
			// exact extent, timed by the watch's own reading (observed_at), never a publish time.
			for _, gap := range finding.gaps {
				if gap.epoch != reading.epoch || !gap.recoverable() {
					continue
				}
				incomplete, err := cievents.CaptureCILossRange(ctx, tx, cievents.CILossObservation{
					Epoch: gap.epoch, First: gap.firstSeq, Last: gap.lastSeq, RetainedThrough: reading.lastSeq,
					Earliest: gap.from, BoundUnknown: gap.boundUnknown, Observed: observed, Now: reading.now,
				})
				if err != nil {
					return ciGapFinding{}, nil, err
				}
				if incomplete != "" {
					finding.incomplete = append(finding.incomplete, ciLossWindow{gap.epoch, gap.firstSeq, gap.lastSeq})
				}
			}
		} else {
			finding.recoveryUnknown, err = cievents.CaptureCILossBound(ctx, tx, bus.DispatchCIDurable, stored.epoch,
				stored.lastAppliedSeq, stored.lastAppliedPublishedAt, !stored.publishedKnown, bus.NotificationStreamState{
					Epoch: reading.epoch, FirstSeq: reading.firstSeq, LastSeq: reading.lastSeq, Now: reading.now,
				})
			if err != nil {
				return ciGapFinding{}, nil, err
			}
			if finding.recoveryUnknown == cievents.CIReceiptWindowIncomplete {
				finding.incomplete = append(finding.incomplete, ciLossWindow{stored.epoch, stored.lastAppliedSeq + 1, reading.firstSeq - 1})
				finding.recoveryUnknown = ""
			}
		}
	}
	var counted []ciGap
	// Each lane counts and closes only its own epochs' rows: the epoch it reads and, when the stream
	// was created again, the stored one. The copy lane's first watch also counts the rows ci-purge
	// recorded before any watch of the lane stored a position.
	gapEpochs := []int64{reading.epoch}
	if finding.recreated && stored.epoch != reading.epoch {
		gapEpochs = append(gapEpochs, stored.epoch)
	}
	if copyLane && finding.first {
		rows, err := tx.Query(ctx, `select distinct stream_epoch from ci_event_gaps where operator_purge and counted_at is null`)
		if err != nil {
			return ciGapFinding{}, nil, err
		}
		purged, err := pgx.CollectRows(rows, pgx.RowTo[int64])
		if err != nil {
			return ciGapFinding{}, nil, err
		}
		for _, epoch := range purged {
			if !slices.Contains(gapEpochs, epoch) {
				gapEpochs = append(gapEpochs, epoch)
			}
		}
	}
	if watchLoss {
		inserted, _, changed, err := storeCIGaps(ctx, tx, finding)
		if err != nil {
			return ciGapFinding{}, nil, err
		}
		if changed {
			if err := cievents.MarkOpenHeadsOwed(ctx, tx); err != nil {
				return ciGapFinding{}, nil, err
			}
		}
		counted, err = countCIGaps(ctx, tx, now, inserted, gapEpochs)
		if err != nil {
			return ciGapFinding{}, nil, err
		}
	}
	if watchLoss && reading.quiet {
		closedAt := reading.now
		if closedAt.IsZero() {
			closedAt = now
		}
		prefixResolved := !reading.metadataOnly || reading.firstSeq <= finding.position.lastAppliedSeq+1
		if _, err := tx.Exec(ctx, `update ci_event_gaps set closed_at = $1
			where closed_at is null and (stream_epoch <> $2 or $3) and stream_epoch = any($4::bigint[])`,
			closedAt, reading.epoch, prefixResolved, gapEpochs); err != nil {
			return ciGapFinding{}, nil, err
		}
	}
	if finding.first {
		_, err = tx.Exec(ctx, `insert into ci_event_positions
				(durable, worker, last_applied_seq, last_applied_published_at, last_commit_at, fetched_seq, stream_epoch, consumer_created, behind_since)
			values ($1, 0, $2, $3, now(), $2, $4, $5, $6)`,
			positionKey, int64(finding.position.lastAppliedSeq), finding.position.lastAppliedPublishedAt, finding.position.epoch,
			finding.position.consumerCreated, finding.position.behindSince)
	} else if finding.position != stored {
		_, err = tx.Exec(ctx, `update ci_event_positions set stream_epoch = $2, fetched_seq = $3, last_applied_seq = $4,
			consumer_created = $5, behind_since = $6,
			last_applied_published_at = case when $8 or $9 then $7 else last_applied_published_at end,
			last_applied_published_epoch = case when $8 or $9 then null else last_applied_published_epoch end,
			last_applied_published_bound = case when $8 or $9 then null else last_applied_published_bound end,
			fetched_published_at = case when $8 then $7 else fetched_published_at end,
			oldest_open_published_at = case when $8 then null else oldest_open_published_at end,
			last_commit_at = case when $8 or $9 then $7 else last_commit_at end
			where durable = $1 and worker = 0`,
			positionKey, finding.position.epoch, int64(finding.position.fetchedSeq), int64(finding.position.lastAppliedSeq),
			finding.position.consumerCreated, finding.position.behindSince, finding.position.lastAppliedPublishedAt, finding.recreated,
			ackAdvance)
	}
	if err != nil {
		return ciGapFinding{}, nil, err
	}
	if receiptFloor {
		if _, err := tx.Exec(ctx, `update ci_event_positions set
				ledger_from = case when $2 then $4 else ledger_from end,
				ack_unproved_at = case when $2 then null when $3 then coalesce(ack_unproved_at, clock_timestamp()) else ack_unproved_at end
			where durable = $1 and worker = 0`, positionKey, restart, floorUnproved, int64(finding.position.lastAppliedSeq)); err != nil {
			return ciGapFinding{}, nil, err
		}
		if _, err := tx.Exec(ctx, `delete from ci_receipt_commits where stream_epoch <> $1 or seq <= $2`,
			finding.position.epoch, int64(finding.position.lastAppliedSeq)); err != nil {
			return ciGapFinding{}, nil, err
		}
	}
	return finding, counted, tx.Commit(ctx)
}

const ciGapRecordedOutside = "recorded_outside_the_intake"

// storeCIGaps records each observation of the finding as its own row (cievents.InsertCIGap), under
// the lane lock the watch holds. It changes no stored row. It returns the rows it inserted with the
// reason each logs, and whether it inserted any.
func storeCIGaps(ctx context.Context, tx pgx.Tx, finding ciGapFinding) (map[int64]string, []ciGap, bool, error) {
	inserted := map[int64]string{}
	for _, gap := range finding.gaps {
		id, ok, err := cievents.InsertCIGap(ctx, tx, gap.row())
		if err != nil {
			return nil, nil, false, err
		}
		if ok {
			inserted[id] = gap.reason
		}
	}
	return inserted, nil, len(inserted) > 0, nil
}

// countCIGaps marks every uncounted row of epochs counted, in one statement after the lane lock, and
// returns the rows that named a copy no earlier counted row named, or whose copies are unknown, in
// id order, each with what it added: copies first named (count), its observation category
// (unknownExtent) and its durable proof (proved). Summed over a statement, count is the growth of
// the union of counted copies of each epoch. A row this watch inserted logs its observation's
// reason; any other logs ciGapRecordedOutside.
func countCIGaps(ctx context.Context, tx pgx.Tx, now time.Time, inserted map[int64]string, epochs []int64) ([]ciGap, error) {
	rows, err := tx.Query(ctx, `with marked as (
			update ci_event_gaps set counted_at = $1
			where counted_at is null and stream_epoch = any($2::bigint[])
			returning id, stream_epoch, first_seq, last_seq, gap_from, gap_to, unmeasured, durable_proved
		)
		select m.id, m.stream_epoch, m.first_seq, m.last_seq, m.gap_from, m.gap_to, m.durable_proved,
			isempty(own.copies) as unknown_extent,
			ci_copy_count(own.copies - coalesce((
				select range_agg(int8range(o.first_seq, o.last_seq, '[]')) from ci_event_gaps o
				where o.stream_epoch = m.stream_epoch and o.id <> m.id and not o.unmeasured and o.first_seq <= o.last_seq
					and (o.counted_at is not null or o.id < m.id)), '{}')) as added_copies
		from marked m
		cross join lateral (select ci_gap_copies(m.unmeasured, m.first_seq, m.last_seq) as copies) as own
		order by m.id`, now, epochs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var gaps []ciGap
	for rows.Next() {
		var gap ciGap
		var id, first, last, added int64
		if err := rows.Scan(&id, &gap.epoch, &first, &last, &gap.from, &gap.to, &gap.proved, &gap.unknownExtent, &added); err != nil {
			return nil, err
		}
		if added <= 0 && !gap.unknownExtent {
			continue
		}
		gap.firstSeq, gap.lastSeq, gap.count = uint64(first), uint64(last), uint64(max(added, 0))
		gap.reason = ciGapRecordedOutside
		if reason, ok := inserted[id]; ok {
			gap.reason = reason
		}
		gaps = append(gaps, gap)
	}
	return gaps, rows.Err()
}

const (
	ciPositionRead = `select coalesce(stream_epoch, 0), coalesce(fetched_seq, last_applied_seq), last_applied_seq,
		last_applied_published_at, coalesce(consumer_created, 0), coalesce(behind_since, last_applied_published_at),
		coalesce(last_applied_published_epoch = stream_epoch and last_applied_published_bound = last_applied_published_at, false)
		from ci_event_positions where durable = $1 and worker = 0`
	ciPositionReadForUpdate = ciPositionRead + ` for update`
)

func readCIPosition(ctx context.Context, q store.Queryer, durable string, forUpdate bool) (ciPosition, error) {
	var row pgx.Row
	if forUpdate {
		row = q.QueryRow(ctx, ciPositionReadForUpdate, durable)
	} else {
		row = q.QueryRow(ctx, ciPositionRead, durable)
	}
	var position ciPosition
	var fetched, applied int64
	err := row.Scan(&position.epoch, &fetched, &applied, &position.lastAppliedPublishedAt,
		&position.consumerCreated, &position.behindSince, &position.publishedKnown)
	if errors.Is(err, pgx.ErrNoRows) {
		return ciPosition{}, nil
	}
	if err != nil {
		return ciPosition{}, err
	}
	position.stored, position.fetchedSeq, position.lastAppliedSeq = true, uint64(fetched), uint64(applied)
	return position, nil
}

func recordCIFetch(ctx context.Context, pool *store.Pool, durable string, epoch int64, newestSeq uint64, newest, oldest time.Time) error {
	tag, err := pool.Exec(ctx, `update ci_event_positions set
			fetched_seq = greatest(coalesce(fetched_seq, last_applied_seq), $3),
			fetched_published_at = greatest(coalesce(fetched_published_at, $4), $4),
			oldest_open_published_at = $5
		where durable = $1 and worker = 0 and stream_epoch = $2`, durable, epoch, int64(newestSeq), newest, oldest)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return errors.New("dispatch ci intake: fetch position has no row for the stream epoch")
	}
	return nil
}
