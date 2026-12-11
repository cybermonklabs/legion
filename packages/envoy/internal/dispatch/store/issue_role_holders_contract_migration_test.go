package store

import "testing"

const roleHoldersContractVersion = 20261211071327

// The contraction removes the mirror and the legacy primary key without changing either set's
// rows or the legacy table's other columns and indexes. Its actual operator rollback rebuilds a
// current legacy fold without changing the authoritative rows, restores both directions of the
// expansion's write protocol, and leaves the migration ready to apply again.
func TestTheContractStepDropsTheMirrorAndTheKeyAndItsWayBackRestoresThem(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openEmptyTestStore(t)
	migrateThrough(t, database, roleHoldersContractVersion-1)
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('INFRA', 'Infra', 'alice@d.example')`,
		`insert into issues (key, project_key, number, title, created_by, rank) values
			('INFRA-1', 'INFRA', 1, 'One', '{"kind":"user","id":"alice"}', 'U'),
			('INFRA-2', 'INFRA', 2, 'Two', '{"kind":"user","id":"alice"}', 'V')`,
		`insert into issue_role_holders (issue_key, role, session) values ('INFRA-1', 'tester', 'ses-stale')`,
		`delete from issue_role_session_holders`,
		`insert into issue_role_session_holders (issue_key, role, session, claim, works_step, recorded_at) values
			('INFRA-1', 'tester', 'ses-work', 'claim-work', true, '2026-12-10 01:00:00+00'),
			('INFRA-1', 'tester', 'ses-new', 'claim-new', false, '2026-12-10 02:00:00+00'),
			('INFRA-1', 'reviewer', 'ses-review-old', 'claim-review-old', false, '2026-12-10 01:00:00+00'),
			('INFRA-1', 'reviewer', 'ses-review-new', 'claim-review-new', false, '2026-12-10 02:00:00+00'),
			('INFRA-1', 'audit', 'ses-a', 'claim-a', false, '2026-12-10 02:00:00+00'),
			('INFRA-1', 'audit', 'ses-z', 'claim-z', false, '2026-12-10 02:00:00+00'),
			('INFRA-2', 'implementer', 'ses-other', 'claim-other', true, '2026-12-10 03:00:00+00')`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("seed %q: %v", statement, err)
		}
	}
	readText := func(label, statement string) string {
		t.Helper()
		var value string
		if err := database.Pool.QueryRow(ctx, statement).Scan(&value); err != nil {
			t.Fatalf("read %s: %v", label, err)
		}
		return value
	}
	const sessionRows = `select coalesce(jsonb_agg(to_jsonb(h) order by issue_key, session), '[]'::jsonb)::text from issue_role_session_holders h`
	const legacyRows = `select coalesce(jsonb_agg(to_jsonb(h) order by issue_key, session), '[]'::jsonb)::text from issue_role_holders h`
	const legacyColumns = `
		select jsonb_agg(jsonb_build_array(attname, atttypid, atttypmod, attnotnull) order by attnum)::text
		from pg_attribute where attrelid = 'issue_role_holders'::regclass and attnum > 0 and not attisdropped
	`
	const legacyIndexes = `
		select coalesce(string_agg(indexname || ':' || indexdef, E'\n' order by indexname), '')
		from pg_indexes where schemaname = 'public' and tablename = 'issue_role_holders'
		  and indexname <> 'issue_role_holders_pkey'
	`
	sessions := readText("the authoritative rows", sessionRows)
	legacy := readText("the stale legacy rows", legacyRows)
	columns := readText("the legacy columns", legacyColumns)
	indexes := readText("the other legacy indexes", legacyIndexes)
	requireSessions := func(when string) {
		t.Helper()
		if got := readText("the authoritative rows "+when, sessionRows); got != sessions {
			t.Fatalf("%s changed the authoritative rows, claims, steps or times: got %s, want %s", when, got, sessions)
		}
	}
	requireSchema := func(restored bool) {
		t.Helper()
		var trigger, function, key bool
		if err := database.Pool.QueryRow(ctx, `
			select exists (select 1 from pg_trigger where tgrelid = 'issue_role_holders'::regclass
			                 and tgname = 'role_holders_mirror' and not tgisinternal),
			       to_regprocedure('role_holders_mirror()') is not null,
			       exists (select 1 from pg_constraint where conrelid = 'issue_role_holders'::regclass and contype = 'p')
		`).Scan(&trigger, &function, &key); err != nil {
			t.Fatalf("read the mirror and primary key: %v", err)
		}
		if trigger != restored || function != restored || key != restored {
			t.Fatalf("mirror trigger=%t function=%t primary key=%t, want all %t", trigger, function, key, restored)
		}
		if got := readText("the legacy columns", legacyColumns); got != columns {
			t.Fatalf("the legacy columns changed: got %s, want %s", got, columns)
		}
		if got := readText("the other legacy indexes", legacyIndexes); got != indexes {
			t.Fatalf("the unrelated indexes changed: got %s, want %s", got, indexes)
		}
	}
	requireCode := func(label, want string, err error) {
		t.Helper()
		if code, _ := sqlState(err); code != want {
			t.Fatalf("%s answered %v, want SQLSTATE %s", label, err, want)
		}
	}
	requireSchema(true)

	migrateAbove(t, database, roleHoldersContractVersion-1, roleHoldersContractVersion)
	requireSchema(false)
	requireSessions("the contraction")
	if got := readText("the legacy rows after contraction", legacyRows); got != legacy {
		t.Fatalf("the contraction changed legacy data: got %s, want %s", got, legacy)
	}
	_, err := database.Pool.Exec(ctx, releaseBeforeInsert, "INFRA-1", []string{"planner"}, []string{"ses-before"})
	requireCode("the pre-expansion insert after contraction", "42P10", err)
	// The primary key is absent, but the independent unique session index still holds. A legacy
	// write neither mirrors a new session nor changes the authoritative claims and steps.
	if _, err := database.Pool.Exec(ctx, `insert into issue_role_holders (issue_key, role, session) values ('INFRA-1', 'tester', 'ses-duplicate-role')`); err != nil {
		t.Fatalf("write another legacy tester after the key dropped: %v", err)
	}
	_, err = database.Pool.Exec(ctx, `insert into issue_role_holders (issue_key, role, session) values ('INFRA-1', 'reviewer', 'ses-duplicate-role')`)
	requireCode("a duplicate legacy session", "23505", err)
	requireSessions("a legacy write with no mirror")

	if _, err := database.Pool.Exec(ctx, wayBackOf(t, "20261211071327_issue_role_holders_contract.up.sql")); err != nil {
		t.Fatalf("the actual operator rollback: %v", err)
	}
	requireSchema(true)
	requireSessions("the rollback")
	if got, want := readText("the restored legacy fold", `
		select string_agg(issue_key || ':' || role || '=' || session, ',' order by issue_key, role collate "C") from issue_role_holders
	`), "INFRA-1:audit=ses-z,INFRA-1:reviewer=ses-review-new,INFRA-1:tester=ses-work,INFRA-2:implementer=ses-other"; got != want {
		t.Fatalf("the restored legacy fold is %q, want %q", got, want)
	}
	var timesKept bool
	if err := database.Pool.QueryRow(ctx, `
		select bool_and(s.session is not null and s.recorded_at = h.recorded_at)
		from issue_role_holders h left join issue_role_session_holders s
		  on s.issue_key = h.issue_key and s.session = h.session and s.role = h.role
	`).Scan(&timesKept); err != nil || !timesKept {
		t.Fatalf("the restored fold kept its winners' recorded times=%t, %v; want true", timesKept, err)
	}
	if got := readText("the restored primary key", `
		select pg_get_constraintdef(oid) from pg_constraint
		where conrelid = 'issue_role_holders'::regclass and contype = 'p'
	`); got != "PRIMARY KEY (issue_key, role)" {
		t.Fatalf("the restored primary key is %q, want (issue_key, role)", got)
	}
	if got := readText("the rollback's version record", `select count(*)::text from schema_migrations where version = 20261211071327`); got != "0" {
		t.Fatalf("after rollback the version is recorded %s times, want zero", got)
	}
	_, err = database.Pool.Exec(ctx, `insert into issue_role_holders (issue_key, role, session) values ('INFRA-1', 'tester', 'ses-refused')`)
	requireCode("a second legacy tester after rollback", "23505", err)
	if _, err := database.Pool.Exec(ctx, releaseBeforeInsert, "INFRA-1", []string{"tester"}, []string{"ses-ignored"}); err != nil {
		t.Fatalf("the pre-expansion insert against a restored role: %v", err)
	}
	requireSessions("the restored key's ON CONFLICT DO NOTHING")

	// A dual writer's marker must skip the restored UPDATE trigger, or it would erase the
	// winner's claim and works_step. The SQL restoration alone does not restore application code.
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin a marked legacy write: %v", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `set local legion.role_holders_by_session = 'on'`); err != nil {
		t.Fatalf("set the dual writer's marker: %v", err)
	}
	if _, err := tx.Exec(ctx, `update issue_role_holders set recorded_at = recorded_at where issue_key = 'INFRA-1' and role = 'tester'`); err != nil {
		t.Fatalf("the marked legacy update: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the marked legacy update: %v", err)
	}
	requireSessions("the marked legacy write")

	// The actual pre-expansion insert works again. Its insert, update and delete mirror into
	// the new table, while the sessions hidden by the legacy fold and their metadata survive.
	if _, err := database.Pool.Exec(ctx, releaseBeforeInsert, "INFRA-1", []string{"planner"}, []string{"ses-before"}); err != nil {
		t.Fatalf("the pre-expansion insert after rollback: %v", err)
	}
	if got := readText("the mirrored insert", `
		select role || ':' || claim || ':' || works_step from issue_role_session_holders where issue_key = 'INFRA-1' and session = 'ses-before'
	`); got != "planner::false" {
		t.Fatalf("the restored mirror inserted %q, want planner with no claim and no step", got)
	}
	if _, err := database.Pool.Exec(ctx, `update issue_role_session_holders set claim = 'claim-before', works_step = true where session = 'ses-before'`); err != nil {
		t.Fatalf("give the mirrored planner a claim and a step: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `update issue_role_holders set recorded_at = recorded_at + interval '1 second' where session = 'ses-before'`); err != nil {
		t.Fatalf("update the legacy planner: %v", err)
	}
	var updated bool
	if err := database.Pool.QueryRow(ctx, `
		select s.claim = '' and not s.works_step and s.recorded_at = h.recorded_at
		from issue_role_holders h join issue_role_session_holders s using (issue_key, session)
		where h.session = 'ses-before'
	`).Scan(&updated); err != nil || !updated {
		t.Fatalf("the restored UPDATE mirror reset the claim and step and kept the time=%t, %v; want true", updated, err)
	}
	if _, err := database.Pool.Exec(ctx, `delete from issue_role_holders where session = 'ses-before'`); err != nil {
		t.Fatalf("delete the legacy planner: %v", err)
	}
	requireSessions("the pre-expansion insert, update and delete")

	legacy = readText("the current legacy fold before reapplication", legacyRows)
	migrateAbove(t, database, roleHoldersContractVersion-1, roleHoldersContractVersion)
	requireSchema(false)
	requireSessions("the roll forward")
	if got := readText("the legacy fold after reapplication", legacyRows); got != legacy {
		t.Fatalf("the roll forward changed legacy rows: got %s, want %s", got, legacy)
	}
	if got := readText("the roll forward's version record", `select count(*)::text from schema_migrations where version = 20261211071327`); got != "1" {
		t.Fatalf("after the roll forward the version is recorded %s times, want one", got)
	}
	_, err = database.Pool.Exec(ctx, releaseBeforeInsert, "INFRA-1", []string{"planner"}, []string{"ses-after"})
	requireCode("the pre-expansion insert after the roll forward", "42P10", err)
	if _, err := database.Pool.Exec(ctx, `insert into issue_role_holders (issue_key, role, session) values ('INFRA-1', 'tester', 'ses-after')`); err != nil {
		t.Fatalf("write a legacy row after the roll forward: %v", err)
	}
	requireSessions("the legacy write after the roll forward")
}
