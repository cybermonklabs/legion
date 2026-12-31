//go:build testhooks

package documents_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testpg/testdb"
)

type documentSearchTriggerFixture struct {
	handler  http.Handler
	database *store.Store
	issueKey string
	document string
}

const (
	triggerOldWord = "quagga"
	triggerWord    = "zebra"
)

func newDocumentSearchTriggerFixture(t *testing.T) documentSearchTriggerFixture {
	t.Helper()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	issue := apitest.CreateInteractionIssue(t, handler, "TRIG", "Range survey", "The herd crosses in spring.")
	document := testserver.UploadIssueDocument(t, handler, issue.Key, "field-notes.md", "# Field notes\n\nQuagga sightings in the north.\n")
	testserver.UploadIssueDocument(t, handler, issue.Key, "field-notes.md", "# Field notes\n\nZebra sightings in the north.\n")
	return documentSearchTriggerFixture{handler: handler, database: database, issueKey: issue.Key, document: document.ID}
}

type documentSearchStored struct {
	number    int
	createdAt time.Time
	lexemes   []string
}

func readDocumentSearchRow(t *testing.T, database *store.Store, artifactID string) (documentSearchStored, bool) {
	t.Helper()
	var row documentSearchStored
	err := database.Pool.QueryRow(context.Background(), `
		select number, created_at, (select array_agg(u.lexeme order by u.lexeme) from unnest(search) u)
		  from document_search where artifact_id = $1
	`, artifactID).Scan(&row.number, &row.createdAt, &row.lexemes)
	if errors.Is(err, pgx.ErrNoRows) {
		return documentSearchStored{}, false
	}
	if err != nil {
		t.Fatalf("read document_search(%s): %v", artifactID, err)
	}
	return row, true
}

func requireDocumentSearchRow(t *testing.T, database *store.Store, artifactID string, number int, holds, lacks string) documentSearchStored {
	t.Helper()
	row, found := readDocumentSearchRow(t, database, artifactID)
	if !found {
		t.Fatalf("document %s has no document_search row", artifactID)
	}
	if row.number != number {
		t.Fatalf("document_search names version %d, want %d (lexemes %v)", row.number, number, row.lexemes)
	}
	if holds != "" && !slices.Contains(row.lexemes, holds) {
		t.Fatalf("document_search's lexemes %v do not hold %q", row.lexemes, holds)
	}
	if lacks != "" && slices.Contains(row.lexemes, lacks) {
		t.Fatalf("document_search's lexemes %v still hold %q", row.lexemes, lacks)
	}
	return row
}

func TestAWordOnlyAnOldVersionHoldsFindsNothing(t *testing.T) {
	t.Parallel()
	fixture := newDocumentSearchTriggerFixture(t)
	requireDocumentSearchRow(t, fixture.database, fixture.document, 2, triggerWord, triggerOldWord)
	if response := apitest.SearchResponse(t, fixture.handler, "q="+triggerOldWord); len(response.Results) != 0 {
		t.Fatalf("search for %q answered %+v, want nothing: only the document's first version holds it",
			triggerOldWord, response.Results)
	}
	if response := apitest.SearchResponse(t, fixture.handler, "q="+triggerWord); len(response.Results) != 1 ||
		response.Results[0].ID != fixture.document {
		t.Fatalf("search for %q answered %+v, want the document %s alone", triggerWord, response.Results, fixture.document)
	}
}

func TestAVersionAnOlderBuildWritesReachesDocumentSearch(t *testing.T) {
	t.Parallel()
	fixture := newDocumentSearchTriggerFixture(t)
	if _, err := fixture.database.Pool.Exec(context.Background(), `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		values ($1, 3, '# Field notes' || chr(10) || chr(10) || 'Oryx sightings in the north.' || chr(10), '[]')
	`, fixture.document); err != nil {
		t.Fatalf("write a version as an older build would: %v", err)
	}
	requireDocumentSearchRow(t, fixture.database, fixture.document, 3, "oryx", triggerWord)
}

func TestAnEditOfTheLatestVersionUpdatesDocumentSearch(t *testing.T) {
	t.Parallel()
	fixture := newDocumentSearchTriggerFixture(t)
	if _, err := fixture.database.Pool.Exec(context.Background(), `
		update artifact_versions set markdown = '# Field notes' || chr(10) || chr(10) || 'Oryx sightings in the north.' || chr(10)
		 where artifact_id = $1 and number = 2
	`, fixture.document); err != nil {
		t.Fatalf("edit the latest version: %v", err)
	}
	requireDocumentSearchRow(t, fixture.database, fixture.document, 2, "oryx", triggerWord)
}

func TestAnEditOfAnOlderVersionLeavesDocumentSearchAsItWas(t *testing.T) {
	t.Parallel()
	fixture := newDocumentSearchTriggerFixture(t)
	before := requireDocumentSearchRow(t, fixture.database, fixture.document, 2, triggerWord, "")
	if _, err := fixture.database.Pool.Exec(context.Background(), `
		update artifact_versions set markdown = '# Field notes' || chr(10) || chr(10) || 'Oryx sightings in the north.' || chr(10)
		 where artifact_id = $1 and number = 1
	`, fixture.document); err != nil {
		t.Fatalf("edit the older version: %v", err)
	}
	after := requireDocumentSearchRow(t, fixture.database, fixture.document, 2, triggerWord, "oryx")
	if !after.createdAt.Equal(before.createdAt) || !slices.Equal(after.lexemes, before.lexemes) {
		t.Fatalf("document_search moved from %+v to %+v on an edit of an older version", before, after)
	}
}

