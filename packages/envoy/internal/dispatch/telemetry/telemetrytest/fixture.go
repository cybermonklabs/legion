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
}

type PartCount struct {
	Table string `json:"table"`
	Rows  uint64 `json:"row_count"`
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
// events database and none of the store's logins and roles.
func RestoreFixture(ctx context.Context, endpoint, dir string) (err error) {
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
	if err := admin.Exec(ctx, "RESTORE DATABASE events FROM "+FixtureBackup); err != nil {
		return err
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
	statements := []string{boot.Versions, "SYSTEM START VIEWS"}
	for _, view := range boot.Refresh {
		statements = append(statements, "SYSTEM REFRESH VIEW "+view)
	}
	for _, view := range boot.Refresh {
		statements = append(statements, "SYSTEM WAIT VIEW "+view)
	}
	for _, statement := range statements {
		if err := admin.Exec(ctx, statement); err != nil {
			return err
		}
	}
	return nil
}
