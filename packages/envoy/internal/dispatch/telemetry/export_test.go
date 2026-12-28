package telemetry

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// The runner's statements a test that stands between it and ClickHouse tells apart
// (newReadBarrier): the version table's DDL, and the read of the recorded versions.
const (
	VersionTableDDL       = versionTableDDL
	ReadRecordedStatement = readRecordedStatement
)

// SchemaFiles is the embedded migration set, from which a control takes a view's statement as the
// migration writes it, to make it again with one rule changed (timeline_test.go,
// repository_ci_test.go).
var SchemaFiles = schemaFiles

// MigrateWithout applies the embedded migrations through last but the omitted versions, as a release
// that never held those does, with no key held: a test then stores rows as that release would and
// applies the rest with MigrateBefore (private_records_test.go).
func MigrateWithout(ctx context.Context, client *Client, last int, omitted ...int) ([]int, error) {
	embedded, err := embeddedSchema()
	if err != nil {
		return nil, fmt.Errorf("load the clickhouse migrations: %w", err)
	}
	migrations := slices.DeleteFunc(slices.Clone(embedded), func(migration pgmigrate.Migration) bool {
		return migration.Version > last || slices.Contains(omitted, migration.Version)
	})
	return migrate(ctx, client, func(ctx context.Context, fn func(context.Context) error) error { return fn(ctx) }, migrations)
}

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
	rows := make(map[string]Visibility, len(current))
	for _, project := range current {
		rows[project.Project] = project
	}
	return &Snapshot{client: client, rows: rows, proofBudget: slowStoreProofBudget}
}

// AllowSlowStore gives the refreshes of a snapshot that Run returned the time of NewSnapshotForTest.
func (s *Snapshot) AllowSlowStore() { s.proofBudget = slowStoreProofBudget }
