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

// OwnerJudgesGraphWrites has the server decide about a write of the graph by every row that the write stands on: whether the
// state, the author, the project and the visibility held for a node allow it, whether the node's parent, links and place, the
// nodes around it and the kinds of lenses do, which revision a node has, and what the write's event says of the node before and
// after it. An answer gives the revision of a node that the caller reads, which is the same for every reader. Whether a node that
// the caller names exists is read as the caller reads, but for a kind of lens, and no refusal names a node that only this rule
// read.
const OwnerJudgesGraphWrites ownerrule.Rule = "judge a write of the graph by every row that it stands on"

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

// AsOwner runs a declared operation on the same transaction and gives back the role that the transaction got at its start.
// It does not ask the database for the role again, since a second answer could differ from the first.
// Failed restoration rolls back tx, and the whole transaction where that fails, as it does once fn ended the savepoint that
// tx is. Nested owner operations and system transactions do not switch roles.
// It refuses an fn that leaves a savepoint of tx.Begin open: a later rollback to it would bring the owner's role back.
// Where the role is lost after every statement of fn held, AsOwner answers that and gives what fn answered as text alone,
// since a caller that matched a refusal of fn would take it for the outcome of work that is rolled back.
func AsOwner(ctx context.Context, tx pgx.Tx, rule ownerrule.Rule, fn func(pgx.Tx) error) error {
	if err := checkOwnerRule(ctx, rule); err != nil {
		return err
	}
	role := requestRoleOf(tx)
	if role == nil {
		return fn(tx)
	}
	if _, err := tx.Exec(ctx, switchToOwnerSQL); err != nil {
		RollbackDetached(ctx, tx)
		return fmt.Errorf("run as the owner for the rule %q: %w", rule, err)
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
	lost := func(err error) error {
		giveUp()
		if held && failed != nil {
			return fmt.Errorf("%w, after the operation answered: %v", err, failed)
		}
		return errors.Join(failed, err)
	}
	if !level.isWithin(state.active) {
		return lost(fmt.Errorf("the operation of the rule %q left a savepoint open", rule))
	}
	if _, err := tx.Exec(ctx, switchBackSQL); err != nil {
		return lost(fmt.Errorf("give the transaction its role back after the rule %q: %w", rule, err))
	}
	return failed
}

type txRole struct{ asOwner bool }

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

// SendsAsRequest is RunsAsRequest for a pool too: whether q sends a request's statements in a database role of requests. Such a pool sends
// the server's own work as the tables' owner, which this does not tell apart.
func SendsAsRequest(q Queryer) bool {
	switch q := q.(type) {
	case pgx.Tx:
		return RunsAsRequest(q)
	case *Pool:
		return q.request != nil && q.request.form == asRequestRole
	}
	return false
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
// caller sends on tx with other reads, so the change of role costs no round trip. A read that fails aborts tx, and
// the rollback gives the role back.
func QueueReadAsOwner(ctx context.Context, tx pgx.Tx, b *pgx.Batch, rule ownerrule.Rule, queue func(b *pgx.Batch)) error {
	if err := checkOwnerRule(ctx, rule); err != nil {
		return err
	}
	if requestRoleOf(tx) == nil {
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
