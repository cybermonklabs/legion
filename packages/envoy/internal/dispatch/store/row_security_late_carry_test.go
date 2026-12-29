package store

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgerrcode"
)

// lateCarry writes a carry of the fifth result of storeOldChain, which has no keys, and says whether it waits for them.
const lateCarry = `insert into check_results (id, issue_key, check_issue_key, check_artifact_id, check_block_id,
		check_version, check_sha256, role, commit_sha, carried_from, verdict, actor)
	select md5('chain-6')::uuid, 'KEYCASE-1', pass.check_issue_key, pass.check_artifact_id, pass.check_block_id, pass.check_version, pass.check_sha256,
		'tester', repeat('f', 40), pass.commit_sha, 'pass', pass.actor
	from check_results pass where pass.id = md5('chain-5')::uuid and pass.target_project_keys is null
	returning target_project_keys is null and array_position(copied_project_keys, null) is not null`

// TestACarryWrittenBehindTheFillHoldsItOpenUntilItHasItsKeys: every full member reads a row without keys, so no project
// may become private while a carry still waits for those of the pass that it copies. Nothing writes the carry again.
func TestACarryWrittenBehindTheFillHoldsItOpenUntilItHasItsKeys(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	fillClock(t, database)
	seedContentProjects(t, database)
	storeOldChain(t, database, "check_results", 5, true)
	changeRow(t, database, `update key_fill_control set paused = false`)
	written := false
	around := func(ctx context.Context, batch func() (bool, error)) (bool, error) {
		done, err := batch()
		var began bool
		if readErr := database.Pool.QueryRow(ctx, `select exists (select from key_fills where table_name = 'check_results' and filled > 0)`).Scan(&began); readErr != nil {
			t.Fatal(readErr)
		}
		if written || !began {
			return done, err
		}
		written = true
		var waits bool
		if writeErr := database.Pool.QueryRow(ctx, lateCarry).Scan(&waits); writeErr != nil || !waits {
			t.Fatalf("carry a pass without keys: waits=%t (%v)", waits, writeErr)
		}
		left, readErr := keyFillsLeft(ctx, database.Pool)
		if readErr != nil || !slices.Contains(left, "the key fill of check_results has not ended") {
			t.Fatalf("while a carry waits for its keys the fills wait for %q (%v), want that of check_results among them", left, readErr)
		}
		return done, err
	}
	fills := rowSecurityKeyFills()
	for index := range fills {
		if fills[index].table == "check_results" {
			fills[index].around = around
		}
	}
	if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, fills); err != nil {
		t.Fatal(err)
	}
	if !written {
		t.Fatal("no carry was written while the fill ran")
	}
	if ended, err := database.KeyFillsDone(t.Context()); err != nil || !ended {
		t.Fatalf("the key fills are done=%t (%v), want done", ended, err)
	}
	if filled, copying := chainKeys(t, database, "check_results"); filled != 6 || copying != 5 {
		t.Errorf("%d results have keys and %d hold the project of the first, want 6 and 5", filled, copying)
	}
}

// TestAResultLeftWithoutKeysFailsTheKeyCheck: the check of the stored keys is the last thing between a row that a fill has
// missed and the first private project. Every other row has its keys here.
func TestAResultLeftWithoutKeysFailsTheKeyCheck(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	fillClock(t, database)
	seedContentProjects(t, database)
	storeOldChain(t, database, "check_results", 5, false)
	if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, []keyFill{{table: "check_results"}}); err != nil {
		t.Fatal(err)
	}
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	for _, statement := range []string{
		`set local session_replication_role = replica`,
		`update check_results set project_key = null, target_project_keys = null where id = ` + chainRow(5),
		`set local session_replication_role = origin`,
	} {
		if _, err := tx.Exec(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	var waits bool
	if err := tx.QueryRow(t.Context(), lateCarry).Scan(&waits); err != nil || !waits {
		t.Fatalf("carry a pass without keys: waits=%t (%v)", waits, err)
	}
	if _, err := tx.Exec(t.Context(), `update check_results set project_key = project_key where id = `+chainRow(5)); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if filled, _ := chainKeys(t, database, "check_results"); filled != 5 {
		t.Fatalf("%d results have keys, want all but the carry", filled)
	}

	name, complete, found := RowSecurityKeyCheck(RowSecurityClasses, "check_results")
	if !found {
		t.Fatal("check_results has no check of its keys")
	}
	changeRow(t, database, `alter table check_results add constraint `+name+` check (`+complete+`) not valid`)
	validate := func() error {
		_, err := database.Pool.Exec(t.Context(), `alter table check_results validate constraint `+name)
		return err
	}
	if state := ReadSQLState(validate()); !state.Is(pgerrcode.CheckViolation) || state.PgError().ConstraintName != name {
		t.Errorf("the check passes with a carry without keys: %v", state.PgError())
	}
	changeRow(t, database, `update check_results set project_key = project_key where id = `+chainRow(6))
	if err := validate(); err != nil {
		t.Errorf("the check fails once the carry has its keys: %v", err)
	}
	if filled, copying := chainKeys(t, database, "check_results"); filled != 6 || copying != 5 {
		t.Errorf("%d results have keys and %d hold the project of the first, want 6 and 5", filled, copying)
	}
}
