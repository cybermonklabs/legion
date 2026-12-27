package store

import (
	"fmt"
	"maps"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

const (
	attributeSecondPullRequest = `update pull_request_heads set issue_key = 'KEYCASE-2' where number = 2`
	moveSecondIssue            = `update pull_request_heads set issue_key = 'GAMMA-3' where number = 2`
	pullRequestTargetRows      = `
		select 'pull_request_heads ' || number as place, to_jsonb(t) as held from pull_request_heads t
		union all select 'ci_workflow_runs ' || run_id, to_jsonb(t) from ci_workflow_runs t
		union all select 'delivery_runs ' || run_id, to_jsonb(t) from delivery_runs t
		union all select 'delivery_run_jobs ' || run_id, to_jsonb(t) from delivery_run_jobs t
		union all select 'delivery_changes ' || kind, to_jsonb(t) from delivery_changes t where kind in ('run', 'run_job')`
)

func seedPullRequestTargets(t *testing.T, database *Store) {
	t.Helper()
	seedContentProjects(t, database)
	changeRow(t, database, `
		insert into issues (key, project_key, number, title, rank, created_by)
			values ('GAMMA-3', 'GAMMA', 3, 'Gamma pull request target', '00000000000000000003', '{"kind":"user","id":"carol"}');
		insert into repo_projects (repo, project, created_by) values ('acme/widgets', 'ALPHA', '{"kind":"user","id":"carol"}');
		insert into pull_request_heads (repo, number, head_sha, state, issue_key) values
			('acme/widgets', 1, 'shared', 'open', 'KEYCASE-1'),
			('acme/widgets', 2, 'shared', 'open', null),
			('acme/widgets', 3, 'alone', 'open', 'KEYCASE-1');
		insert into ci_workflow_runs (run_id, run_attempt, check_suite_id, repo, head_sha, path, event, status, updated_at,
			first_stored_at, last_message_at, stream_seq, stream_epoch, delivery) values
			(10, 1, 1, 'Acme/Widgets', 'shared', 'ci.yaml', 'pull_request', 'completed', now(), now(), now(), 1, 1, 'shared'),
			(30, 1, 3, 'Acme/Widgets', 'alone', 'ci.yaml', 'pull_request', 'completed', now(), now(), now(), 3, 1, 'alone');
		insert into delivery_runs (repo, run_id, kind, pr_number, head_sha, head_commit_at, started_at, url)
			values ('acme/widgets', 20, 'pr_checks', 2, 'shared', now(), now(), 'https://github.com/acme/widgets/actions/runs/20');
		insert into delivery_run_jobs (repo, run_id, name) values ('acme/widgets', 20, 'build')`)
}

func pullRequestTargetProblems(t *testing.T, q Queryer, shared, second string) []string {
	t.Helper()
	held := map[string]string{}
	if err := q.QueryRow(t.Context(), `select jsonb_object_agg(place, concat_ws(' ',
		held ->> 'target_project_keys', held ->> 'target_owner_required', held ->> 'target_parties',
		held ->> 'project_key', held ->> 'owner', held ->> 'parties')) from (`+pullRequestTargetRows+`) stored`).Scan(&held); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"pull_request_heads 1":     `["SEEDA"] false []`,
		"pull_request_heads 2":     second + ` false []`,
		"pull_request_heads 3":     `["SEEDA"] false []`,
		"ci_workflow_runs 10":      shared + ` false []`,
		"ci_workflow_runs 30":      `["SEEDA"] false []`,
		"delivery_runs 20":         second + ` false []`,
		"delivery_run_jobs 20":     second + ` false []`,
		"delivery_changes run":     second + ` false []`,
		"delivery_changes run_job": second + ` false []`,
	}
	var problems []string
	for _, place := range slices.Sorted(maps.Keys(want)) {
		if held[place] != want[place] {
			problems = append(problems, fmt.Sprintf("%s holds %q, want %q", place, held[place], want[place]))
		}
	}
	return problems
}

func pullRequestTargetSources(t *testing.T, q Queryer) string {
	t.Helper()
	var held string
	if err := q.QueryRow(t.Context(), `select jsonb_agg(held - array['issue_key', 'target_project_keys', 'target_owner_required', 'target_parties',
		'copied_project_keys', 'copied_owner_required', 'copied_parties'] order by place)::text from (`+pullRequestTargetRows+`) stored`).Scan(&held); err != nil {
		t.Fatal(err)
	}
	return held
}

