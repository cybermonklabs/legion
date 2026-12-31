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
	"time"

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
// events database and none of the store's logins and roles, and starts the store's refreshable
// views.
func RestoreFixture(ctx context.Context, endpoint, dir string) error {
	return restoreFixture(ctx, endpoint, dir, false)
}

// RestoreHeldFixture restores the prebuilt store as RestoreFixture does, into a server that holds
// its refreshable views from its start (stop_refreshable_materialized_views_on_startup, which
// bazel/clickhouse/run-clickhouse.sh sets for CLICKHOUSE_HOLD_VIEWS=1), and starts none of them:
// there the restore creates every view held. It runs each of the store's snapshot views
// (FixtureStartup.Refresh) once, as it starts it, and holds it again, so that their snapshots are
// there before use, and it fails unless every view of the store is held at its end. A case then
// starts each view it refreshes.
func RestoreHeldFixture(ctx context.Context, endpoint, dir string) error {
	return restoreFixture(ctx, endpoint, dir, true)
}

func restoreFixture(ctx context.Context, endpoint, dir string, held bool) (err error) {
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
		for _, view := range boot.Refresh {
			if view != restoreMinuteView {
				statements = append(statements, "SYSTEM STOP VIEW "+view)
			}
		}
		if slices.Contains(boot.Refresh, restoreMinuteView) {
			statements = append(statements, "SYSTEM STOP VIEW "+restoreMinuteView)
		}
	} else {
		statements = append(statements, "SYSTEM START VIEWS")
		each("SYSTEM REFRESH VIEW")
		each("SYSTEM WAIT VIEW")
	}
	for _, statement := range statements {
		if statement == "SYSTEM STOP VIEW "+restoreMinuteView {
			defer func() {
				if resetErr := admin.Exec(ctx, "SYSTEM TEST VIEW "+restoreMinuteView+" UNSET FAKE TIME"); resetErr != nil {
					err = errors.Join(err, resetErr)
				}
			}()
			if err := plantRestoreMinute(ctx, admin); err != nil {
				return err
			}
		}
		if err := admin.Exec(ctx, statement); err != nil {
			return err
		}
	}
	if held {
		waitCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		tick := time.NewTicker(50 * time.Millisecond)
		defer tick.Stop()
		var running string
		for waitCtx.Err() == nil {
			rows, err := admin.Query(waitCtx, "SELECT view, status FROM system.view_refreshes WHERE database = 'events' AND status != 'Disabled' FORMAT TabSeparated")
			if err != nil {
				if waitCtx.Err() != nil {
					break
				}
				return err
			}
			if running = strings.TrimSpace(rows); running == "" {
				return nil
			}
			select {
			case <-waitCtx.Done():
			case <-tick.C:
			}
		}
		return fmt.Errorf("the restored store's refreshable views are not held, so the server does not hold them from its start (stop_refreshable_materialized_views_on_startup): %q: %w", running, waitCtx.Err())
	}
	return nil
}

const restoreMinuteView = "events.tree_fact_rows_refresh"

func plantRestoreMinute(ctx context.Context, admin *telemetry.Client) error {
	plantCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	tick := time.NewTicker(2 * time.Millisecond)
	defer tick.Stop()
	const from = " FROM system.view_refreshes WHERE database = 'events' AND view = 'tree_fact_rows_refresh'"
	read := func(sql string) (string, error) {
		for {
			rows, err := admin.Query(plantCtx, sql)
			if err != nil {
				return "", err
			}
			if value := strings.TrimSpace(rows); value != "" {
				return value, nil
			}
			select {
			case <-plantCtx.Done():
				return "", plantCtx.Err()
			case <-tick.C:
			}
		}
	}
	times, err := read("SELECT formatDateTime(subtractSeconds(next_refresh_time, 1), '%Y-%m-%d %H:%i:%S'), " +
		"formatDateTime(next_refresh_time, '%Y-%m-%d %H:%i:%S')" + from +
		" AND status = 'Scheduled' AND toSecond(next_refresh_time) = 0 FORMAT TabSeparated")
	if err != nil {
		return fmt.Errorf("minute boundary plant could not read the scheduled minute: %w", err)
	}
	before, boundary, ok := strings.Cut(times, "\t")
	if !ok || before == "" || boundary == "" {
		return fmt.Errorf("minute boundary plant read invalid times: %q", times)
	}
	for _, at := range []string{before, boundary} {
		if err := admin.Exec(plantCtx, "SYSTEM TEST VIEW "+restoreMinuteView+" SET FAKE TIME "+quote(at)); err != nil {
			return fmt.Errorf("minute boundary plant could not set the view clock: %w", err)
		}
	}
	if _, err := read("SELECT status" + from + " AND status = 'Running' FORMAT TabSeparated"); err != nil {
		return fmt.Errorf("minute boundary plant saw no scheduled refresh begin: %w", err)
	}
	fmt.Printf("minute boundary plant: %s crossed %s and is Running before stop\n", restoreMinuteView, boundary)
	return nil
}
