package api

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"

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
