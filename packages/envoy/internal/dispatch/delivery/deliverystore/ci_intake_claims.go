package deliverystore

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var clearCIHeldClaim = store.NewStatement("delivery.clearCIHeldClaim", `delete from ci_event_held where delivery_id = $1 and effect = $2`, store.Write)
var dropCIHeldClaim = store.NewStatement("delivery.dropCIHeldClaim", `with pending as (delete from ci_event_held where delivery_id = $1 and effect = $2)
	delete from applied_deliveries where delivery_id = $1 and effect = $2`, store.Write)

// ClearCIHeldClaim clears pending held work before its delivery is acknowledged.
func ClearCIHeldClaim(ctx context.Context, db any, id, effect string) error {
	_, err := store.RunOn(db).ExecStatement(ctx, clearCIHeldClaim, id, effect)
	return err
}

// DropCIHeldClaim removes both claims before held work is handed back for another attempt.
func DropCIHeldClaim(ctx context.Context, db any, id, effect string) error {
	_, err := store.RunOn(db).ExecStatement(ctx, dropCIHeldClaim, id, effect)
	return err
}
