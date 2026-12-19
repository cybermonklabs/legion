package store_test

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// fillApplication names the pool of the boot's version count fill a test holds a row against.
const fillApplication = "version-count-fill"

// The boot's fill of artifact_version_counts, beside a version write whose first count row of an
// artifact of the fill's batch is uncommitted for 6 s, waits for that row outside its transaction
// (Verification v30, a moved lock wait's head test): from before the wait until the fill commits,
// every transaction of the fill ends within 5 s, its bounded tries included; no transaction that
// waited is the one that writes the batch; that one began after the holder let go; and, the write
// rolled back, the fill stores the artifact's count.
func TestTheVersionCountFillWaitsForAWritersCountRowOutsideItsTransaction(t *testing.T) {
	// Not parallel: the witness's samplers judge gaps of 100 ms between their reads, which the
	// package's tests beside it could stretch.
	ctx := context.Background()
	database := store.OpenMigratedTestStoreForTest(t, store.LatestMigrationVersionForTest())
	var artifact string
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('FILL', 'FILL', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank)
			values ('FILL-1', 'FILL', 1, 'A fill beside a write', '{"kind":"user","id":"alice"}'::jsonb, 'U')`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	if err := database.Pool.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ('FILL-1', 'FILL', 'notes', 'notes', 'doc', false, '{"kind":"user","id":"alice"}'::jsonb)
		returning id::text`).Scan(&artifact); err != nil {
		t.Fatalf("seed the artifact: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `delete from artifact_version_counts where artifact_id = $1::uuid`, artifact); err != nil {
		t.Fatalf("leave the artifact with no count row: %v", err)
	}
	storetest.RecordInvocationWrites(t, database, "artifact_version_counts")
	firstRow := storetest.InvocationRows(`insert into artifact_version_counts (artifact_id, version_count) values ('` + artifact + `', 1)`)
	named := storetest.InvocationStore(t, database, fillApplication)
	err, invocation := storetest.WitnessInvocation(t, database, fillApplication, firstRow, func(ctx context.Context) error {
		_, err := store.FillVersionCounts(ctx, named.Pool)
		return err
	})
	if err != nil {
		t.Fatalf("FillVersionCounts: %v", err)
	}
	invocation.RequireMovedWait(t)
	var count int
	if err := database.Pool.QueryRow(ctx, `select version_count from artifact_version_counts where artifact_id = $1::uuid`, artifact).Scan(&count); err != nil || count != 0 {
		t.Fatalf("the artifact's count row once the write rolled back: %d, %v; want 0, the fill's own", count, err)
	}
}
