package api

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/conversations"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	apidelivery "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/rolesend"
)

var _ routing.JSONWriter = (*core.SchemaAnswer)(nil)

type undeliveredWriter struct{ server *server }

func (writer undeliveredWriter) Queue(ctx context.Context, tx pgx.Tx, end rolesend.End) (model.CommitComment, error) {
	return (&conversations.Server{Server: writer.server.Server}).QueueUndelivered(ctx, tx, end)
}

func (undeliveredWriter) UnderSchema(ctx context.Context, write func(context.Context) error) error {
	return apidelivery.UnderBackgroundWriteSchema(ctx, write)
}

func (undeliveredWriter) Fence(ctx context.Context, tx pgx.Tx) pgx.Tx {
	return docs.FenceTransactionSchema(ctx, tx)
}
