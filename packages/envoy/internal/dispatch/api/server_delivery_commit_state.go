package api

import (
	"context"

	"github.com/jackc/pgx/v5"
)

type serverDeliveryCommitState struct {
	beforeDeliveryCommit func(ctx context.Context, tx pgx.Tx, write deliveryWrite) error
	afterDeliveryCommit  func(ctx context.Context, write deliveryWrite)
}

type deliveryWrite struct {
	PostKind  string
	PostID    string
	IntentIDs []string
}
