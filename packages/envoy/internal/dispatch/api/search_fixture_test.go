package api

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// This file holds the search fixtures and statement runners that document_search_test.go and
// document_search_backfill_test.go declared, which this change deleted with the document arm's
// document_search index and its fill (R17 of the issue-tree spec): the tests of the search
// statements that still stand read them (search_index_test.go, document_search_oracle_test.go,
// search_oracle_test.go), and the newest-event fill's test applies a migration with
// applyStoreMigration (priority_fixture_test.go).

// documentSearchWord is in the latest version of two of the project's documents, and in its
// issue, a comment, an ask and a message, so every arm of the keyword union answers it.
const documentSearchWord = "zebra"

// documentSearchSeen is the acting credential every statement of this build binds last
// (refs.VisibilityArg): these reads act for a credential that proves no author, which is what a
// read of a corpus holding no author-private node answers for anyone. Search's own two
// statements take it from searchQueryArguments; the related-item check's four are bound by
// hand, as the check binds them.
func documentSearchSeen() []any {
	return []any{refs.VisibilityArg(model.Actor{})}
}

// documentSearchFixture is the corpus of the search plan and equality tests: one project whose
// documents, issue, comment, ask and message all hold documentSearchWord, a document whose first
// version alone holds another word, and a second project holding the same word, which every
// statement's project filter must leave out.
type documentSearchFixture struct {
	handler  http.Handler
	database *store.Store
	embedder *fakeEmbedder
	project  string
	issueKey string
	spec     string
	notes    string
	atlas    string
}

const (
	documentSearchTitle     = "Zebra census plan"
	documentSearchSpec      = "The herd crosses the plateau in spring."
	documentSearchNotesOld  = "# Field notes\n\nQuagga sightings in the north.\n"
	documentSearchNotesNew  = "# Field notes\n\nZebra sightings in the north.\n"
	documentSearchAtlasText = "# Atlas\n\nZebra ranges of the plateau.\n"
)

func newDocumentSearchFixture(t *testing.T) documentSearchFixture {
	t.Helper()
	// The issue and the newest field notes are the only embedded texts with a vector near the
	// query's, so the meaning arms of the two meaning statements answer rows rather than nothing.
	embedder := &fakeEmbedder{vectors: map[string][]float32{
		issueEmbeddingText(documentSearchTitle, documentSearchSpec): angledVector(0.9, 2),
		documentSearchNotesNew: angledVector(0.8, 3),
	}}
	handler, database, _ := newTestServer(t, testServerOptions{embedder: embedder})
	issue := createInteractionIssue(t, handler, "DOCS", documentSearchTitle, documentSearchSpec)
	// The same name twice: the first call creates the document, the second writes a version of
	// it, so the word of the first version is in no version search reads.
	notes := uploadIssueDocument(t, handler, issue.Key, "field-notes.md", documentSearchNotesOld)
	uploadIssueDocument(t, handler, issue.Key, "field-notes.md", documentSearchNotesNew)
	atlas := createProjectDocument(t, handler, "DOCS", "atlas.md", documentSearchAtlasText)

	comment := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "The zebra count is stable.",
	}, "alice")
	if comment.Code != http.StatusCreated {
		t.Fatalf("create the comment: status=%d body=%s", comment.Code, comment.Body.String())
	}
	ask := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Count the zebra herd again?",
	}, "alice")
	if ask.Code != http.StatusCreated {
		t.Fatalf("create the ask: status=%d body=%s", ask.Code, ask.Body.String())
	}
	createIssueMessage(t, handler, issue.Key, map[string]any{"body": "The zebra survey is booked."}, "alice")

	// A second project holding the same word, so every statement's project filter has something
	// to leave out.
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "OPS", "name": "Operations",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create the second project: status=%d body=%s", response.Code, response.Body.String())
	}
	createProjectDocument(t, handler, "OPS", "range-log.md", "# Range log\n\nZebra sightings on the plateau.\n")

	// The bulk the planner needs, which no read above returns: on a handful of documents every
	// plan costs about the same and the planner's choice says nothing, and production's shape is
	// a few matches in a table holding many. They are written as SQL, the only part of the
	// fixture that is not a writer's own work, and 20261101182454's trigger fills document_search
	// for them as it does for the rest.
	//
	// Two thousand, not the four hundred this started at: below about a thousand rows a full
	// scan of a table's primary key is cheaper than its other indexes whatever the statement
	// says, so a plan's index assertion decided nothing about the statement. At two thousand the
	// index wins on its own merits and the assertion is about the statement again. The fixture
	// costs about ten seconds more to build.
	ctx := context.Background()
	for _, bulk := range []struct{ what, statement string }{
		{"the other documents", `
			insert into artifacts (project_key, slug, name, kind, created_by)
			select 'DOCS', 'sheet-' || n, 'Sheet ' || n || '.md', 'doc', '{"kind":"user","id":"alice"}'
			from generate_series(1, 2000) n
		`},
		{"their versions", `
			insert into artifact_versions (artifact_id, number, markdown, authors)
			select a.id, 1, '# ' || a.name || chr(10) || chr(10) || 'Routine survey notes for the northern sector, sheet ' || a.slug || '.' || chr(10), '[]'
			from artifacts a where a.slug like 'sheet-%'
		`},
	} {
		if _, err := database.Pool.Exec(ctx, bulk.statement); err != nil {
			t.Fatalf("seed %s: %v", bulk.what, err)
		}
	}

	processAllPending(t, database, embedder)
	if _, err := database.Pool.Exec(ctx, "analyze"); err != nil {
		t.Fatalf("analyze the fixture: %v", err)
	}
	return documentSearchFixture{
		handler: handler, database: database, embedder: embedder,
		project: "DOCS", issueKey: issue.Key, spec: issue.PrimaryArtifactID, notes: notes.ID, atlas: atlas.ID,
	}
}

