package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
)

// OwnerReadsAccess resolves authoritative grants without relying on the caller's content visibility.
const OwnerReadsAccess ownerrule.Rule = "resolve what a caller sees"

// ErrOwnerRuleNotDeclared refuses an owner operation not declared by its route.
var ErrOwnerRuleNotDeclared = errors.New("store: the route does not declare this owner rule")

type ownerRulesKey struct{}
type declaredRules struct {
	route string
	rules []ownerrule.Rule
}

// WithOwnerRules declares the narrow owner operations allowed on a route.
// Contexts with no declaration are system work and permit every rule.
func WithOwnerRules(ctx context.Context, route string, rules []ownerrule.Rule) context.Context {
	return context.WithValue(ctx, ownerRulesKey{}, &declaredRules{route: route, rules: rules})
}

func checkOwnerRule(ctx context.Context, rule ownerrule.Rule) error {
	declared, _ := ctx.Value(ownerRulesKey{}).(*declaredRules)
	if declared == nil || slices.Contains(declared.rules, rule) {
		return nil
	}
	afterUndeclaredRule(ctx, declared.route, rule)
	return fmt.Errorf("%s: owner rule %q: %w", declared.route, rule, ErrOwnerRuleNotDeclared)
}

func requireStatementRules(ctx context.Context, sql string) error {
	if !strings.Contains(sql, "dispatch_issue_inherited_values(") {
		return nil
	}
	return checkOwnerRule(ctx, OwnerReadsIssueInheritance)
}

func requireBatchRules(ctx context.Context, batch *pgx.Batch) error {
	for _, queued := range batch.QueuedQueries {
		if err := requireStatementRules(ctx, queued.SQL); err != nil {
			return err
		}
	}
	return nil
}

const (
	switchToOwnerSQL = `select set_config('role', 'none', true)`
	switchBackSQL    = `select ` + keptRoleSQL
	lockAsOwnerSQL   = `set local role none`
)

// BeginLocked opens a transaction as BeginSet does, with lock, one LOCK statement, behind settings in the message of
// the begin, where the tables' owner takes it under rule. On a request pool it comes before the statement that gives the
// transaction its reader and its role, which takes the snapshot of a repeatable-read transaction. So such a transaction
// reads nothing older than its lock, on a request pool as on the system pool.
func (p *Pool) BeginLocked(ctx context.Context, options pgx.TxOptions, settings string, rule ownerrule.Rule, lock string) (pgx.Tx, error) {
	if err := checkOwnerRule(ctx, rule); err != nil {
		return nil, err
	}
	if statementClasses.of(lock).class != Lock || strings.Contains(lock, ";") {
		return nil, fmt.Errorf("store: BeginLocked takes one LOCK statement, not %q", lock)
	}
	if err := p.guard(ctx); err != nil {
		return nil, err
	}
	if settings != "" {
		settings += "; "
	}
	return p.conn.BeginTx(ctx, BeginOptions{TxOptions: options, Settings: settings + lockAsOwnerSQL + "; " + lock})
}

