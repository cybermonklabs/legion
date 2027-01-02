package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

// txRole is who the statements of a request's transaction run as. The next one has to run as the tables' owner in a step of
// AsOwner (asOwner), and where the part of a write batch that was sent last ended within an owner section (inSection).
// current is who the connection works as. Where the two differ, the switch travels in front of that next statement, in its message, or in
// one of its own where the lock registry knows the statement by its place. So a transaction sends each statement through exec,
// query, sendBatch or sendCommit, or after switchRole.
type txRole struct {
	asOwner   bool
	inSection bool
	current   connRole
}

type connRole int

const (
	roleOfRequest connRole = iota
	roleOfOwner
	roleUnknown
)

func (r *txRole) wanted() connRole {
	if r.asOwner || r.inSection {
		return roleOfOwner
	}
	return roleOfRequest
}

func (r *txRole) due() string {
	switch {
	case r == nil || r.current == r.wanted():
		return ""
	case r.wanted() == roleOfOwner:
		return switchToOwnerSQL
	}
	return switchBackSQL
}

func lastSwitch(queued []*pgx.QueuedQuery) (to connRole, found bool) {
	for _, query := range slices.Backward(queued) {
		switch query.SQL {
		case switchToOwnerSQL:
			return roleOfOwner, true
		case switchBackSQL:
			return roleOfRequest, true
		}
	}
	return roleUnknown, false
}

// roleSwitchFailed is the failure of the switch due, or of a statement behind it that could not be prepared or encoded, which
// it answers as it is. Of a refused switch it keeps the text alone: a caller that matched the code would take it for the
// answer to its own statement, which did not run.
func roleSwitchFailed(due string, err error) error {
	var unsent pgx.ErrPreprocessingBatch
	if errors.As(err, &unsent) && unsent.SQL() != due {
		return err
	}
	const what = "store: switch the role of a request's transaction"
	if state := ReadSQLState(err); state.PgError() != nil && !state.OperatorIntervention() {
		return fmt.Errorf("%s: %v", what, err)
	}
	return fmt.Errorf("%s: %w", what, err)
}

// switchRole sends the switch that is due in a message of its own, for a statement that no switch can travel with.
func (t *classedTx) switchRole(ctx context.Context) error {
	role := t.state.role
	due := role.due()
	if due == "" {
		return nil
	}
	role.current = roleUnknown
	if _, err := t.inner.Exec(ctx, due); err != nil {
		return roleSwitchFailed(due, err)
	}
	role.current = role.wanted()
	return nil
}

// roleResults notes who the connection works as once every statement of a batch with a switch in it has run. Where one did
// not, nobody knows, and the next statement brings its switch again.
type roleResults struct {
	pgx.BatchResults
	role  *txRole
	after connRole
	ended bool
}

func (r *roleResults) Close() error {
	err := r.BatchResults.Close()
	if !r.ended && err == nil {
		r.role.current = r.after
	}
	r.ended = true
	return err
}

// passSection notes whether a part of a write batch ends within an owner section. A part without a switch ends where it began.
func (r *txRole) passSection(part *pgx.Batch) {
	if r == nil {
		return
	}
	if last, switches := lastSwitch(part.QueuedQueries); switches {
		r.inSection = last == roleOfOwner
	}
}

// followRole has the results of batch keep the transaction's role, where batch has a switch in it.
func (t *classedTx) followRole(batch *pgx.Batch, results pgx.BatchResults) pgx.BatchResults {
	role := t.state.role
	if role == nil {
		return results
	}
	after, switches := lastSwitch(batch.QueuedQueries)
	if !switches {
		return results
	}
	role.current = roleUnknown
	return &roleResults{BatchResults: results, role: role, after: after}
}

