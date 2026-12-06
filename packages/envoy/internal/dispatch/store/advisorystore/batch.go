package advisorystore

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type BatchSender interface {
	SendBatch(context.Context, *pgx.Batch) pgx.BatchResults
}

type batchKey struct{}

// Batch tracks only the advisory items of a pgx.Batch. Its zero value is ready to use. Queue
// lock takes beside the caller's other statements, then send through Batch.Send. For a write
// batch that already owns its queue and callbacks, track each advisory item with Track. The
// queued query keeps its SQL and args unchanged; metadata travels separately in the context.
type Batch struct {
	takes map[*pgx.QueuedQuery]*attempt
}

// Queue adds one take. Close normally reads the result; use the returned item if consuming that
// result manually. In particular, read a multi-owner result through QueuedTake.Query.
func (b *Batch) Queue(batch *pgx.Batch, t Take) QueuedTake {
	return b.Track(batch.Queue(t.statement.sql, t.args...), t)
}

// Track ties a take to a query already queued, preserving its existing callback. Its SQL and
// args must be those of the take. Install the caller's callback before calling Track.
func (b *Batch) Track(q *pgx.QueuedQuery, t Take) QueuedTake {
	if b.takes == nil {
		b.takes = make(map[*pgx.QueuedQuery]*attempt)
	}
	a := newAttempt(t)
	b.takes[q] = a
	item := QueuedTake{a}
	fn := q.Fn
	q.Fn = func(results pgx.BatchResults) error {
		if fn != nil {
			err := fn(results)
			a.untraced()
			return err
		}
		if t.statement.Mode == Tried {
			if t.triesEachKey() {
				rows, err := item.Query(results)
				if err != nil {
					return err
				}
				for rows.Next() {
				}
				return rows.Err()
			}
			_, err := item.Try(results)
			return err
		}
		_, err := item.Exec(results)
		return err
	}
	return item
}

// Send sends one batch, or one part of a write batch, without changing statement order or the
// number of round trips. Close the returned results as usual.
func (b *Batch) Send(ctx context.Context, sender BatchSender, batch *pgx.Batch) pgx.BatchResults {
	if len(b.takes) == 0 {
		return sender.SendBatch(ctx, batch)
	}
	started := time.Now()
	for _, q := range batch.QueuedQueries {
		if a := b.takes[q]; a != nil {
			a.started = started
		}
	}
	return sender.SendBatch(context.WithValue(ctx, batchKey{}, b), batch)
}

// QueuedTake reads a particular advisory lock's result. Call its method when that take is next
// in results, rather than reading the result directly, so the take can see a try's answer.
type QueuedTake struct{ a *attempt }

func (t QueuedTake) Exec(results pgx.BatchResults) (pgconn.CommandTag, error) {
	tag, err := results.Exec()
	t.a.untraced()
	return tag, err
}

func (t QueuedTake) Try(results pgx.BatchResults) (bool, error) {
	err := results.QueryRow().Scan(&t.a.granted)
	t.a.untraced()
	return t.a.granted, err
}

func (t QueuedTake) Query(results pgx.BatchResults) (pgx.Rows, error) {
	rows, err := results.Query()
	if err != nil {
		t.a.untraced()
		return rows, err
	}
	return t.a.rows(rows), nil
}
