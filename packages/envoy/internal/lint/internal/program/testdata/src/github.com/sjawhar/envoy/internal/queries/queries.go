package queries // want package:`\Q") internal/queries (declares 12): queries.Work.Go {uses 0 calls 0, 0 f -> nothing go}; queries.send {iface queries.queryer.Exec recv 1 param 2, returns 0 (result 0 of call 0), 0 queries.queryer.Exec -> nothing arg 1 unread holds 0 as 0}; queries.committed {returns 0 (result 0 of call 0), 0 queries.tx.Exec -> nothing arg 1 "delete from t" holds 0 as 0}; queries.reassigned {iface queries.queryer.Exec unread, assigns 1 2, returns 0 (result 0 of call 0), 0 queries.queryer.Exec -> nothing arg 1 unread holds 0 as 0}; queries.forward {returns 0 (result 0 of call 0), 0 queries.send arg 2 unread holds 0 as 0 holds 1 as 1}; queries.calls {uses 1 calls 0 hands 1:1 answers, uses 2 unfollowed answers, returns 0 (result 0 of call 1), changes internal/queries.saved, 0 lock -> nothing holds 0 as 0, 1 queries.through after 0 holds 0 as 0}; queries.server.setRelay {uses 0 unfollowed answers}; queries.through {uses 1 calls 0 answers, returns 0 (result 0 of a call of param 1), 0 lock -> nothing holds 0 as 0}; queries.lockGeneric {iface queries.queryer.Exec recv 1 "select 1", returns 0 (result 0 of call 0), 0 queries.queryer.Exec -> nothing arg 1 "select 1" holds 0 as 0}; queries.server.handle {0 queries.calls passes queries.lockGeneric hands queries.lockGeneric holds 0 as 0, 1 queries.send after 0 arg 2 "update a set b = 1" holds 0 as 0, 2 queries.committed after 0 1 inside 1 holds 0 as 0, 3 queries.forward after 0 1 2 arg 2 "select 2" holds 0 as 0, 4 queries.Work.Go after 0 1 2 3 passes queries.server.handle.func@73 field internal/queries.server.detached}; queries.server.handle.func@73 {iface queries.queryer.Exec "select 3", 0 queries.queryer.Exec -> nothing field internal/queries.server.q arg 1 "select 3"}; type queries.Work {Go}; type queries.server {handle setRelay}; store internal/queries.saved {param 2 of queries.calls}; store internal/queries.server.relay {param 0 of queries.server.setRelay}; store internal/queries@internal/queries/queries.go:68:2.chosen {queries.lockGeneric}}\E$`

import "context"

// queryer may hold a pool: it has no Commit. tx runs a statement inside itself: it has one.
type (
	queryer interface {
		Exec(ctx context.Context, sql string, args ...any) error
	}
	tx interface {
		Exec(ctx context.Context, sql string, args ...any) error
		Commit(ctx context.Context) error
	}
)

// Work runs what it is handed.
type Work struct{}

func (w *Work) Go(f func()) { go f() }

type server struct {
	detached Work
	q        queryer
	t        tx
	relay    func(context.Context, queryer) error
}

// send sends its SQL on its receiver, both parameters it never assigns.
func send(ctx context.Context, q queryer, sql string) error { return q.Exec(ctx, sql) }

// committed sends on a transaction, which is no statement the summary reads.
func committed(ctx context.Context, t tx) error { return t.Exec(ctx, "delete from t") }

// reassigned assigns its receiver and takes its SQL's address: neither is read as a parameter.
func reassigned(ctx context.Context, q queryer, sql string) error {
	q = nil
	keep(&sql)
	return q.Exec(ctx, sql)
}

func keep(*string) {}

// forward hands its SQL on to send, so it carries it too.
func forward(ctx context.Context, q queryer, sql string) error { return send(ctx, q, sql) }

// calls calls its lock, hands it on, and stores another, which it can no longer follow.
func calls(ctx context.Context, lock func(context.Context, queryer) error, stored func(context.Context, queryer) error) error {
	saved = stored
	_ = lock(ctx, nil)
	return through(ctx, lock)
}

var saved func(context.Context, queryer) error

// setRelay is the one method that writes the field relay, from its parameter, and does nothing
// else: it is kept, so its calls are where the stored parameter is followed.
func (s *server) setRelay(lock func(context.Context, queryer) error) { s.relay = lock }

func through(ctx context.Context, lock func(context.Context, queryer) error) error {
	return lock(ctx, nil)
}

func lockGeneric[T any](ctx context.Context, q queryer) error {
	return q.Exec(ctx, "select 1")
}

func (s *server) handle(ctx context.Context) {
	chosen := lockGeneric[int]
	_ = calls(ctx, chosen, lockGeneric[string])
	_ = send(ctx, s.q, "update a set b = 1")
	_ = committed(ctx, s.t)
	_ = forward(ctx, s.q, "select 2")
	s.detached.Go(func() { _ = s.q.Exec(ctx, "select 3") })
}
