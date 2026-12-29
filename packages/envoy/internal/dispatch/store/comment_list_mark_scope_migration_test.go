package store

import (
	"context"
	"fmt"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/explaintest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
)

const commentListMarkScopeOwnersVersion = 20261226082000

func TestCommentListMarkScopeMigrationDownAndUpPreserveMarksAndDistinguishBuffers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	var correction pgmigrate.Migration
	for _, migration := range shippedMigrations(t) {
		if migration.Version == commentListMarkScopeOwnersVersion {
			correction = migration
			break
		}
	}
	if correction.Down == "" {
		t.Fatalf("migration %d needs its reversible function replacement", commentListMarkScopeOwnersVersion)
	}
	database := openMigratedTestStore(t, migrationBefore(t, commentListMarkScopeOwnersVersion))
	seedScopeMarkGraph(t, database)
	if _, err := database.Pool.Exec(ctx, `alter table comments set (autovacuum_enabled = off, toast.autovacuum_enabled = off)`); err != nil {
		t.Fatal(err)
	}
	up := func() {
		t.Helper()
		if err := database.migrate(ctx, migrationsThrough(t, commentListMarkScopeOwnersVersion)); err != nil {
			t.Fatalf("apply scope-owner migration: %v", err)
		}
	}
	down := func(commit bool) {
		t.Helper()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		for _, statement := range pgmigrate.Statements(correction.Down) {
			if _, err := tx.Exec(ctx, statement); err != nil {
				t.Fatalf("run scope-owner rollback: %v", err)
			}
		}
		if _, err := tx.Exec(ctx, `delete from schema_migrations where version = $1`, commentListMarkScopeOwnersVersion); err != nil {
			t.Fatalf("remove rolled-back migration's recorded version: %v", err)
		}
		if commit {
			if err := tx.Commit(ctx); err != nil {
				t.Fatalf("commit scope-owner rollback: %v", err)
			}
		}
	}
	up()
	var before, after, oldBefore, oldAfter float64
	var readBefore, readAfter, oldReadBefore, oldReadAfter float64
	for i, size := range []int{1024, 8192} {
		first := 1
		if i > 0 {
			first = 1025
		}
		growScopeUnrelatedComments(t, database, first, size)
		down(false)
		repaired := measureScopeMarkBuffers(t, database)
		repairedRead := requireScopeCalls(t, database, []string{scopeCommentID(1)}, scopeCycleMarks())
		down(true)
		prior := measureScopeMarkBuffers(t, database)
		priorRead := requireScopeCalls(t, database, []string{scopeCommentID(1)}, scopeCycleMarks())
		up()
		again := measureScopeMarkBuffers(t, database)
		reapplied := fmt.Sprintf("reapplied scope function at %d unrelated comments", size)
		requireScopeBufferObservations(t, reapplied, repaired, again)
		requireScopeBufferGrowth(t, reapplied, repaired, again)
		if i == 0 {
			before, oldBefore = repaired, prior
			readBefore, oldReadBefore = repairedRead, priorRead
		} else {
			after, oldAfter = repaired, prior
			readAfter, oldReadAfter = repairedRead, priorRead
		}
		t.Logf("unrelated comments %d; production up %.0f, down %.0f, up again %.0f; scope read with local recorder up %.0f, down %.0f shared hit+read buffers", size, repaired, prior, again, repairedRead, priorRead)
	}
	requireScopeBufferObservations(t, "repaired scope function", before, after)
	requireScopeBufferObservations(t, "repaired scope read with local recorder", readBefore, readAfter)
	requireScopeBufferObservations(t, "prior scope function", oldBefore, oldAfter)
	requireScopeBufferObservations(t, "prior scope read with local recorder", oldReadBefore, oldReadAfter)
	requireScopeBufferGrowth(t, "repaired scope function", before, after)
	requireScopeBufferGrowth(t, "repaired scope read with local recorder", readBefore, readAfter)
	explaintest.RequireControlFails(t, "scope marking with unrelated-table growth", "the restored prior function",
		"a scope walk from the redundant owner refetch over unrelated comments",
		nil,
		func(tb testing.TB) { requireScopeBufferGrowth(tb, "prior scope function", oldBefore, oldAfter) })
	explaintest.RequireControlFails(t, "scope read with unrelated-table growth", "the restored prior read with local recorder",
		"a scope walk from the redundant owner refetch over unrelated comments",
		nil,
		func(tb testing.TB) {
			requireScopeBufferGrowth(tb, "prior scope read with local recorder", oldReadBefore, oldReadAfter)
		})
}
