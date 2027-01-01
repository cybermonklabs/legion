package store

import "context"

type beforeWriteKey struct{}

type writeCheck struct {
	begin  BeforeWrite
	commit BeforeCommit
}

func writeCheckOf(ctx context.Context) writeCheck {
	check, _ := ctx.Value(beforeWriteKey{}).(writeCheck)
	return check
}

// BeforeWrite checks a request before its storing transaction takes a connection.
// The function it returns, which may be nil, runs once that transaction has committed a write.
// It never runs after a rollback, or after a begin, a before-commit step or a COMMIT that failed.
type BeforeWrite func(ctx context.Context) (committed func(), err error)

// WithBeforeWrite runs check before each transaction opened under ctx that does not begin read-only,
// and step on that transaction's own connection before it commits (BeforeCommit), where its record
// holds a write. A write can wait for a lock after check has run, and only step sees what ended during
// that wait. One call installs both, so a later one replaces both. A request's change is stored in
// a transaction of the pool, since nothing checks a statement that the pool commits by itself.
// A write that takes its turn (Pool.BeginInTurn) runs check once, before it waits: check can ask
// another service, and a write whose turn is up holds up each later write of its owner. What ends
// during that wait is for step to find too. A repeat that finds the place its step kept in line
// (KeepPlaceForRepeat) goes on with the first attempt's answer and runs check no second time.
func WithBeforeWrite(ctx context.Context, check BeforeWrite, step BeforeCommit) context.Context {
	return context.WithValue(ctx, beforeWriteKey{}, writeCheck{begin: check, commit: step})
}

// WithoutBeforeWrite takes both questions of WithBeforeWrite off work that no longer belongs to the
// request.
func WithoutBeforeWrite(ctx context.Context) context.Context {
	return WithBeforeWrite(ctx, nil, nil)
}

func withWriteChecked(ctx context.Context, committed func()) context.Context {
	check := writeCheckOf(ctx)
	if check.begin == nil {
		return ctx
	}
	check.begin = func(context.Context) (func(), error) { return committed, nil }
	return context.WithValue(ctx, beforeWriteKey{}, check)
}

func beforeWrite(ctx context.Context) (func(), error) {
	if check := writeCheckOf(ctx).begin; check != nil {
		return check(ctx)
	}
	return nil, nil
}
