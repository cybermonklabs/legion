package dashboard

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func migrationText() (string, error) {
	text, err := store.TriggerSQL("dashboard_assets") // allowed: only builds a string
	return "-- The dashboard's triggers.\n" + text, err
}

func installTriggers(ctx context.Context, tx pgx.Tx) error {
	text, err := migrationText()
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, text) // want `^lockwaits: internal/dispatch/dashboard/trigger_text\.go holds the trigger function's text of internal/dispatch/store/trigger_text\.go \S+, which only a migration may install, and Go can send it: installTriggers passes it to tx\.Exec$`
	return err
}
