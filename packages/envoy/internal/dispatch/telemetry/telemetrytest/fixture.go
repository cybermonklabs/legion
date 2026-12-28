package telemetrytest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
)

// FixtureBackup is where a prebuilt store's backup lies, under the backups allowed_path of the
// server that restores it (bazel/clickhouse/run-clickhouse.sh sets that path to the fixture).
const FixtureBackup = "File('backup')"

// FixtureStartup is the startup.json of a prebuilt store (cmd/storestate): what its backup does
// not carry, and what the restore checks.
type FixtureStartup struct {
	Roles           []string
	Grants          []string
	Versions        string
	TimelineChanges string `json:",omitempty"`
	Refresh         []string
	Rows            []PartCount
	// Digests are the restored tables' rows (TableDigests), checked after the restore; HoldTTL are
	// the tables whose TTL merges the restore stops before merges resume, so that a store built
	// days before its restore keeps the rows it was built with.
	Digests []TableDigest `json:",omitempty"`
	HoldTTL []string      `json:",omitempty"`
}

type PartCount struct {
	Table string `json:"table"`
	Rows  uint64 `json:"row_count"`
}

// TableDigest is a table's row count and the sum of its rows' cityHash64, over its raw parts.
type TableDigest struct {
	Table string `json:"table"`
	Rows  uint64 `json:"rows"`
	Hash  uint64 `json:"hash"`
}

// TableDigests digests each of tables of the events database (TableDigest).
func TableDigests(ctx context.Context, admin *telemetry.Client, tables []string) ([]TableDigest, error) {
	digests := make([]TableDigest, 0, len(tables))
	for _, table := range tables {
		text, err := admin.Query(ctx, "SELECT count() AS rows, sum(cityHash64(*)) AS hash FROM events.`"+table+"` FORMAT JSONEachRow")
		if err != nil {
			return nil, fmt.Errorf("digest events.%s: %w", table, err)
		}
		digest := TableDigest{Table: table}
		if err := json.Unmarshal([]byte(text), &digest); err != nil {
			return nil, fmt.Errorf("digest events.%s: %w", table, err)
		}
		digests = append(digests, digest)
	}
	return digests, nil
}

// PartRows counts the rows in the active parts of the events tables, or of tables when it names any.
func PartRows(ctx context.Context, admin *telemetry.Client, tables []string) ([]PartCount, error) {
	query := "SELECT table, sum(rows) AS row_count FROM system.parts WHERE database = 'events' AND active AND rows > 0"
	if len(tables) != 0 {
		names := make([]string, 0, len(tables))
		for _, table := range tables {
			names = append(names, quote(table))
		}
		query += " AND table IN (" + strings.Join(names, ",") + ")"
	}
	text, err := admin.Query(ctx, query+" GROUP BY table ORDER BY table FORMAT JSONEachRow")
	if err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(strings.NewReader(text))
	var rows []PartCount
	for {
		var row PartCount
		err := decoder.Decode(&row)
		if err == io.EOF {
			return rows, nil
		}
		if err != nil {
			return nil, err
		}
		rows = append(rows, row)
	}
}

// RestoreFixture restores the prebuilt store in dir into the server at endpoint, which holds no
// events database and none of the store's logins and roles, and starts the store's refreshable
// views.
func RestoreFixture(ctx context.Context, endpoint, dir string) error {
	return restoreFixture(ctx, endpoint, dir, FixtureBackup, false)
}

// RestoreHeldFixture restores the prebuilt store as RestoreFixture does, into a server that holds
// its refreshable views from its start (stop_refreshable_materialized_views_on_startup, which
// bazel/clickhouse/run-clickhouse.sh sets for CLICKHOUSE_HOLD_VIEWS=1), and starts none of them:
// there the restore creates every view held. It runs each of the store's snapshot views
// (FixtureStartup.Refresh) once, as it starts it, and holds it again, so that their snapshots are
// there before use, and it fails unless every view of the store is held at its end. A case then
// starts each view it refreshes.
func RestoreHeldFixture(ctx context.Context, endpoint, dir string) error {
	return restoreFixture(ctx, endpoint, dir, FixtureBackup, true)
}

