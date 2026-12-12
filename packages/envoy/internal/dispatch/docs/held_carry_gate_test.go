package docs

import (
	"context"
	"sync/atomic"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// heldTermsGate is the form gate of a service whose documents root judges, as the api package's
// form gate (api.SpecForm) takes the lock of root's list of terms (heldTermsKey) in its three
// places, and judging no break: the hold of the lock before a transaction that may carry begins
// (SpecForm.carryHold), the try of it a settlement makes before it writes into the room
// (SpecForm.tryCarryHold), and the carry's own take of it (SpecForm.carryBreaksForm), which tries
// it under WithCarryTry and waits for it otherwise, inside the transaction, as it always has. A try
// that finds the lock held answers ErrFormGateBusy. Where moved, the first hold it hands out is of
// another root's list, read before the document's root moved to root.
func heldTermsGate(root string, moved bool) FormGate {
	var holds atomic.Int32
	return FormGate{
		Hold: func(context.Context, *store.Pool, string) (store.HoldStep, error) {
			if holds.Add(1) == 1 && moved {
				return store.HoldKeys(heldTermsKey("former-" + root)), nil
			}
			return store.HoldKeys(heldTermsKey(root)), nil
		},
		TryHold: func(ctx context.Context, tx pgx.Tx, _ string) error {
			return tryHeldTerms(ctx, tx, root)
		},
		Breaks: func(ctx context.Context, tx pgx.Tx, _ *model.AskApproval, _ model.AskApprovalDocument) (bool, error) {
			if CarryTries(ctx) {
				return false, tryHeldTerms(ctx, tx, root)
			}
			key := heldTermsKey(root)
			_, err := tx.Exec(ctx, key.Xact, key.Args...)
			return false, err
		},
	}
}

// tryHeldTerms takes the lock of root's list of terms in tx without waiting (heldTermsTry), and
// answers ErrFormGateBusy where another transaction holds it.
func tryHeldTerms(ctx context.Context, tx pgx.Tx, root string) error {
	var taken bool
	if err := tx.QueryRow(ctx, heldTermsTry, root).Scan(&taken); err != nil {
		return err
	}
	if !taken {
		return ErrFormGateBusy
	}
	return nil
}
