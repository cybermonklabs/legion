//go:build testhooks

package store

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

var calledFunction = regexp.MustCompile(`([a-z_][a-z0-9_]*)\s*\(`)

// TestTheUnmetBlockersAreJudgedInOneSnapshot: a checked admission reads its blockers' links and
// delivery facts in the one statement of IssueUnmetBlockersOf, and a delivery write takes no lock
// against it. PostgreSQL gives a VOLATILE function a snapshot of its own for each statement in it,
// so one such function would let the admission judge a mix of two states.
func TestTheUnmetBlockersAreJudgedInOneSnapshot(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	called := func(text string) []string {
		var names []string
		for _, match := range calledFunction.FindAllStringSubmatch(text, -1) {
			names = append(names, match[1])
		}
		return names
	}
	reached := map[string]bool{}
	for next := called(IssueUnmetBlockersOf("$1")); len(next) > 0; {
		rows, err := database.Pool.Query(t.Context(), `
			select p.proname, p.provolatile = 'v',
			       case when l.lanname in ('sql', 'plpgsql') then pg_get_functiondef(p.oid) else '' end
			from pg_proc p join pg_language l on l.oid = p.prolang
			where p.proname = any($1::text[]) and pg_function_is_visible(p.oid)`, next)
		if err != nil {
			t.Fatal(err)
		}
		next = nil
		var name, body string
		var volatile bool
		if _, err := pgx.ForEachRow(rows, []any{&name, &volatile, &body}, func() error {
			reached[name] = true
			if volatile {
				t.Errorf("%s is VOLATILE, so the statement that judges an admission's blockers reads more than one snapshot", name)
			}
			next = append(next, called(body)...)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		next = slices.DeleteFunc(next, func(name string) bool { return reached[name] })
	}
	for _, rule := range []string{"issue_unmet_blockers", "issue_planned_blocker_delivery_enabled", "issue_unmet_planned_blockers", "issue_blocker_deliveries"} {
		if !reached[rule] {
			t.Errorf("the walk from IssueUnmetBlockersOf did not reach %s", rule)
		}
	}
}

// TestTheDeliveryFunctionJudgesByTheSharedMergeTarget: issue_blocker_deliveries holds a copy of
// AttributedPullRequestMergeTargetJoin, which task readiness and the finalized writer read in Go. A
// blocker and a task that waits on it would settle at different merges where the two differ. The
// function is stable: it reads tables, so an immutable one could answer from an earlier state. Its
// two settings count too, since `create or replace` drops a SET clause that the new text leaves out:
// without the plan setting PostgreSQL plans the rule again for the first calls of each connection, and
// without the path the function reads whatever table of that name its caller's path finds first.
func TestTheDeliveryFunctionJudgesByTheSharedMergeTarget(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	var stable bool
	var body string
	var settings []string
	if err := database.Pool.QueryRow(t.Context(), `
		select provolatile = 's', prosrc, coalesce(proconfig, '{}')
		from pg_proc where oid = 'issue_blocker_deliveries(text[])'::regprocedure`).Scan(&stable, &body, &settings); err != nil {
		t.Fatal(err)
	}
	if !stable {
		t.Error("issue_blocker_deliveries is not STABLE")
	}
	for _, setting := range []string{"plan_cache_mode=force_generic_plan", "search_path=pg_catalog, public, pg_temp"} {
		if !slices.Contains(settings, setting) {
			t.Errorf("issue_blocker_deliveries has the settings %q, want %s among them", settings, setting)
		}
	}
	words := func(text string) string { return strings.Join(strings.Fields(text), " ") }
	if !strings.Contains(words(body), words(AttributedPullRequestMergeTargetJoin)) {
		t.Errorf("issue_blocker_deliveries follows a merge by another rule than AttributedPullRequestMergeTargetJoin: "+
			"replace the function in a new migration with this join in it:\n%s", AttributedPullRequestMergeTargetJoin)
	}
}

func TestForwardedDeliveryRequiresOrderedBases(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := t.Context()
	execFixture(t, ctx, database, "seed a three-pull delivery and its terminal finalization", `
		insert into projects (key, name, default_assignee) values ('FWD', 'Forwarded delivery', 'alice');
		insert into issues (key, project_key, number, title, status, created_by, rank) values
			('FWD-1', 'FWD', 1, 'Blocker', 'todo', '{"kind":"user","id":"alice"}', 'a'),
			('FWD-2', 'FWD', 2, 'Joiners', 'todo', '{"kind":"user","id":"alice"}', 'b');
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
			values ('acme/widgets', 'main', repeat('e', 40), '{}', now());
		insert into pull_request_heads (repo, number, head_sha, base_ref, state, issue_key, merge_commit_sha,
			attribution_complete, pull_repository_id, pull_request_id) values
			('acme/widgets', 1, repeat('a', 40), 'main', 'merged', 'FWD-1', repeat('b', 40), true, 100, 101),
			('acme/widgets', 2, repeat('b', 40), 'main', 'merged', 'FWD-2', repeat('c', 40), true, 100, 102),
			('acme/widgets', 3, repeat('c', 40), 'main', 'merged', 'FWD-2', repeat('d', 40), true, 100, 103);
		insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id)
			values ('FWD-1', '00000000-0000-4000-8000-000000000001', 1, 'work', 'implementer', 0, 1, 'worker', gen_random_uuid());
		insert into workflow_run_reports (issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks,
			task_decision, result_pull_request, pull_repository_id, pull_request_id)
			select issue_key, run_id, launch, 'Done', 'pass', repeat('a', 40), '{}', 'pass',
				'{"repository":"acme/widgets","number":1}', 100, 101 from workflow_run_launches where issue_key = 'FWD-1';
		insert into workflow_task_slots (issue_key, task_key, task_id, attempt, merges)
			select issue_key, 'default/work', 'work', run_id, true from workflow_run_reports where issue_key = 'FWD-1';
		insert into events (issue_key, seq, type, actor, payload, notify)
			values ('FWD-2', 1, 'pull_request.finalized', '{"kind":"system","id":"pull-request-finalized"}',
				jsonb_build_object('repository', 'acme/widgets', 'number', 3, 'head', repeat('c', 40),
					'merge', repeat('d', 40), 'base', 'main', 'state', 'merged', 'protected', true), false);
	`)

	requireDelivery := func(t *testing.T, qualified, owed int64) {
		t.Helper()
		var integrations, gotQualified, gotOwed int64
		if err := database.Pool.QueryRow(t.Context(), `
			select integrations, qualified, owed from issue_blocker_deliveries(array['FWD-1'])`,
		).Scan(&integrations, &gotQualified, &gotOwed); err != nil {
			t.Fatal(err)
		}
		if integrations != 1 || gotQualified != qualified || gotOwed != owed {
			t.Errorf("blocker delivery = (%d integrations, %d qualified, %d owed); want (1, %d, %d)",
				integrations, gotQualified, gotOwed, qualified, owed)
		}
	}

	terminalMerge := strings.Repeat("d", 40)
	for _, tc := range []struct {
		name            string
		unorderedNumber int
		joiner          int
		deliveredMerge  string
		qualified, owed int64
	}{
		{name: "all bases ordered", joiner: 3, deliveredMerge: terminalMerge, qualified: 1},
		{name: "terminal base unordered", unorderedNumber: 3, joiner: 3, owed: 1},
		{name: "intermediate base unordered", unorderedNumber: 2, joiner: 3, owed: 1},
		{name: "source base unordered", unorderedNumber: 1, owed: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			if _, err := database.Pool.Exec(ctx, `update pull_request_heads set base_sha_unordered = (number = $1) where repo = 'acme/widgets'`, tc.unorderedNumber); err != nil {
				t.Fatal(err)
			}

			var direct bool
			var joiner int
			var basic string
			if err := database.Pool.QueryRow(ctx, `
				select `+ProtectedPullRequestMerge+`, coalesce(j.number, 0), coalesce(j.delivered_merge, '')
				from pull_request_heads h
				`+PullRequestDefaultBranchJoins+`
				`+PullRequestMergeTargetJoin+`
				where h.repo = 'acme/widgets' and h.number = 1`).Scan(&direct, &joiner, &basic); err != nil {
				t.Fatal(err)
			}
			if direct || joiner != tc.joiner || basic != tc.deliveredMerge {
				t.Errorf("protected merge = direct %t, joiner #%d, commit %q; want false, #%d, %q", direct, joiner, basic, tc.joiner, tc.deliveredMerge)
			}

			var attributed string
			if err := database.Pool.QueryRow(ctx, `
				select coalesce((select landed.merge_commit_sha from pull_request_heads h
					`+AttributedPullRequestMergeTargetJoin+`
					where h.repo = 'acme/widgets' and h.number = 1), '')`).Scan(&attributed); err != nil {
				t.Fatal(err)
			}
			if attributed != tc.deliveredMerge {
				t.Errorf("attributed merge = %q; want %q", attributed, tc.deliveredMerge)
			}

			requireDelivery(t, tc.qualified, tc.owed)

			var ancestry string
			if err := database.Pool.QueryRow(ctx, `
				with pull_request_heads as (
					select repo, number, base_ref, head_sha, state, merge_commit_sha, issue_key, merged_at,
						attribution_rule, pull_repository_id from public.pull_request_heads
				)
				select j.delivered_merge from pull_request_heads h
				`+PullRequestMergeTargetJoinFrom("h.repo", "h.pull_repository_id", "false")+`
				where h.repo = 'acme/widgets' and h.number = 1`).Scan(&ancestry); err != nil {
				t.Fatal(err)
			}
			if ancestry != terminalMerge {
				t.Errorf("branch ancestry reached merge %q; want %q", ancestry, terminalMerge)
			}
		})
	}
	execFixture(t, ctx, database, "leave the source base unordered", `
		update pull_request_heads set base_sha_unordered = (number = 1) where repo = 'acme/widgets';
	`)
	for _, run := range psqlRuns {
		t.Run(run.name, func(t *testing.T) {
			const version int64 = 20270101183147
			requireApplied := func(want bool) {
				t.Helper()
				var applied bool
				if err := database.Pool.QueryRow(t.Context(), `select exists (
					select from schema_migrations where version = $1)`, version).Scan(&applied); err != nil {
					t.Fatal(err)
				}
				if applied != want {
					t.Errorf("migration %d recorded = %t, want %t", version, applied, want)
				}
			}
			requireApplied(true)
			requireDelivery(t, 0, 1)
			if err := runDownScript(t, database, "20270101183147_issue_blocker_deliveries_ordered_bases", run); err != nil {
				t.Fatal(err)
			}
			requireApplied(false)
			requireDelivery(t, 1, 0)
			if err := database.migrate(t.Context(), migrationFiles); err != nil {
				t.Fatal(err)
			}
			requireApplied(true)
			requireDelivery(t, 0, 1)
		})
	}
}
