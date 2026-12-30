package main

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheCopyStopsAtAValueThatNoServerWrites gives values to three of the columns that the copy
// expects to be empty (copyEmptyColumns) and writes one agent session, whose table is new and empty
// on the server. The copy names each filled column at once, before it scrubs or multiplies anything.
// Without those values the same copy runs, and leaves the columns empty.
func TestTheCopyStopsAtAValueThatNoServerWrites(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	writeSmallCopySource(t, database, "EMP", 1)
	exec := func(sql string) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", firstLine(sql), err)
		}
	}
	opts := copyOptions{Multiple: 2, PrivateProjects: []string{}, RecoveryPoint: time.Now().Add(-72 * time.Hour).UTC()}

	exec(`update comments set project_key = 'EMP';
		update artifacts set owner = 'alice', parties = '{}';
		insert into agent_sessions (id) values ('ses-emp')`)
	_, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts)
	const filled = "holds values in agent_sessions.id, agent_sessions.target_project_keys, agent_sessions.first_at, artifacts.owner, artifacts.parties, comments.project_key, "
	if err == nil || !strings.Contains(err.Error(), filled) {
		t.Fatalf("the copy of a source with values that no server writes answered %v, want a refusal that %s", err, filled)
	}
	var steps int
	if err := database.Pool.QueryRow(ctx, `select count(*) from public.loadtest_copy_progress where step <> $1`, copyStepCensus).Scan(&steps); err != nil {
		t.Fatal(err)
	}
	if issues := countTable(t, ctx, database.Pool, "issues"); steps != 0 || issues != 1 {
		t.Errorf("the refused copy recorded %d steps past its census and left %d issues, want none and the source's 1", steps, issues)
	}

	exec(`update comments set project_key = null;
		update artifacts set owner = null, parties = null;
		delete from agent_sessions`)
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts); err != nil {
		t.Fatalf("the copy of the source without those values: %v", err)
	}
	if issues := countTable(t, ctx, database.Pool, "issues"); issues != 2 {
		t.Errorf("the copy holds %d issues, want 2", issues)
	}
	after, err := copyFilledColumns(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	if len(after) > 0 {
		t.Errorf("the copy wrote values in %v, want none", after)
	}
}
