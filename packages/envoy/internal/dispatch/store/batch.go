package store

import (
	"context"
	"runtime"

	"github.com/jackc/pgx/v5"
)

// Batch is statements sent to Postgres in one round trip, as a pgx.Batch is, that keeps beside
// each statement the program counter of the call that queued it. A statement queued into a batch
// is sent once the batch is, often after the function that queued it has returned, and the
// statement timer names it by that function (StatementDurationMetric), not by the one that sends
// the batch: an issue create sends graphstore's statements in api's batch. The pgx batch is
// unexported, so Send is the only way to send one, and no batch is sent without its owners.
//
// The zero Batch is empty and ready to queue into.
type Batch struct {
	batch  pgx.Batch
	owners []queueOwner
	// queries is the chunk the next statement Queue hands out is taken from. A full chunk is left
	// as it is, since each caller keeps a pointer into it, and a new one is made: a statement queued
	// into a chunk with room allocates nothing.
	queries []pgx.QueuedQuery
}

// queueOwner names a statement queued for a later send: pc is the program counter of the call
// that queued it, and step the owner a docs ledger saved for the step that queued it
// (WriteBatch.RunStep), zero outside one. The statement timer resolves each once and keeps it.
type queueOwner struct {
	pc   uintptr
	step uintptr
}

// BatchSender sends a pgx batch: a pool, a transaction or a connection.
type BatchSender interface {
	SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults
}

// Queue queues sql with args after every statement queued so far, as pgx.Batch.Queue does, and
// records its caller as the statement's owner.
func (b *Batch) Queue(sql string, args ...any) *pgx.QueuedQuery {
	return b.queue(queueOwner{pc: callerPC(1)}, sql, args)
}

func (b *Batch) queue(owner queueOwner, sql string, args []any) *pgx.QueuedQuery {
	if len(b.queries) == cap(b.queries) {
		b.queries = make([]pgx.QueuedQuery, 0, max(8, 2*cap(b.queries)))
	}
	b.queries = append(b.queries, pgx.QueuedQuery{SQL: sql, Arguments: args})
	query := &b.queries[len(b.queries)-1]
	b.batch.QueuedQueries = append(b.batch.QueuedQueries, query)
	b.owners = append(b.owners, owner)
	return query
}

// Len is how many statements are queued.
func (b *Batch) Len() int { return b.batch.Len() }

// Send sends every queued statement through q in one round trip and returns their results, as
// q.SendBatch does, with each statement's owner on the context q sends them under: the statement
// timer names each statement by its owner, and a read at a cut, which sends each statement on its
// own (cutBatchResults), hands each its owner.
func (b *Batch) Send(ctx context.Context, q BatchSender) pgx.BatchResults {
	return q.SendBatch(withQueueOwners(ctx, &b.batch, b.owners), &b.batch)
}

// callerPC is the program counter of the call frames above the function that calls it: 1 is that
// function's caller. It reads one frame and no name.
func callerPC(frames int) uintptr {
	var pc [1]uintptr
	runtime.Callers(frames+2, pc[:])
	return pc[0]
}

// queuedOwners is the context a batch is sent under: the batch, and its statements' owners, in
// the batch's order.
type queuedOwners struct {
	context.Context
	batch  *pgx.Batch
	owners []queueOwner
}

type queuedOwnersKey struct{}

func (c *queuedOwners) Value(key any) any {
	if key == (queuedOwnersKey{}) {
		return c
	}
	return c.Context.Value(key)
}

func withQueueOwners(ctx context.Context, batch *pgx.Batch, owners []queueOwner) context.Context {
	return &queuedOwners{Context: ctx, batch: batch, owners: owners}
}

// queueOwnersOf is the owners of batch's statements that ctx carries, nil where ctx carries none
// for batch: a pgx.Batch sent on its own, or another batch sent under the context of one.
func queueOwnersOf(ctx context.Context, batch *pgx.Batch) []queueOwner {
	queued, ok := ctx.Value(queuedOwnersKey{}).(*queuedOwners)
	if !ok || queued.batch != batch || len(queued.owners) != len(batch.QueuedQueries) {
		return nil
	}
	return queued.owners
}

// ownedStatement is the context a read at a cut sends one statement of a batch under: the
// statement's owner.
type ownedStatement struct {
	context.Context
	owner queueOwner
}

type ownedStatementKey struct{}

func (c *ownedStatement) Value(key any) any {
	if key == (ownedStatementKey{}) {
		return c
	}
	return c.Context.Value(key)
}

func withStatementOwner(ctx context.Context, owner queueOwner) context.Context {
	if owner == (queueOwner{}) {
		return ctx
	}
	return &ownedStatement{Context: ctx, owner: owner}
}

func statementOwnerOf(ctx context.Context) (queueOwner, bool) {
	owned, ok := ctx.Value(ownedStatementKey{}).(*ownedStatement)
	if !ok {
		return queueOwner{}, false
	}
	return owned.owner, true
}
