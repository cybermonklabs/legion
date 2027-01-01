//go:build !testhooks

package storetest

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func setViewer(context.Context, pgx.Tx, store.Viewer) error {
	return errors.New("storetest: only a build with -tags testhooks sets the viewer of a transaction")
}
