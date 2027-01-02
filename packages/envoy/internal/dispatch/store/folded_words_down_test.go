//go:build testhooks

package store

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

func TestTheWaysBackRefuseWhileAVersionIsFolded(t *testing.T) {
	t.Parallel()
	const document = "7c000000-0000-4000-8000-000000000001"
	database := openTestStore(t)
	changeRow(t, database, `insert into projects (key, name, default_assignee) values ('FLD', 'FLD', 'alice')`)
	changeRow(t, database, `insert into artifacts (id, project_key, slug, name, kind, created_by)
		values ($1, 'FLD', 'rope', 'rope.md', 'doc', '{"kind":"user","id":"alice"}')`, document)
	changeRow(t, database, `insert into artifact_versions (artifact_id, number, markdown, authors)
		select $1::uuid, turn, 'Turn ' || turn || ' of the rope.', '[]' from generate_series(1, 101) turn`, document)
	words := func() []string {
		return readNames(t, database.Pool, `select number || ' ' || artifact_version_search(search)::text from artifact_versions`)
	}
	before := words()
	room := func(context.Context, pgx.Tx, string) (bool, error) { return true, nil }
	specs := func(context.Context, pgx.Tx, string, []int) (func(context.Context) error, error) {
		return func(context.Context) error { return nil }, nil
	}
	if report, err := versions.Fold(t.Context(), database.Pool, room, specs, versions.DefaultFoldLimits, discardLog); err != nil || report.Versions != 100 {
		t.Fatalf("the fold did %+v, %v; want the 100 old versions folded", report, err)
	}
	down := func(name string) error {
		return runScript(t.Context(), database, heldMigration(t, "migrations/"+name+".down.sql"))
	}
	var unfold string
	for _, name := range []string{"20270102040503_artifact_version_sections_keys", "20270102040502_version_words_folded"} {
		refusal := ReadSQLState(down(name))
		if !refusal.Is(pgerrcode.RaiseException) {
			t.Fatalf("while versions are folded %s.down.sql answers %v, want a refusal", name, refusal.PgError())
		}
		var found bool
		if _, unfold, found = strings.Cut(refusal.PgError().Hint, "until it gives no row: "); !found {
			t.Fatalf("the refusal of %s.down.sql names no statement that unfolds: %q", name, refusal.PgError().Hint)
		}
	}
	if sections := readNames(t, database.Pool, strings.Replace(unfold, "artifact_version_unfold(artifact_id, section)", "artifact_version_unfold(artifact_id, section)::text", 1)); len(sections) != 5 {
		t.Errorf("the statement of the refusal unfolds %d sections, want 5", len(sections))
	}
	if after := words(); !slices.Equal(after, before) {
		t.Errorf("the unfolded versions read the words %.300q, want %.300q", after, before)
	}
	for _, name := range []string{"20270102040503_artifact_version_sections_keys", "20270102040502_version_words_folded",
		"20270102040501_artifact_version_sections", "20270102040500_version_word_pieces"} {
		if err := down(name); err != nil {
			t.Fatalf("once no version is folded, %s.down.sql answers %v", name, err)
		}
	}
	if after := words(); !slices.Equal(after, before) {
		t.Errorf("after the ways back the versions read the words %.300q, want %.300q", after, before)
	}
}
