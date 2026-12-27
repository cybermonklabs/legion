package store

import (
	"slices"
	"strings"
	"testing"
)

func TestParentApprovalRolloutOwesPublishedChecksForUngatedChildren(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	var before, through int
	migrations := migratedTemplates.migrations(t)
	for _, migration := range migrations {
		switch {
		case strings.HasSuffix(migration.Name, "_parent_approval_reparent_basis.up.sql"):
			before = migration.Version - 1
		case strings.HasSuffix(migration.Name, "_parent_approval.up.sql"):
			through = migration.Version
		}
	}
	if before == 0 || through <= before {
		t.Fatal("cannot locate the parent approval upgrade in the embedded migrations")
	}
	db := openMigratedTestStore(t, before)

	execFixture(t, ctx, db, "seed Verification reviews and the earlier release's published check sets", `
		insert into projects (key, name, default_assignee, gated_steps) values
			('PAUG', 'Ungated', 'alice', '{}'),
			('PAGD', 'Gated', 'alice', '{spec}');
		insert into issues (key, project_key, number, title, created_by, rank) values
			('PAUG-1', 'PAUG', 1, 'Ungated root', '{"kind":"user","id":"alice"}', 'A'),
			('PAGD-1', 'PAGD', 1, 'Gated root', '{"kind":"user","id":"alice"}', 'B');
		insert into issues (key, project_key, number, title, created_by, rank, parent_key) values
			('PAUG-2', 'PAUG', 2, 'Ungated child', '{"kind":"user","id":"alice"}', 'C', 'PAUG-1'),
			('PAUG-3', 'PAUG', 3, 'Unapproved child', '{"kind":"user","id":"alice"}', 'D', 'PAUG-1'),
			('PAUG-4', 'PAUG', 4, 'Root with a parent in another project', '{"kind":"user","id":"alice"}', 'E', 'PAGD-1'),
			('PAUG-5', 'PAUG', 5, 'Child whose approval was withdrawn', '{"kind":"user","id":"alice"}', 'G', 'PAUG-1'),
			('PAGD-2', 'PAGD', 2, 'Gated child', '{"kind":"user","id":"alice"}', 'F', 'PAGD-1');

		insert into artifacts (issue_key, project_key, slug, name, kind, role, created_by)
		select key, project_key, 'verification-md', 'verification.md', 'doc', 'verification', created_by
		from issues where key <> 'PAGD-1';

		insert into artifact_versions (artifact_id, number, markdown)
		select a.id, v.number, v.markdown from artifacts a cross join (values
			(1, E':::check{#approved-check}\nThe command exits successfully.\n:::\n'),
			(2, E':::check{#draft-check}\nThe command prints a receipt.\n:::\n')
		) v(number, markdown);

		insert into artifact_reviews (artifact_id, version, state, kind, actor, carries_version, event_seq)
		select id, 1, 'approved', 'person', created_by, null, 1 from artifacts where issue_key <> 'PAUG-3';
		insert into artifact_reviews (artifact_id, version, state, kind, actor, carries_version, event_seq)
		select id, 1, 'changes_requested', 'person', created_by, null, 2 from artifacts where issue_key = 'PAUG-5';

		insert into check_state_sets
			(issue_key, repo, head_sha, check_artifact_id, checks, pull_requests, event_seq, verification_serial)
		select issue_key, 'acme/widgets', repeat('1', 40), id,
			case when issue_key = 'PAGD-2' then '{approved-check}'::text[] else '{draft-check}'::text[] end,
			'{7}', 11, 7
		from artifacts;

		insert into check_state_serials (issue_key, serial, verification_serial)
		select issue_key, 7, 7 from artifacts
		on conflict (issue_key) do update set serial = excluded.serial,
			verification_serial = excluded.verification_serial, basis_owed = null;
		delete from check_states_owed;
	`)

	assertPublication := func(phase string, wantOwed ...string) {
		t.Helper()
		var owed []string
		var legacyOwed, marked bool
		// Read a missing column as no stamp so the old schema can reach the repair assertion.
		if err := db.Pool.QueryRow(ctx, `
			select array(select issue_key from check_state_serials s
				where to_jsonb(s)->>'parent_verification_owed' is not null order by issue_key),
				exists (select from check_state_serials where basis_owed is not null),
				exists (select from check_states_owed)
		`).Scan(&owed, &legacyOwed, &marked); err != nil {
			t.Fatalf("%s: read pending check-state repairs: %v", phase, err)
		}
		if !slices.Equal(owed, wantOwed) || legacyOwed || marked {
			t.Errorf("%s: issues with parent_verification_owed = %v, legacy repair = %t, ordinary marks = %t; want %v, false, false",
				phase, owed, legacyOwed, marked, wantOwed)
		}
		for _, issue := range []string{"PAUG-1", "PAUG-2", "PAUG-3", "PAUG-4", "PAUG-5", "PAGD-2"} {
			var serial, serialBasis, setBasis, eventSeq int64
			if err := db.Pool.QueryRow(ctx, `
				select s.serial, s.verification_serial, sets.verification_serial, sets.event_seq
				from check_state_serials s join check_state_sets sets using (issue_key)
				where s.issue_key = $1
			`, issue).Scan(&serial, &serialBasis, &setBasis, &eventSeq); err != nil {
				t.Fatalf("%s: read %s's published check set: %v", phase, issue, err)
			}
			if serial != 7 || serialBasis != 7 || setBasis != 7 || eventSeq != 11 {
				t.Errorf("%s: %s's serial, issue stamp, set stamp, event sequence = (%d, %d, %d, %d), want (7, 7, 7, 11)",
					phase, issue, serial, serialBasis, setBasis, eventSeq)
			}
		}
	}

	assertPublication("before upgrade")
	applyAbove(t, db, migrations, before, through)
	assertPublication("after upgrade", "PAUG-2")
}