func (t *classedTx) sendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	if advisorystore.HasTakes(ctx) {
		if err := t.switchRole(ctx); err != nil {
			return pgx.FailedBatchResults(&pgx.Batch{}, err)
		}
	}
	due := t.state.role.due()
	t.state.role.passSection(batch)
	if due == "" {
		return t.followRole(batch, t.inner.SendBatch(ctx, batch))
	}
	behind := &pgx.Batch{QueuedQueries: slices.Concat([]*pgx.QueuedQuery{{SQL: due}}, batch.QueuedQueries)}
	results := t.followRole(behind, t.inner.SendBatch(ctx, behind))
	if _, err := results.Exec(); err != nil {
		_ = results.Close()
		return pgx.FailedBatchResults(&pgx.Batch{}, roleSwitchFailed(due, err))
	}
	return results
}

// behindSwitch sends a statement behind the switch that is due. It answers nil where the caller has to send the statement by
// itself: no switch is due, or the statement cannot be a batch's, because of its options, its several commands or the lock that
// it takes.
func (t *classedTx) behindSwitch(ctx context.Context, sql string, args []any) (pgx.BatchResults, error) {
	if t.state.role.due() == "" {
		return nil, nil
	}
	if !queues(args) || strings.Contains(sql, ";") || advisorystore.HasTakes(ctx) {
		return nil, t.switchRole(ctx)
	}
	return t.sendBatch(ctx, &pgx.Batch{QueuedQueries: []*pgx.QueuedQuery{{SQL: sql, Arguments: args}}}), nil
}

func (t *classedTx) exec(ctx context.Context, sql string, args []any) (pgconn.CommandTag, error) {
	results, err := t.behindSwitch(ctx, sql, args)
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	if results == nil {
		return t.inner.Exec(ctx, sql, args...)
	}
	tag, err := results.Exec()
	if ended := results.Close(); err == nil {
		err = ended
	}
	return tag, err
}

func (t *classedTx) query(ctx context.Context, sql string, args []any) (pgx.Rows, error) {
	results, err := t.behindSwitch(ctx, sql, args)
	if err != nil {
		return failedRows(err), err
	}
	if results == nil {
		return t.inner.Query(ctx, sql, args...)
	}
	end := func(failed error) error {
		if ended := results.Close(); failed == nil {
			return ended
		}
		return failed
	}
	rows, err := results.Query()
	if err != nil {
		return rows, end(err)
	}
	return &viewedRows{Rows: rows, end: end}, nil
}

func (t *classedTx) queryRow(ctx context.Context, sql string, args []any) pgx.Row {
	if t.state.role.due() == "" {
		return t.inner.QueryRow(ctx, sql, args...)
	}
	rows, err := t.query(ctx, sql, args)
	if err != nil {
		return pgx.FailedBatchResults(&pgx.Batch{}, err).QueryRow()
	}
	return batchRow{rows: rows}
}

// sendCommit brings the switch that is due with the COMMIT, since deferred constraints and triggers run as the role of the
// COMMIT. The two are one text, because noteCommitStored reads the answer to a COMMIT from a query and not from a batch.
// PostgreSQL runs no COMMIT behind a switch that failed.
func (s *transactionState) sendCommit(ctx context.Context) error {
	inner, conn, due := s.root.inner, s.root.inner.Conn(), s.role.due()
	if due == "" || conn.PgConn().TxStatus() != 'T' {
		return inner.Commit(ctx)
	}
	_, err := inner.Exec(ctx, due+"; commit")
	if err == nil {
		return nil
	}
	switch conn.PgConn().TxStatus() {
	case 'I':
		return err
	case 'E':
		_ = RollbackDetached(ctx, inner)
		return &CommitNotSentError{Err: roleSwitchFailed(due, err)}
	}
	_ = conn.Close(ctx)
	return err
}

// rolledBack notes that the connection works again as it did when the savepoint t began.
func (t *classedTx) rolledBack(err error) {
	role := t.state.role
	if role == nil {
		return
	}
	role.current, role.inSection = t.began, false
	if err != nil {
		role.current = roleUnknown
	}
}
