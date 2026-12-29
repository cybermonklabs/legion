package api

import (
	"net/http"
	"net/url"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

const (
	searchedRunID    = "47011001522"
	nineDigitNumber  = "470110015"
	proseWithRunID   = "receipt " + searchedRunID
	proseAlone       = "signed receipt"
	proseOfDocuments = "tide tables"
)

type runIDWorld struct {
	handler http.Handler
	names   map[string]string
}

func newRunIDWorld(t *testing.T) runIDWorld {
	t.Helper()
	embedder := &fakeEmbedder{vectors: map[string][]float32{}}
	for _, query := range []string{searchedRunID, `"` + searchedRunID + `"`, nineDigitNumber, proseWithRunID, proseAlone, proseOfDocuments} {
		embedder.vectors[query] = queryVector()
	}
	handler, database, _ := newTestServer(t, testServerOptions{embedder: embedder})
	w := runIDWorld{handler: handler, names: map[string]string{}}

	host := createInteractionIssue(t, handler, "RUNS", "Harbour logbook", "Daily entries.").Key
	comment := func(name, body string) string {
		id := searchComment(t, handler, host, "alice", body)
		w.names[id] = name
		return id
	}
	comment("receipt", "The owner signed this receipt for run "+searchedRunID+" after a long night of repeated attempts at the quay.")
	mention := comment("mention", "`"+searchedRunID+"` passed: "+searchedRunID+".")
	comment("markdown link", "The [build](https://github.com/example/widgets/actions/runs/"+searchedRunID+") passed.")
	comment("bare link", "https://github.com/example/widgets/actions/runs/"+searchedRunID)
	for _, number := range []string{"4701100152", "470110015221", "12345678901", "1522", nineDigitNumber} {
		comment(number, "Attempt "+number+" failed.")
	}
	embedWindowsAs(t, database, embedder, "comment_block", "comment/"+mention, angledVector(0.5, 2))

	issue := func(name, title, spec string, vector []float32) string {
		embedder.vectors[issueEmbeddingText(title, spec)] = vector
		key := createSearchIssue(t, handler, "RUNS", title, spec)
		w.names[key] = name
		w.names[readTestIssue(t, handler, key).PrimaryArtifactID] = name + "'s spec"
		return key
	}
	issue("chosen 1", "Heron census", "Tide tables for the north quay.", angledVector(0.95, 3))
	last := issue("chosen 2", "Osprey census", "The tide reaches the south quay at noon.", angledVector(0.9, 4))
	message := searchIssueMessage(t, handler, last, "alice", "Ring the chicks.")
	w.names[message] = "chosen 3"
	embedWindowsAs(t, database, embedder, "message_block", "message/"+message, angledVector(0.85, 5))
	ask := createSearchAsk(t, handler, last, "Which ring colour?", "Blue", "Green")
	w.names[ask] = "chosen 4"
	embedWindowsAs(t, database, embedder, "ask_part", "ask/"+ask, angledVector(0.8, 6))
	processAllPending(t, database, embedder)
	return w
}

func (w runIDWorld) search(t *testing.T, query url.Values) displaymodel.SearchResponse {
	t.Helper()
	answer := searchResponseOn(t, w.handler, "/api/v1/search/results", query.Encode())
	if answer.Degraded != "" {
		t.Fatalf("%v answered degraded %q, so its meaning list decides nothing", query, answer.Degraded)
	}
	return answer
}

func (w runIDWorld) searchV2(t *testing.T, query url.Values) displaymodel.SearchResponse {
	t.Helper()
	response := dispatchRequest(t, w.handler, http.MethodGet, "/api/v2/search-results?"+query.Encode(), nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET /api/v2/search-results?%s: status=%d body=%s", query.Encode(), response.Code, response.Body)
	}
	answer := decodeBody[searchResultsV2](t, response)
	if answer.Degraded != "" {
		t.Fatalf("%v answered degraded %q, so its meaning list decides nothing", query, answer.Degraded)
	}
	return displaymodel.SearchResponse{Results: answer.Items, Total: answer.Total, Reachable: answer.Reachable, TotalCapped: answer.TotalCapped}
}

func (w runIDWorld) named(answer displaymodel.SearchResponse) []string {
	named := make([]string, 0, len(answer.Results))
	for _, result := range answer.Results {
		name, known := w.names[result.ID]
		if !known {
			name = result.Kind + " " + result.ID
		}
		named = append(named, name)
	}
	return named
}

func requireCounts(t *testing.T, answer displaymodel.SearchResponse, total int) {
	t.Helper()
	if answer.Total != total || answer.Reachable != total || answer.TotalCapped {
		t.Errorf("total=%d reachable=%d total_capped=%t, want %d, %d and false", answer.Total, answer.Reachable, answer.TotalCapped, total, total)
	}
}

func TestABareRunIDListsTheItemsThatHoldItFirst(t *testing.T) {
	t.Parallel()
	w := newRunIDWorld(t)
	for _, row := range []struct {
		name  string
		query url.Values
		want  []string
		total int
	}{
		{"on a first page of four", url.Values{"q": {searchedRunID}, "limit": {"4"}},
			[]string{"mention", "receipt", "chosen 1", "chosen 2"}, 6},
		{"with space around it", url.Values{"q": {" " + searchedRunID + "\n"}, "limit": {"4"}},
			[]string{"mention", "receipt", "chosen 1", "chosen 2"}, 6},
		{"and no item of another number or of a link beside them", url.Values{"q": {searchedRunID}},
			[]string{"mention", "receipt", "chosen 1", "chosen 2", "chosen 3", "chosen 4"}, 6},
		{"and those alone by keywords", url.Values{"q": {searchedRunID}, "keywords_only": {"true"}},
			[]string{"mention", "receipt"}, 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			answer := w.search(t, row.query)
			if got := w.named(answer); !slices.Equal(got, row.want) {
				t.Errorf("results = %q, want %q", got, row.want)
			}
			requireCounts(t, answer, row.total)
		})
	}
}

