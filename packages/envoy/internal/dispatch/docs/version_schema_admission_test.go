package docs

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The background passes' test of the admission by the stored schema version: each pass that
// parses a stored version admits it by the schema version it declares before the parse, and
// answers a version that declares one this build does not read as it answers an element this
// build does not know. The test reaches each pass through the package's API and writes each
// declaration by SQL, in the version's form row, making the table of the versions' forms where the
// database lacks it (addDeclaredTable).

// backgroundVariant is one row of what a stored version holds and declares: known elements alone,
// or beside an element this build does not know (UnknownElementForTest), and the schema version
// the row declares, 0 for none. newer is whether a pass answers it as unknown content.
type backgroundVariant struct {
	name     string
	unknown  bool
	declares int
	newer    bool
}

// backgroundVariants is the five rows each pass is walked with: known elements declaring nothing
// and declaring this build's schema version, which each pass reads; known elements declaring the
// version after it, which only the admission refuses; and an unknown element declaring nothing and
// this build's version, which the parse refuses either way.
func backgroundVariants() []backgroundVariant {
	reads := pmdoc.SchemaVersion()
	return []backgroundVariant{
		{name: "known elements declaring nothing"},
		{name: "known elements declaring the schema version this build reads", declares: reads},
		{name: "known elements declaring a newer schema version", declares: reads + 1, newer: true},
		{name: "an unknown element declaring nothing", unknown: true, newer: true},
		{name: "an unknown element declaring the schema version this build reads", unknown: true, declares: reads, newer: true},
	}
}

// addDeclaredTable makes the table of the versions' forms, artifact_version_forms, with its
// columns and its key and no other constraint, where the database lacks it. Where the migrations
// have run the table is there, so the statement changes nothing.
func addDeclaredTable(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		create table if not exists artifact_version_forms (
		  version_id uuid primary key,
		  text_form smallint,
		  delta_base integer,
		  delta jsonb,
		  text_sha256 bytea,
		  text_length integer,
		  schema_version integer
		)`); err != nil {
		t.Fatalf("make the table of the versions' forms the database lacks: %v", err)
	}
}

// newestVersionNumber is the number of artifactID's newest version.
func newestVersionNumber(t *testing.T, database *store.Store, artifactID string) int {
	t.Helper()
	var newest int
	if err := database.Pool.QueryRow(context.Background(),
		`select coalesce(max(number), 0) from artifact_versions where artifact_id = $1::uuid`, artifactID).Scan(&newest); err != nil {
		t.Fatalf("read the newest version of %s: %v", artifactID, err)
	}
	return newest
}
