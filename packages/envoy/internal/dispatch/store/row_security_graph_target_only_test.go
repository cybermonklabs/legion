package store

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

const (
	attributeSecondPullRequest = `update pull_request_heads set issue_key = 'KEYCASE-2' where number = 2`
	moveSecondPullRequest      = `update pull_request_heads set issue_key = 'KEYCASE-3' where number = 2`

	pullRequestTargetMetadata = `array['target_project_keys', 'target_owner_required', 'target_parties',
		'copied_project_keys', 'copied_owner_required', 'copied_parties', 'source_rule_required', 'words_unread',
		'item_claim_issue_keys', 'item_claims_unread', 'item_own_claimed', 'item_words_unread']`

	pullRequestTargetRows = `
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

func seedMoveIssues(t *testing.T, database *Store) {
	t.Helper()
	changeRow(t, database, `insert into issues (key, project_key, number, title, rank, created_by) values
		('KEYCASE-3', 'GAMMA', 3, 'gamma source control', '00000000000000000003', '{"kind":"user","id":"carol"}'),
		('KEYCASE-4', 'BETA', 4, 'beta source control', '00000000000000000004', '{"kind":"user","id":"carol"}')`)
}

// pullRequestTargetProblems compares the stored keys of the seeded rows. rule is what each of them holds as
// source_rule_required, or empty at a stage without that column.
func pullRequestTargetProblems(t *testing.T, q Queryer, rule, first, shared, second string) []string {
	t.Helper()
	held := map[string]string{}
	if err := q.QueryRow(t.Context(), `select jsonb_object_agg(place, concat_ws(' ',
		held ->> 'target_project_keys', held ->> 'target_owner_required', held ->> 'target_parties',
		held ->> 'project_key', held ->> 'owner', held ->> 'parties', held ->> 'source_rule_required')) from (`+pullRequestTargetRows+`) stored`).Scan(&held); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"pull_request_heads 1":     first + ` false []`,
		"pull_request_heads 2":     second + ` false []`,
		"pull_request_heads 3":     first + ` false []`,
		"ci_workflow_runs 10":      shared + ` false []`,
		"ci_workflow_runs 30":      first + ` false []`,
		"delivery_runs 20":         second + ` false []`,
		"delivery_run_jobs 20":     second + ` false []`,
		"delivery_changes run":     second + ` false []`,
		"delivery_changes run_job": second + ` false []`,
	}
	var problems []string
	for _, place := range slices.Sorted(maps.Keys(want)) {
		if want := strings.TrimSpace(want[place] + " " + rule); held[place] != want {
			problems = append(problems, fmt.Sprintf("%s holds %q, want %q", place, held[place], want))
		}
	}
	return problems
}

func pullRequestTargetSources(t *testing.T, q Queryer) string {
	t.Helper()
	var held string
	if err := q.QueryRow(t.Context(), `select jsonb_agg(held - `+pullRequestTargetMetadata+` order by place)::text from (`+pullRequestTargetRows+`) stored`).Scan(&held); err != nil {
		t.Fatal(err)
	}
	return held
}

func TestPullRequestTargetsReachEveryRunThroughTheInstalledStages(t *testing.T) {
	t.Parallel()
	type targets struct{ shared, second string }
	attributed, moved := targets{`["SEEDA", "SEEDB"]`, `["SEEDB"]`}, targets{`["GAMMA", "SEEDA"]`, `["GAMMA"]`}
	for _, stage := range []struct {
		name    string
		version int
		rule    string
	}{
		{"graph stage", 20261225204641, ""},
		// The words of these pull requests are unread, so only the source rule keeps the rows from a limited member.
		{"newest schema", latestVersion, "true"},
	} {
		t.Run(stage.name, func(t *testing.T) {
			t.Parallel()
			database := openMigratedTestStore(t, stage.version)
			require := func(when string, q Queryer, shared, second string) {
				t.Helper()
				for _, problem := range pullRequestTargetProblems(t, q, stage.rule, `["SEEDA"]`, shared, second) {
					t.Errorf("%s: %s", when, problem)
				}
			}
			seedPullRequestTargets(t, database)
			seedMoveIssues(t, database)
			settleItems(t, database)
			require("after the inserts", database.Pool, `["SEEDA"]`, `[]`)
			changeRow(t, database, attributeSecondPullRequest)
			settleItems(t, database)
			require("after the late attribution", database.Pool, attributed.shared, attributed.second)

			before := pullRequestTargetSources(t, database.Pool)
			tx, err := database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(t.Context())
			if _, err := tx.Exec(t.Context(), moveSecondPullRequest); err != nil {
				t.Fatal(err)
			}
			if stage.version >= repositoryItemClaimsVersion {
				settleItemIn(t, tx, 2)
			}
			require("inside the moving transaction", tx, moved.shared, moved.second)
			if err := tx.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
			require("after the move rolls back", database.Pool, attributed.shared, attributed.second)
			changeRow(t, database, moveSecondPullRequest)
			settleItems(t, database)
			require("after the move commits", database.Pool, moved.shared, moved.second)
			want := strings.Replace(before, `"issue_key": "KEYCASE-2"`, `"issue_key": "KEYCASE-3"`, 1)
			if after := pullRequestTargetSources(t, database.Pool); after != want {
				t.Errorf("the move changed more than the attribution and the targets: %s, want %s", after, want)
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
			problems := pullRequestTargetProblems(t, database.Pool, "", `["SEEDA"]`, `["SEEDA", "SEEDB"]`, `["SEEDB"]`)
			if want := fmt.Sprintf("ci_workflow_runs 10 holds %q, want %q", control.held, `["SEEDA", "SEEDB"] false []`); !slices.Contains(problems, want) {
				t.Errorf("the comparison finds %q, want %q", problems, want)
			}
		})
	}
}

func TestEveryTargetOnlyTableFillsItsKeysAndTakesItsOwnPolicy(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	names := targetOnlyRelations(RowSecurityClasses)
	slices.Sort(names)
	seedPullRequestTargets(t, database)
	changeRow(t, database, `
		insert into merge_bot_tree_checks (repo, id, kind, head_sha, head_ref, base_sha, members, state)
		values ('acme/widgets', '96000000-0000-4000-8000-000000000001', 'merge_group', 'shared', 'refs/heads/queue', 'base', '[{"number":1}]', 'binding');
		insert into merge_window_events (repo, number, head, kind, source, source_id, event_at)
		values ('acme/widgets', 1, 'shared', 'head', 'github', 'seed-1', now())`)
	relationshipSeed(t, database, names)
	settleItems(t, database)
	content := func(name string) string {
		t.Helper()
		var held string
		relation := pgx.Identifier{"public", name}.Sanitize()
		if err := database.Pool.QueryRow(t.Context(), "select coalesce(jsonb_agg(held order by held::text), '[]'::jsonb)::text from "+
			"(select to_jsonb(t) - "+pullRequestTargetMetadata+" as held from "+relation+" t) stored").Scan(&held); err != nil {
			t.Fatalf("read the unrelated content of %s: %v", name, err)
		}
		return held
	}
	before := make(map[string]string, len(names))
	for _, name := range names {
		before[name] = content(name)
	}
	requireContent := func(name string) {
		t.Helper()
		if held := content(name); held != before[name] {
			t.Errorf("%s changed outside its target metadata: %s, before %s", name, held, before[name])
		}
	}
	clearTargets := func(name string) {
		t.Helper()
		relation := pgx.Identifier{"public", name}.Sanitize()
		changeRow(t, database, "alter table "+relation+" disable trigger user; update "+relation+
			" set target_project_keys = null, target_owner_required = null, target_parties = null, source_rule_required = null, words_unread = null;"+
			" alter table "+relation+" enable trigger user")
	}
	targetsUnfilled := func(name string) bool {
		t.Helper()
		keys, err := RowSecurityExpectedKeys(RowSecurityClasses, name)
		if err != nil {
			t.Fatal(err)
		}
		relation := pgx.Identifier{"public", name}.Sanitize()
		var unfinished bool
		if err := database.Pool.QueryRow(t.Context(), "select count(*) = 0 or bool_or("+RowSecurityClasses.unfilledRow(name, "t")+" or "+
			"(t.target_project_keys, t.target_owner_required, t.target_parties, t.source_rule_required, t.words_unread) is distinct from "+
			"(k.key_target_project_keys, k.key_target_owner_required, k.key_target_parties, k.key_source_rule_required, k.key_words_unread)) from "+
			relation+" t cross join lateral ("+keys+") k").Scan(&unfinished); err != nil {
			t.Fatalf("read the targets of %s: %v", name, err)
		}
		return unfinished
	}
	for _, name := range names {
		if targetsUnfilled(name) {
			t.Errorf("the inserted rows of %s have unfilled targets", name)
		}
	}
	fills := rowSecurityKeyFills()
	for _, name := range names {
		index := slices.IndexFunc(fills, func(fill keyFill) bool { return fill.table == name && fill.progress == "" })
		if index < 0 {
			t.Errorf("target-only %s has no canonical background key fill", name)
			continue
		}
		clearTargets(name)
		relation := pgx.Identifier{"public", name}.Sanitize()
		var rows int64
		var cleared bool
		if err := database.Pool.QueryRow(t.Context(), "select count(*), bool_and(target_project_keys is null and target_owner_required is null and "+
			"target_parties is null and source_rule_required is null and words_unread is null) from "+relation).Scan(&rows, &cleared); err != nil {
			t.Fatal(err)
		}
		if rows == 0 || !cleared {
			t.Fatalf("the background-fill fixture of %s has %d rows, all unfilled=%t", name, rows, cleared)
		}
		if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, fills[index:index+1]); err != nil {
			t.Fatalf("run the canonical background fill of %s: %v", name, err)
		}
		record := readKeyFill(t, database, name)
		if !record.done || record.filled != rows {
			t.Errorf("the background fill of %s records %+v, want done with %d rows", name, record, rows)
		}
		if targetsUnfilled(name) {
			t.Errorf("the background fill of %s leaves targets unfilled", name)
		}
		requireContent(name)
		if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, fills[index:index+1]); err != nil {
			t.Fatalf("resume the completed background fill of %s: %v", name, err)
		}
		if resumed := readKeyFill(t, database, name); resumed != record {
			t.Errorf("resuming the completed fill of %s changes %+v to %+v", name, record, resumed)
		}
		requireContent(name)
	}
	unfilled := func() []string {
		t.Helper()
		var left []string
		for _, name := range names {
			relation := pgx.Identifier{"public", name}.Sanitize()
			clearTargets(name)
			changeRow(t, database, "update "+relation+" set repo = repo")
			unfinished := targetsUnfilled(name)
			if name == "pull_request_window_checks" || name == "pull_request_event_window_checks" {
				before[name] = content(name)
			} else {
				requireContent(name)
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
		if RowSecurityClasses[name].Class == RowSecurityServer {
			requireTargetOnlyServerPolicies(t, database, name)
			continue
		}
		metadata, err := RowSecurityMetadataFor(RowSecurityClasses, name)
		if err != nil {
			t.Fatal(err)
		}
		if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
			differences, err := contentPolicyDifferences(t.Context(), tx, name, metadata.Policies)
			for _, difference := range differences {
				t.Error(difference)
			}
			return err
		}); err != nil {
			t.Errorf("read the policies of %s: %v", name, err)
		}
	}
	for _, name := range names {
		requireContent(name)
	}
	changeRow(t, database, `drop trigger zz_row_security_stamp on pull_request_reviews; drop trigger zz_row_security_stamp_unfilled on pull_request_reviews`)
	if left := unfilled(); !slices.Equal(left, []string{"pull_request_reviews"}) {
		t.Errorf("without the stamp of pull_request_reviews, %v stay unfilled, want it alone", left)
	}
}
