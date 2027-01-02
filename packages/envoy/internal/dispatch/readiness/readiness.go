// Package readiness reads the database prerequisites a Dispatch build needs before serving.
package readiness

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const (
	PassMovedPostsCopy              = "moved-posts-copy"
	PassMovedPostWritersCopy        = "moved-post-writers-copy"
	PassWorkflowStepOrderFill       = "workflow-step-order-fill"
	PassWorkflowTaskAttemptKeysFill = "workflow-task-attempt-keys-fill"
	PassPersonNodesFill             = "person-nodes-fill"
	PassTextLinksCopy               = "text-links-copy"
	PassParentStatusRepair          = "parent-status-repair"
	PassProjectOwners               = "project-owners"
	PassDashboardAssets             = "dashboard-assets"
)

var embeddedMigrations = sync.OnceValues(store.EmbeddedVersions)

// Build identifies the executable and dashboard and the passes their settings require.
type Build struct {
	ReleaseBuild    string
	DashboardBuild  string   // Empty when the web dist has no index.html.
	DashboardAssets []string // Sorted asset keys from dashboard.ListAssets.
	// ParentStatusRepair is whether DISPATCH_PARENT_STATUS_RULE_PROJECTS lists a project, so that
	// the parent status repair must record its end for this release build.
	ParentStatusRepair bool
}

// Report lists every missing prerequisite: the migrations of the build, those that its baseline covers, then the passes.
type Report struct{ Missing []string }

func (r Report) Ready() bool { return len(r.Missing) == 0 }

// RecordPassReceipt records a completed pass for this release build, renewing its completion time
// if the same pass completed before.
func RecordPassReceipt(ctx context.Context, pool *store.Pool, pass, build string) error {
	if _, err := pool.Exec(ctx, `
		insert into public.release_pass_receipts (pass, build, completed_at) values ($1, $2, now())
		on conflict (pass, build) do update set completed_at = now()`, pass, build); err != nil {
		return fmt.Errorf("record completion of pass %s for build %s: %w", pass, build, err)
	}
	return nil
}

// PassEnded reports whether pass has ended for any release build, this one or an earlier one.
func PassEnded(ctx context.Context, pool *store.Pool, pass string) (bool, error) {
	var ended bool
	if err := pool.QueryRow(ctx, `select exists (select from public.release_pass_receipts where pass = $1)`, pass).Scan(&ended); err != nil {
		return false, fmt.Errorf("read whether pass %s has ended: %w", pass, err)
	}
	return ended, nil
}

// CheckAssets reports whether the dashboard build and all the requested links are stored.
// An empty build has no index.html and needs nothing stored.
func CheckAssets(ctx context.Context, q store.Queryer, dashboardBuild string, assets []string) (bool, error) {
	if dashboardBuild == "" {
		return true, nil
	}
	for _, table := range [...]string{"dashboard_builds", "dashboard_build_assets"} {
		if exists, err := tableExists(ctx, q, table); err != nil || !exists {
			return false, err
		}
	}
	found, err := readBool(ctx, q, `select exists (select 1 from public.dashboard_builds where build = $1)`, dashboardBuild)
	if err != nil {
		return false, fmt.Errorf("read dashboard build %s: %w", dashboardBuild, err)
	}
	if !found || len(assets) == 0 {
		return found, nil
	}

	rows, err := q.Query(ctx, `select path from public.dashboard_build_assets where build = $1`, dashboardBuild)
	if err != nil {
		return false, fmt.Errorf("read links for dashboard build %s: %w", dashboardBuild, err)
	}
	linked := make(map[string]struct{}, len(assets))
	var path string
	if _, err := pgx.ForEachRow(rows, []any{&path}, func() error {
		linked[path] = struct{}{}
		return nil
	}); err != nil {
		return false, fmt.Errorf("read links for dashboard build %s: %w", dashboardBuild, err)
	}
	for _, path := range assets {
		if _, ok := linked[path]; !ok {
			return false, nil
		}
	}
	return true, nil
}

const releasePassReceiptQuery = `select exists (select 1 from public.release_pass_receipts where pass = $1 and build = $2)`