func TestAQuotedRunIDFindsTheItemsThatHoldItAlone(t *testing.T) {
	t.Parallel()
	w := newRunIDWorld(t)
	for name, kinds := range map[string][]string{"among comments": {"comment"}, "among every kind": nil} {
		t.Run(name, func(t *testing.T) {
			answer := w.search(t, url.Values{"q": {`"` + searchedRunID + `"`}, "kind": kinds})
			if got, want := w.named(answer), []string{"mention", "receipt"}; !slices.Equal(got, want) {
				t.Errorf("results = %q, want %q", got, want)
			}
			requireCounts(t, answer, 2)
		})
	}
}

func TestARunIDInProseOrUnderNamedKindsKeepsTheFusedOrder(t *testing.T) {
	t.Parallel()
	w := newRunIDWorld(t)
	for _, row := range []struct {
		name  string
		query url.Values
		want  []string
	}{
		{"prose that names the run", url.Values{"q": {proseWithRunID}},
			[]string{"mention", "chosen 1", "receipt", "chosen 2", "chosen 3", "chosen 4"}},
		{"prose alone", url.Values{"q": {proseAlone}},
			[]string{"chosen 1", "receipt", "chosen 2", "chosen 3", "chosen 4"}},
		{"prose among documents", url.Values{"q": {proseOfDocuments}, "kind": {"document"}},
			[]string{"chosen 1's spec", "chosen 2's spec"}},
		{"the run among documents", url.Values{"q": {searchedRunID}, "kind": {"document"}},
			[]string{}},
		{"the run among issues and comments", url.Values{"q": {searchedRunID}, "kind": {"issue", "comment"}},
			[]string{"mention", "chosen 1", "chosen 2", "receipt"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			answer := w.search(t, row.query)
			if got := w.named(answer); !slices.Equal(got, row.want) {
				t.Errorf("results = %q, want %q", got, row.want)
			}
			requireCounts(t, answer, len(row.want))
		})
	}
}

