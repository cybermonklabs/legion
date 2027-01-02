package telemetry

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/eventstoreaccess"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// SchemaFiles is the embedded migration set, from which a control takes a view's statement as the
// migration writes it, to make it again with one rule changed (timeline_test.go,
// repository_ci_test.go).
var SchemaFiles = schemaFiles

// Apply sends one migration's file and records its version, as the runner does for a version that
// the store has not recorded (later_migrations_test.go).
func Apply(ctx context.Context, client *eventstoreaccess.Client, migration pgmigrate.Migration) error {
	return apply(ctx, client.Exec, migration)
}

// SnapshotOf is the Snapshot that Run answers once client's store holds the boot's rows
// (store_schema_test.go).
func SnapshotOf(client *eventstoreaccess.Client) *Snapshot { return &Snapshot{client: client} }

// DropViewerFilter makes every statement of a Reader keep the rows of every viewer until t ends:
// the control of the board's read as a limited member, which must then find a hidden project's
// numbers (dispatch_reads_test.go).
func DropViewerFilter(t testing.TB) {
	kept := viewerClause
	viewerClause = func([]string) string { return "1" }
	t.Cleanup(func() { viewerClause = kept })
}

// SetExpectedDefinitions gives a store check the expected definitions of a test in place of
// storecheck_definitions.tsv's (storecheck_test.go).
func SetExpectedDefinitions(check *StoreCheck, expected map[string]string) { check.expected = expected }

// CheckStatements are every statement the store check sends (storecheck_test.go).
var CheckStatements = []string{checkServerStatement, readRecordedStatement, checkDuplicatesStatement, checkTablesStatement, checkUserStatement,
	checkGrantsStatement, checkKeeperStatement, checkReplicasStatement, checkChangesStatement, checkDDLStatement,
	checkRewriteStatement, checkRewritePartsStatement, heldVisibilitiesStatement}
