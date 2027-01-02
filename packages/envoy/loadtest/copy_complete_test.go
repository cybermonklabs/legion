package main

import (
	"context"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestCheckCompletePassesAFinishedCopy runs a whole small copy, then `loadgen copy -check-complete`
// on its copy id (through copyDatabase, so the target guard runs first) and finds it complete. The
// copy's source holds no setting of the server's role, as a restored dump holds none, and the
// finished copy's sessions of that role start at production's limit. With one trigger off that fills
// stored keys, the check refuses the same copy and names the trigger.
func TestCheckCompletePassesAFinishedCopy(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeSmallCopySource(t, database, "DONE", 3)
	limit := func() (shown string) {
		t.Helper()
		conn, err := pgx.Connect(ctx, database.Pool.Config().ConnString())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close(ctx)
		if err := conn.QueryRow(ctx, "show statement_timeout").Scan(&shown); err != nil {
			t.Fatal(err)
		}
		return shown
	}
	const reset = `do $$ begin execute format('alter role %I in database %I reset statement_timeout', current_user, current_database()); end $$`
	if _, err := database.Pool.Exec(ctx, reset); err != nil {
		t.Fatal(err)
	}
	if shown := limit(); shown != "0" {
		t.Fatalf("the source's role starts at a statement_timeout of %s, want none, as on a restored dump", shown)
	}
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		CopyID: "done-copy", Multiple: copyTestMultiple, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}
	if shown := limit(); shown != "30s" {
		t.Errorf("the copy's server starts its sessions at a statement_timeout of %s, want production's 30s", shown)
	}
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		CheckComplete: true, CopyID: "done-copy",
	}); err != nil {
		t.Fatalf("copy -check-complete on a finished copy = %v, want nil", err)
	}
	_, counted, err := parseCopyCLI([]string{"-dsn-file", credentialFileAt(t, "dsn", "postgres://user@postgres.ns.svc:5432/dispatch"),
		"-target", "incluster", "-namespace", "ns", "-check-complete", "-upkeep-counted", "-copy-id", "done-copy"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), counted); err == nil || !strings.Contains(err.Error(), "search_upkeep") {
		t.Errorf("copy -check-complete -upkeep-counted before the search upkeep's first count = %v, want it refused by name", err)
	}
	if _, err := database.Pool.Exec(ctx, `update search_upkeep_state set marking = true, activated_at = now()`); err != nil {
		t.Fatal(err)
	}
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), counted); err != nil {
		t.Errorf("copy -check-complete -upkeep-counted after that count = %v, want nil", err)
	}
	if _, err := database.Pool.Exec(ctx, `alter table comments disable trigger zz_row_security_stamp`); err != nil {
		t.Fatal(err)
	}
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), counted); err == nil || !strings.Contains(err.Error(), "comments.zz_row_security_stamp") {
		t.Errorf("copy -check-complete with a key trigger off = %v, want it refused by name", err)
	}
}

// TestCheckCompleteRefusesACopyStoppedPartWay stops a copy after a few replicate steps (the resume
// test's StopAfterSteps) and finds -check-complete refuse it, naming the first table and replica
// the copy did not reach -- a table and replica that genuinely has no replicate row.
func TestCheckCompleteRefusesACopyStoppedPartWay(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeResumeCopySource(t, database)
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		CopyID: "stopped-copy", Multiple: copyTestMultiple, PrivateProjects: []string{}, SkipMigrate: true, StopAfterSteps: 40, RecoveryPoint: time.Now().UTC(),
	}); !errors.Is(err, errCopyStopped) {
		t.Fatalf("the stopped copy ended with %v, want errCopyStopped", err)
	}
	_, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		CheckComplete: true, CopyID: "stopped-copy",
	})
	if err == nil {
		t.Fatal("copy -check-complete on a copy stopped part way = nil, want refusal")
	}
	m := regexp.MustCompile(`table "(.+?)" replica (\d+) is not copied`).FindStringSubmatch(err.Error())
	if m == nil {
		t.Fatalf("stopped-copy refusal = %v, want it to name the first undone table and replica", err)
	}
	namedTable := m[1]
	namedReplica, convErr := strconv.Atoi(m[2])
	if convErr != nil {
		t.Fatal(convErr)
	}
	var copied bool
	if e := database.Pool.QueryRow(ctx, `select exists (select 1 from public.loadtest_copy_progress
		where copy_id = 'stopped-copy' and step = 'replicate' and table_name = $1 and replica = $2)`,
		namedTable, namedReplica).Scan(&copied); e != nil {
		t.Fatal(e)
	}
	if copied {
		t.Errorf("the refusal named table %q replica %d, but the stopped copy did copy it", namedTable, namedReplica)
	}
}

// TestCheckCompleteRefusesAForeignCopyID makes one finished copy, then -check-complete on another
// copy id is refused for holding no rows of public.loadtest_copy_progress.
func TestCheckCompleteRefusesAForeignCopyID(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeSmallCopySource(t, database, "OWNED", 3)
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		CopyID: "owned-copy", Multiple: copyTestMultiple, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}
	_, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		CheckComplete: true, CopyID: "someone-elses-copy",
	})
	if err == nil {
		t.Fatal("copy -check-complete on a foreign copy id = nil, want refusal")
	}
	if !strings.Contains(err.Error(), "holds no row") {
		t.Errorf("foreign copy id refusal = %v, want it to name that the copy id holds no rows", err)
	}
}

// TestCheckCompleteRefusesADatabaseWithNoProgressTable finds -check-complete refuse a clone that was
// never copied: it holds no public.loadtest_copy_progress table at all.
func TestCheckCompleteRefusesADatabaseWithNoProgressTable(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	_, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		CheckComplete: true, CopyID: "any-copy",
	})
	if err == nil {
		t.Fatal("copy -check-complete on a database with no progress table = nil, want refusal")
	}
	if !strings.Contains(err.Error(), "no public.loadtest_copy_progress table") {
		t.Errorf("no-progress-table refusal = %v, want it to name the missing table", err)
	}
}

// TestCheckCompleteRefusesAnUndecodableCensusRecord writes every single-step progress row of a copy
// but leaves the census row's record null, so its multiple cannot be read. -check-complete must
// refuse it rather than read the multiple as zero and pass on the handful of single-step rows.
func TestCheckCompleteRefusesAnUndecodableCensusRecord(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	prog := copyProgress{pool: database.Pool, copyID: "broken-census"}
	if err := prog.ensure(ctx); err != nil {
		t.Fatal(err)
	}
	for _, step := range []string{copyStepCensus, copyStepScrub, copyStepMaps, copyStepDropIndex, copyStepBuildIndex, copyStepNumbers, copyStepRebuild, copyStepSearch} {
		if _, err := database.Pool.Exec(ctx, `insert into public.loadtest_copy_progress (copy_id, step, table_name, replica, record) values ($1, $2, '', 0, null)`, "broken-census", step); err != nil {
			t.Fatal(err)
		}
	}
	if err := checkCopyComplete(ctx, database, "broken-census", nil); err == nil {
		t.Fatal("checkCopyComplete passed a copy whose census record does not decode")
	}
}
