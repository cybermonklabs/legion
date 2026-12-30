package api

import (
	"context"

	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/writequeue"
	"github.com/sjawhar/envoy/internal/dispatch/refs"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func (s *server) queueEditedReferences(ctx context.Context, tx pgx.Tx, queue core.WriteQueue, writer model.Actor, fromKind, fromID, previous, body string) (model.ReferenceChanges, error) {
	ctx = queue.ReadContext(ctx)
	found := text.Refs(refs.NewReader(ctx, tx, writer, fromKind, fromID, s.Deps.Origins).Mentions(body))
	replacement, changes, err := core.PlanFoundReferences(ctx, tx, fromKind, fromID, found, refs.EditedTargets(previous, body, s.Deps.Origins, found))
	if err != nil {
		return model.ReferenceChanges{}, err
	}
	return changes, core.QueueReplacement(queue, replacement)
}

func (s *server) queueEditedItemReferences(ctx context.Context, tx pgx.Tx, queue core.WriteQueue, writer model.Actor, kind refs.ItemKind, itemID, previous, body string, at time.Time, carried *refs.CarriedEdit) (model.ReferenceChanges, error) {
	changes, write, err := s.planEditedItem(queue.ReadContext(ctx), tx, writer, kind, itemID, previous, body, at, carried)
	if err != nil {
		return model.ReferenceChanges{}, err
	}
	return changes, queue.Queue(write)
}

func (s *server) planEditedItem(
	ctx context.Context, tx pgx.Tx, writer model.Actor, kind refs.ItemKind, itemID, previous, body string, at time.Time, carried *refs.CarriedEdit,
) (model.ReferenceChanges, writequeue.Step, error) {
	return s.PlanItemWrite(ctx, tx, writer, kind, itemID, body, nil, at, true, carried, func(found []text.Ref) []refs.Target {
		return refs.EditedTargets(previous, body, s.Deps.Origins, found)
	}, nil)
}
