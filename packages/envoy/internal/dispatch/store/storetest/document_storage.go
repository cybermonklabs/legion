package storetest

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

// kept for one release: decisions-step
func DocumentStorage(t testing.TB, database *store.Store) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select format('doc_updates %s v%s xmin=%s content_changed=%s sha256=%s',
			artifact_id, version, xmin, content_changed, encode(sha256(update), 'hex')) from doc_updates
		union all select format('doc_compaction_owed %s xmin=%s', artifact_id, xmin) from doc_compaction_owed
		union all select format('artifact_versions %s v%s xmin=%s', artifact_id, number, xmin) from artifact_versions
		union all select format('doc_settlements_pending %s xmin=%s', artifact_id, xmin) from doc_settlements_pending
		order by 1
	`)
	if err != nil {
		t.Fatalf("read the documents' storage: %v", err)
	}
	stored, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the documents' storage: %v", err)
	}
	return stored
}

// kept for one release: decisions-step
func RequireDocumentStorageAsStored(t testing.TB, database *store.Store, before []string, during string) {
	t.Helper()
	after := DocumentStorage(t, database)
	if !slices.Equal(before, after) {
		gone := slices.DeleteFunc(slices.Clone(before), func(line string) bool { return slices.Contains(after, line) })
		added := slices.DeleteFunc(slices.Clone(after), func(line string) bool { return slices.Contains(before, line) })
		if len(gone) > 0 || len(added) > 0 {
			t.Fatalf("the documents' storage changed during %s: of its %d rows, %d are gone or rewritten:\n  %s\nand %d stand that it did not hold:\n  %s",
				during, len(before), len(gone), strings.Join(gone, "\n  "), len(added), strings.Join(added, "\n  "))
		}
	}
	t.Logf("the documents' storage held the same %d rows, each under the transaction that wrote it, through %s", len(after), during)
}
