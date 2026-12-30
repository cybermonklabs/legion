package api

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
)

var _ routing.JSONWriter = (*core.SchemaAnswer)(nil)

func underBackgroundWriteSchema(ctx context.Context, step func(context.Context) error) error {
	_, err := docs.UnderTransactionSchema(ctx, func(ctx context.Context) (struct{}, error) {
		return struct{}{}, step(ctx)
	})
	return err
}

type undeliveredWriter struct{ server *server }

func (writer undeliveredWriter) Queue(ctx context.Context, tx pgx.Tx, end rolesend.End) (model.CommitComment, error) {
	return writer.server.queueUndelivered(ctx, tx, end)
}

func (undeliveredWriter) UnderSchema(ctx context.Context, write func(context.Context) error) error {
	return underBackgroundWriteSchema(ctx, write)
}

func (undeliveredWriter) Fence(ctx context.Context, tx pgx.Tx) pgx.Tx {
	return docs.FenceTransactionSchema(ctx, tx)
}
