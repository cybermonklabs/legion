package telemetry

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const (
	VersionTableDDL       = versionTableDDL
	ReadRecordedStatement = readRecordedStatement
)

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
