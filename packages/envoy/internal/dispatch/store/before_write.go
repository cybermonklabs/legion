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

// WithBeforeWrite runs check before each transaction opened under ctx that does not begin
// read-only. A request's change is stored in a transaction of the pool, since
// nothing checks a statement that the pool commits by itself. A write that takes its turn
// (Pool.BeginInTurn) runs check once, before it waits: check can ask another service, and a write
// whose turn is up holds up each later write of its owner. What ends during the wait is for the step
// of WithBeforeWriteCommit to find.
// A nil check clears the callback, and the step of WithBeforeWriteCommit, from derived work that
// has no request.
func WithBeforeWrite(ctx context.Context, check BeforeWrite) context.Context {
	return context.WithValue(ctx, beforeWriteKey{}, writeCheck{begin: check})
}

// WithBeforeWriteCommit adds step to the check that ctx carries (WithBeforeWrite). Every transaction
// opened under ctx whose record holds a write takes it on its own connection before it commits
// (BeforeCommit). A write can wait for a lock after its check has run, and only this step sees what
// ended during that wait. It holds step with the check, so whatever clears the check clears both.
func WithBeforeWriteCommit(ctx context.Context, step BeforeCommit) context.Context {
	check := writeCheckOf(ctx)
	check.commit = chainBeforeCommit(check.commit, step)
	return context.WithValue(ctx, beforeWriteKey{}, check)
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
