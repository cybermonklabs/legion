package telemetry

import "testing"

const (
	VersionTableDDL       = versionTableDDL
	ReadRecordedStatement = readRecordedStatement
)

var SchemaFiles = schemaFiles


func DropViewerFilter(t testing.TB) {
	kept := viewerClause
	viewerClause = func([]string) string { return "1" }
	t.Cleanup(func() { viewerClause = kept })
}
