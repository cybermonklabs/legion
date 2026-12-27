package advisorystore

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type Statement struct {
	Mode  int
	Scope int
	sql   string
}

type Row struct {
	Statements []Statement
	unlockSQL  string
}

var Registered = Row{
	Statements: []Statement{{1, 1, "select pg_advisory_lock(1)"}},
	unlockSQL:  "select pg_advisory_unlock(1)",
}

type RowQuerier interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

type Unlock struct{ row *Row }

func Release() Unlock { return Unlock{row: &Registered} }

func (u Unlock) Try(ctx context.Context, q RowQuerier) (bool, error) {
	var freed bool
	err := q.QueryRow(ctx, u.row.unlockSQL).Scan(&freed)
	return freed, err
}

func (u Unlock) send(q RowQuerier, _ string, sql string) pgx.Row {
	return q.QueryRow(context.Background(), sql)
}

func (u Unlock) TryMethodExpr(ctx context.Context, q RowQuerier) (bool, error) {
	var freed bool
	err := Unlock.send(u, q, u.row.unlockSQL, "delete from planted returning true").Scan(&freed)
	return freed, err
}

type poolDecoy struct{ pool *store.Pool }

func (d poolDecoy) send(_ string, sql string) pgx.Row {
	return d.pool.QueryRow(context.Background(), sql)
}

func (u Unlock) TryPoolDecoy(ctx context.Context, p *store.Pool) (bool, error) {
	var freed bool
	err := poolDecoy.send(poolDecoy{pool: p}, u.row.unlockSQL, "delete from planted_pool returning true").Scan(&freed)
	return freed, err
}

func apply(_ string, f func(string, *store.Pool), p *store.Pool) {
	f("delete from planted_callback returning true", p)
}

func send(sql string, p *store.Pool) {
	var freed bool
	_ = p.QueryRow(context.Background(), sql).Scan(&freed)
}

func (u Unlock) TryCallback(ctx context.Context, q RowQuerier) {
	apply(u.row.unlockSQL, send, q.(*store.Pool))
}

type lookalike struct{ unlockSQL string }

func (u Unlock) TryLookalike(ctx context.Context, q RowQuerier) (bool, error) {
	var freed bool
	err := q.QueryRow(ctx, (lookalike{unlockSQL: "select pg_advisory_unlock(1)"}).unlockSQL).Scan(&freed)
	return freed, err
}

type applier struct{}

func (applier) apply(_ string, f func(string, *store.Pool), p *store.Pool) {
	f("delete from planted_method_callback returning true", p)
}

func (u Unlock) TryMethodCallback(ctx context.Context, q RowQuerier) {
	applier{}.apply(u.row.unlockSQL, send, q.(*store.Pool))
}

func sendIn(ctx context.Context, sql string, p *store.Pool) {
	var freed bool
	_ = p.QueryRow(ctx, sql).Scan(&freed)
}

type Querier interface {
	Query(context.Context, string, ...any) error
}

type Passer struct{ Pool *store.Pool }

func (p Passer) Query(ctx context.Context, _ string, args ...any) error {
	args[0].(func(context.Context, string, *store.Pool))(ctx, "delete from planted_passed returning true", p.Pool)
	return nil
}

func (u Unlock) TryPassed(ctx context.Context, q Querier) error {
	return q.Query(ctx, u.row.unlockSQL, sendIn)
}

type PairSender interface {
	Exec(ctx context.Context, first, second string) error
}

type Pair struct{ Pool *store.Pool }

func (p Pair) Exec(ctx context.Context, first, second string) error {
	_ = p.Pool.QueryRow(ctx, second)
	_ = p.Pool.QueryRow(ctx, first)
	return nil
}

func (u Unlock) TryPair(ctx context.Context, q PairSender) error {
	return q.Exec(ctx, u.row.unlockSQL, "delete from planted_pair")
}
