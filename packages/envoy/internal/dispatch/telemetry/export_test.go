package telemetry

import "testing"

// SchemaFiles is the embedded migration set, from which a control takes a view's statement as the
// migration writes it, to make it again with one rule changed (timeline_test.go,
// repository_ci_test.go).
var SchemaFiles = schemaFiles

// EmbeddedSchema is the migrations as the runner loads them, in version order
// (later_migrations_test.go).
var EmbeddedSchema = embeddedSchema

// ExperimentStatements are the experiment reads' constant statements, each as a Reader sends it:
// every value of a read is a bound parameter, so these texts are all a read may send.
var ExperimentStatements = []string{
	experimentBoundsStatement + "\nFORMAT JSONEachRow",
	experimentMidpointStatement + "\nFORMAT JSONEachRow",
	experimentTiesStatement + "\nFORMAT JSONEachRow",
	experimentSumsStatement + "\nFORMAT JSONEachRow",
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
