// Package plantcommit stands in for store's commit steps: WithStep chains a step onto those its
// context already holds, under a key Census.RequestScoped names, as store.WithBeforeRequestWriteCommit
// does, and a transaction Begin opens takes them all as it commits. WithAudit stores a step under a
// second such key as it is handed, which Audit runs.
package plantcommit

import "context"

type Step func(ctx context.Context) error

type stepKey struct{}

type auditKey struct{}

func WithStep(ctx context.Context, step Step) context.Context {
	earlier, _ := ctx.Value(stepKey{}).(Step)
	return context.WithValue(ctx, stepKey{}, chain(earlier, step))
}

func WithAudit(ctx context.Context, audit Step) context.Context {
	return context.WithValue(ctx, auditKey{}, audit)
}

func Audit(ctx context.Context) error {
	audit, _ := ctx.Value(auditKey{}).(Step)
	if audit == nil {
		return nil
	}
	return audit(ctx)
}

func chain(first, then Step) Step {
	if first == nil {
		return then
	}
	if then == nil {
		return first
	}
	return func(ctx context.Context) error {
		if err := first(ctx); err != nil {
			return err
		}
		return then(ctx)
	}
}

func stepOf(ctx context.Context) Step {
	step, _ := ctx.Value(stepKey{}).(Step)
	return chain(step, nil)
}

type Tx struct {
	step Step
}

func Begin(ctx context.Context) *Tx {
	return &Tx{step: stepOf(ctx)}
}

func (t *Tx) Commit(ctx context.Context) error {
	if t.step != nil {
		return t.step(ctx)
	}
	return nil
}
