package store

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// errRecorded is what recordingConn answers each call with: the call reached the decorator, and
// nothing went on to a database.
var errRecorded = errors.New("recorded by the inventory's decorator")

// recordingConn is a decorator that records the name of each Conn method a Pool calls and answers
// it without passing it on, so the inventory below needs no database.
type recordingConn struct {
	calls *[]string
}

func (c recordingConn) record(method string) { *c.calls = append(*c.calls, method) }

func (c recordingConn) Query(context.Context, string, ...any) (pgx.Rows, error) {
	c.record("Query")
	return nil, errRecorded
}

func (c recordingConn) QueryRow(context.Context, string, ...any) pgx.Row {
	c.record("QueryRow")
	return errRow{err: errRecorded}
}

func (c recordingConn) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	c.record("Exec")
	return pgconn.CommandTag{}, errRecorded
}

func (c recordingConn) SendBatch(context.Context, *pgx.Batch) pgx.BatchResults {
	c.record("SendBatch")
	return errBatchResults{err: errRecorded}
}

func (c recordingConn) Begin(context.Context) (pgx.Tx, error) {
	c.record("Begin")
	return nil, errRecorded
}

func (c recordingConn) BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error) {
	c.record("BeginTx")
	return nil, errRecorded
}

func (c recordingConn) BeginRead(context.Context) (pgx.Tx, error) {
	c.record("BeginRead")
	return nil, errRecorded
}

func (c recordingConn) Acquire(context.Context) (*pgxpool.Conn, error) {
	c.record("Acquire")
	return nil, errRecorded
}

func (c recordingConn) AcquireFunc(context.Context, func(*pgxpool.Conn) error) error {
	c.record("AcquireFunc")
	return errRecorded
}

func (c recordingConn) AcquireAllIdle(context.Context) []*pgxpool.Conn {
	c.record("AcquireAllIdle")
	return nil
}

func (c recordingConn) CopyFrom(context.Context, pgx.Identifier, []string, pgx.CopyFromSource) (int64, error) {
	c.record("CopyFrom")
	return 0, errRecorded
}

func (c recordingConn) Config() *pgxpool.Config {
	c.record("Config")
	return nil
}

func (c recordingConn) Stat() *pgxpool.Stat {
	c.record("Stat")
	return nil
}

func (c recordingConn) Close() { c.record("Close") }

// store.Pool names no feature: whether it serves the shared pool or a purpose pool under the shared
// pool's decorators (WithSameDecorators), its one connection source is its Conn, and no field holds
// another pool, a registry of one or a size; and every exported method either sends a statement or
// hands out a connection through the Conn its decorators wrap, or reads or ends the pool itself. A
// purpose pool is declared outside store and opened through store.PurposePool, so a method that
// opens, returns or reports one - the rooms, the health probe, the listener, the leases and the
// rest, or a count of their connections - fails here, as does an exported method added without a
// row below, and a statement path that reaches no decorator.
func TestPoolExposesNoFeatureAndDecoratesEverySQLPath(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// Each field is the Conn or what built it: one Conn, and the decorators and context checkers
	// it was composed of (NewPool).
	allowedFields := map[reflect.Type]string{
		reflect.TypeFor[Conn]():             "the shared pool under its decorators",
		reflect.TypeFor[[]Decorator]():      "the decorators the Conn was composed of",
		reflect.TypeFor[[]contextChecker](): "the layers of the Conn that check a context before a dial",
	}
	poolType := reflect.TypeFor[Pool]()
	conns := 0
	for field := range poolType.Fields() {
		if field.Type == reflect.TypeFor[Conn]() {
			conns++
		}
		if _, ok := allowedFields[field.Type]; !ok {
			t.Errorf("store.Pool holds field %s of type %s: a pool holds its Conn alone, and a purpose pool, its registry and its size belong to the package that uses it (store.PurposePool)",
				field.Name, field.Type)
		}
	}
	if conns != 1 {
		t.Errorf("store.Pool holds %d Conn fields, want 1: the shared pool is its one connection source", conns)
	}

	// A method that sends a statement or hands out a connection reaches the pool's decorators:
	// each row calls it on a pool whose one decorator records the call.
	var calls []string
	pool := NewPool(nil, WithDecorator(func(Conn) Conn { return recordingConn{calls: &calls} }))
	decorated := map[string]func(){
		"Query": func() { _, _ = pool.Query(ctx, "select 1") },
		"QueryRow": func() {
			var one int
			_ = pool.QueryRow(ctx, "select 1").Scan(&one)
		},
		"Exec":           func() { _, _ = pool.Exec(ctx, "select 1") },
		"SendBatch":      func() { _ = pool.SendBatch(ctx, &pgx.Batch{}).Close() },
		"Begin":          func() { _, _ = pool.Begin(ctx) },
		"BeginTx":        func() { _, _ = pool.BeginTx(ctx, pgx.TxOptions{}) },
		"Acquire":        func() { _, _ = pool.Acquire(ctx) },
		"AcquireFunc":    func() { _ = pool.AcquireFunc(ctx, func(*pgxpool.Conn) error { return nil }) },
		"AcquireAllIdle": func() { _ = pool.AcquireAllIdle(ctx) },
		"CopyFrom": func() {
			_, _ = pool.CopyFrom(ctx, pgx.Identifier{"t"}, []string{"c"}, pgx.CopyFromRows(nil))
		},
		"Config": func() { _ = pool.Config() },
		"Stat":   func() { _ = pool.Stat() },
		"Close":  func() { pool.Close() },
	}
	// A method that reads the pool's own composition sends nothing and hands out nothing.
	ownComposition := map[string]bool{"Decorators": true}

	// No method returns or reports a pool beside the shared one, or a count of their connections.
	forbiddenResults := []reflect.Type{
		reflect.TypeFor[*pgxpool.Pool](),
		reflect.TypeFor[*Pool](),
		reflect.TypeFor[*PurposePool](),
		reflect.TypeFor[*LeaseCallers](),
		reflect.TypeFor[ConnectionUse](),
	}
	methods := reflect.TypeFor[*Pool]()
	for method := range methods.Methods() {
		for result := range method.Type.Outs() {
			if slices.Contains(forbiddenResults, result) {
				t.Errorf("store.Pool.%s returns %s: a purpose pool, its registry and its connection counts are its user's (store.PurposePool, store.ConnectionUseOf)",
					method.Name, result)
			}
		}
		row, sends := decorated[method.Name]
		switch {
		case sends:
			calls = calls[:0]
			row()
			if !slices.Contains(calls, method.Name) {
				t.Errorf("store.Pool.%s reached no decorator (its decorator saw %v): each statement it sends and each connection it hands out goes through the pool's Conn",
					method.Name, calls)
			}
		case ownComposition[method.Name]:
		default:
			t.Errorf("store.Pool.%s is neither a statement path through its decorators nor a read of the pool's own composition: a method that opens, returns or reports a purpose pool belongs to the package that uses that pool, and a new statement path gets a row of this test",
				method.Name)
		}
	}
}
