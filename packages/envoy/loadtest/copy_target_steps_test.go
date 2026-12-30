package main

import (
	"testing"

	"github.com/jackc/pgx/v5"
)

// TestEachReplicaOwesWhatTheSnapshotOwedAlone gives the snapshot marks of owed check-state work on a
// public and a private issue. The server's own functions mark every issue again before the scrub
// and after the multiply, as the copy's writes do. The copy ends with the snapshot's marks, once
// for each replica under its own key, and with no other.
func TestEachReplicaOwesWhatTheSnapshotOwedAlone(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	target := openCopyDocuments(t, `
insert into check_state_pull_scope_owed (issue_key, generation) values ('WORK-1', '7'), ('WORK-1', '8'), ('QUOKKA-1', '9');
insert into check_state_serials (issue_key, serial, basis_owed, parent_verification_owed)
values ('WORK-1', 3, '10', null), ('WORK-9', 2, null, null), ('QUOKKA-1', 1, null, '11');`)
	progress := copyProgress{pool: target.Pool, copyID: "target-replicas"}
	if err := progress.ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if err := saveOwedQueues(ctx, target.Pool, progress, false); err != nil {
		t.Fatal(err)
	}
	owe := func() {
		t.Helper()
		if _, err := target.Pool.Exec(ctx, `select check_scope_owe_issue(key) from issues;
			update check_state_serials set basis_owed = pg_current_xact_id(), parent_verification_owed = pg_current_xact_id()`, pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatal(err)
		}
	}
	owe()
	if _, _, err := scrubPrivateData(ctx, target, nil, 7, nil); err != nil {
		t.Fatalf("scrub the private issue: %v", err)
	}
	tables := []string{"issues", "check_state_pull_scope_owed", "check_state_serials"}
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
	wantReplicas(t, mp, `select concat_ws(' ', p.visibility, i.number, s.serial, coalesce(s.basis_owed::text, '-'), coalesce(s.parent_verification_owed::text, '-'))
		from check_state_serials s join issues i on i.key = s.issue_key join projects p on p.key = i.project_key
		where p.key <> 'FILL' order by p.visibility desc, i.number`,
		"public 1 3 10 -", "public 9 2 - -", "public 10 3 10 -", "public 18 2 - -", "private 1 1 - 11", "private 10 1 - 11")
}

// TestAReplicaOwesTheApprovalThatItsSourceOwed takes a snapshot with two approved Verifications. The
// server has settled that of WORK-9. That of WORK-1 it has not: the approval is the snapshot's last
// write, and the issue's serials are equal, so basis_owed alone says that the approval still counts
// for nothing. The replica of each issue stands as its source does.
func TestAReplicaOwesTheApprovalThatItsSourceOwed(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	target := openFillCompatibilityDatabase(t, "f860341")
	exec := func(query string) {
		t.Helper()
		if _, err := target.Pool.Exec(ctx, query, pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatal(err)
		}
	}
	const approve = `insert into artifact_reviews (artifact_id, version, state, actor)
		select id, 1, 'approved', '{"kind":"user","id":"fixture@example.invalid"}' from artifacts where issue_key = `
	exec(copyReplicaIssueRows + `
insert into artifacts (issue_key, project_key, slug, name, kind, role, created_by)
select key, 'WORK', 'verification-md', 'Verification.md', 'doc', 'verification', '{"kind":"session","id":"fixture-session"}' from issues where project_key = 'WORK';
insert into artifact_versions (artifact_id, number, markdown, authors)
select id, 1, 'Checked.', '[{"kind":"session","id":"fixture-session"}]' from artifacts where project_key = 'WORK';` + approve + `'WORK-9';
delete from check_state_serials;
insert into check_state_serials (issue_key, serial, verification_serial) values ('WORK-1', 4, 4), ('WORK-9', 2, 2);`)
	exec(approve + `'WORK-1'`)
	var owed string
	if err := target.Pool.QueryRow(ctx, `select basis_owed::text from check_state_serials
		where issue_key = 'WORK-1' and serial = 4 and verification_serial = 4 and basis_owed is not null`).Scan(&owed); err != nil {
		t.Fatalf("read what the snapshot owes for the approval: %v", err)
	}
	progress := copyProgress{pool: target.Pool, copyID: "target-replicas"}
	if err := progress.ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if err := saveOwedQueues(ctx, target.Pool, progress, false); err != nil {
		t.Fatal(err)
	}
	tables := []string{"issues", "artifacts", "artifact_versions", "artifact_reviews", "check_state_serials"}
	mp := prepareReplicas(t, target, 2, tables...)
	if err := mp.pauseQuietTriggers(ctx); err != nil {
		t.Fatal(err)
	}
	writeReplicas(t, mp, tables...)
	if err := pgx.BeginFunc(ctx, target.Pool, func(tx pgx.Tx) error { return restoreOwedQueues(ctx, tx, 2, 0) }); err != nil {
		t.Fatal(err)
	}
	wantReplicas(t, mp, `select concat_ws(' ', issue_key, serial, verification_serial, coalesce(basis_owed::text, 'settled'))
		from check_state_serials where issue_key like 'WORK-%' order by length(issue_key), issue_key`,
		"WORK-1 4 4 "+owed, "WORK-9 2 2 settled", "WORK-10 4 4 "+owed, "WORK-18 2 2 settled")
}

// TestTheMultiplyOwesNoReplicaForItsApproval writes a Verification approval at multiple 2 with the
// multiply's triggers paused. The replica's approval is its source's, so it owes no new work.
func TestTheMultiplyOwesNoReplicaForItsApproval(t *testing.T) {
	t.Parallel()
	tables := []string{"issues", "artifacts", "artifact_versions", "artifact_reviews"}
	mp := openReplicas(t, 2, `
insert into artifacts (id, issue_key, project_key, slug, name, kind, role, created_by)
values ('60000000-0000-4000-8000-000000000001', 'WORK-1', 'WORK', 'verification-md', 'Verification.md', 'doc', 'verification', '{"kind":"session","id":"fixture-session"}');
insert into artifact_versions (artifact_id, number, markdown, authors)
values ('60000000-0000-4000-8000-000000000001', 1, 'Checked.', '[{"kind":"session","id":"fixture-session"}]');
insert into artifact_reviews (artifact_id, version, state, actor) values ('60000000-0000-4000-8000-000000000001', 1, 'approved', '{"kind":"user","id":"fixture@example.invalid"}');
delete from check_state_serials;`, tables...)
	if err := mp.pauseQuietTriggers(t.Context()); err != nil {
		t.Fatal(err)
	}
	writeReplicas(t, mp, tables...)
	wantReplicas(t, mp, `select concat_ws(' ', a.issue_key, r.state) from artifact_reviews r join artifacts a on a.id = r.artifact_id where a.project_key = 'WORK' order by a.issue_key`,
		"WORK-1 approved", "WORK-10 approved")
	wantReplicas(t, mp, `select issue_key from check_state_serials`)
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
		modes = `select string_agg(tgname || ' ' || tgenabled, ', ' order by tgname) from pg_trigger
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