func TestNamingEveryKindKeepsTheFusedOrderOfARunID(t *testing.T) {
	t.Parallel()
	w := newRunIDWorld(t)
	for route, search := range map[string]func(*testing.T, url.Values) displaymodel.SearchResponse{"/api/v1": w.search, "/api/v2": w.searchV2} {
		t.Run(route, func(t *testing.T) {
			for _, row := range []struct {
				kinds, want []string
			}{
				{nil, []string{"mention", "receipt", "chosen 1", "chosen 2", "chosen 3", "chosen 4"}},
				{[]string{"issue", "document", "comment", "ask", "message"},
					[]string{"mention", "chosen 1", "chosen 2", "receipt", "chosen 3", "chosen 4"}},
			} {
				answer := search(t, url.Values{"q": {searchedRunID}, "kind": row.kinds})
				if got := w.named(answer); !slices.Equal(got, row.want) {
					t.Errorf("kinds %q: results = %q, want %q", row.kinds, got, row.want)
				}
				requireCounts(t, answer, 6)
			}
		})
	}
}

func TestANumberOfNineDigitsKeepsTheFusedOrder(t *testing.T) {
	t.Parallel()
	w := newRunIDWorld(t)
	answer := w.search(t, url.Values{"q": {nineDigitNumber}})
	if got, want := w.named(answer), []string{"chosen 1", nineDigitNumber, "chosen 2", "chosen 3", "chosen 4"}; !slices.Equal(got, want) {
		t.Errorf("results = %q, want %q", got, want)
	}
	requireCounts(t, answer, 5)
}

func TestAnIssueStandsAboveItsDocumentThatHoldsABareRunID(t *testing.T) {
	t.Parallel()
	const liftedTitle, liftedSpec = "Kestrel mapping effort", "Survey crew notes."
	const nearTitle, nearSpec = "Heron census", "Count the nests."
	embedder := &fakeEmbedder{vectors: map[string][]float32{
		searchedRunID: queryVector(),
		issueEmbeddingText(liftedTitle, liftedSpec): angledVector(0.4, 2),
		issueEmbeddingText(nearTitle, nearSpec):     angledVector(0.95, 3),
	}}
	handler, database, _ := newTestServer(t, testServerOptions{embedder: embedder, searchAddedIssues: true})
	w := runIDWorld{handler: handler, names: map[string]string{}}
	document := func(name, issue, body string) {
		w.names[issue] = name
		w.names[uploadSearchDocument(t, handler, issue, "notes.md", body).ID] = name + "'s document"
	}
	document("added", createInteractionIssue(t, handler, "RUNS", "Pelican roster duties", "Weekly crew notes.").Key,
		"# Rollout\n\nRun "+searchedRunID+" and again "+searchedRunID+".\n")
	document("lifted", createSearchIssue(t, handler, "RUNS", liftedTitle, liftedSpec),
		"# Mapping\n\nThe crews mapped the whole north shore, from the quay to the far lighthouse, in run "+searchedRunID+" last autumn.\n")
	document("found by meaning", createSearchIssue(t, handler, "RUNS", nearTitle, nearSpec),
		"# Census\n\nThe nests by the quay, counted at dawn.\n")
	processAllPending(t, database, embedder)

	for _, row := range []struct {
		name, keywordsOnly string
		want               []string
		total              int
	}{
		{"by words and meaning", "false", []string{"added's document", "lifted's document", "lifted", "added", "found by meaning"}, 4},
		{"by keywords alone", "true", []string{"added's document", "lifted's document", "added", "lifted"}, 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			answer := w.search(t, url.Values{"q": {searchedRunID}, "keywords_only": {row.keywordsOnly}})
			if got := w.named(answer); !slices.Equal(got, row.want) {
				t.Errorf("results = %q, want %q", got, row.want)
			}
			if answer.Total != row.total || answer.Reachable != len(row.want) || answer.TotalCapped {
				t.Errorf("total=%d reachable=%d total_capped=%t, want %d, %d and false", answer.Total, answer.Reachable, answer.TotalCapped, row.total, len(row.want))
			}
		})
	}
}
