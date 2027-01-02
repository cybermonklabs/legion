// Package envoylogin is the program envoy-login, the login of the NATS hub outside the secrets broker.
package envoylogin

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/natslogin"
)

// Migrate makes the login's tables that are missing in the database that BROKER_NATS_LOGIN_DATABASE_URL names, and
// prints the database's id as its only line on stdout. It reads no other setting. Several may run at once: each waits
// for the one before it. A database that a later release has changed stays as it is: Migrate warns where all changes of
// this release are made, so that an older release can come back, and answers an error where one is missing.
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
		if len(check.Pending) > 0 {
			return fmt.Errorf("the NATS login's database: %s records the changes %v of a later release and lacks %s, so nothing was changed: run this command of that later release", check.Table, check.NoFile, strings.Join(check.Pending, ", "))
		}
		slog.Warn("the NATS login's database is newer than this release, which has no file for some of its changes", "table", check.Table, "changes", check.NoFile)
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
