package main

import (
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestEachReplicaOwesWhatTheSnapshotOwedAlone gives the snapshot marks of owed pull-scope work on a
// public and a private issue. The server's own function marks every issue again before the scrub
// and after the multiply, as the copy's writes do. The copy ends with the snapshot's marks, once
// for each replica under its own key, and with no other.
func TestEachReplicaOwesWhatTheSnapshotOwedAlone(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	target := openCopyDocuments(t, `
insert into check_state_pull_scope_owed (issue_key, generation) values ('WORK-1', '7'), ('WORK-1', '8'), ('QUOKKA-1', '9');`)
	progress := copyProgress{pool: target.Pool, copyID: "target-replicas"}
	if err := progress.ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if err := saveOwedQueues(ctx, target.Pool, progress, false); err != nil {
		t.Fatal(err)
	}
	owe := func() {
		t.Helper()
		if _, err := target.Pool.Exec(ctx, `select check_scope_owe_issue(key) from issues`); err != nil {
			t.Fatal(err)
		}
	}
	owe()
	if _, _, err := scrubPrivateData(ctx, target, nil, 7, nil); err != nil {
		t.Fatalf("scrub the private issue: %v", err)
	}
	tables := []string{"issues", "check_state_pull_scope_owed"}
	mp := prepareReplicas(t, target, 2, tables...)
	writeReplicas(t, mp, tables...)
	owe()
	if err := pgx.BeginFunc(ctx, target.Pool, func(tx pgx.Tx) error { return restoreOwedQueues(ctx, tx, 2, 0) }); err != nil {
		t.Fatal(err)
	}
	wantReplicas(t, mp, `select concat_ws(' ', p.visibility, i.number, string_agg(o.generation::text, ',' order by o.generation::text))
		from check_state_pull_scope_owed o join issues i on i.key = o.issue_key join projects p on p.key = i.project_key
		group by p.visibility, i.number order by p.visibility desc, i.number`,
		"public 1 7,8", "public 10 7,8", "private 1 9", "private 10 9")
}

// TestEachDocumentsRoomStandsAtItsHistory settles documents whose recorded room heads are all
// wrong: one with a checkpoint, one with updates alone, one with neither, and one that was removed.
func TestEachDocumentsRoomStandsAtItsHistory(t *testing.T) {
	t.Parallel()
	mp := openReplicas(t, 2, `
insert into artifacts (id, project_key, slug, name, kind, created_by)
select ('60000000-0000-4000-8000-00000000000' || n)::uuid, 'WORK', 'doc-' || n, 'Doc ' || n, 'doc', '{"kind":"user","id":"fixture@example.invalid"}' from generate_series(1, 3) n;
insert into doc_updates (artifact_id, version, update)
select ('60000000-0000-4000-8000-00000000000' || n)::uuid, version, '' from (values (1, 4), (2, 5), (2, 7)) held (n, version);
insert into doc_checkpoints (artifact_id, ceiling) values ('60000000-0000-4000-8000-000000000001', 5);
delete from doc_room_state;
insert into doc_room_state (artifact_id, generation, head, removed, removed_at)
select ('60000000-0000-4000-8000-00000000000' || n)::uuid, 2, 99, n = 4, case when n = 4 then now() end from generate_series(1, 4) n;`, "issues")
	if err := pgx.BeginFunc(t.Context(), mp.db.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `truncate artifact_version_counts`); err != nil {
			return err
		}
		return settleDocuments(t.Context(), tx)
	}); err != nil {
		t.Fatal(err)
	}
	wantReplicas(t, mp, `select concat_ws(' ', right(artifact_id::text, 1), generation, head) from doc_room_state order by artifact_id`,
		"1 2 5", "2 2 7", "3 2 0", "4 2 99")
}

