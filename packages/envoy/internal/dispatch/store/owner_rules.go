package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// OwnerRule identifies a narrow operation whose invariants require rows hidden from its caller.
type OwnerRule string

// OwnerReadsAccess resolves authoritative grants without relying on the caller's content visibility.
const OwnerReadsAccess OwnerRule = "resolve what a caller sees"

// ErrOwnerRuleNotDeclared refuses an owner operation not declared by its route.
var ErrOwnerRuleNotDeclared = errors.New("store: the route does not declare this owner rule")

type ownerRulesKey struct{}
type declaredRules struct {
	route string
	rules []OwnerRule
}

// WithOwnerRules declares the narrow owner operations allowed on a route.
// Contexts with no declaration are system work and permit every rule.
func WithOwnerRules(ctx context.Context, route string, rules []OwnerRule) context.Context {
	return context.WithValue(ctx, ownerRulesKey{}, &declaredRules{route: route, rules: rules})
}

var undeclaredRuleObserver func(ctx context.Context, route string, rule OwnerRule)

// ObserveUndeclaredRulesForTest has observe hear each refusal of a rule that a route does not declare. A
// test binary sets it before its tests run.
func ObserveUndeclaredRulesForTest(observe func(ctx context.Context, route string, rule OwnerRule)) {
	undeclaredRuleObserver = observe
}

func checkOwnerRule(ctx context.Context, rule OwnerRule) error {
	declared, _ := ctx.Value(ownerRulesKey{}).(*declaredRules)
	if declared == nil || slices.Contains(declared.rules, rule) {
		return nil
	}
	if undeclaredRuleObserver != nil {
		undeclaredRuleObserver(ctx, declared.route, rule)
	}
	return fmt.Errorf("%s: owner rule %q: %w", declared.route, rule, ErrOwnerRuleNotDeclared)
}

func requireStatementRules(ctx context.Context, sql string) error {
	if strings.Contains(sql, "dispatch_issue_inherited_values(") {
		if err := checkOwnerRule(ctx, OwnerReadsIssueInheritance); err != nil {
			return err
		}
	}
	if strings.Contains(sql, "dispatch_issue_has_unmet_blocker(") {
		return checkOwnerRule(ctx, OwnerReadsIssueEligibility)
	}
	return nil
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
	switchBackSQL    = `select ` + requestRoleSQL
)

// AsOwner runs a declared operation on the same transaction and restores RequestRole before returning.
// Failed restoration rolls back the transaction; nested owner operations and system transactions do not switch roles.
func AsOwner(ctx context.Context, tx pgx.Tx, rule OwnerRule, fn func(pgx.Tx) error) error {
	if err := checkOwnerRule(ctx, rule); err != nil {
		return err
	}
	role := txRoleOf(tx)
	if role == nil {
		return fn(tx)
	}
	if role.asOwner {
		around := role.owner
		role.owner = rule
		defer func() { role.owner = around }()
		return fn(tx)
	}
	if _, err := tx.Exec(ctx, switchToOwnerSQL); err != nil {
		rollbackBounded(ctx, tx)
		return fmt.Errorf("run as the owner for the rule %q: %w", rule, err)
	}
	role.asOwner, role.owner = true, rule
	defer func() {
		if role.asOwner {
			role.asOwner = false
			rollbackBounded(ctx, tx)
		}
	}()
	failed := fn(tx)
	role.asOwner = false
	if _, err := tx.Exec(ctx, switchBackSQL); err != nil {
		rollbackBounded(ctx, tx)
		return errors.Join(failed, fmt.Errorf("give the transaction back to %s after the rule %q: %w", RequestRole, rule, err))
	}
	return failed
}

type txRole struct {
	asOwner bool
	owner   OwnerRule
}
type requestTx struct {
	pgx.Tx
	role          *txRole
	viewerContext context.Context
}

func (t *requestTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if err := requireStatementRules(ctx, sql); err != nil {
		return nil, err
	}
	return t.Tx.Query(ctx, sql, args...)
}

func (t *requestTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if err := requireStatementRules(ctx, sql); err != nil {
		return errRow{err: err}
	}
	return t.Tx.QueryRow(ctx, sql, args...)
}

func (t *requestTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if err := requireStatementRules(ctx, sql); err != nil {
		return pgconn.CommandTag{}, err
	}
	return t.Tx.Exec(ctx, sql, args...)
}

func (t *requestTx) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	if err := requireBatchRules(ctx, batch); err != nil {
		return errBatchResults{err: err}
	}
	return t.Tx.SendBatch(ctx, batch)
}

func (t *requestTx) Begin(ctx context.Context) (pgx.Tx, error) {
	savepoint, err := t.Tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return &requestTx{Tx: savepoint, role: t.role, viewerContext: t.viewerContext}, nil
}

// WrappedTx is a transaction that a Decorator wrapped. The store looks through it for the reader and the
// role of a request's transaction. A caller sends its statements through the wrapper, never past it.
type WrappedTx interface {
	pgx.Tx
	Unwrapped() pgx.Tx
}

