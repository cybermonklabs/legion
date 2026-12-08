package advisorystore

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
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
// args must be those of the take. Install the caller's callback before calling Track. The
// callback reads the take's own result alone: Close reads those of the statements Send adds
// around a take that waits.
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
			if t.owners {
				rows, err := item.query(results, false)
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
		_, err := item.exec(results)
		return err
	}
	return item
}

// Send sends one batch, or one part of a write batch, without changing the order of its
// statements or the number of round trips. Each take that waits (Take.waits) goes out between the
// statements around its wait, which Send adds to batch before and after the take's own query
// (lockwait.go). Close the returned results as usual.
func (b *Batch) Send(ctx context.Context, sender BatchSender, batch *pgx.Batch) pgx.BatchResults {
	if len(b.takes) == 0 {
		return sender.SendBatch(ctx, batch)
	}
	started := time.Now()
	waits := 0
	for _, q := range batch.QueuedQueries {
		if a := b.takes[q]; a != nil {
			a.started = started
			if a.take.waits() {
				waits++
			}
		}
	}
	if waits > 0 {
		batch.QueuedQueries = aroundWaits(batch.QueuedQueries, b.takes, waits)
	}
	return sender.SendBatch(context.WithValue(ctx, batchKey{}, b), batch)
}

// QueuedTake reads a particular advisory lock's result. Call its method when that take is next
// in results, rather than reading the result directly, so the take can see a try's answer. For a
// take that waits, next is the first statement Send added ahead of it, and Exec and Query read the
// answers of the statements Send added around it too. A take queued with Queue is read through its
// QueuedTake or by Close, never by a plain results.Exec or results.Query: Send adds statements
// around a take that waits, which a plain read would take for the take's own answer.
type QueuedTake struct{ a *attempt }

func (t QueuedTake) Exec(results pgx.BatchResults) (pgconn.CommandTag, error) {
	waits := t.a.take.waits()
	if waits {
		if err := t.readBeforeWait(results); err != nil {
			return pgconn.CommandTag{}, err
		}
	}
	tag, err := t.exec(results)
	if err == nil && waits {
		_, err = results.Exec()
	}
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return tag, nil
}

// exec reads the take's own result.
func (t QueuedTake) exec(results pgx.BatchResults) (pgconn.CommandTag, error) {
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
	return t.query(results, false)
}

// query reads the take's rows. For a take that waits it reads the answers of the statements before
// it first, and answers rows that read the one after it once they end, and close results then
// too where closes is true (Take.Query, which sent the batch for them alone); where those
// statements fail, it answers rows that hold the failure, as pgx answers a query that failed.
func (t QueuedTake) query(results pgx.BatchResults, closes bool) (pgx.Rows, error) {
	waits := t.a.take.waits()
	if waits {
		if err := t.readBeforeWait(results); err != nil {
			if closes {
				_ = results.Close()
			}
			return failedRows{err}, err
		}
	}
	rows, err := results.Query()
	if err != nil {
		t.a.untraced()
		if closes {
			_ = results.Close()
		}
		return rows, err
	}
	rows = t.a.rows(rows)
	if waits {
		rows = &waitedRows{Rows: rows, results: results, closes: closes}
	}
	return rows, nil
}

// scan scans the take's one row into dest, between the answers of the statements around it for
// a take that waits (Take.Scan).
func (t QueuedTake) scan(results pgx.BatchResults, dest ...any) error {
	waits := t.a.take.waits()
	if waits {
		if err := t.readBeforeWait(results); err != nil {
			return err
		}
	}
	err := results.QueryRow().Scan(dest...)
	t.a.untraced()
	if err == nil && waits {
		_, err = results.Exec()
	}
	return err
}

// readBeforeWait reads the answers of the two statements Send added ahead of the take, the save
// and the lift. Where one fails, the take's statement never ran: its attempt ends there, timing no
// wait and starting no hold (attempt.abandon).
func (t QueuedTake) readBeforeWait(results pgx.BatchResults) error {
	for range 2 {
		if _, err := results.Exec(); err != nil {
			t.a.abandon()
			return err
		}
	}
	return nil
}

// waitedRows are the rows of a take that waits, in a batch where the statement that gives back
// the statement_timeout in force before them follows them (lockwait.go). Once they end, by Next
// or Close, they read that statement's answer, which Err answers after their own failure, and
// close the batch where closes is true, so its connection is free once they are.
type waitedRows struct {
	pgx.Rows
	results pgx.BatchResults
	closes  bool
	ended   bool
	err     error
}

func (r *waitedRows) Next() bool {
	if r.Rows.Next() {
		return true
	}
	r.end()
	return false
}

func (r *waitedRows) Close() {
	r.Rows.Close()
	r.end()
}

func (r *waitedRows) Err() error {
	if err := r.Rows.Err(); err != nil {
		return err
	}
	return r.err
}

func (r *waitedRows) end() {
	if r.ended {
		return
	}
	r.ended = true
	r.Rows.Close()
	failed := r.Rows.Err() != nil
	if !failed {
		_, r.err = r.results.Exec()
	}
	if r.closes {
		if err := r.results.Close(); !failed && r.err == nil {
			r.err = err
		}
	}
}

// failedRows are the rows of a take whose batch failed before the take's statement answered:
// closed, holding the failure, as pgx's rows of a query that failed are.
type failedRows struct{ err error }

func (r failedRows) Close()                                       {}
func (r failedRows) Err() error                                   { return r.err }
func (r failedRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (r failedRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (r failedRows) Next() bool                                   { return false }
func (r failedRows) Scan(...any) error                            { return r.err }
func (r failedRows) Values() ([]any, error)                       { return nil, r.err }
func (r failedRows) RawValues() [][]byte                          { return nil }
func (r failedRows) Conn() *pgx.Conn                              { return nil }
func (r failedRows) TypeMap() *pgtype.Map                         { return nil }