// TestNoDocumentOfTheCopyHasAnOwner copies the room state of a public and a private document and of a
// removed one, each owned by a server process that took it several times. No row of the copy names an
// owner, and each fence starts at 0 again.
func TestNoDocumentOfTheCopyHasAnOwner(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	target := storetest.Open(t)
	if _, err := target.Pool.Exec(ctx, copyDocumentProjects+`
insert into artifacts (id, project_key, slug, name, kind, created_by)
select ('60000000-0000-4000-8000-00000000000' || n)::uuid, project, 'doc-' || n, 'Doc ' || n, 'doc', '{"kind":"user","id":"fixture@example.invalid"}'
from (values (1, 'WORK'), (2, 'QUOKKA')) held (n, project);
delete from doc_room_state;
insert into doc_room_state (artifact_id, generation, head, removed, removed_at, owner, owner_fence)
select ('60000000-0000-4000-8000-00000000000' || n)::uuid, 1, 0, n = 3, case when n = 3 then now() end, gen_random_uuid(), 4 + n from generate_series(1, 3) n;`,
		pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatalf("write the owned documents: %v", err)
	}
	mp := prepareReplicas(t, target, 2, "doc_room_state")
	writeReplicas(t, mp, "doc_room_state")
	if err := pgx.BeginFunc(ctx, target.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `truncate artifact_version_counts`); err != nil {
			return err
		}
		return settleDocuments(ctx, tx)
	}); err != nil {
		t.Fatal(err)
	}
	wantReplicas(t, mp, `select concat_ws(' ', removed, owner, owner_fence, count(*)) from doc_room_state group by removed, owner, owner_fence order by 1`,
		"f 0 4", "t 0 1")
}

