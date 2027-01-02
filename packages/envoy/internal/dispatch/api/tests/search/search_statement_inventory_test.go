//go:build testhooks

package search_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var embeddingsAlias = regexp.MustCompile(`(?i)\b(?:from|join)\s+(?:public\.)?embeddings\s+(?:as\s+)?([a-z_][a-z0-9_]*)`)

// readsAVectorOfEmbeddings says whether a statement reads the column embedding of the table embeddings, by its name or
// by the alias the statement gives the table.
func readsAVectorOfEmbeddings(statement string) bool {
	if strings.Contains(strings.ToLower(statement), "embeddings.embedding") {
		return true
	}
	for _, named := range embeddingsAlias.FindAllStringSubmatch(statement, -1) {
		if regexp.MustCompile(`(?i)\b` + regexp.QuoteMeta(named[1]) + `\.embedding\b`).MatchString(statement) {
			return true
		}
	}
	return false
}

// TestNoSearchStatementReadsAVectorOfEmbeddings: no statement of a search reads a vector of the table embeddings. Every
// vector a search compares comes from meaning_vectors. The inventory is each page statement of each set of kinds, each
// index missing and each keyword reader; the statements of the related-item check, of its leg to other projects and of
// the nearest asks; and each statement a server sends for searches of the present, with the arms of issues and asks
// and with every arm, with a filter, in one project, at a past time, and for the related-item check. The writes that
// build the test's world before those searches copy vectors and are not searches. The controls: the check finds the
// older arm of issues, which read embeddings, and a statement that reads a vector of embeddings and that the test sends
// through the server's own traced pool; it finds no read in a statement that compares copies in meaning_vectors.
func TestNoSearchStatementReadsAVectorOfEmbeddings(t *testing.T) {
	t.Parallel()
	const olderIssueArm = `select e.id as issue_key, e.embedding <=> $9::vector as distance
    from embeddings e
   where e.kind = 'issue' and e.embedding is not null and e.model = $11`
	const copies = `select v.project_key, v.id, v.embedding <=> $9::vector::halfvec(1536) as distance
    from meaning_vectors v join embeddings e on e.id = v.id and e.project_key = v.project_key
   where v.kind = 'issue' and e.model = $11`
	if !readsAVectorOfEmbeddings(olderIssueArm) || !readsAVectorOfEmbeddings("select embeddings.embedding from embeddings") {
		t.Fatal("control: the check finds no read of a vector of embeddings in the older arm of issues, so it shows nothing")
	}
	if readsAVectorOfEmbeddings(copies) {
		t.Fatal("control: the check finds a read of a vector of embeddings where a statement compares copies in meaning_vectors")
	}

	var inventory []string
	missing := []store.SearchIndexSet{0}
	for at := range store.PresentSearchIndexes() {
		missing = append(missing, store.SearchIndexSet(1)<<at)
	}
	for kinds := searchkit.SearchKinds(0); kinds < searchkit.SearchNoKind; kinds++ {
		for _, set := range missing {
			for _, builtin := range []bool{false, true} {
				reads, keywordPages, meaningPages := searchkit.SearchStatementTextsForTest(kinds, set, builtin, kindLists)
				inventory = append(inventory, reads...)
				inventory = append(inventory, keywordPages...)
				inventory = append(inventory, meaningPages...)
			}
		}
	}
	inventory = append(inventory, searchkit.RelatedMeaningPlainForTest, searchkit.RelatedMeaningExcludingForTest,
		searchkit.RelatedOtherProjectsBoundSQLForTest, searchkit.NearestAsksSQLForTest)
	for _, statement := range inventory {
		if readsAVectorOfEmbeddings(statement) {
			t.Errorf("a search statement reads a vector of embeddings: %.300s", strings.Join(strings.Fields(statement), " "))
		}
	}

	const project = "VINV"
	trace := &apitest.StatementTrace{}
	w := buildVectorArmWorld(t, project, testserver.TestServerOptions{Tracer: trace})
	apitest.CreateSearchAsk(t, w.handler, w.issue, "Which sextant do we keep?", "Brass")
	cut := w.Cut(t)
	w.Fill(t, cut)
	query, scoped := url.Values{"q": {searchAtCutQuery}}, url.Values{"q": {searchAtCutQuery}, "project": {project}}
	filtered := url.Values{"q": {searchAtCutQuery}, "status": {model.IssueStatusTriage}}
	targets := []string{
		"/api/v1/search/results?" + query.Encode(),
		"/api/v1/search/results?" + scoped.Encode(),
		"/api/v1/search/results?" + filtered.Encode(),
		"/api/v2/search-results?" + scoped.Encode(),
		"/api/v1/search?" + query.Encode(),
		testserver.WithAsOf(t, "/api/v1/search/results?"+query.Encode(), cut),
		testserver.WithAsOf(t, "/api/v1/search/results?"+scoped.Encode(), cut),
	}
	start := len(trace.Recorded())
	for _, all := range []bool{false, true} {
		for _, target := range targets {
			path, raw, _ := strings.Cut(target, "?")
			request := apitest.AliceSearch(t.Context(), path, raw)
			if all {
				request.Header.Set(searchkit.MeaningVectorArmsHeader, "all")
			}
			answer := httptest.NewRecorder()
			w.handler.ServeHTTP(answer, request)
			if answer.Code != http.StatusOK {
				t.Fatalf("%s (every arm: %t) answered %d %s", target, all, answer.Code, answer.Body)
			}
		}
	}
	apitest.WantStatus(t, "the related-item check", apitest.DispatchRequest(t, w.handler, http.MethodPost, "/api/v1/projects/"+project+"/related",
		map[string]any{"title": "Rig the schooner", "text": searchAtCutQuery}, "alice"), http.StatusOK)

	sent := 0
	for _, event := range trace.Recorded()[start:] {
		if event.Ended {
			continue
		}
		sent++
		if readsAVectorOfEmbeddings(event.Sql) {
			t.Errorf("a search sent a statement that reads a vector of embeddings: %.300s", strings.Join(strings.Fields(event.Sql), " "))
		}
	}
	if sent == 0 {
		t.Fatal("the trace holds no statement of a search, so the test shows nothing")
	}

	const planted = "select e.embedding <=> $1::vector from embeddings e limit 0"
	if _, err := w.database.Pool.Exec(t.Context(), planted, embed.Literal(apitest.QueryVector())); err != nil {
		t.Fatalf("send the planted statement: %v", err)
	}
	found := false
	for _, event := range trace.Recorded() {
		found = found || (!event.Ended && event.Sql == planted && readsAVectorOfEmbeddings(event.Sql))
	}
	if !found {
		t.Error("control: the trace did not catch the planted statement that reads a vector of embeddings, so the test shows nothing")
	}
}