// Check reads all prerequisites at the same snapshot, without taking write locks or writing rows.
func Check(ctx context.Context, pool *store.Pool, build Build) (Report, error) {
	migrations, err := embeddedMigrations()
	if err != nil {
		return Report{}, fmt.Errorf("read embedded migrations: %w", err)
	}
	tx, err := pool.Snapshot(ctx)
	if err != nil {
		return Report{}, fmt.Errorf("begin the release readiness check: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	recorded, err := pgmigrate.RecordedVersions(ctx, tx, "schema_migrations")
	if err != nil {
		return Report{}, err
	}
	var report Report
	for _, migration := range pgmigrate.Unrecorded(migrations, recorded) {
		// Name already includes the version, including the leading zeros of numbered files.
		report.Missing = append(report.Missing, "migration "+strings.TrimSuffix(migration.Name, ".up.sql"))
	}
	for _, version := range pgmigrate.MissingCovers(migrations, recorded) {
		report.Missing = append(report.Missing, "migration "+strconv.Itoa(version))
	}

	for _, pass := range [...]struct {
		name, table, query string
		args               []any
		skip               bool
	}{
		{name: PassMovedPostsCopy, table: "moved_posts_copy",
			query: `select exists (select 1 from public.moved_posts_copy where done)`},
		// The pass that met a time limit leaves its row open and no receipt. Nothing that the server does needs what is left.
		{name: PassMovedPostWritersCopy, table: "release_pass_receipts",
			query: `select exists (select 1 from public.release_pass_receipts where pass = $1 and build = $2)
				or exists (select 1 from public.key_fills where table_name = $3 and done_at is null)`,
			args: []any{PassMovedPostWritersCopy, build.ReleaseBuild, store.MovedPostWritersStep}},
		{name: PassWorkflowStepOrderFill, table: "workflow_step_fill",
			query: `select exists (select 1 from public.workflow_step_fill where singleton and done)`},
		{name: PassWorkflowTaskAttemptKeysFill, table: "workflow_task_attempt_keys_fill",
			query: store.WorkflowTaskAttemptKeysReadySQL},
		{name: PassPersonNodesFill, table: "release_pass_receipts",
			query: releasePassReceiptQuery,
			args:  []any{PassPersonNodesFill, build.ReleaseBuild}},
		{name: PassTextLinksCopy, table: "text_links",
			query: `select not exists (select from public.table_copies where copy = $1 and copied_at is null and ended_at is null)
				and not exists (select from public.text_links l where l.to_kind = any($2::text[])
					and not exists (select from public.table_copy_open o where o.copy = $1 and o.kind = l.from_kind and o.id = l.from_id::text))`,
			args: []any{refs.TextLinksCopy, graphstore.PartFactKinds()}},
		{name: PassParentStatusRepair, table: "release_pass_receipts",
			query: releasePassReceiptQuery,
			args:  []any{PassParentStatusRepair, build.ReleaseBuild}, skip: !build.ParentStatusRepair},
	} {
		if pass.skip {
			continue
		}
		ok, err := tableExists(ctx, tx, pass.table)
		if err == nil && ok {
			ok, err = readBool(ctx, tx, pass.query, pass.args...)
		}
		if err != nil {
			return Report{}, fmt.Errorf("check pass %s: %w", pass.name, err)
		}
		if !ok {
			report.Missing = append(report.Missing, "pass "+pass.name)
		}
	}

	owners, err := checkProjectOwners(ctx, tx)
	if err != nil {
		return Report{}, fmt.Errorf("check pass %s: %w", PassProjectOwners, err)
	}
	if !owners {
		report.Missing = append(report.Missing, "pass "+PassProjectOwners)
	}
	assets, err := CheckAssets(ctx, tx, build.DashboardBuild, build.DashboardAssets)
	if err != nil {
		return Report{}, err
	}
	if !assets {
		report.Missing = append(report.Missing, "assets")
	}
	return report, nil
}

func checkProjectOwners(ctx context.Context, q store.Queryer) (bool, error) {
	// The projects table predates its owner column. If either is absent, the pass is not ready.
	found, err := readBool(ctx, q, `select exists (
		select 1 from pg_catalog.pg_attribute where attrelid = to_regclass('public.projects')
			and attname = 'owner' and attnum > 0 and not attisdropped)`)
	if err != nil || !found {
		return false, err
	}
	return readBool(ctx, q, `select not exists (select 1 from public.projects where owner is null)`)
}

// A check for a missing table must run as a separate statement: Postgres resolves names before
// evaluating a query's conditions, and a reference to a missing table would abort the snapshot.
func tableExists(ctx context.Context, q store.Queryer, table string) (bool, error) {
	found, err := readBool(ctx, q, `select to_regclass($1) is not null`, "public."+table)
	if err != nil {
		return false, fmt.Errorf("check whether %s exists: %w", table, err)
	}
	return found, nil
}

func readBool(ctx context.Context, q store.Queryer, query string, args ...any) (bool, error) {
	var value bool
	err := q.QueryRow(ctx, query, args...).Scan(&value)
	return value, err
}
