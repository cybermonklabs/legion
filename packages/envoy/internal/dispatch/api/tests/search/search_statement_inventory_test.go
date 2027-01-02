//go:build testhooks

package search_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func readsAVectorOfEmbeddings(statement string) bool {
	lowered := strings.ToLower(statement)
	if strings.Contains(lowered, "embeddings.embedding") {
		return true
	}
	seen := map[string]bool{}
	for from := 0; ; {
		at := strings.Index(lowered[from:], "embeddings")
		if at < 0 {
			return false
		}
		at += from
		from = at + len("embeddings")
		alias, named := embeddingsAliasAt(lowered, at)
		if !named || seen[alias] {
			continue
		}
		seen[alias] = true
		needle := alias + ".embedding"
		for after := 0; ; {
			found := strings.Index(lowered[after:], needle)
			if found < 0 {
				break
			}
			found += after
			end := found + len(needle)
			if (found == 0 || !identifierByte(lowered[found-1])) && (end == len(lowered) || !identifierByte(lowered[end])) {
				return true
			}
			after = found + 1
		}
	}
}

func embeddingsAliasAt(lowered string, at int) (string, bool) {
	start := at
	if strings.HasSuffix(lowered[:at], "public.") {
		start -= len("public.")
	}
	gap := start
	for gap > 0 && spaceByte(lowered[gap-1]) {
		gap--
	}
	keyword := lowered[:gap]
	if gap == start || !strings.HasSuffix(keyword, "from") && !strings.HasSuffix(keyword, "join") ||
		len(keyword) > 4 && identifierByte(keyword[len(keyword)-5]) {
		return "", false
	}
	next := at + len("embeddings")
	name := next
	for name < len(lowered) && spaceByte(lowered[name]) {
		name++
	}
	if name == next {
		return "", false
	}
	if strings.HasPrefix(lowered[name:], "as") && name+2 < len(lowered) && spaceByte(lowered[name+2]) {
		past := name + 2
		for past < len(lowered) && spaceByte(lowered[past]) {
			past++
		}
		if alias := identifierAt(lowered, past); alias != "" {
			return alias, true
		}
	}
	alias := identifierAt(lowered, name)
	return alias, alias != ""
}

func identifierAt(lowered string, at int) string {
	if at >= len(lowered) || !(lowered[at] == '_' || lowered[at] >= 'a' && lowered[at] <= 'z') {
		return ""
	}
	end := at
	for end < len(lowered) && identifierByte(lowered[end]) {
		end++
	}
	return lowered[at:end]
}

func identifierByte(b byte) bool {
	return b == '_' || b >= 'a' && b <= 'z' || b >= '0' && b <= '9'
}

func spaceByte(b byte) bool {
	return strings.IndexByte(" \t\n\f\r", b) >= 0
}

func functionsReadingAVectorOfEmbeddings(statements []string, definitions map[string][]string) (map[string]bool, []string) {
	calls := map[string]bool{}
	for _, statement := range distinctStatements(statements) {
		lowered := strings.ToLower(statement)
		for at := 0; at < len(lowered); {
			if !identifierByte(lowered[at]) {
				at++
				continue
			}
			end := at
			for end < len(lowered) && identifierByte(lowered[end]) {
				end++
			}
			next := end
			for next < len(lowered) && spaceByte(lowered[next]) {
				next++
			}
			if next < len(lowered) && lowered[next] == '(' {
				calls[lowered[at:end]] = true
			}
			at = end
		}
	}
	called, read := map[string]bool{}, []string{}
	for name, bodies := range definitions {
		if !calls[strings.ToLower(name)] {
			continue
		}
		called[name] = true
		for _, body := range bodies {
			if readsAVectorOfEmbeddings(body) {
				read = append(read, name)
				break
			}
		}
	}
	return called, read
}

func distinctStatements(statements []string) []string {
	seen, kept := map[string]bool{}, []string{}
	for _, statement := range statements {
		if !seen[statement] {
			seen[statement] = true
			kept = append(kept, statement)
		}
	}
	return kept
}

// TestNoSearchStatementReadsAVectorOfEmbeddings: no statement of a search reads a vector of the table embeddings. Every
// vector a search compares comes from meaning_vectors. The inventory is each page statement of each set of kinds, each
// index missing and each keyword reader; the statements of the related-item check, of its leg to other projects and of
// the nearest asks; and each statement a server sends for searches of the present, with the arms of issues and asks
// and with every arm, with a filter, in one project, at a past time, and for the related-item check. The writes that
// build the test's world before those searches copy vectors and are not searches. Each function that such a statement
// calls is checked by its definition in the database, since a trace holds the call and not the function's body. The
// controls: the check finds the older arm of issues, which read embeddings, a function whose definition reads it, and a
// statement that reads a vector of embeddings and that the test sends through the server's own traced pool; it finds
// no read in a statement that compares copies in meaning_vectors; and the searches at a past time call
// search_texts_copied.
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
	if called, read := functionsReadingAVectorOfEmbeddings([]string{"select * from public.planted_read($1)"},
		map[string][]string{"planted_read": {olderIssueArm}, "planted_copies": {olderIssueArm}, "planted": {copies}}); !called["planted_read"] || called["planted_copies"] || called["planted"] || len(read) != 1 {
		t.Fatalf("control: the check of called functions found calls %v and readers %v, want planted_read alone", called, read)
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
	for _, statement := range distinctStatements(inventory) {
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

	var searched []string
	for _, event := range trace.Recorded()[start:] {
		if !event.Ended {
			searched = append(searched, event.Sql)
		}
	}
	if len(searched) == 0 {
		t.Fatal("the trace holds no statement of a search, so the test shows nothing")
	}
	for _, statement := range distinctStatements(searched) {
		if readsAVectorOfEmbeddings(statement) {
			t.Errorf("a search sent a statement that reads a vector of embeddings: %.300s", strings.Join(strings.Fields(statement), " "))
		}
	}
	definitions := map[string][]string{}
	rows, err := w.database.Pool.Query(t.Context(), `select p.proname, pg_get_functiondef(p.oid)
    from pg_proc p join pg_namespace n on n.oid = p.pronamespace
   where n.nspname = 'public' and p.prokind = 'f'`)
	if err != nil {
		t.Fatalf("read the definitions of the functions: %v", err)
	}
	for rows.Next() {
		var name, definition string
		if err := rows.Scan(&name, &definition); err != nil {
			rows.Close()
			t.Fatalf("read the definition of a function: %v", err)
		}
		definitions[name] = append(definitions[name], definition)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the definitions of the functions: %v", err)
	}
	called, read := functionsReadingAVectorOfEmbeddings(searched, definitions)
	for _, name := range read {
		t.Errorf("a search called the function %s, whose definition reads a vector of embeddings", name)
	}
	if !called["search_texts_copied"] {
		t.Error("control: no search called search_texts_copied, so the check of the functions that searches call shows nothing")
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
