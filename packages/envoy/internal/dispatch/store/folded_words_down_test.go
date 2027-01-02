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
	makeVersionWords(t, database)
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
	ways := []string{"20270102060003_artifact_version_sections_keys", "20270102060002_version_words_folded",
		"20270102060001_artifact_version_sections", "20270102060000_version_word_pieces"}
	changeRow(t, database, `delete from artifact_version_sections where artifact_id = $1 and section in (21, 41)`, document)
	changeRow(t, database, `update artifact_version_forms f set word_pieces = null, word_starts = null
		from artifact_versions v where f.version_id = v.id and v.artifact_id = $1 and v.number between 41 and 60`, document)
	hints := map[string]string{}
	for _, name := range ways {
		refusal := ReadSQLState(down(name))
		if !refusal.Is(pgerrcode.RaiseException) {
			t.Fatalf("while versions are folded %s.down.sql answers %v, want a refusal", name, refusal.PgError())
		}
		_, hint, found := strings.Cut(refusal.PgError().Hint, "until it gives no row: ")
		if !found {
			t.Fatalf("the refusal of %s.down.sql names no statement that unfolds: %q", name, refusal.PgError().Hint)
		}
		hints[name] = hint
	}
	unfold := func(statement string) int {
		return len(readNames(t, database.Pool, strings.Replace(statement, "artifact_version_unfold(artifact_id, section)", "artifact_version_unfold(artifact_id, section)::text", 1)))
	}
	functions := ways[1]
	statement, rest, found := strings.Cut(hints[functions], ". If this refuses after that, run once: ")
	if !found {
		t.Fatalf("the refusal of %s.down.sql names no statement for a section that lost its rows and its pieces: %q", functions, hints[functions])
	}
	for _, name := range ways {
		if name != functions && hints[name] != statement {
			t.Errorf("%s.down.sql names another statement than the others: %q", name, hints[name])
		}
	}
	if sections := unfold(statement); sections != 4 {
		t.Errorf("the statement of the refusals unfolds %d sections, want 4: three that are whole and the one without rows", sections)
	}
	if sections := unfold(statement); sections != 0 {
		t.Errorf("run again, the statement of the refusals unfolds %d sections, want none", sections)
	}
	if refusal := ReadSQLState(down(functions)); !refusal.Is(pgerrcode.RaiseException) {
		t.Errorf("while a version has lost its section and its pieces %s.down.sql answers %v, want a refusal", functions, refusal.PgError())
	}
	if sections := unfold(rest); sections != 1 {
		t.Errorf("the second statement of %s.down.sql unfolds %d sections, want the one that lost its rows and its pieces", functions, sections)
	}
	if after := words(); !slices.Equal(after, before) {
		t.Errorf("the unfolded versions read the words %.300q, want %.300q", after, before)
	}
	for _, name := range ways {
		if err := down(name); err != nil {
			t.Fatalf("once no version is folded, %s.down.sql answers %v", name, err)
		}
	}
	if after := words(); !slices.Equal(after, before) {
		t.Errorf("after the ways back the versions read the words %.300q, want %.300q", after, before)
	}
}