func TestAnOlderVersionCommittedLastLeavesTheHigherNumber(t *testing.T) {
	t.Parallel()
	fixture := newDocumentSearchTriggerFixture(t)
	ctx := context.Background()
	late, err := fixture.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the late writer's transaction: %v", err)
	}
	defer late.Rollback(ctx)
	if _, err := fixture.database.Pool.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		values ($1, 4, '# Field notes' || chr(10) || chr(10) || 'Oryx sightings in the north.' || chr(10), '[]')
	`, fixture.document); err != nil {
		t.Fatalf("write version 4: %v", err)
	}
	if _, err := late.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		values ($1, 3, '# Field notes' || chr(10) || chr(10) || 'Gemsbok sightings in the north.' || chr(10), '[]')
	`, fixture.document); err != nil {
		t.Fatalf("write version 3 in the transaction opened first: %v", err)
	}
	if err := late.Commit(ctx); err != nil {
		t.Fatalf("commit the late writer: %v", err)
	}
	requireDocumentSearchRow(t, fixture.database, fixture.document, 4, "oryx", "gemsbok")
}

func TestABinaryVersionLeavesTheDocumentsRowAsItWas(t *testing.T) {
	t.Parallel()
	fixture := newDocumentSearchTriggerFixture(t)
	before := requireDocumentSearchRow(t, fixture.database, fixture.document, 2, triggerWord, "")
	if _, err := fixture.database.Pool.Exec(context.Background(), `
		insert into artifact_versions (artifact_id, number, content, mime, size, sha256, authors)
		values ($1, 3, '\x89504e47'::bytea, 'image/png', 4, repeat('0', 64), '[]')
	`, fixture.document); err != nil {
		t.Fatalf("write a version with no markdown: %v", err)
	}
	after := requireDocumentSearchRow(t, fixture.database, fixture.document, 2, triggerWord, "")
	if !after.createdAt.Equal(before.createdAt) || !slices.Equal(after.lexemes, before.lexemes) {
		t.Fatalf("document_search moved from %+v to %+v on a version with no markdown", before, after)
	}
}

// The weighted keyword statement is what a search at a cut and the related-item check build on
// (searchQueryBody over searchKeywordLegsSQL): it reads a document's words from document_search,
// which main's statement does not, so equal answers say that the triggers keep each document's
// latest version there and no older one.
func TestTheRowsTheTriggersKeepAnswerWhatMainsStatementDoes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "KEEP", "Range survey", "The herd crosses the plateau in spring.")
	notes := testserver.UploadIssueDocument(t, handler, issue.Key, "field-notes.md", "# Field notes\n\nQuagga sightings in the north.\n")
	testserver.UploadIssueDocument(t, handler, issue.Key, "field-notes.md", "# Field notes\n\nZebra sightings in the north.\n")
	testserver.UploadIssueDocument(t, handler, issue.Key, "field-notes.md", "# Field notes\n\nZebra sightings on the plateau.\n")
	atlas := testserver.UploadIssueDocument(t, handler, issue.Key, "atlas.md", "# Atlas\n\nOryx ranges of the plateau.\n")
	testserver.UploadIssueDocument(t, handler, issue.Key, "atlas.md", "# Atlas\n\nZebra ranges of the plateau.\n")
	requireDocumentSearchRow(t, database, notes.ID, 3, "plateau", "quagga")
	requireDocumentSearchRow(t, database, atlas.ID, 2, "zebra", "oryx")
	if err := testdb.ExecSetupMaintenance(ctx, database.Pool, "analyze"); err != nil {
		t.Fatalf("analyze the database: %v", err)
	}

	weighted := core.SearchQOpenerForTest(9, false) + core.SearchQueryBodyForTest(testserver.SearchKeywordLegsSQL, core.SearchFusedSQLForTest, "", core.SearchSeenParamForTest)
	for _, word := range []string{"zebra", "plateau", "quagga"} {
		t.Run(word, func(t *testing.T) {
			subject := *core.NewSearchParametersForTest(core.SearchParametersFieldsForTest{Text: word, Project: "KEEP", Limit: core.SearchDefaultLimitForTest, Viewer: apitest.EveryProjectViewer})
			arguments := core.SearchQueryArgumentsForTest(ctx, subject)
			want := apitest.ReadStatementAnswer(t, ctx, database, apitest.MainSearchQuery, arguments[:8], nil).Rows
			got := apitest.ReadStatementAnswer(t, ctx, database, weighted, arguments, nil).Uncapped
			if !slices.Equal(got, want) {
				t.Fatalf("search for %q answered\n%v\nwant main's rows\n%v", word, got, want)
			}
			answer := strings.Join(want, "\n")
			switch word {
			case "quagga":
				if strings.Contains(answer, notes.ID) {
					t.Fatalf("search for %q named the field notes, whose first version alone holds it:\n%v", word, want)
				}
			default:
				if !strings.Contains(answer, notes.ID) || !strings.Contains(answer, atlas.ID) {
					t.Fatalf("search for %q named neither document, so the comparison decided nothing:\n%v", word, want)
				}
			}
		})
	}
}
