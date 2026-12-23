package telemetry

import (
	"context"
	"testing"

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

func MigrateBefore(ctx context.Context, client *Client, version int) ([]int, error) {
	migrations, err := embeddedSchema()
	if err != nil {
		return nil, err
	}
	var before []pgmigrate.Migration
	for _, migration := range migrations {
		if migration.Version < version {
			before = append(before, migration)
		}
	}
	return migrate(ctx, client, func(ctx context.Context, fn func(context.Context) error) error { return fn(ctx) }, before)
}

func DropViewerFilter(t testing.TB) {
	kept := viewerClause
	viewerClause = func([]string) string { return "1" }
	t.Cleanup(func() { viewerClause = kept })
}
