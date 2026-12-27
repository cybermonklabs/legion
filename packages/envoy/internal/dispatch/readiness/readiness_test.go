package readiness_test

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/readiness"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestMain(m *testing.M) {
	storetest.SetDefaultParallel()
	os.Exit(storetest.Main(m))
}

const (
	middleVersion = 136
	middleMissing = "migration 0136_dashboard_assets"
	newerVersion  = 99991231235959
	noRepair      = "delete from release_pass_receipts where pass = 'parent-status-repair'"
	noDecisions   = "delete from release_pass_receipts where pass = 'decisions-phase-1'"
	noCounts      = "delete from release_pass_receipts where pass = 'version-counts-fill'"
	noLastEvent   = "delete from release_pass_receipts where pass = 'issue-last-event-fill'"
)

var readinessCases = []struct {
	name, change, missing string
	configure             func(*readiness.Build)
}{
	{name: "every prerequisite met"},
	{name: "middle migration unrecorded", change: `delete from schema_migrations where version = 136`, missing: middleMissing},
	{name: "version from a newer build", change: `insert into schema_migrations (version) values (99991231235959)`},
	{name: "document search row absent", change: `delete from document_search_backfill`, missing: "pass document-search-fill"},
	{name: "document search incomplete", change: `update document_search_backfill set done = false`, missing: "pass document-search-fill"},
	{name: "session titles row present", change: `insert into session_titles_backfill default values`, missing: "pass session-titles-fill"},
	{name: "session titles table absent", change: `drop table session_titles_backfill`, missing: "pass session-titles-fill"},
	{name: "issue last event receipt absent", change: noLastEvent, missing: "pass issue-last-event-fill"},
	{name: "issue last event receipt for another build", change: `update release_pass_receipts set build = 'another-release' where pass = 'issue-last-event-fill'`, missing: "pass issue-last-event-fill"},
	{name: "version counts receipt absent", change: noCounts, missing: "pass version-counts-fill"},
	{name: "version counts receipt for another build", change: `update release_pass_receipts set build = 'another-release' where pass = 'version-counts-fill'`, missing: "pass version-counts-fill"},
	{name: "task run starts receipt absent", change: `delete from release_pass_receipts where pass = 'task-run-starts-fill'`, missing: "pass task-run-starts-fill"},
	{name: "task run starts receipt for another build", change: `update release_pass_receipts set build = 'another-release' where pass = 'task-run-starts-fill'`, missing: "pass task-run-starts-fill"},
	{name: "issue sessions row present", change: `insert into issue_sessions_fill default values`, missing: "pass issue-sessions-fill"},
	{name: "issue sessions table absent", change: `drop table issue_sessions_fill`, missing: "pass issue-sessions-fill"},
	{name: "agent projection receipt absent", change: `delete from release_pass_receipts where pass = 'agent-projection-fill'`, missing: "pass agent-projection-fill"},
	{name: "agent projection receipt for another build", change: `update release_pass_receipts set build = 'another-release' where pass = 'agent-projection-fill'`, missing: "pass agent-projection-fill"},
	{name: "unread counter receipt absent", change: `delete from release_pass_receipts where pass = 'user-agent-unread-fill'`, missing: "pass user-agent-unread-fill"},
	{name: "unread counter receipt for another build", change: `update release_pass_receipts set build = 'another-release' where pass = 'user-agent-unread-fill'`, missing: "pass user-agent-unread-fill"},
	{name: "comment anchors receipt absent", change: `delete from release_pass_receipts where pass = 'comment-anchor-artifacts-fill'`, missing: "pass comment-anchor-artifacts-fill"},
	{name: "comment anchors receipt for another build", change: `update release_pass_receipts set build = 'another-release' where pass = 'comment-anchor-artifacts-fill'`, missing: "pass comment-anchor-artifacts-fill"},
	{name: "comment scope receipt absent", change: `delete from release_pass_receipts where pass = 'comment-scope-facts-fill'`, missing: "pass comment-scope-facts-fill"},
	{name: "comment scope receipt for another build", change: `update release_pass_receipts set build = 'another-release' where pass = 'comment-scope-facts-fill'`, missing: "pass comment-scope-facts-fill"},
	{name: "issue sessions incomplete with no dashboard index", change: `insert into issue_sessions_fill default values`, missing: "pass issue-sessions-fill", configure: func(build *readiness.Build) { build.DashboardBuild = "" }},
	{name: "decisions receipt absent", change: noDecisions, missing: "pass decisions-phase-1"},
	{name: "decisions receipt for another build", change: `update release_pass_receipts set build = 'another-release' where pass = 'decisions-phase-1'`, missing: "pass decisions-phase-1"},
	{name: "old writer added an ask after the receipt", change: unmarkedAsk},
	{name: "decisions step held", change: noDecisions, configure: func(build *readiness.Build) { build.HoldDecisionsStep = true }},
	{name: "parent status repair receipt absent", change: noRepair, missing: "pass parent-status-repair"},
	{name: "parent status repair receipt for another build", change: `update release_pass_receipts set build = 'another-release' where pass = 'parent-status-repair'`, missing: "pass parent-status-repair"},
	{name: "parent status repair not required", change: noRepair, configure: func(build *readiness.Build) { build.ParentStatusRepair = false }},
	{name: "ownerless project", change: `
			alter table projects disable trigger projects_owner_from_default;
			insert into projects (key, name, default_assignee) values ('OTHER', 'Other Project', 'unregistered')`, missing: "pass project-owners"},
	{name: "projects table predates the owner column", change: `alter table projects drop column owner cascade`, missing: "pass project-owners"},
	{name: "no projects", change: `delete from projects`},
	{name: "dashboard build row absent", change: `delete from dashboard_builds`, missing: "assets"},
	{name: "dashboard asset link absent", change: `delete from dashboard_build_assets where path = 'assets/main.js'`, missing: "assets"},
	{name: "dashboard links another path", change: `update dashboard_build_assets set path = 'assets/other.js' where path = 'assets/main.js'`, missing: "assets"},
	{name: "dashboard build has no assets", change: `delete from dashboard_build_assets`, configure: func(build *readiness.Build) { build.DashboardAssets = nil }},
	{name: "no dashboard index", change: `drop table dashboard_build_assets, dashboard_builds`, configure: func(build *readiness.Build) { build.DashboardBuild = "" }},
}

