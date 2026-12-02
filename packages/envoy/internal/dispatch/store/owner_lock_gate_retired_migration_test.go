package store

import (
	"context"
	"fmt"
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate/pgmigratetest"
)

const ownerLockGateRetiredVersion = 20261202073945

func TestTheGateRetirementRefusesToRunWhileABuildAtProtocolZeroCanComeBack(t *testing.T) {
	t.Parallel()
	const (
		instance = "6395764d-79bb-4c00-98d1-4d018a9df885"
		commit   = "earlier-commit"
		build    = "earlier-build"
	)
	for _, row := range []struct {
		name            string
		heartbeatAge    string
		lastLiveAge     string
		deleteProcess   bool
		processBlocks   bool
		dashboardBlocks bool
	}{
		{name: "live process", heartbeatAge: "0 minutes", processBlocks: true},
		{name: "lapsed but not pruned", heartbeatAge: "11 minutes", processBlocks: true},
		{name: "process beyond the window", heartbeatAge: "71 minutes"},
		{name: "late prune still within the window", heartbeatAge: "30 minutes", deleteProcess: true, lastLiveAge: "59 minutes", dashboardBlocks: true},
		{name: "late prune beyond the window", heartbeatAge: "30 minutes", deleteProcess: true, lastLiveAge: "61 minutes"},
		{name: "build with no process", lastLiveAge: "5 minutes", dashboardBlocks: true},
		{name: "both rows hold off retirement", heartbeatAge: "11 minutes", lastLiveAge: "5 minutes", processBlocks: true, dashboardBlocks: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := t.Context()
			database := openMigratedTestStore(t, ownerLockGateRetiredVersion-1)
			if _, err := database.Pool.Exec(ctx, `insert into dashboard_builds (build, entry, commit) values ($1, '', $2)`, build, commit); err != nil {
				t.Fatalf("seed the protocol-0 dashboard: %v", err)
			}
			if row.heartbeatAge != "" {
				if _, err := database.Pool.Exec(ctx, `
					insert into server_processes (instance, commit, dashboard_build, heartbeat_at)
					values ($1, $2, $3, now() - $4::text::interval)`, instance, commit, build, row.heartbeatAge); err != nil {
					t.Fatalf("seed the protocol-0 process: %v", err)
				}
			}
			if row.deleteProcess {
				// Delete at about 30 minutes after the last heartbeat, as a late prune would.
				// Check the real trigger stamped that deletion, then age both by the given time.
				tx, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(ctx)
				if _, err := tx.Exec(ctx, `delete from server_processes where instance = $1`, instance); err != nil {
					t.Fatalf("prune the old process: %v", err)
				}
				var stamped bool
				if err := tx.QueryRow(ctx, `select last_live_at is not distinct from now() from dashboard_builds where build = $1`, build).Scan(&stamped); err != nil || !stamped {
					t.Fatalf("the prune stamps last_live_at with its transaction time: %t, %v", stamped, err)
				}
				if err := tx.Commit(ctx); err != nil {
					t.Fatal(err)
				}
			}
			if row.lastLiveAge != "" {
				if _, err := database.Pool.Exec(ctx, `update dashboard_builds set last_live_at = now() - $2::text::interval where build = $1`, build, row.lastLiveAge); err != nil {
					t.Fatalf("set the dashboard's last-live age: %v", err)
				}
			}
			// A recent row from a supported build does not count in either table.
			if _, err := database.Pool.Exec(ctx, `
				insert into dashboard_builds (build, entry, owner_lock_protocol, last_live_at) values ('current-build', '', $1, now())`, OwnerLockProtocol); err != nil {
				t.Fatalf("seed the protocol-1 dashboard: %v", err)
			}
			if _, err := database.Pool.Exec(ctx, `
				insert into server_processes (instance, dashboard_build, owner_lock_protocol) values (gen_random_uuid(), 'current-build', $1)`, OwnerLockProtocol); err != nil {
				t.Fatalf("seed the protocol-1 process: %v", err)
			}

			var blockers []string
			if row.processBlocks {
				var heartbeat, end string
				if err := database.Pool.QueryRow(ctx, `select heartbeat_at::text, (heartbeat_at + interval '70 minutes')::text from server_processes where instance = $1`, instance).Scan(&heartbeat, &end); err != nil {
					t.Fatal(err)
				}
				blockers = append(blockers, fmt.Sprintf("server_processes instance %s (commit '%s', heartbeat_at %s): window ends %s", instance, commit, heartbeat, end))
			}
			if row.dashboardBlocks {
				var lastLive, end string
				if err := database.Pool.QueryRow(ctx, `select last_live_at::text, (last_live_at + interval '1 hour')::text from dashboard_builds where build = $1`, build).Scan(&lastLive, &end); err != nil {
					t.Fatal(err)
				}
				blockers = append(blockers, fmt.Sprintf("dashboard_builds build '%s' (last_live_at %s): window ends %s", build, lastLive, end))
			}
			if got := censusCount(t, database, ownerLockGateRetiredVersion); got != int64(len(blockers)) {
				t.Fatalf("retirement census counted %d rows, want %d", got, len(blockers))
			}
			before := schemaVersion(t, database)
			migrations := migrationsThrough(t, ownerLockGateRetiredVersion)
			err := database.migrate(ctx, migrations)
			if len(blockers) == 0 {
				if err != nil {
					t.Fatalf("retire the gate: %v", err)
				}
				if got := schemaVersion(t, database); got != ownerLockGateRetiredVersion {
					t.Fatalf("schema version = %d, want %d", got, ownerLockGateRetiredVersion)
				}
				return
			}
			if err == nil {
				t.Fatal("the migration applied over a build at protocol 0 that could still return")
			}
			for _, want := range append(blockers, "Stop those processes and boot again after the latest window end") {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("migration error %q does not contain %q", err, want)
				}
			}
			if got := schemaVersion(t, database); got != before {
				t.Errorf("schema version after refusal = %d, want %d", got, before)
			}
			if got := censusCount(t, database, ownerLockGateRetiredVersion); got != int64(len(blockers)) {
				t.Errorf("the migration changed the census from %d to %d despite refusing", len(blockers), got)
			}
			if _, err := database.Pool.Exec(ctx, `insert into dashboard_builds (build, entry) values ('still-admitted', '')`); err != nil {
				t.Fatalf("a refusal must leave the preceding schema's publish trigger in effect: %v", err)
			}
			if _, err := database.Pool.Exec(ctx, `insert into server_processes (instance) values (gen_random_uuid())`); err != nil {
				t.Fatalf("a refusal must leave the preceding schema's registration trigger in effect: %v", err)
			}
		})
	}
}

