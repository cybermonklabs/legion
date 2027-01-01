//go:build testhooks

package documents_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

// document_search holds one row for each document, of its latest version, however many versions it
// has, which is what bounds it. So a keyword search finds the word only the newest version holds and
// none that only an older one held, and a restore of the database answers the same.
func TestDocumentSearchKeepsOneRowPerDocumentAcrossItsVersions(t *testing.T) {
	t.Parallel()
	handler, database := testserver.BlockIndexHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "SRCH")
	const versions = 30
	word := func(version int) string { return fmt.Sprintf("plinth%c%cquor", 'a'+version/26, 'a'+version%26) }
	markdown := func(version int) string {
		return "# Search rule\n\nEvery version of this document holds one word that no other version holds.\n\n" +
			"The word of this version is " + word(version) + ".\n"
	}
	document := testserver.CreateProjectDocument(t, handler, "SRCH", "Search rule", markdown(1))
	for version := 2; version <= versions; version++ {
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/projects/SRCH/artifacts", map[string]any{
			"name": "Search rule", "content": markdown(version), "precondition": apitest.UploadBase(t, handler, document.ID),
		}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("write version %d: status=%d body=%s", version, response.Code, response.Body.String())
		}
	}
	if latest := apitest.LatestVersion(t, database, document.ID); latest.Number != versions {
		t.Fatalf("the document's latest version is %d, want %d", latest.Number, versions)
	}

	requireOneSearchRow(t, database, document.ID, versions, "the source")
	searches := []struct {
		word  string
		found bool
	}{{word(versions), true}, {word(1), false}, {word(versions / 2), false}, {word(versions - 1), false}}
	answers := make([]string, len(searches))
	for index, search := range searches {
		answers[index] = keywordSearchResults(t, handler, search.word)
		if found := searchFound(t, answers[index], document.ID); found != search.found {
			t.Fatalf("a keyword search for %q found the document: %v, want %v; it answered %s", search.word, found, search.found, answers[index])
		}
	}

	restored := storetest.Restore(t, database)
	restoredHandler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: restored, Settle: time.Hour})
	requireOneSearchRow(t, restored, document.ID, versions, "the restore")
	for index, search := range searches {
		if got := keywordSearchResults(t, restoredHandler, search.word); got != answers[index] {
			t.Fatalf("a keyword search for %q answers otherwise from the restore:\n%s\nwant\n%s", search.word, got, answers[index])
		}
	}
}

func requireOneSearchRow(t *testing.T, database *store.Store, artifactID string, version int, stage string) {
	t.Helper()
	var rows, number int
	var held string
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*), coalesce(max(number), 0), coalesce(max(artifact_id::text), '') from document_search
	`).Scan(&rows, &number, &held); err != nil {
		t.Fatalf("%s: read document_search: %v", stage, err)
	}
	if rows != 1 || held != artifactID || number != version {
		t.Fatalf("%s: document_search holds %d rows, the newest of %q at version %d, want one row, of %s at version %d",
			stage, rows, held, number, artifactID, version)
	}
}

func keywordSearchResults(t *testing.T, handler http.Handler, word string) string {
	t.Helper()
	answer := apitest.SearchResponse(t, handler, url.Values{"q": {word}, "keywords_only": {"true"}}.Encode())
	results, err := json.Marshal(answer.Results)
	if err != nil {
		t.Fatalf("encode the results of a search for %q: %v", word, err)
	}
	return string(results)
}

func searchFound(t *testing.T, results, artifactID string) bool {
	t.Helper()
	var hits []displaymodel.SearchResult
	if err := json.Unmarshal([]byte(results), &hits); err != nil {
		t.Fatalf("decode search results: %v", err)
	}
	for _, hit := range hits {
		if hit.Kind == "document" && hit.ID == artifactID {
			return true
		}
	}
	return false
}
