package telemetry

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// SchemaFiles is the embedded migration set, from which a control takes a view's statement as the
// migration writes it, to make it again with one rule changed (timeline_test.go,
// repository_ci_test.go).
var SchemaFiles = schemaFiles

// EmbeddedSchema is the migrations as the runner loads them, in version order
// (later_migrations_test.go).
var EmbeddedSchema = embeddedSchema

// MigrateWithout applies every embedded migration but those of versions, as a store holds them that
// ran a release with later migrations before the release that brings these.
func MigrateWithout(ctx context.Context, client *Client, versions ...int) ([]int, error) {
	migrations, err := embeddedSchema()
	if err != nil {
		return nil, err
	}
	return migrate(ctx, client, Unlocked, slices.DeleteFunc(slices.Clone(migrations), func(migration pgmigrate.Migration) bool {
		return slices.Contains(versions, migration.Version)
	}))
}

// SnapshotOf is the Snapshot that Run answers once client's store holds the boot's rows
// (store_schema_test.go).
func SnapshotOf(client *Client) *Snapshot { return &Snapshot{client: client} }

// DropViewerFilter makes every statement of a Reader keep the rows of every viewer until t ends:
// the control of the board's read as a limited member, which must then find a hidden project's
// numbers (dispatch_reads_test.go).
func DropViewerFilter(t testing.TB) {
	kept := viewerClause
	viewerClause = func([]string) string { return "1" }
	t.Cleanup(func() { viewerClause = kept })
}

// slowStoreProofBudget is the time that a test's refresh gives the capture and the proofs of public
// records, so that a store that writes slowly finishes both in the one refresh that the test reads.
const slowStoreProofBudget = time.Minute

// NewSnapshotForTest supplies a previously completed observation for source-order and grant tests.
func NewSnapshotForTest(client *Client, current []Visibility) *Snapshot {
	return &Snapshot{client: client, rows: byProject(current), proofBudget: slowStoreProofBudget}
}

// AllowSlowStore gives the refreshes of a snapshot that Run returned the time of NewSnapshotForTest.
func (s *Snapshot) AllowSlowStore() { s.proofBudget = slowStoreProofBudget }