func TestTheGateRetirementCensusRunsBeforeDashboardHistoryIsAdded(t *testing.T) {
	t.Parallel()
	const dashboardHistoryVersion = 20261130115613
	database := openMigratedTestStore(t, dashboardHistoryVersion-1)
	ctx := t.Context()
	if _, err := database.Pool.Exec(ctx, `
		insert into dashboard_builds (build, entry) values ('earlier', '');
		insert into server_processes (instance, dashboard_build) values (gen_random_uuid(), 'earlier');
	`); err != nil {
		t.Fatalf("seed a protocol-0 build and process: %v", err)
	}
	var count int64
	if err := database.Pool.QueryRow(ctx, gateRetirementCensusSQL(t)).Scan(&count); err != nil {
		t.Fatalf("take the census on the schema before dashboard history: %v", err)
	}
	if count != 1 {
		t.Errorf("the census counted %d rows, want only the process", count)
	}
}

func gateRetirementCensusSQL(t *testing.T) string {
	t.Helper()
	censusSQL, err := fs.ReadFile(migrationFiles, "migrations/20261202073945_owner_lock_gate_retired.census.sql")
	if err != nil {
		t.Fatal(err)
	}
	return string(censusSQL)
}

func TestTheGateRetirementsWindowsArePruneAgeAndTheMarkHour(t *testing.T) {
	t.Parallel()
	// processes.TestTheOwnerLockLegacyWindowIsThePruneAge ties this value to the registry.
	const processWindow = 70 * time.Minute
	if want := OwnerLockLegacyWindow + time.Hour; processWindow != want {
		t.Errorf("the process guard is %s, want the registry's prune age plus one hour (%s)", processWindow, want)
	}
	migration, err := MigrationText(ownerLockGateRetiredVersion)
	if err != nil {
		t.Fatal(err)
	}
	for _, source := range []struct{ name, sql, lastLive string }{
		{"migration", migration, "last_live_at"},
		{"census", gateRetirementCensusSQL(t), "(pg_catalog.to_jsonb(b)->>'last_live_at')::timestamptz"},
	} {
		for _, predicate := range []string{
			"heartbeat_at > pg_catalog.now() - interval '70 minutes'",
			source.lastLive + " > pg_catalog.now() - interval '1 hour'",
		} {
			if !strings.Contains(source.sql, predicate) {
				t.Errorf("%s must use the guard window in %q", source.name, predicate)
			}
		}
	}
}

func TestTheGateRetirementTouchesOnlyTheTablesItLocks(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openMigratedTestStore(t, ownerLockGateRetiredVersion-1)
	conn, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })
	const path = "migrations/20261202073945_owner_lock_gate_retired.up.sql"
	sql, err := fs.ReadFile(migrationFiles, path)
	if err != nil {
		t.Fatal(err)
	}
	if err := pgmigratetest.CheckTouchedTablesAgainstLocks(ctx, conn, fstest.MapFS{path: {Data: sql}}, "migrations"); err != nil {
		t.Fatal(err)
	}
}