// RestoreHeldFixtureIn restores the prebuilt store in dir as RestoreHeldFixture does, from the
// backup in dir itself, which must lie under one of the server's backup allowed_paths
// (bazel/clickhouse/run-clickhouse.sh adds CLICKHOUSE_EXTRA_STATE's).
func RestoreHeldFixtureIn(ctx context.Context, endpoint, dir string) error {
	return restoreFixture(ctx, endpoint, dir, BackupIn(dir), true)
}

// BackupIn is the backup of the prebuilt store in dir, as a backup location of the server.
func BackupIn(dir string) string {
	return "File(" + quote(filepath.Join(dir, "backup")) + ")"
}

func restoreFixture(ctx context.Context, endpoint, dir, backup string, held bool) (err error) {
	data, err := os.ReadFile(filepath.Join(dir, "startup.json"))
	if err != nil {
		return err
	}
	var boot FixtureStartup
	if err := json.Unmarshal(data, &boot); err != nil {
		return err
	}
	admin := telemetry.NewClient(endpoint, Admin)
	if err := admin.Exec(ctx, "CREATE USER "+Schema.User+" IDENTIFIED WITH sha256_password BY "+quote(Schema.Password)); err != nil {
		return err
	}
	for _, statement := range append(boot.Roles, boot.Grants...) {
		if err := admin.Exec(ctx, statement); err != nil {
			return err
		}
	}
	if len(boot.Rows) != 0 {
		if err := admin.Exec(ctx, "SYSTEM STOP MERGES ON VOLUME default.default"); err != nil {
			return fmt.Errorf("pause merges during fixture restore: %w", err)
		}
		defer func() {
			if resumeErr := admin.Exec(ctx, "SYSTEM START MERGES ON VOLUME default.default"); resumeErr != nil {
				err = errors.Join(err, fmt.Errorf("resume merges after fixture restore: %w", resumeErr))
			}
		}()
	}
	if err := admin.Exec(ctx, "RESTORE DATABASE events FROM "+backup); err != nil {
		return err
	}
	for _, table := range boot.HoldTTL {
		if err := admin.Exec(ctx, "SYSTEM STOP TTL MERGES events.`"+table+"`"); err != nil {
			return fmt.Errorf("hold events.%s's TTL merges: %w", table, err)
		}
	}
	if boot.TimelineChanges != "" {
		if err := admin.Exec(ctx, boot.TimelineChanges); err != nil {
			return err
		}
	}
	if len(boot.Rows) != 0 {
		tables := make([]string, 0, len(boot.Rows))
		for _, table := range boot.Rows {
			tables = append(tables, table.Table)
		}
		rows, err := PartRows(ctx, admin, tables)
		if err != nil {
			return err
		}
		if !slices.Equal(rows, boot.Rows) {
			return fmt.Errorf("restored ClickHouse fixture rows %v, want %v", rows, boot.Rows)
		}
	}
	if len(boot.Digests) != 0 {
		tables := make([]string, 0, len(boot.Digests))
		for _, digest := range boot.Digests {
			tables = append(tables, digest.Table)
		}
		digests, err := TableDigests(ctx, admin, tables)
		if err != nil {
			return err
		}
		if !slices.Equal(digests, boot.Digests) {
			return fmt.Errorf("restored ClickHouse fixture digests %v, want %v", digests, boot.Digests)
		}
	}
	statements := []string{boot.Versions}
	each := func(statement string) {
		for _, view := range boot.Refresh {
			statements = append(statements, statement+" "+view)
		}
	}
	if held {
		// A held view keeps a refresh asked of it until it starts, and runs that refresh as it starts.
		each("SYSTEM REFRESH VIEW")
		each("SYSTEM START VIEW")
		each("SYSTEM WAIT VIEW")
		each("SYSTEM STOP VIEW")
	} else {
		statements = append(statements, "SYSTEM START VIEWS")
		each("SYSTEM REFRESH VIEW")
		each("SYSTEM WAIT VIEW")
	}
	for _, statement := range statements {
		if err := admin.Exec(ctx, statement); err != nil {
			return err
		}
	}
	if held {
		running, err := admin.Query(ctx, "SELECT view, status FROM system.view_refreshes WHERE database = 'events' AND status != 'Disabled' FORMAT TabSeparated")
		if err != nil {
			return err
		}
		if running = strings.TrimSpace(running); running != "" {
			return fmt.Errorf("the restored store's refreshable views are not held, so the server does not hold them from its start (stop_refreshable_materialized_views_on_startup): %q", running)
		}
	}
	return nil
}