func TestReadinessNamesEachIncompletePrerequisite(t *testing.T) {
	t.Parallel()
	for _, tc := range readinessCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			database, build := readyBuild(t)
			if tc.change != "" {
				exec(t, database, tc.change)
			}
			if tc.configure != nil {
				tc.configure(&build)
			}
			if tc.missing == "" {
				requireMissing(t, database, build)
			} else {
				requireMissing(t, database, build, tc.missing)
			}
		})
	}
}

func TestReadinessNamesEveryMissingPrerequisiteAtOnce(t *testing.T) {
	t.Parallel()
	database := storetest.OpenFrom(t, "readiness: no migrations", func(string) error { return nil })
	versions, err := store.EmbeddedVersions()
	if err != nil {
		t.Fatal(err)
	}
	want := make([]string, 0, len(versions))
	for _, migration := range versions {
		want = append(want, "migration "+strings.TrimSuffix(migration.Name, ".up.sql"))
	}
	for _, tc := range readinessCases {
		if tc.missing != "" && !slices.Contains(want, tc.missing) {
			want = append(want, tc.missing)
		}
	}
	requireMissing(t, database, readiness.Build{ReleaseBuild: "release", DashboardBuild: "dashboard", ParentStatusRepair: true}, want...)
}

func TestReadinessAcceptsMigrationsANewerBuildAdded(t *testing.T) {
	t.Parallel()
	database, build := readyBuild(t)
	exec(t, database, `insert into schema_migrations (version) values ($1)`, newerVersion)
	requireMissing(t, database, build)
}

func TestReadinessReadsAMiddleMigrationNotTheHighest(t *testing.T) {
	t.Parallel()
	database, build := readyBuild(t)
	exec(t, database, `delete from schema_migrations where version = $1`, middleVersion)
	requireMissing(t, database, build, middleMissing)
}

func TestReadinessReadsTheDecisionsRecordNotTheOwedRows(t *testing.T) {
	t.Parallel()
	database, build := readyBuild(t)
	exec(t, database, unmarkedAsk)
	owed, err := graphcensus.AsksOwed(t.Context(), database)
	if err != nil || !owed {
		t.Fatalf("the older writer must leave graph backfill work: owed=%t, err=%v", owed, err)
	}
	requireMissing(t, database, build)

	exec(t, database, noDecisions)
	requireMissing(t, database, build, "pass decisions-phase-1")
}

func readyBuild(t *testing.T) (*store.Store, readiness.Build) {
	t.Helper()
	database := storetest.Open(t)
	build := readiness.Build{
		ReleaseBuild:       "release",
		DashboardBuild:     "dashboard",
		DashboardAssets:    []string{"assets/main.js", "assets/style.css"},
		ParentStatusRepair: true,
	}
	exec(t, database, `insert into dashboard_builds (build, entry, owner_lock_protocol) values ('dashboard', 'assets/main.js', $1)`,
		store.OwnerLockProtocol)
	exec(t, database, `
		update document_search_backfill set done = true;
		delete from session_titles_backfill;
		delete from issue_sessions_fill;
		insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'owner');
		insert into dashboard_assets (path, content, size, sha256)
			select path, ''::bytea, 0, sha256(''::bytea)
			from unnest(array['assets/main.js', 'assets/style.css', 'assets/other.js']) as paths(path);
		insert into dashboard_build_assets (build, path)
			values ('dashboard', 'assets/main.js'), ('dashboard', 'assets/style.css')`)
	for _, pass := range []string{readiness.PassIssueLastEventFill, readiness.PassVersionCountsFill, readiness.PassTaskRunStartsFill,
		readiness.PassAgentProjectionFill, readiness.PassUserAgentUnreadFill, readiness.PassCommentAnchorArtifactsFill,
		readiness.PassCommentScopeFactsFill,
		readiness.PassDecisionsPhase1, readiness.PassParentStatusRepair} {
		if err := readiness.RecordPassReceipt(t.Context(), database.Pool, pass, build.ReleaseBuild); err != nil {
			t.Fatal(err)
		}
	}
	return database, build
}

const unmarkedAsk = `
	insert into issues (key, project_key, number, title, created_by, rank)
		values ('CORE-1', 'CORE', 1, 'An issue', '{"kind":"session","id":"older"}', 'U');
	insert into asks (issue_key, author, question)
		values ('CORE-1', '{"kind":"session","id":"older"}', 'An ask from an older build?')`

func requireMissing(t *testing.T, database *store.Store, build readiness.Build, want ...string) {
	t.Helper()
	report, err := readiness.Check(t.Context(), database.Pool, build)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(report.Missing, want) || report.Ready() != (len(want) == 0) {
		t.Errorf("readiness = %t, missing %q; want %t, missing %q", report.Ready(), report.Missing, len(want) == 0, want)
	}
}

func exec(t *testing.T, database *store.Store, statement string, args ...any) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), statement, args...); err != nil {
		t.Fatalf("set up readiness fixture: %v", err)
	}
}