func TestPullRequestTargetsReachEveryRunThroughTheInstalledStages(t *testing.T) {
	t.Parallel()
	for _, stage := range []struct {
		name    string
		version int
	}{
		{"graph stage", 20261225204641},
		{"newest schema", latestVersion},
	} {
		t.Run(stage.name, func(t *testing.T) {
			t.Parallel()
			database := openMigratedTestStore(t, stage.version)
			require := func(when string, q Queryer, shared, second string) {
				t.Helper()
				for _, problem := range pullRequestTargetProblems(t, q, shared, second) {
					t.Errorf("%s: %s", when, problem)
				}
			}
			seedPullRequestTargets(t, database)
			require("after the inserts", database.Pool, `["SEEDA"]`, `[]`)
			changeRow(t, database, attributeSecondPullRequest)
			require("after the late attribution", database.Pool, `["SEEDA", "SEEDB"]`, `["SEEDB"]`)
			before := pullRequestTargetSources(t, database.Pool)
			tx, err := database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(t.Context())
			if _, err := tx.Exec(t.Context(), moveSecondIssue); err != nil {
				t.Fatal(err)
			}
			require("inside the re-attributing transaction", tx, `["GAMMA", "SEEDA"]`, `["GAMMA"]`)
			if err := tx.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
			require("after the re-attribution rolls back", database.Pool, `["SEEDA", "SEEDB"]`, `["SEEDB"]`)
			changeRow(t, database, moveSecondIssue)
			require("after the re-attribution commits", database.Pool, `["GAMMA", "SEEDA"]`, `["GAMMA"]`)
			if after := pullRequestTargetSources(t, database.Pool); after != before {
				t.Errorf("the re-attribution changed more than the targets: %s, before %s", after, before)
			}
		})
	}
}

func TestPullRequestTargetsShowAStageWithoutATableOrItsPropagation(t *testing.T) {
	t.Parallel()
	for _, control := range []struct{ name, omitted, held string }{
		{"stage without the runs", "ci_workflow_runs", ``},
		{"stage without the pull requests", "pull_request_heads", `[] false []`},
		{"pull requests that do not propagate", "", `["SEEDA"] false []`},
	} {
		t.Run(control.name, func(t *testing.T) {
			t.Parallel()
			database := openMigratedTestStore(t, 20261225204641)
			if control.omitted == "" {
				changeRow(t, database, `drop trigger zz_row_security_propagate on pull_request_heads`)
			} else {
				classes, tables := graphStageRegistry()
				omitted := classes[control.omitted]
				omitted.TargetOnly = false
				classes[control.omitted] = omitted
				statements, err := rowSecuritySQL(classes, slices.DeleteFunc(tables, func(name string) bool { return name == control.omitted }))
				if err != nil {
					t.Fatal(err)
				}
				for _, trigger := range []string{"zz_row_security_stamp", "zz_row_security_stamp_unfilled", "zz_row_security_propagate"} {
					changeRow(t, database, "drop trigger if exists "+trigger+" on public."+control.omitted)
				}
				changeRow(t, database, statements.Stamps)
			}
			seedPullRequestTargets(t, database)
			changeRow(t, database, attributeSecondPullRequest)
			problems := pullRequestTargetProblems(t, database.Pool, `["SEEDA", "SEEDB"]`, `["SEEDB"]`)
			if want := fmt.Sprintf("ci_workflow_runs 10 holds %q, want %q", control.held, `["SEEDA", "SEEDB"] false []`); !slices.Contains(problems, want) {
				t.Errorf("the comparison finds %q, want %q", problems, want)
			}
		})
	}
}

