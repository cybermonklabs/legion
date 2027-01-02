//go:build testhooks

package readiness_test

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/readiness"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

func TestMain(m *testing.M) {
	storetest.SetDefaultParallel()
	os.Exit(storetest.Main(m))
}

const (
	middleVersion = 20261223213700
	middleMissing = "migration 20261223213700_issues_project_status"
	newerVersion  = 99991231235959
	noRepair      = "delete from release_pass_receipts where pass = 'parent-status-repair'"
	noWriters     = "delete from release_pass_receipts where pass = 'moved-post-writers-copy'"
	oldNameLink   = "select set_config('dispatch.copy_mirrors', 'on', true); insert into text_links (from_kind, from_id, block_id, kind, to_kind, to_id, created_at) values ('comment', gen_random_uuid(), 'b1', 'mentions', 'ask_block', 'ask/1#question', now())"
	noNodes       = "delete from release_pass_receipts where pass = 'person-nodes-fill'"
)

var readinessCases = []struct {
	name, change, missing string
	configure             func(*readiness.Build)
	copy                  bool
}{
	{name: "every prerequisite met"},
	{name: "moved posts copy record absent", change: `drop table moved_posts_copy`, missing: "pass moved-posts-copy"},
	{name: "moved posts copy past its last batch and not marked", change: `update moved_posts_copy set step = '', cursor = null, done = false`,
		copy: true, missing: "pass moved-posts-copy"},
	{name: "middle migration unrecorded", change: `delete from schema_migrations where version = 20261223213700`, missing: middleMissing},
	{name: "version from a newer build", change: `insert into schema_migrations (version) values (99991231235959)`},
	{name: "moved post writers receipt absent", change: noWriters, missing: "pass moved-post-writers-copy"},
	{name: "moved post writers receipt for another build", change: `update release_pass_receipts set build = 'another-release' where pass = 'moved-post-writers-copy'`, missing: "pass moved-post-writers-copy"},
	{name: "moved post writers receipt absent and the row left open by the pass", change: noWriters + `; insert into key_fills (table_name) values ('moved_post_writers') on conflict (table_name) do update set done_at = null`},
	{name: "workflow step order fill incomplete", change: `update workflow_step_fill set done = false`, missing: "pass workflow-step-order-fill"},
	{name: "workflow task attempt keys fill incomplete", change: `update workflow_task_attempt_keys_fill set done = false`, missing: attemptKeysPass},
	{name: "workflow task attempt keys insert trigger disabled", change: `alter table workflow_task_attempts disable trigger workflow_task_attempt_keys_insert`, missing: attemptKeysPass},
	{name: "workflow task attempt keys update trigger origin only", change: `alter table workflow_task_attempts enable trigger workflow_task_attempt_keys_update`, missing: attemptKeysPass},
	{name: "workflow task attempt keys delete trigger replica only", change: `alter table workflow_task_attempts enable replica trigger workflow_task_attempt_keys_delete`, missing: attemptKeysPass},
	{name: "person nodes receipt absent", change: noNodes, missing: "pass person-nodes-fill"},
	{name: "person nodes receipt for another build", change: `update release_pass_receipts set build = 'another-release' where pass = 'person-nodes-fill'`, missing: "pass person-nodes-fill"},
	{name: "links not copied", change: `update table_copies set copied_at = null where copy = 'text_links'`, missing: "pass text-links-copy"},
	{name: "links not copied and the copy ended for good", change: `update table_copies set copied_at = null, ended_at = now() where copy = 'text_links'`},
	{name: "a link has a name of the release before", change: oldNameLink, missing: "pass text-links-copy"},
	{name: "a link of an open text has a name of the release before", change: oldNameLink + `;
			insert into table_copy_open (copy, kind, id, why, detail) select 'text_links', from_kind, from_id::text, 'to_build', 'names' from text_links where to_kind = 'ask_block'`},
	{name: "no copy of the links", change: `delete from table_copies where copy = 'text_links'`},
	{name: "parent status repair receipt absent", change: noRepair, missing: "pass parent-status-repair"},
	{name: "parent status repair receipt absent with no dashboard index", change: noRepair, missing: "pass parent-status-repair", configure: func(build *readiness.Build) { build.DashboardBuild = "" }},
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
	t.Run("receipts table absent", func(t *testing.T) {
		t.Parallel()
		database, build := readyBuild(t)
		exec(t, database, `drop table release_pass_receipts`)
		requireMissing(t, database, build, "pass moved-post-writers-copy", "pass person-nodes-fill", "pass parent-status-repair")
	})
	t.Run("migration that the baseline covers unrecorded", func(t *testing.T) {
		t.Parallel()
		database, build := readyBuild(t)
		exec(t, database, `delete from schema_migrations where version = 20261211125128`)
		requireMissing(t, database, build, "migration 20261211125128")
	})
	for _, tc := range readinessCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			database, build := readyBuild(t)
			if tc.change != "" {
				exec(t, database, tc.change)
			}
			if tc.copy {
				if _, err := store.CopyMovedPosts(t.Context(), database.Pool, store.MovedPostsCopy{}); err != nil {
					t.Fatalf("run the copy of the moved posts: %v", err)
				}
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

// readyBuild starts with all the records and links the checker needs.
func readyBuild(t *testing.T) (*store.Store, readiness.Build) {
	t.Helper()
	database := storetest.Open(t)
	facts.LetRowsDiffer(t, database.Pool)
	build := readiness.Build{
		ReleaseBuild:       "release",
		DashboardBuild:     "dashboard",
		DashboardAssets:    []string{"assets/main.js", "assets/style.css"},
		ParentStatusRepair: true,
	}
	exec(t, database, `insert into dashboard_builds (build, entry, owner_lock_protocol) values ('dashboard', 'assets/main.js', $1)`,
		store.OwnerLockProtocol)
	exec(t, database, `
		insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'owner');
		insert into dashboard_assets (path, content, size, sha256)
			select path, ''::bytea, 0, sha256(''::bytea)
			from unnest(array['assets/main.js', 'assets/style.css', 'assets/other.js']) as paths(path);
		insert into dashboard_build_assets (build, path)
			values ('dashboard', 'assets/main.js'), ('dashboard', 'assets/style.css')`)
	for _, pass := range []string{readiness.PassMovedPostWritersCopy, readiness.PassPersonNodesFill, readiness.PassParentStatusRepair} {
		if err := readiness.RecordPassReceipt(t.Context(), database.Pool, pass, build.ReleaseBuild); err != nil {
			t.Fatal(err)
		}
	}
	exec(t, database, `update table_copies set copied_at = now() where copy = 'text_links'`)
	if err := database.FillWorkflowStepOrder(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := database.FillWorkflowTaskAttemptKeys(t.Context()); err != nil {
		t.Fatal(err)
	}
	return database, build
}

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