// meaningArguments are the three parameters a meaning statement reads beyond search's own: the
// query's vector, the floor a meaning arm's row must clear, and the embedder whose vectors it
// reads.
func (f documentSearchFixture) meaningArguments() []any {
	return []any{embed.Literal(queryVector()), searchMeaningFloor, f.embedder.Identity()}
}

// documentSearchRows runs statement under settings and returns one string per row, in the order
// the statement answers them.
func documentSearchRows(t *testing.T, ctx context.Context, database *store.Store, statement string, arguments []any, settings []string) []string {
	t.Helper()
	read := []string{}
	runSearchStatement(t, ctx, database, statement, arguments, settings, func(row pgx.CollectableRow) error {
		values, err := row.Values()
		if err != nil {
			return err
		}
		read = append(read, fmt.Sprint(values...))
		return nil
	})
	return read
}

// runSearchStatement runs statement bound to arguments in a transaction of its own under
// settings, as the route runs a search's statement in the scan it opens (beginKeywordScan,
// beginMeaningScan), and hands each row to read, in the order the statement answers them.
func runSearchStatement(t *testing.T, ctx context.Context, database *store.Store, statement string, arguments []any, settings []string, read func(pgx.CollectableRow) error) {
	t.Helper()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the statement's transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, setting := range settings {
		if _, err := tx.Exec(ctx, setting); err != nil {
			t.Fatalf("%s: %v", setting, err)
		}
	}
	rows, err := tx.Query(ctx, statement, arguments...)
	if err != nil {
		t.Fatalf("run the statement: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		if err := read(rows); err != nil {
			t.Fatalf("read a row: %v", err)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the statement's rows: %v", err)
	}
}

// applyStoreMigration applies one migration of the store's set, as the runner applies it: the
// whole file in one statement batch.
func applyStoreMigration(t *testing.T, database *store.Store, name string) {
	t.Helper()
	sql, err := os.ReadFile("../store/migrations/" + name)
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	if _, err := database.Pool.Exec(context.Background(), string(sql)); err != nil {
		t.Fatalf("apply %s: %v", name, err)
	}
}
