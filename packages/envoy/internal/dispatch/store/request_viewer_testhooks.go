//go:build testhooks

package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// WithViewerSource installs an ordinary viewer source, replacing any system-work mark.
func WithViewerSource(ctx context.Context, source ViewerSource) context.Context {
	return context.WithValue(ctx, scopeKey{}, &scope{viewer: source})
}

// WithTransactionViewerSource installs the resolver called at every explicit request transaction boundary.
func WithTransactionViewerSource(ctx context.Context, source TransactionViewerSource) context.Context {
	return context.WithValue(ctx, transactionViewerSourceKey{}, source)
}

// WithViewerOf returns ctx under which a transaction takes the viewer that tx resolved, and resolves none. It is for a
// transaction that imports the snapshot of tx: the access lists of that snapshot are the ones tx read, so a resolve
// there could answer nothing else. Where tx resolved no viewer, it returns ctx as it is.
func WithViewerOf(ctx context.Context, tx pgx.Tx) context.Context {
	viewer := stateOf(tx).viewer
	if viewer == nil {
		return ctx
	}
	ctx = context.WithValue(ctx, scopeKey{}, &scope{fixed: true, viewer: func(context.Context) (*PreparedViewer, error) { return viewer, nil }})
	return WithTransactionViewerSource(ctx, nil)
}

// TransactionContext returns the context returned by this transaction's viewer source, and nil when no source ran.
func TransactionContext(tx pgx.Tx) context.Context { return stateOf(tx).viewerContext }

const viewerWithoutRoleSQL = `select ` + viewerSettingsSQL

// SetViewer replaces all five transaction-local settings without changing the transaction's role.
func SetViewer(ctx context.Context, tx pgx.Tx, viewer Viewer) error {
	prepared, err := Prepare(viewer)
	if err != nil {
		return err
	}
	batch := &pgx.Batch{QueuedQueries: []*pgx.QueuedQuery{{SQL: viewerWithoutRoleSQL, Arguments: prepared.args}}}
	return unwrapped(tx).SendBatch(ctx, batch).Close()
}
