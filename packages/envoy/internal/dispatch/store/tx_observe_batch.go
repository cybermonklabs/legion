package store

import (
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store/internal/txrecord"
)

// sampleBatch adds lock reads on either side of each item in the same pipeline. Sending
// items separately changes transaction semantics and can separate a lock from its timeout.
func sampleBatch(batch *pgx.Batch, send func(*pgx.Batch) pgx.BatchResults, bare bool) pgx.BatchResults {
	if !observingCensus() || batch.Len() == 0 {
		return send(batch)
	}
	contained := bare && selfContainedBatch(batch)
	var wire pgx.Batch
	sampled := make([]bool, batch.Len())
	for i, item := range batch.QueuedQueries {
		if bare && !contained && !canObserveBare(item.SQL) && ClassOf(item.SQL) != Read {
			return send(batch)
		}
		control := contained && (i == 0 || i == batch.Len()-1)
		sampled[i] = !control && !strings.HasPrefix(item.SQL, conflictComment)
		if sampled[i] {
			wire.Queue(classCensus.SampleSQL)
		}
		wire.Queue(item.SQL, item.Arguments...)
		if sampled[i] {
			wire.Queue(classCensus.SampleSQL)
		}
	}
	return &sampledBatch{inner: send(&wire), items: batch.QueuedQueries, sampled: sampled}
}

type sampledBatch struct {
	inner   pgx.BatchResults
	items   []*pgx.QueuedQuery
	sampled []bool
	next    int
	pending pgx.Rows
	err     error
	closed  bool
}

func (b *sampledBatch) readSample() (bool, []txrecord.Lock, error) {
	rows, err := b.inner.Query()
	if err != nil {
		return false, nil, err
	}
	defer rows.Close()
	var xid bool
	var locks []txrecord.Lock
	for rows.Next() {
		var lock txrecord.Lock
		if err := rows.Scan(&xid, &lock.Type, &lock.Mode, &lock.Relation, &lock.RelKind, &lock.Identity); err != nil {
			return false, nil, err
		}
		if lock.Type != "" {
			locks = append(locks, lock)
		}
	}
	return xid, locks, rows.Err()
}

func (b *sampledBatch) closeRows() {
	if b.pending != nil {
		b.pending.Close()
		if err := b.pending.Err(); b.err == nil {
			b.err = err
		}
		b.pending = nil
	}
}

func (b *sampledBatch) startItem() (*statementObservation, error) {
	b.closeRows()
	if b.err != nil {
		return nil, b.err
	}
	if b.closed || b.next == len(b.items) {
		return nil, errors.New("no more results in batch")
	}
	i := b.next
	b.next++
	if !b.sampled[i] {
		return nil, nil
	}
	_, before, err := b.readSample()
	if err != nil {
		b.err = err
		return nil, err
	}
	return &statementObservation{batchEnd: func(tag pgconn.CommandTag, err error) error {
		if err != nil {
			b.err = err
			return err
		}
		xid, after, err := b.readSample()
		if err == nil {
			captureObservation(classCensus, RanStatement{SQL: b.items[i].SQL}, tag, xid, before, after)
		} else {
			b.err = err
		}
		return err
	}}, nil
}

func (b *sampledBatch) Exec() (pgconn.CommandTag, error) {
	obs, err := b.startItem()
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	tag, err := b.inner.Exec()
	b.err = obs.finish(tag, err)
	return tag, b.err
}

func (b *sampledBatch) Query() (pgx.Rows, error) {
	obs, err := b.startItem()
	if err != nil {
		return failedRows(err), err
	}
	rows, err := b.inner.Query()
	if err != nil {
		b.err = err
		return failedRows(err), err
	}
	b.pending = protectRows(rows, nil, nil, obs)
	return b.pending, nil
}

func (b *sampledBatch) QueryRow() pgx.Row {
	rows, _ := b.Query()
	return batchRow{rows: rows}
}

func (b *sampledBatch) Close() error {
	if b.closed {
		return b.err
	}
	b.closeRows()
	for b.err == nil && b.next < len(b.items) {
		if fn := b.items[b.next].Fn; fn != nil {
			b.err = fn(b)
		} else {
			_, _ = b.Exec()
		}
		b.closeRows()
	}
	if err := b.inner.Close(); b.err == nil {
		b.err = err
	}
	b.closed = true
	return b.err
}

func (b *sampledBatch) Tx() pgx.Tx { return nil }