// AsOwner runs a declared operation on the same transaction as the tables' owner, and each statement after it in the role that
// the transaction got at its start. It does not ask the database for that role again, since a second answer could differ from
// the first. It sends nothing of its own: the switches travel with the next statements of the transaction, or with its COMMIT
// (txRole). One that fails fails that statement, which does not run. Nested owner operations and system transactions do not
// switch roles.
// An fn that leaves tx failed, or a savepoint or a result open, rolls tx back, and the whole transaction where that fails, as
// it does once fn ended the savepoint that tx is. Where every statement of fn held, AsOwner gives what fn answered as text
// alone, since a caller that matched a refusal of fn would take it for the outcome of work that is rolled back.
func AsOwner(ctx context.Context, tx pgx.Tx, rule ownerrule.Rule, fn func(pgx.Tx) error) error {
	if err := checkOwnerRule(ctx, rule); err != nil {
		return err
	}
	role := requestRoleOf(tx)
	if role == nil {
		return fn(tx)
	}
	state := stateOf(tx)
	level := state.active
	giveUp := func() {
		if err := RollbackDetached(ctx, tx); err != nil {
			RollbackDetached(ctx, &state.root)
		}
	}
	role.asOwner = true
	defer func() {
		if role.asOwner {
			role.asOwner = false
			giveUp()
		}
	}()
	failed := fn(tx)
	role.asOwner = false
	held := TxStatus(tx) == 'T' && !ConnClosed(tx)
	left := ""
	switch {
	case !held:
		left = "left the transaction failed or ended"
	case state.active != level && level.closed:
		left = "ended the savepoint that it began in"
	case state.active != level:
		left = "left a savepoint open"
	case pgxConnOf(tx).PgConn().IsBusy():
		left = "left a result open"
	default:
		return failed
	}
	giveUp()
	lost := fmt.Errorf("give the transaction its role back after the rule %q: the operation %s", rule, left)
	if held && failed != nil {
		return fmt.Errorf("%w, after the operation answered: %v", lost, failed)
	}
	return errors.Join(failed, lost)
}

// WrappedTx is a transaction that a Decorator wrapped. The store looks through it for the reader and the
// role of a request's transaction. A caller sends its statements through the wrapper, never past it.
type WrappedTx interface {
	pgx.Tx
	Unwrapped() pgx.Tx
}

func unwrapped(tx pgx.Tx) pgx.Tx {
	for {
		wrapped, ok := tx.(WrappedTx)
		if !ok {
			return tx
		}
		tx = wrapped.Unwrapped()
	}
}

func stateOf(tx pgx.Tx) *transactionState {
	if classed, ok := unwrapped(tx).(*classedTx); ok && classed.state != nil {
		return classed.state
	}
	return &transactionState{}
}

func requestRoleOf(tx pgx.Tx) *txRole {
	role := stateOf(tx).role
	if role == nil || role.asOwner {
		return nil
	}
	return role
}

// RunsAsRequest reports whether the statements of tx run in a database role of requests, and not as the tables' owner. It is false for no
// transaction.
func RunsAsRequest(tx pgx.Tx) bool { return requestRoleOf(tx) != nil }

// MayRunAsRequest reports whether a statement that ctx sends on q may run in a database role of requests, whose reader the
// row policies can hide rows from. In doubt it says yes.
func MayRunAsRequest(ctx context.Context, q Queryer) bool {
	switch q := q.(type) {
	case nil, ownerReads, ownerStatements:
		return false
	case pgx.Tx:
		return RunsAsRequest(q)
	case *Pool:
		carried, _ := ctx.Value(scopeKey{}).(*scope)
		return q.IsRequest() && (carried == nil || !carried.system)
	}
	return true
}

// OwnerReadProvider preserves a Queryer decorator's accounting and bounds during an owner-authorized read.
type OwnerReadProvider interface {
	WithOwnerReads(context.Context, ownerrule.Rule, func(Queryer) error) error
}

// AsOwnerIn provides owner-authorized reads on a pool or in the supplied transaction's snapshot.
func AsOwnerIn(ctx context.Context, q Queryer, rule ownerrule.Rule, fn func(Queryer) error) error {
	if err := checkOwnerRule(ctx, rule); err != nil {
		return err
	}
	switch q := q.(type) {
	case OwnerReadProvider:
		return q.WithOwnerReads(ctx, rule, fn)
	case pgx.Tx:
		if requestRoleOf(q) == nil {
			return fn(q)
		}
		return fn(ownerReads{tx: q})
	case *Pool:
		if !q.IsRequest() {
			return fn(q)
		}
		return fn(ownerStatements{pool: q})
	case ownerReads, ownerStatements:
		return fn(q)
	}
	return fmt.Errorf("run as the owner for the rule %q: %T is neither a pool nor a transaction", rule, q)
}

