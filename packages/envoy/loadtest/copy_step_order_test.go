package main

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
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
// fill stands where it stood. A mark and the sweep's count that the server stamped after the recovery
// point keep their times, and a mark from before it moves with the shift. The fill of the attempts'
// keys, part way too, starts again. The pass over the anchors' old spellings keeps its counts and its
// start, which the server stamped after the recovery point too. Settled a second time, the step order
// counts no run twice, and a sweep and a fill that finished stay finished.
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
	exec(`update artifact_version_pass_sweep set after_artifact = 'ffffffff-ffff-ffff-ffff-ffffffffffff', marked = 7, left_rows = 2, left_at = now()`)
	exec(`update artifact_version_pass_owed set owed_at = now() - interval '4 days' where artifact_id = (select id from artifacts where issue_key = 'OPEN-1' and is_primary)`)
	const place = `after_issue_key = 'SHUT-1', after_id = 'ffffffff-ffff-ffff-ffff-ffffffffffff', ceiling_issue_key = 'SHUT-1', ceiling_id = 'ffffffff-ffff-ffff-ffff-ffffffffffff'`
	exec(`update workflow_task_attempt_keys_fill set done = false, ` + place)
	const stamps = `select concat_ws(' ', max(owed_at), (select left_at from artifact_version_pass_sweep)) from artifact_version_pass_owed`
	stamped := read(stamps)
	exec(`update workflow_step_fill set after_id = (select min(id) from workflow_nodes where made_by->>'id' = 'ses-OPEN')`)
	const fill = `select concat_ws(' ', after_id, done) from workflow_step_fill`
	filled := read(fill)
	exec(`update anchor_artifact_spelling_fill set comments = 3, asks = 2, started_at = now()`)
	const spelling = `select concat_ws(' ', comments, asks, done, started_at) from anchor_artifact_spelling_fill`
	spelled := read(spelling)

	copies := map[string]int64{
		"issue_list_times": 2, "artifact_version_pass_owed": 2, "workflow_step_order": 2, "workflow_step_groups": 2, "workflow_step_counts": 2,
		"artifact_version_pass_sweep": 1, "workflow_step_fill": 1, "anchor_artifact_spelling_fill": 1,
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
	if got := read(stamps); got != stamped {
		t.Errorf("the newest mark and the sweep's count are stamped %q after the copy, want %q, since the server wrote both after the recovery point", got, stamped)
	}
	if n := read(`select count(*)::text from artifact_version_pass_owed where owed_at between now() - interval '2 days' and now() - interval '12 hours'`); n != "2" {
		t.Errorf("%s marks from before the recovery point moved three days, want the source's and its replica's", n)
	}
	const sweep = `select concat_ws(' ', coalesce(after_artifact::text, 'start'), marked, finished_at is not null) from artifact_version_pass_sweep`
	if got := read(sweep); got != "start 0 f" {
		t.Errorf("the unfinished sweep stands at %q after the copy, want it to start again", got)
	}
	if got := read(fill); got != filled {
		t.Errorf("the step order's fill stands at %q after the copy, want %q as in its source", got, filled)
	}
	if got := read(spelling); got != spelled {
		t.Errorf("the pass over the anchors' spellings stands at %q after the copy, want %q as in its source", got, spelled)
	}

	const attempts = `select concat_ws(' ', coalesce(after_issue_key, 'start'), coalesce(ceiling_issue_key, 'no end'), num_nonnulls(after_id, ceiling_id), done) from workflow_task_attempt_keys_fill`
	if got := read(attempts); got != "start no end 0 f" {
		t.Errorf("the unfinished fill of the attempts' keys stands at %q after the copy, want it to start again", got)
	}

	exec(`update workflow_task_attempt_keys_fill set done = true, ` + place)
	exec(`update artifact_version_pass_sweep set after_artifact = 'ffffffff-ffff-ffff-ffff-ffffffffffff', marked = 7, finished_at = now()`)
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error { return settleNewerTables(ctx, tx) }); err != nil {
		t.Fatalf("settle the copy a second time: %v", err)
	}
	requireHeld("settled a second time,")
	if got := read(sweep); got != "ffffffff-ffff-ffff-ffff-ffffffffffff 7 t" {
		t.Errorf("the finished sweep stands at %q after a second settling, want it as it finished", got)
	}
	if got := read(attempts); got != "SHUT-1 SHUT-1 2 t" {
		t.Errorf("the finished fill of the attempts' keys stands at %q after a second settling, want it as it finished", got)
	}
}