// TestARenamedBranchOwesNoReadiness scrubs a private issue whose pull request the server watches,
// with the base it observed and a readiness it has reported. The scrub renames the pull request's
// branches and commits, and nothing else moved: the base stays observed and the readiness reported,
// also when the server next compares the two, and the triggers keep their modes.
func TestARenamedBranchOwesNoReadiness(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	target := openCopyDocuments(t, `
insert into workflow_task_slots (issue_key, task_key, task_id) values ('QUOKKA-1', 'default/build', 'build');
insert into workflow_task_readiness_repositories (repo) values ('quokka-labs/billing');
insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
values ('quokka-labs/billing', 'quokka/base', repeat('a', 40), '{}', '2026-01-02T03:04:05Z');
insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, event_at, base_sha, base_sha_head, base_sha_ref, base_sha_event_at)
values ('quokka-labs/billing', 7, repeat('b', 40), 'quokka/work', 'quokka/base', 'open', 'QUOKKA-1', '2026-01-02T03:04:05Z', repeat('a', 40), repeat('b', 40), 'quokka/base', '2026-01-02T03:04:05Z');
insert into pull_request_window_facts (repo, number, head_sha, github_readiness) values ('quokka-labs/billing', 7, repeat('b', 40),
	jsonb_build_object('head', repeat('b', 40), 'base', repeat('a', 40), 'base_ref', 'quokka/base', 'review', 'approved', 'conflict', 'clean'));`)
	read := func(query string) (value string) {
		t.Helper()
		if err := target.Pool.QueryRow(ctx, query).Scan(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	const (
		owed  = `select concat_ws(' ', count(*), coalesce(bool_or(pending), true)) from workflow_task_github_readiness_owed`
		modes = `select string_agg(tgname || ' ' || tgenabled::text, ', ' order by tgname) from pg_trigger
			where tgname in ('pull_request_heads_base_observation', 'owe_workflow_task_readiness_write', 'owe_workflow_task_readiness_trunk')`
	)
	if _, err := target.Pool.Exec(ctx, `update workflow_task_github_readiness_owed set pending = false`); err != nil {
		t.Fatal(err)
	}
	if got := read(owed); got != "1 f" {
		t.Fatalf("the source holds the readiness (rows, pending) %q, want 1 reported one", got)
	}
	before := read(modes)
	if _, _, err := scrubPrivateData(ctx, target, nil, 7, nil); err != nil {
		t.Fatalf("scrub the private issue: %v", err)
	}
	if got := read(`select concat_ws(' ', base_ref like '%quokka%', base_sha is not null, base_sha_head = head_sha, base_sha_event_at = event_at) from pull_request_heads`); got != "f t t t" {
		t.Errorf("the pull request reads (private branch, base observed, at its head, at its event) %q, want f t t t", got)
	}
	if got := read(owed); got != "1 f" {
		t.Errorf("the copy holds the readiness (rows, pending) %q, want 1 reported one", got)
	}
	if after := read(modes); after != before {
		t.Errorf("the scrub left the triggers %s, want %s", after, before)
	}
	if _, err := target.Pool.Exec(ctx, `select owe_workflow_task_readiness(repo, number, '') from pull_request_window_facts`); err != nil {
		t.Fatal(err)
	}
	if got := read(owed); got != "1 f" {
		t.Errorf("the server compares the renamed readiness and holds (rows, pending) %q, want 1 reported one", got)
	}
}

// TestAReplicasDeadlineNamesItsOwnDeclaration maps the payload of an acknowledgement of a wait at
// its deadline, whose event the server compares with the one that declared the wait.
func TestAReplicasDeadlineNamesItsOwnDeclaration(t *testing.T) {
	t.Parallel()
	mp := openReplicas(t, 2, "", "issues")
	wantReplicas(t, mp, `select ((loadtest_copy.evp('{"wait_id": "wait-1", "deadline_event_id": 9001}', 1)->>'deadline_event_id') = new_id::text and new_id <> 9001)::text
		from loadtest_copy.event_map where old_id = 9001 and r = 1`, "true")
}

// TestTheSearchStepEndsOnTheTargetServer writes the search items of a copy at multiple 2 on the
// target server's schema, which has no record of the fill that older servers ran at boot.
func TestTheSearchStepEndsOnTheTargetServer(t *testing.T) {
	t.Parallel()
	mp := openReplicas(t, 2, "", "issues")
	writeReplicas(t, mp, "issues")
	if err := truncateNonKeptTables(t.Context(), mp.db.Pool); err != nil {
		t.Fatal(err)
	}
	if err := mp.writeSearchItems(t.Context(), newLogger("copy"), copyOptions{}); err != nil {
		t.Fatalf("write the search items: %v", err)
	}
	wantReplicas(t, mp, `select id from search_items where kind = 'issue' and project_key = 'WORK' order by length(id), id`,
		"WORK-1", "WORK-9", "WORK-10", "WORK-18")
}

// TestTheSearchStepLeavesNoNoteOfAnUnwrittenRow stops a copy before its last index of search_items and
// again once that one stands, and lets it go on. The triggers' notes stay until the step ends.
func TestTheSearchStepLeavesNoNoteOfAnUnwrittenRow(t *testing.T) {
	t.Parallel()
	target := storetest.Open(t)
	if _, err := target.Pool.Exec(t.Context(), copyReplicaIssueRows, pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatal(err)
	}
	mp := prepareReplicas(t, target, 2, "issues")
	writeReplicas(t, mp, "issues")
	if err := truncateNonKeptTables(t.Context(), mp.db.Pool); err != nil {
		t.Fatal(err)
	}
	const counts = `select concat_ws(' ', (select count(*) from search_items), (select count(*) from search_items_unwritten))`
	stopAfter := func(steps int) {
		t.Helper()
		mp.stopper = &copyStopper{left: steps}
		if err := mp.writeSearchItems(t.Context(), newLogger("copy"), copyOptions{}); err == nil || !strings.Contains(err.Error(), errCopyStopped.Error()) {
			t.Fatalf("the search step ended with %v, want it stopped with %q", err, errCopyStopped)
		}
	}
	indexesLeft := func() int {
		t.Helper()
		left, err := mp.indexesLeft(t.Context(), copySearchIndexSet(copyOptions{}))
		if err != nil {
			t.Fatal(err)
		}
		return len(left)
	}
	// A step is a shard of the rows or an index, and every shard is written before the first index.
	stopAfter(1)
	for dropped := indexesLeft(); indexesLeft() == dropped; {
		stopAfter(1)
	}
	var rows int
	if err := mp.db.Pool.QueryRow(t.Context(), `select count(*) from search_items`).Scan(&rows); err != nil || rows == 0 {
		t.Fatalf("the copy holds %d rows of search_items (%v), want some", rows, err)
	}
	wantReplicas(t, mp, counts, fmt.Sprintf("%d %d", rows, rows))
	left := indexesLeft()
	if left == 0 {
		t.Fatal("the stopped copy has no index of search_items to build, want some")
	}
	stopAfter(left)
	if left := indexesLeft(); left != 0 {
		t.Fatalf("the copy stopped after its indexes has %d to build, want none", left)
	}
	wantReplicas(t, mp, counts, fmt.Sprintf("%d %d", rows, rows))
	mp.stopper = nil
	if err := mp.writeSearchItems(t.Context(), newLogger("copy"), copyOptions{}); err != nil {
		t.Fatalf("go on with the search step: %v", err)
	}
	wantReplicas(t, mp, counts, fmt.Sprintf("%d 0", rows))
}
