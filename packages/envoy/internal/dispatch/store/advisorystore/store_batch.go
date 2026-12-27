package advisorystore

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
)

// BatchPlan holds only the registry's own metadata of a batch a store sends: the clock a timed
// part opens with and the lift spans whose statements the sender prepares. ExtractBatch alone
// makes one, and it holds no connection and runs no statement.
type BatchPlan struct {
	at    int
	clock *clockArm
	waits []*liftedPrepare
}

// ExtractBatch validates the registry's metadata in batch and answers a copy without it, and the
// plan of the work the sender does in its place, or batch itself and no plan where it holds
// none. Every other argument, a caller's query rewriter among them, stays for the sender's own
// checks.
func ExtractBatch(ctx context.Context, batch *pgx.Batch) (*pgx.Batch, *BatchPlan, error) {
	var plan *BatchPlan
	var queries []*pgx.QueuedQuery
	for i, q := range batch.QueuedQueries {
		if q == nil {
			return nil, nil, fmt.Errorf("advisorystore: nil batch item at %d", i)
		}
		if !carriesMetadata(q.Arguments) {
			continue
		}
		if len(q.Arguments) != 1 {
			return nil, nil, fmt.Errorf("advisorystore: registry metadata must be the sole argument at item %d", i)
		}
		if plan == nil {
			plan = &BatchPlan{at: i}
			queries = slices.Clone(batch.QueuedQueries)
		}
		switch m := q.Arguments[0].(type) {
		case *clockArm:
			part, _ := ctx.Value(batchKey{}).(*sentPart)
			if i != 0 || q.SQL != clockSQL || part == nil || m != &part.arm || !part.sends(batch.QueuedQueries) {
				return nil, nil, fmt.Errorf("advisorystore: invalid opening clock metadata at item %d", i)
			}
			plan.clock = m
		case *liftedPrepare:
			if err := m.seal(batch.QueuedQueries, i); err != nil {
				return nil, nil, err
			}
			plan.waits = append(plan.waits, m)
		}
		stripped := *q
		stripped.Arguments = nil
		queries[i] = &stripped
	}
	if plan == nil {
		return batch, nil, nil
	}
	return &pgx.Batch{QueuedQueries: queries}, plan, nil
}

// SealLifts validates each lift span QueueLift queued on batch and keeps its statements' texts.
// A write batch calls it over its whole queue before it cuts the queue into parts, so the part
// that sends a span's save prepares every statement of the span, those a later part sends
// included. It refuses takes nested in those spans before their own lift statements are added.
// It reads no argument builder and changes no argument or callback.
func (b *Batch) SealLifts(batch *pgx.Batch) error {
	for i, q := range batch.QueuedQueries {
		if q == nil {
			return fmt.Errorf("advisorystore: nil batch item at %d", i)
		}
		if len(q.Arguments) != 1 {
			if carriesMetadata(q.Arguments) {
				return fmt.Errorf("advisorystore: registry metadata must be the sole argument at item %d", i)
			}
			continue
		}
		if w, ok := q.Arguments[0].(*liftedPrepare); ok {
			if err := w.seal(batch.QueuedQueries, i); err != nil {
				return err
			}
			for _, statement := range w.statements {
				if b.takes[statement] != nil {
					return fmt.Errorf("advisorystore: malformed timeout-lift span at batch item %d: nested advisory take", i)
				}
			}
		}
	}
	return nil
}

func carriesMetadata(args []any) bool {
	for _, arg := range args {
		switch arg.(type) {
		case *clockArm, *liftedPrepare:
			return true
		}
	}
	return false
}

func (p *sentPart) sends(queued []*pgx.QueuedQuery) bool {
	return slices.EqualFunc(p.items, queued, func(item partItem, q *pgx.QueuedQuery) bool { return q != nil && item.sql == q.SQL })
}

func (w *liftedPrepare) seal(queued []*pgx.QueuedQuery, from int) error {
	malformed := func() error {
		return fmt.Errorf("advisorystore: malformed timeout-lift span at batch item %d", from)
	}
	if w == nil {
		return malformed()
	}
	if w.texts != nil {
		for i := range min(len(w.texts), len(queued)-from) {
			if queued[from+i] == nil || queued[from+i].SQL != w.texts[i] {
				return malformed()
			}
		}
		return nil
	}
	n := len(w.statements)
	if n < 3 || from+n > len(queued) {
		return malformed()
	}
	texts := make([]string, n)
	for i, statement := range w.statements {
		if queued[from+i] == nil {
			return malformed()
		}
		sql := queued[from+i].SQL
		nested := i > 0 && i < n-1 && (sql == SaveStatementTimeout || sql == RestoreStatementTimeout)
		if statement == nil || statement.SQL != sql || nested || (i > 0 && carriesMetadata(statement.Arguments)) {
			return malformed()
		}
		texts[i] = sql
	}
	if texts[0] != SaveStatementTimeout || (texts[1] != LiftDefaultStatementTimeout && texts[1] != liftWithClock) ||
		texts[n-1] != RestoreStatementTimeout || len(w.statements[1].Arguments) != 0 || len(w.statements[n-1].Arguments) != 0 {
		return malformed()
	}
	w.texts = texts
	return nil
}

// At is the batch index of the first item that carried metadata, where the sender's own batch
// hook goes: the opening clock's, or a lift span's save.
func (p *BatchPlan) At() int { return p.at }

// ArmClock arms the registry's write clock for a timed part on the connection that sends it, and
// does nothing for a batch without one. The sender calls it from its pgx batch hook, after pgx
// has deallocated invalidated statements and before it prepares or sends any.
func (p *BatchPlan) ArmClock(conn *pgx.Conn) {
	if p.clock != nil {
		p.clock.arm(conn)
	}
}

// CheckStatements calls check with the text and caller arguments of every statement of every
// lift span, those a later part of a write batch sends included, since the sender prepares them
// all with this batch, and answers check's first error.
func (p *BatchPlan) CheckStatements(check func(sql string, args []any) error) error {
	for _, w := range p.waits {
		for i, sql := range w.texts {
			var args []any
			if i > 0 {
				args = w.statements[i].Arguments
			}
			if err := check(sql, args); err != nil {
				return err
			}
		}
	}
	return nil
}

// Waits is the number of lift spans whose save this batch sends.
func (p *BatchPlan) Waits() int { return len(p.waits) }

// ColdStatements answers the distinct texts of lift span wait that conn has not prepared, and
// none in the query exec modes that prepare nothing apart. It sends nothing.
func (p *BatchPlan) ColdStatements(ctx context.Context, conn *pgx.Conn, wait int) []string {
	if !preparesApart(conn) {
		return nil
	}
	ended := endedChild(ctx)
	var cold []string
	for _, sql := range p.waits[wait].texts {
		cold = appendUnprepared(ended, conn, cold, sql)
	}
	return cold
}

// Prepared records that the sender prepared sql on conn under a lift, so that RefreshLiftedPrepares
// closes a connection on which that prepared statement's result type went stale.
func (p *BatchPlan) Prepared(conn *pgx.Conn, sql string) { liftedTexts(conn.PgConn())[sql] = true }