// QueueReadAsOwner queues the reads that queue puts on b to run as the tables' owner, where b is a batch that its
// caller sends on q with other reads, so the change of role costs no round trip. A read that fails aborts the
// transaction of the batch, and the rollback gives the role back.
func QueueReadAsOwner(ctx context.Context, q Queryer, b *pgx.Batch, rule ownerrule.Rule, queue func(b *pgx.Batch)) error {
	if err := checkOwnerRule(ctx, rule); err != nil {
		return err
	}
	if !MayRunAsRequest(ctx, q) {
		queue(b)
		return nil
	}
	b.Queue(switchToOwnerSQL)
	queue(b)
	b.Queue(switchBackSQL)
	return nil
}

type ownerReads struct{ tx pgx.Tx }

func (o ownerReads) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if !queues(args) {
		return nil, errors.New("store: a read as the owner in a transaction takes no execution mode or result format")
	}
	batch := &pgx.Batch{}
	batch.Queue(switchToOwnerSQL)
	batch.Queue(sql, args...)
	batch.Queue(switchBackSQL)
	results := o.tx.SendBatch(ctx, batch)
	finish := func(failed error) error {
		err := results.Close()
		if failed != nil || err != nil {
			RollbackDetached(ctx, o.tx)
		}
		return errors.Join(failed, err)
	}
	if _, err := results.Exec(); err != nil {
		return nil, finish(err)
	}
	rows, err := results.Query()
	if err != nil {
		return nil, finish(err)
	}
	return &viewedRows{Rows: rows, end: finish}, nil
}
func (o ownerReads) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	rows, err := o.Query(ctx, sql, args...)
	if err != nil {
		return pgx.FailedBatchResults(&pgx.Batch{}, err).QueryRow()
	}
	return batchRow{rows: rows}
}

type ownerStatements struct{ pool *Pool }

func (o ownerStatements) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if err := o.pool.guard(ctx); err != nil {
		return nil, err
	}
	return o.pool.query(context.WithValue(ctx, ownerStatementKey{}, true), sql, args)
}
func (o ownerStatements) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if err := o.pool.guard(ctx); err != nil {
		return pgx.FailedBatchResults(&pgx.Batch{}, err).QueryRow()
	}
	return o.pool.queryRow(context.WithValue(ctx, ownerStatementKey{}, true), sql, args)
}

type ownerSwitches struct{ to, back int }

// QueueAsOwner confines a write phase's derived effects to a declared owner operation.
// It returns no protected row to the request's caller.
func QueueAsOwner(b *WriteBatch, rule ownerrule.Rule, queue func(*WriteBatch)) {
	b.ownerRules = append(b.ownerRules, rule)
	queueAsOwner(b, queue)
}

func queueAsOwner(b *WriteBatch, queue func(*WriteBatch)) {
	if b.asOwner {
		queue(b)
		return
	}
	switches := ownerSwitches{to: b.batch.Len()}
	b.Queue("run as the owner", switchToOwnerSQL)
	b.asOwner = true
	queue(b)
	b.asOwner = false
	if b.batch.Len() == switches.to+1 {
		b.batch.QueuedQueries[switches.to] = nil
		b.batch.QueuedQueries = b.batch.QueuedQueries[:switches.to]
		b.builds = b.builds[:switches.to]
		return
	}
	switches.back = b.batch.Len()
	b.Queue("give the transaction its role back", switchBackSQL)
	b.switches = append(b.switches, switches)
}

func withoutSwitches(queued []*pgx.QueuedQuery, builds []func() ([]any, error), switches []ownerSwitches) ([]*pgx.QueuedQuery, []func() ([]any, error)) {
	kept, keptBuilds := queued[:0], builds[:0]
	for index, query := range queued {
		if slices.ContainsFunc(switches, func(s ownerSwitches) bool { return index == s.to || index == s.back }) {
			continue
		}
		kept, keptBuilds = append(kept, query), append(keptBuilds, builds[index])
	}
	return kept, keptBuilds
}

func leftAsOwner(switches []ownerSwitches, sent int) bool {
	return slices.ContainsFunc(switches, func(s ownerSwitches) bool { return s.to < sent && s.back >= sent })
}