func unwrapped(tx pgx.Tx) pgx.Tx {
	for {
		switch wrapped := tx.(type) {
		case WrappedTx:
			tx = wrapped.Unwrapped()
		case *trackedTx:
			tx = wrapped.Tx
		default:
			return tx
		}
	}
}

// TransactionContext returns the context returned by this transaction's viewer source, and nil when no source ran.
func TransactionContext(tx pgx.Tx) context.Context {
	if request, ok := unwrapped(tx).(*requestTx); ok {
		return request.viewerContext
	}
	return nil
}

func txRoleOf(tx pgx.Tx) *txRole {
	request, ok := unwrapped(tx).(*requestTx)
	if !ok {
		return nil
	}
	return request.role
}

func requestRoleOf(tx pgx.Tx) *txRole {
	role := txRoleOf(tx)
	if role == nil || role.asOwner {
		return nil
	}
	return role
}

// OwnerReadProvider preserves a Queryer decorator's accounting and bounds during an owner-authorized read.
type OwnerReadProvider interface {
	WithOwnerReads(context.Context, OwnerRule, func(Queryer) error) error
}

// AsOwnerIn provides owner-authorized reads on a pool or in the supplied transaction's snapshot.
func AsOwnerIn(ctx context.Context, q Queryer, rule OwnerRule, fn func(Queryer) error) error {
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

type ownerReads struct{ tx pgx.Tx }

func (o ownerReads) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if !queues(args) {
		return nil, errors.New("store: a read as the owner in a transaction takes no execution mode or result format")
	}
	batch := &pgx.Batch{}
	batch.Queue(sql, args...)
	results := o.SendBatch(ctx, batch)
	finish := func(failed error) error {
		err := results.Close()
		if failed != nil && err == nil {
			rollbackBounded(ctx, o.tx)
		}
		return errors.Join(failed, err)
	}
	rows, err := results.Query()
	if err != nil {
		return nil, finish(err)
	}
	return &viewedRows{Rows: rows, end: finish}, nil
}

func (o ownerReads) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	owned := &pgx.Batch{}
	owned.Queue(switchToOwnerSQL)
	owned.QueuedQueries = append(owned.QueuedQueries, batch.QueuedQueries...)
	owned.Queue(switchBackSQL)
	sent := o.tx.SendBatch(ctx, owned)
	results := ownerResults{BatchResults: sent, end: func() error {
		err := sent.Close()
		if err != nil {
			rollbackBounded(ctx, o.tx)
		}
		return err
	}}
	if _, err := results.Exec(); err != nil {
		return errBatchResults{err: errors.Join(err, results.Close())}
	}
	return results
}

type ownerResults struct {
	pgx.BatchResults
	end func() error
}

func (r ownerResults) Close() error { return r.end() }

func (o ownerReads) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	rows, err := o.Query(ctx, sql, args...)
	if err != nil {
		return errRow{err: err}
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
func (o ownerStatements) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	return o.pool.SendBatch(context.WithValue(ctx, ownerStatementKey{}, true), batch)
}
func (o ownerStatements) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if err := o.pool.guard(ctx); err != nil {
		return errRow{err: err}
	}
	return o.pool.conn.QueryRow(context.WithValue(ctx, ownerStatementKey{}, true), sql, args...)
}

type ownerSwitches struct{ to, back int }

// QueueAsOwner confines a write phase's derived effects to a declared owner operation.
// It returns no protected row to the request's caller.
func QueueAsOwner(b *WriteBatch, rule OwnerRule, queue func(*WriteBatch)) {
	b.ownerRules = append(b.ownerRules, rule)
	b.queueAsOwner(rule, queue)
}

// QueueAsOwnerWithin is QueueAsOwner for effects that the operations named by outer have as a part of theirs: inside
// one of those, which its route has declared, rule needs no declaration of its own. Any other operation around it
// gives it none.
func QueueAsOwnerWithin(b *WriteBatch, rule OwnerRule, outer []OwnerRule, queue func(*WriteBatch)) {
	switch {
	case !b.asOwner:
		b.nestedRules = append(b.nestedRules, nestedRule{rule: rule, outer: outer})
	case b.owner != rule && !slices.Contains(outer, b.owner):
		b.ownerRules = append(b.ownerRules, rule)
	}
	b.queueAsOwner(rule, queue)
}

type nestedRule struct {
	rule  OwnerRule
	outer []OwnerRule
}

func (n nestedRule) check(ctx context.Context, tx pgx.Tx) error {
	role := txRoleOf(tx)
	if role == nil || role.asOwner && (role.owner == n.rule || slices.Contains(n.outer, role.owner)) {
		return nil
	}
	return checkOwnerRule(ctx, n.rule)
}

func (b *WriteBatch) queueAsOwner(rule OwnerRule, queue func(*WriteBatch)) {
	around := b.owner
	b.owner = rule
	defer func() { b.owner = around }()
	if b.asOwner {
		queue(b)
		return
	}
	switches := ownerSwitches{to: b.batch.Len()}
	b.Queue("run as the owner", switchToOwnerSQL)
	b.asOwner = true
	queue(b)
	b.asOwner = false
	switches.back = b.batch.Len()
	b.Queue("give the transaction back to "+RequestRole, switchBackSQL)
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
