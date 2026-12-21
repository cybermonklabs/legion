package store

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

const ownerLockGateRetiredVersion = 20261221015254

func TestTheGateRetirementRefusesToRunWhileABuildAtProtocolZeroCanComeBack(t *testing.T) {
	t.Parallel()
	const (
		instance = "6395764d-79bb-4c00-98d1-4d018a9df885"
		commit   = "earlier-commit"
		build    = "earlier-build"
	)
	// seconds spells d as a Postgres interval in whole seconds.
	seconds := func(d time.Duration) string { return fmt.Sprintf("%d seconds", int64(d/time.Second)) }
	for _, row := range []struct {
		name            string
		startedAge      string // the build's publish; "" seeds one long past the hour
		heartbeatAge    string
		lastLiveAge     string
		deleteProcess   bool
		processBlocks   bool
		dashboardBlocks bool
		arrivalBlocks   bool
	}{
		{name: "live process", heartbeatAge: "0 minutes", processBlocks: true},
		{name: "lapsed but not pruned", heartbeatAge: "11 minutes", processBlocks: true},
		{name: "process just inside the prune-and-mark window", heartbeatAge: seconds(OwnerLockLegacyWindow + time.Hour - time.Minute), processBlocks: true},
		{name: "process beyond the window", heartbeatAge: seconds(OwnerLockLegacyWindow + time.Hour + time.Minute)},
		{name: "late prune still within the window", heartbeatAge: "30 minutes", deleteProcess: true, lastLiveAge: "59 minutes", dashboardBlocks: true},
		{name: "late prune beyond the window", heartbeatAge: "30 minutes", deleteProcess: true, lastLiveAge: "61 minutes"},
		{name: "build with no process", lastLiveAge: "5 minutes", dashboardBlocks: true},
		{name: "both rows hold off retirement", heartbeatAge: "11 minutes", lastLiveAge: "5 minutes", processBlocks: true, dashboardBlocks: true},
		// A build that has published and not registered writes owners under the owner's row
		// alone, so its publish holds off retirement for an hour unless a departure followed it.
		{name: "publish within the hour and not registered", startedAge: "5 minutes", arrivalBlocks: true},
		{name: "publish within the hour after the build's last departure", startedAge: "5 minutes", lastLiveAge: "61 minutes", arrivalBlocks: true},
		{name: "publish beyond the hour and not registered", startedAge: "61 minutes"},
		{name: "publish within the hour that a departure followed", startedAge: "50 minutes", lastLiveAge: "40 minutes", dashboardBlocks: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := t.Context()
			database := openMigratedTestStore(t, ownerLockGateRetiredVersion-1)
			startedAge := row.startedAge
			if startedAge == "" {
				startedAge = "3 hours"
			}
			if _, err := database.Pool.Exec(ctx, `insert into dashboard_builds (build, entry, commit, last_started_at) values ($1, '', $2, now() - $3::text::interval)`,
				build, commit, startedAge); err != nil {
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
				// Check the real trigger stamped the deletion; lastLiveAge then dates it.
				tx, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = tx.Rollback(ctx) }()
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

			// blockingRows counts the protocol-0 rows inside the migration's three guard windows.
			blockingRows := func() int64 {
				t.Helper()
				var count int64
				if err := database.Pool.QueryRow(ctx, `
					select (select count(*) from server_processes
					        where owner_lock_protocol = 0 and heartbeat_at > now() - interval '70 minutes')
					     + (select count(*) from dashboard_builds
					        where owner_lock_protocol = 0 and last_live_at > now() - interval '1 hour')
					     + (select count(*) from dashboard_builds
					        where owner_lock_protocol = 0 and last_started_at > now() - interval '1 hour'
					          and (last_live_at is null or last_live_at < last_started_at))`).Scan(&count); err != nil {
					t.Fatalf("count the protocol-0 rows inside the guard windows: %v", err)
				}
				return count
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
			if row.arrivalBlocks {
				var started, end string
				if err := database.Pool.QueryRow(ctx, `select last_started_at::text, (last_started_at + interval '1 hour')::text from dashboard_builds where build = $1`, build).Scan(&started, &end); err != nil {
					t.Fatal(err)
				}
				blockers = append(blockers, fmt.Sprintf("dashboard_builds build '%s' (last_started_at %s, no departure since): window ends %s", build, started, end))
			}
			if got := blockingRows(); got != int64(len(blockers)) {
				t.Fatalf("the guard windows hold %d protocol-0 rows, want %d", got, len(blockers))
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
			if got := blockingRows(); got != int64(len(blockers)) {
				t.Errorf("the refused migration changed the protocol-0 rows inside the guard windows from %d to %d", len(blockers), got)
			}
			if _, err := database.Pool.Exec(ctx, `insert into dashboard_builds (build, entry) values ('still-admitted', '')`); err != nil {
				t.Fatalf("a refused migration must not install the protocol-0 refusal on dashboard_builds: %v", err)
			}
			if _, err := database.Pool.Exec(ctx, `insert into server_processes (instance) values (gen_random_uuid())`); err != nil {
				t.Fatalf("a refused migration must not install the protocol-0 refusal on server_processes: %v", err)
			}
		})
	}
}
