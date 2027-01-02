package versionstest

import (
	"context"
	"crypto/sha256"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// T is what a helper here needs of a testing.TB. The seed command imports this package too, and links no test library.
type T interface {
	Helper()
	Fatalf(format string, args ...any)
	Context() context.Context
}

// DB is what a helper here needs of a pool or a transaction.
type DB interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// SeedDocument adds a document to an issue, and the issue and its project where they are missing, and returns its id.
func SeedDocument(t T, db DB, projectKey, issueKey string, issueNum int, slug string) (artifactID string) {
	t.Helper()
	if _, err := db.Exec(t.Context(), `
		insert into projects (key, name, default_assignee) values ($1, $1, 'alice@d.example')
		on conflict (key) do nothing`, projectKey); err != nil {
		t.Fatalf("seed project %s: %v", projectKey, err)
	}
	if _, err := db.Exec(t.Context(), `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ($1, $2, $3, 'Doc', '{"kind":"user","id":"alice"}', 'U')
		on conflict (key) do nothing`, issueKey, projectKey, issueNum); err != nil {
		t.Fatalf("seed issue %s: %v", issueKey, err)
	}
	if err := db.QueryRow(t.Context(), `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ($1, $2, $3, $3 || '.md', 'doc', false, '{"kind":"user","id":"alice"}')
		returning id::text`, issueKey, projectKey, slug).Scan(&artifactID); err != nil {
		t.Fatalf("seed document %s/%s: %v", issueKey, slug, err)
	}
	return artifactID
}

// InsertWhole adds a version that holds its whole text, without its search words.
func InsertWhole(t T, db DB, artifactID string, number int, markdown string, schemaVersion int) {
	t.Helper()
	stmt, args, err := versions.Insert(versions.InsertParams{
		Columns:       "artifact_id, number, authors",
		Values:        "$1::uuid, $2, '[]'",
		Args:          []any{artifactID, number},
		Markdown:      markdown,
		SchemaVersion: schemaVersion,
	})
	if err != nil {
		t.Fatalf("versions.Insert: %v", err)
	}
	if _, err := db.Exec(t.Context(), stmt, args...); err != nil {
		t.Fatalf("insert whole version %d: %v", number, err)
	}
}

const plantDeltaSQL = `
	with form as (
	  insert into artifact_version_forms as f (version_id, text_form, delta_base, delta, text_sha256, text_length)
	  select v.id, 2, $6, $3::jsonb, $4, $5
	    from artifact_versions v
	   where v.artifact_id = $1::uuid and v.number = $2 and v.markdown is not null
	  on conflict (version_id) do update
	     set text_form = excluded.text_form, delta_base = excluded.delta_base, delta = excluded.delta,
	         text_sha256 = excluded.text_sha256, text_length = excluded.text_length
	  returning f.version_id
	)
	update artifact_versions v
	   set markdown = null, content = null
	  from form
	 where v.id = form.version_id`

// PlantDelta turns a whole version into the delta that the caller gives, right or wrong.
func PlantDelta(t T, db DB, artifactID string, number, deltaBase int, delta string, sum []byte, length int) {
	t.Helper()
	tag, err := db.Exec(t.Context(), plantDeltaSQL, artifactID, number, delta, sum, length, deltaBase)
	if err != nil {
		t.Fatalf("turn version %d into a delta: %v", number, err)
	}
	if tag.RowsAffected() != 1 {
		t.Fatalf("turning version %d into a delta updated %d rows, want 1", number, tag.RowsAffected())
	}
}

// ConvertToDelta turns a whole version with this text into a delta from the text of the version after it.
func ConvertToDelta(t T, db DB, artifactID string, number int, base, text string) {
	t.Helper()
	sum := sha256.Sum256([]byte(text))
	PlantDelta(t, db, artifactID, number, number+1, string(versions.Encode(base, text)), sum[:], len(text))
}

// ManyWords is a text of 300 words, more than one row of a folded section holds.
func ManyWords() string {
	var words strings.Builder
	for i := range 300 {
		fmt.Fprintf(&words, "knot%d ", i)
	}
	return words.String()
}