// TestAFinishedVersionPassStaysFinishedInTheCopy copies at multiple 3 a document of two versions, the
// older one stored as a delta, once the version pass owes no document and its sweep is done. Each
// replica holds both versions, the older one as a delta too, and reads the source's texts. No document
// is owed after the copy, and the sweep stands as it finished.
func TestAFinishedVersionPassStaysFinishedInTheCopy(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	writeSmallCopySource(t, database, "PACK", 1)
	var spec string
	if err := database.Pool.QueryRow(ctx, `select id::text from artifacts where issue_key = 'PACK-1' and is_primary`).Scan(&spec); err != nil {
		t.Fatal(err)
	}
	if !t.Run("edit", func(t *testing.T) {
		copyTestPost(t, newCopyTestServer(t, database), "/api/v1/artifacts/"+spec+"/edits", `{"ops":[{"op":"replace","find":"Copied text.","with":"Newer text."}]}`)
	}) {
		t.FailNow()
	}
	older := storeVersionAsDelta(t, ctx, database.Pool, spec, 1)
	if _, err := database.Pool.Exec(ctx, `delete from artifact_version_pass_owed;
		update artifact_version_pass_sweep set after_artifact = 'ffffffff-ffff-ffff-ffff-ffffffffffff', marked = 7, finished_at = now()`); err != nil {
		t.Fatalf("finish the version pass: %v", err)
	}

	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		Multiple: 3, PrivateProjects: []string{}, RecoveryPoint: time.Now().Add(-72 * time.Hour).UTC(),
	}); err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}

	rows, err := database.Pool.Query(ctx, `select artifact_id::text from artifact_versions group by artifact_id
		having array_agg(number order by number) = '{1,2}' and array_agg(markdown is null order by number) = '{t,f}'`)
	if err != nil {
		t.Fatal(err)
	}
	packed, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if len(packed) != 3 {
		t.Errorf("%d documents hold a delta below a whole version after the copy, want the source and its two replicas", len(packed))
	}
	for _, document := range packed {
		if text, err := versions.Text(ctx, database.Pool, document, 1); err != nil || text.Text != older {
			t.Errorf("version 1 of %s reads %q, %v after the copy, want its source's %q", document, text.Text, err, older)
		}
	}
	if owed := countTable(t, ctx, database.Pool, "artifact_version_pass_owed"); owed != 0 {
		t.Errorf("the version pass owes %d documents after the copy, want none", owed)
	}
	var sweep string
	if err := database.Pool.QueryRow(ctx, `select concat_ws(' ', after_artifact, marked, finished_at is not null) from artifact_version_pass_sweep`).Scan(&sweep); err != nil {
		t.Fatal(err)
	}
	if want := "ffffffff-ffff-ffff-ffff-ffffffffffff 7 t"; sweep != want {
		t.Errorf("the finished sweep stands at %q after the copy, want %q", sweep, want)
	}
}

// TestEachReplicaHoldsTheRowsThatTriggersKeepOfItsIssue copies at multiple 2 an issue with events and
// one that no event names. The triggers of issues write each issue's folded key and title and the keys
// of the issues without an event; the copy pauses the trigger of events, and writes each issue's newest
// event itself. For each row of the source the three tables hold one more, the replica's, under its own
// key and its own event, and no other.
func TestEachReplicaHoldsTheRowsThatTriggersKeepOfItsIssue(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	writeSmallCopySource(t, database, "KEPT", 1)
	if _, err := database.Pool.Exec(ctx, `insert into issues (key, project_key, number, title, status, created_by, rank)
		values ('KEPT-2', 'KEPT', 2, 'An Issue Without Events', 'todo', '{"kind":"user","id":"alice"}', 'b')`); err != nil {
		t.Fatalf("write an issue without an event: %v", err)
	}
	read := func(table, sql string) []string {
		t.Helper()
		rows, err := database.Pool.Query(ctx, sql)
		if err != nil {
			t.Fatal(err)
		}
		held, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read %s: %v", table, err)
		}
		return held
	}
	tables := []struct {
		name, sql string
		source    int
	}{
		{"issue_folds", `select concat_ws(' ', key, project_key, key_folded, title_folded) from issue_folds`, 2},
		{"issues_never_appended", `select key from issues_never_appended`, 1},
		{"issue_last_event", `select concat_ws(' ', l.key, l.project_key, e.issue_key, e.seq, e.type,
			l.last_event_id = (select max(id) from events where issue_key = l.key))
			from issue_last_event l left join events e on e.id = l.last_event_id`, 1},
	}
	replica := strings.NewReplacer("KEPT-1", "KEPT-3", "KEPT-2", "KEPT-4", "kept-1", "kept-3", "kept-2", "kept-4")
	want := map[string][]string{}
	for _, table := range tables {
		source := read(table.name, table.sql)
		if len(source) != table.source {
			t.Fatalf("%s holds %q in the source, want %d rows", table.name, source, table.source)
		}
		for _, row := range source {
			want[table.name] = append(want[table.name], row, replica.Replace(row))
		}
	}

	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		Multiple: 2, PrivateProjects: []string{}, RecoveryPoint: time.Now().Add(-72 * time.Hour).UTC(),
	}); err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}
	for _, table := range tables {
		if got := read(table.name, table.sql); !slices.Equal(slices.Sorted(slices.Values(got)), slices.Sorted(slices.Values(want[table.name]))) {
			t.Errorf("%s holds %q after the copy, want the source's rows and its replica's, %q", table.name, got, want[table.name])
		}
	}
}
