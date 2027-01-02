// Package envoylogin is the program envoy-login, the login of the NATS hub outside the secrets broker.
package envoylogin

import (
	"context"
	"fmt"
	"io"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/natslogin"
)

// Migrate makes the login's tables that are missing in the database that BROKER_NATS_LOGIN_DATABASE_URL names, and
// prints the database's id as its only line on stdout. It reads no other setting. A database that records a change
// which this release has no file for stays as it is. Several may run at once: each waits for the one before it.
func Migrate(ctx context.Context, getenv func(string) string, stdout io.Writer) error {
	settings, err := config.LoadNATSLoginDatabase(getenv)
	if err != nil {
		return err
	}
	database, err := natslogin.OpenDatabase(ctx, settings, nil, nil)
	if err != nil {
		return err
	}
	defer database.Close()
	check, err := database.CheckVersions(ctx)
	if err != nil {
		return fmt.Errorf("the NATS login's database: %w", err)
	}
	if len(check.NoFile) > 0 {
		return fmt.Errorf("the NATS login's database: %s records the changes %v, which a later release made and this one has no file for, so nothing was changed", check.Table, check.NoFile)
	}
	if err := database.Migrate(ctx); err != nil {
		return err
	}
	id, err := database.ID(ctx)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(stdout, id)
	return err
}
