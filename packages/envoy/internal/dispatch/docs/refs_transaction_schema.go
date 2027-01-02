package docs

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// errIndexSchemaOvertaken answers an index that a block schema install overtook before its commit: it
// wrote nothing, and its source stays owed for the next pass.
var errIndexSchemaOvertaken = errors.New("a block schema install overtook the index, which wrote nothing")

func underIndexSchema[T any](ctx context.Context, step func(context.Context) (T, error)) (T, error) {
	if transactionSchemaOf(ctx) != nil {
		return step(ctx)
	}
	state := &transactionSchema{schema: pmdoc.ServedSchema()}
	made, err := step(context.WithValue(ctx, transactionSchemaKey{}, state))
	if state.overtaken() {
		var zero T
		return zero, errIndexSchemaOvertaken
	}
	return made, err
}

func (s *Service) beginIndexTransaction(ctx context.Context) (pgx.Tx, error) {
	tx, err := s.store.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return FenceTransactionSchema(ctx, tx), nil
}

// indexSteps runs the steps of an index, each of which commits only under the block schema of its index
// (underIndexSchema).
type indexSteps struct{ pool *store.Pool }

func (steps indexSteps) InBackground(ctx context.Context, step store.BackgroundStep) error {
	work := step.Work
	step.Work = func(ctx context.Context, tx pgx.Tx) error {
		tx = FenceTransactionSchema(ctx, tx)
		if err := work(ctx, tx); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}
	return steps.pool.InBackground(ctx, step)
}

func (s *Service) reindexOwed(ctx context.Context, source refs.Owed) (bool, error) {
	indexed, err := underIndexSchema(ctx, func(ctx context.Context) (bool, error) {
		return refs.ReindexOwed(ctx, indexSteps{s.store.Pool}, source, s.origins)
	})
	if errors.Is(err, errIndexSchemaOvertaken) {
		return false, nil
	}
	return indexed, err
}

func (s *Service) indexOwedItemBlocks(ctx context.Context, item refs.OwedItemBlock) (bool, error) {
	indexed, err := underIndexSchema(ctx, func(ctx context.Context) (bool, error) {
		return refs.IndexOwedItemBlocks(ctx, indexSteps{s.store.Pool}, item, s.origins)
	})
	if errors.Is(err, errIndexSchemaOvertaken) {
		return false, nil
	}
	return indexed, err
}

func (s *Service) seedOneSourceBatch(ctx context.Context, limit int) (refs.OneSourceSeedBatch, error) {
	return underIndexSchema(ctx, func(ctx context.Context) (refs.OneSourceSeedBatch, error) {
		return refs.SeedOneSourceBatch(ctx, s.beginIndexTransaction, limit, s.origins, clock.Real())
	})
}

func (s *Service) reindexScopeSource(ctx context.Context, kind, id string, change refs.ScopeChange) (bool, error) {
	return underIndexSchema(ctx, func(ctx context.Context) (bool, error) {
		return refs.ReindexScopeSource(ctx, s.store.Pool, indexSteps{s.store.Pool}, kind, id, s.origins, change)
	})
}
