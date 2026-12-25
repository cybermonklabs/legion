package telemetry

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry/migrator"
)

// The runner's statements a test that stands between it and ClickHouse tells apart
// (newReadBarrier): the version table's DDL, and the read of the recorded versions.
const (
	VersionTableDDL       = migrator.VersionTableDDL
	ReadRecordedStatement = migrator.ReadRecordedStatement
)

// SchemaFiles is the embedded migration set, from which a control takes a view's statement as the
// migration writes it, to make it again with one rule changed (timeline_test.go,
// repository_ci_test.go).
var SchemaFiles = migrationFiles

// DropViewerFilter makes every statement of a Reader keep the rows of every viewer until t ends:
// the control of the board's read as a limited member, which must then find a hidden project's
// numbers (dispatch_reads_test.go).
func DropViewerFilter(t testing.TB) {
	kept := viewerClause
	viewerClause = func([]string) string { return "1" }
	t.Cleanup(func() { viewerClause = kept })
}
