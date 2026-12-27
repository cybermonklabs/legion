// Package readiness reads the database prerequisites a Dispatch build needs before serving.
package readiness

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	PassDocumentSearchFill         = "document-search-fill"
	PassSessionTitlesFill          = "session-titles-fill"
	PassIssueLastEventFill         = "issue-last-event-fill"
	PassVersionCountsFill          = "version-counts-fill"
	PassTaskRunStartsFill          = "task-run-starts-fill"
	PassIssueSessionsFill          = "issue-sessions-fill"
	PassAgentProjectionFill        = "agent-projection-fill"
	PassUserAgentUnreadFill        = "user-agent-unread-fill"
	PassCommentAnchorArtifactsFill = "comment-anchor-artifacts-fill"
	PassCommentScopeFactsFill      = "comment-scope-facts-fill"
	PassDecisionsPhase1            = "decisions-phase-1"
	PassParentStatusRepair         = "parent-status-repair"
	PassProjectOwners              = "project-owners"
	PassDashboardAssets            = "dashboard-assets"
)

var embeddedMigrations = sync.OnceValues(store.EmbeddedVersions)

// Build identifies the executable and dashboard and the passes their settings require.
type Build struct {
	ReleaseBuild       string
	DashboardBuild     string
	DashboardAssets    []string
	ParentStatusRepair bool
	HoldDecisionsStep  bool
}

// Report lists every missing prerequisite in migration and pass order.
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

// Check reads all prerequisites at the same snapshot, without taking write locks or writing rows.
func Check(ctx context.Context, pool *store.Pool, build Build) (Report, error) {
	migrations, err := embeddedMigrations()
	if err != nil {
		return Report{}, fmt.Errorf("read embedded migrations: %w", err)
	}
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return Report{}, fmt.Errorf("begin the release readiness check: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	recorded, err := recordedVersions(ctx, tx)
	if err != nil {
		return Report{}, err
	}
	var report Report
	for _, migration := range migrations {
		if _, ok := recorded[migration.Version]; !ok {
			report.Missing = append(report.Missing, "migration "+strings.TrimSuffix(migration.Name, ".up.sql"))
		}
	}

	for _, pass := range [...]struct {
		name, table, query string
		args               []any
		skip               bool
	}{
		{name: PassDocumentSearchFill, table: "document_search_backfill",
			query: `select exists (select 1 from public.document_search_backfill where done = true)`},
		{name: PassSessionTitlesFill, table: "session_titles_backfill",
			query: `select not exists (select 1 from public.session_titles_backfill)`},
		{name: PassIssueLastEventFill, table: "release_pass_receipts",
			query: `select exists (select 1 from public.release_pass_receipts where pass = $1 and build = $2)`,
			args:  []any{PassIssueLastEventFill, build.ReleaseBuild}},
		{name: PassVersionCountsFill, table: "release_pass_receipts",
			query: `select exists (select 1 from public.release_pass_receipts where pass = $1 and build = $2)`,
			args:  []any{PassVersionCountsFill, build.ReleaseBuild}},
		{name: PassTaskRunStartsFill, table: "release_pass_receipts",
			query: `select exists (select 1 from public.release_pass_receipts where pass = $1 and build = $2)`,
			args:  []any{PassTaskRunStartsFill, build.ReleaseBuild}},
		{name: PassIssueSessionsFill, table: "issue_sessions_fill",
			query: `select not exists (select 1 from public.issue_sessions_fill)`},
		{name: PassAgentProjectionFill, table: "release_pass_receipts",
			query: `select exists (select 1 from public.release_pass_receipts where pass = $1 and build = $2)`,
			args:  []any{PassAgentProjectionFill, build.ReleaseBuild}},
		{name: PassUserAgentUnreadFill, table: "release_pass_receipts",
			query: `select exists (select 1 from public.release_pass_receipts where pass = $1 and build = $2)`,
			args:  []any{PassUserAgentUnreadFill, build.ReleaseBuild}},
		{name: PassCommentAnchorArtifactsFill, table: "release_pass_receipts",
			query: `select exists (select 1 from public.release_pass_receipts where pass = $1 and build = $2)`,
			args:  []any{PassCommentAnchorArtifactsFill, build.ReleaseBuild}},
		{name: PassCommentScopeFactsFill, table: "release_pass_receipts",
			query: `select exists (select 1 from public.release_pass_receipts where pass = $1 and build = $2)`,
			args:  []any{PassCommentScopeFactsFill, build.ReleaseBuild}},
		{name: PassDecisionsPhase1, table: "release_pass_receipts",
			query: `select exists (select 1 from public.release_pass_receipts where pass = $1 and build = $2)`,
			args:  []any{PassDecisionsPhase1, build.ReleaseBuild}, skip: build.HoldDecisionsStep},
		{name: PassParentStatusRepair, table: "release_pass_receipts",
			query: `select exists (select 1 from public.release_pass_receipts where pass = $1 and build = $2)`,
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

func recordedVersions(ctx context.Context, q store.Queryer) (map[int]struct{}, error) {
	if exists, err := tableExists(ctx, q, "schema_migrations"); err != nil || !exists {
		return nil, err
	}
	rows, err := q.Query(ctx, `select version from public.schema_migrations`)
	if err != nil {
		return nil, fmt.Errorf("read recorded migration versions: %w", err)
	}
	recorded := make(map[int]struct{})
	var version int
	if _, err := pgx.ForEachRow(rows, []any{&version}, func() error {
		recorded[version] = struct{}{}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read recorded migration versions: %w", err)
	}
	return recorded, nil
}

func checkProjectOwners(ctx context.Context, q store.Queryer) (bool, error) {
	found, err := readBool(ctx, q, `select exists (
		select 1 from pg_catalog.pg_attribute where attrelid = to_regclass('public.projects')
			and attname = 'owner' and attnum > 0 and not attisdropped)`)
	if err != nil || !found {
		return false, err
	}
	return readBool(ctx, q, `select not exists (select 1 from public.projects where owner is null)`)
}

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