func TestEveryTargetOnlyTableFillsItsTargetsAndTakesNoPolicy(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	var names []string
	for name, table := range RowSecurityClasses {
		if table.TargetOnly {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	changeRow(t, database, `
		insert into merge_bot_tree_checks (repo, id, kind, head_sha, head_ref, base_sha, members, state)
		values ('acme/widgets', '96000000-0000-4000-8000-000000000001', 'merge_group', 'shared', 'refs/heads/queue', 'base', '[{"number":1}]', 'binding');
		insert into merge_window_events (repo, number, head, kind, source, source_id, event_at)
		values ('acme/widgets', 1, 'shared', 'head', 'github', 'seed-1', now())`)
	relationshipSeed(t, database, names)
	unfilled := func() []string {
		t.Helper()
		var left []string
		for _, name := range names {
			relation := pgx.Identifier{"public", name}.Sanitize()
			changeRow(t, database, "alter table "+relation+" disable trigger user; update "+relation+
				" set target_project_keys = null, target_owner_required = null, target_parties = null; alter table "+relation+
				" enable trigger user; update "+relation+" set repo = repo")
			keys, err := RowSecurityExpectedKeys(RowSecurityClasses, name)
			if err != nil {
				t.Fatal(err)
			}
			var unfinished bool
			if err := database.Pool.QueryRow(t.Context(), "select count(*) = 0 or bool_or(t.target_project_keys is null or "+
				"(t.target_project_keys, t.target_owner_required, t.target_parties) is distinct from "+
				"(k.key_target_project_keys, k.key_target_owner_required, k.key_target_parties)) from "+
				relation+" t cross join lateral ("+keys+") k").Scan(&unfinished); err != nil {
				t.Fatalf("read the targets of %s: %v", name, err)
			}
			if unfinished {
				left = append(left, name)
			}
		}
		return left
	}
	if left := unfilled(); len(left) != 0 {
		t.Errorf("an ordinary update leaves the targets of %v unfilled", left)
	}
	for _, name := range names {
		var secured bool
		if err := database.Pool.QueryRow(t.Context(), `select c.relrowsecurity or exists (select from pg_policy p where p.polrelid = c.oid)
			from pg_class c where c.oid = ('public.' || $1)::regclass`, name).Scan(&secured); err != nil || secured {
			t.Errorf("target-only %s takes a row policy (%v)", name, err)
		}
	}
	changeRow(t, database, `drop trigger zz_row_security_stamp on pull_request_reviews; drop trigger zz_row_security_stamp_unfilled on pull_request_reviews`)
	if left := unfilled(); !slices.Equal(left, []string{"pull_request_reviews"}) {
		t.Errorf("without the stamp of pull_request_reviews, %v stay unfilled, want it alone", left)
	}
}

func TestTreeCheckMembersOfAnyShapeKeepTheirPullRequests(t *testing.T) {
	database := openMigratedTestStore(t, 20261225204641)
	changeRow(t, database, `insert into projects (key, name, default_assignee) values ('SHAPEP', 'Shape', 'shape');
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('SHAPEP-1', 'SHAPEP', 1, 'Shape', '{"kind":"user","id":"shape"}', 'U');
		insert into pull_request_heads (repo, number, head_sha, head_ref, state, issue_key, attribution_source)
		values ('acme/widgets', 8, 'member', 'work', 'open', 'SHAPEP-1', 'branch')`)
	for index, check := range []struct {
		members string
		want    []string
	}{
		{`[{"number": 8}]`, []string{"SHAPEP"}},
		{`[{"number": "8"}, {"number": "none"}, {"number": 8.5}]`, []string{"SHAPEP"}},
		{`[{"number": 99999999999999999999}, 8, "8", null, [8]]`, []string{}},
		{`{"number": 8}`, []string{}},
		{`"8"`, []string{}},
		{`null`, []string{}},
	} {
		id := fmt.Sprintf("96000000-0000-4000-8000-%012d", index+1)
		changeRow(t, database, `insert into merge_bot_tree_checks (repo, id, kind, head_sha, head_ref, base_sha, members, state)
			values ('acme/widgets', $1::text::uuid, 'merge_group', $1::text, 'refs/heads/queue', 'base', $2::jsonb, 'binding')`, id, check.members)
		var held []string
		if err := database.Pool.QueryRow(t.Context(), `select target_project_keys from merge_bot_tree_checks where id = $1::uuid`, id).Scan(&held); err != nil {
			t.Fatal(err)
		}
		if held == nil || !slices.Equal(held, check.want) {
			t.Errorf("members %s targets %#v, want %v", check.members, held, check.want)
		}
	}
}
