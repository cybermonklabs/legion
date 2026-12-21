package files_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The storage guard's line is written by the store, for every statement it refuses whichever
// writer sent it: through a store opened at the release before this one's schema version, the
// backfill (files/backfill.go) meets a version of an artifact whose read floor is this release's,
// its clearing of the row's bytes is refused once, and the store writes one line naming
// artifact_versions. The pass names the row it could not move, which keeps its bytes. Package
// docs samples its passes in its row of this name.
func TestEveryGuardRefusalWritesOneLineWhateverItsWriter(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	version := seedFileVersion(t, database, "floored", []byte("floored bytes"))
	if _, err := database.Pool.Exec(ctx, `
		insert into document_read_floors (artifact_id, read_version)
		select artifact_id, $2 from artifact_versions where id = $1
	`, version, pmdoc.SchemaVersion()); err != nil {
		t.Fatalf("give the artifact its read floor: %v", err)
	}
	guarded, lines := docstest.GuardedStore(t, database, pmdoc.SchemaVersion()-1)

	var report files.PassReport
	tables, err := lines.During(func() error {
		var err error
		report, err = files.BackfillRows(ctx, guarded.Pool, filestest.NewMemory(), &strings.Builder{})
		return err
	})
	if err != nil || report.Done != 0 || len(report.Failed) != 1 || !strings.Contains(report.Failed[0], version) {
		t.Fatalf("the backfill = %+v, %v; want the floored row named as failed and nothing moved", report, err)
	}
	if !slices.Equal(tables, []string{"artifact_versions"}) {
		t.Errorf("the backfill wrote storage guard lines naming %v, want one naming artifact_versions", tables)
	}
	if rowBytes(t, database, version) == nil {
		t.Error("the refused row lost its bytes")
	}
}
