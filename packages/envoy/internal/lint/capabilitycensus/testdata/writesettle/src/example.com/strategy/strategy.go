// Package strategy stands in for a module outside the server's that calls back into a store the
// server hands it, as a DPoP strategy records a proof in the server's replay store.
package strategy

import "context"

// Store is where the strategy records what it checks.
type Store interface {
	Record(ctx context.Context, key string) error
}

// Strategy checks keys against its store.
type Strategy struct{ store Store }

// New is a strategy over store.
func New(store Store) *Strategy { return &Strategy{store: store} }

// Check records key in the strategy's store.
func (s *Strategy) Check(ctx context.Context, key string) error { return s.store.Record(ctx, key) }

// Hook is what a caller registers to run at each step.
type Hook interface {
	Fire(ctx context.Context) error
}

// Run fires each hook.
func Run(ctx context.Context, hooks ...Hook) error {
	for _, hook := range hooks {
		if err := hook.Fire(ctx); err != nil {
			return err
		}
	}
	return nil
}

// Sink takes the keys a caller puts in it.
type Sink interface {
	Put(key string)
}

// SealedSink is a Sink a caller can also seal.
type SealedSink interface {
	Sink
	Seal()
}
