package main

import (
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const stepOrderSource = `
insert into workflow_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
	select 'step', md5('{P}/' || run)::uuid::text, 'step', 'project', 'live', jsonb_build_object('task', task, 'generation', 1, 'started_at', started),
		now(), '{"kind":"session","id":"ses-{P}"}', 0
	from (values (1, 'build', '2026-12-02T00:00:00Z'), (2, 'build', '2026-12-01T00:00:00Z'), (3, 'check', '2026-12-03T00:00:00Z')) r (run, task, started);
insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
	select kind, id, 'part_of', 'issue', '{P}-1', now(), made_by, 0 from workflow_nodes where made_by->>'id' = 'ses-{P}';
insert into issue_continuations values (md5('{P}/list')::uuid, 'alice', 'GET /api/v2/issues', '', repeat('a', 64), '{{P}}', 1, now(), now() + interval '15 minutes');
insert into issue_continuation_keys values (md5('{P}/list')::uuid, 0, '{{P}-1}');
`

// TestTheCopyHoldsTheIssueListsTheVersionPassAndTheStepOrder copies at multiple 2 a public and a
// private issue, each with three runs of two tasks, a kept issue list and a document whose versions
// the version pass still owes, while that pass's sweep and the step order's fill are part way. The
// copy holds each of the four issues' list times as the issue does. It owes twice the documents, each
// one of its own. Its step order holds each run once, by the task its node names, with each task's
// earliest run and each issue's number of runs. It holds no kept list. The sweep starts again and the
// fill stands where it stood. Settled a second time, the step order counts no run twice, and a sweep
// that finished stays finished.
func TestTheCopyHoldsTheIssueListsTheVersionPassAndTheStepOrder(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", firstLine(strings.TrimSpace(sql)), err)
		}
	}
	read := func(sql string) string {
		t.Helper()
		var found string
		if err := database.Pool.QueryRow(ctx, sql).Scan(&found); err != nil {
			t.Fatalf("%s: %v", firstLine(sql), err)
		}
		return found
	}
	for _, project := range []string{"OPEN", "SHUT"} {
		writeSmallCopySource(t, database, project, 1)
		exec(strings.ReplaceAll(stepOrderSource, "{P}", project))
	}
	exec(`update artifact_version_pass_sweep set after_artifact = 'ffffffff-ffff-ffff-ffff-ffffffffffff', marked = 7`)
	exec(`update workflow_step_fill set after_id = (select min(id) from workflow_nodes where made_by->>'id' = 'ses-OPEN')`)
	const fill = `select concat_ws(' ', after_id, done) from workflow_step_fill`
	filled := read(fill)

	copies := map[string]int64{
		"issue_list_times": 2, "artifact_version_pass_owed": 2, "workflow_step_order": 2, "workflow_step_groups": 2, "workflow_step_counts": 2,
		"artifact_version_pass_sweep": 1, "workflow_step_fill": 1,
		"issue_continuations": 0, "issue_continuation_keys": 0,
	}
	held := map[string]int64{}
	for table := range copies {
		if held[table] = countTable(t, ctx, database.Pool, table); held[table] == 0 {
			t.Fatalf("the source holds no row of %s, so the test reads nothing of it", table)
		}
	}
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		Multiple: 2, PrivateProjects: []string{"SHUT"}, RecoveryPoint: time.Now().Add(-72 * time.Hour).UTC(),
	}); err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}

	requireHeld := func(when string) {
		t.Helper()
		for table, multiple := range copies {
			if n := countTable(t, ctx, database.Pool, table); n != multiple*held[table] {
				t.Errorf("%s %s holds %d rows, want %d times its source's %d", when, table, n, multiple, held[table])
			}
		}
		for _, check := range []struct{ table, whole string }{
			{"issue_list_times", `join issues i on i.key = t.key and i.updated_at = t.updated_at and i.closed_at is not distinct from t.closed_at`},
			{"artifact_version_pass_owed", `join artifacts a on a.id = t.artifact_id`},
			{"workflow_step_order", `join workflow_tuples l on l.seq = t.edge and l.from_id = t.id and l.to_id = t.issue
				join workflow_nodes n on n.kind = 'step' and n.id = t.id and n.attributes->>'task' = t.task join issues i on i.key = t.issue`},
			{"workflow_step_groups", `where t.runs = (select count(*) from workflow_step_order o where (o.issue, o.task) = (t.issue, t.task))
				and t.id = (select o.id from workflow_step_order o where (o.issue, o.task) = (t.issue, t.task) order by o.started limit 1)`},
			{"workflow_step_counts", `where t.runs = 3`},
		} {
			if n, want := read(`select count(*)::text from `+check.table+` t `+check.whole), read(`select count(*)::text from `+check.table); n != want {
				t.Errorf("%s %s of the %s rows of %s agree with the rows they are kept from, want each", when, n, want, check.table)
			}
		}
	}
	requireHeld("after the copy")
	const sweep = `select concat_ws(' ', coalesce(after_artifact::text, 'start'), marked, finished_at is not null) from artifact_version_pass_sweep`
	if got := read(sweep); got != "start 0 f" {
		t.Errorf("the unfinished sweep stands at %q after the copy, want it to start again", got)
	}
	if got := read(fill); got != filled {
		t.Errorf("the step order's fill stands at %q after the copy, want %q as in its source", got, filled)
	}

	exec(`update artifact_version_pass_sweep set after_artifact = 'ffffffff-ffff-ffff-ffff-ffffffffffff', marked = 7, finished_at = now()`)
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error { return settleNewerTables(ctx, tx) }); err != nil {
		t.Fatalf("settle the copy a second time: %v", err)
	}
	requireHeld("settled a second time,")
	if got := read(sweep); got != "ffffffff-ffff-ffff-ffff-ffffffffffff 7 t" {
		t.Errorf("the finished sweep stands at %q after a second settling, want it as it finished", got)
	}
}
