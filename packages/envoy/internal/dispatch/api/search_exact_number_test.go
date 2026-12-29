package api

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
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

func TestAnIssueWithoutABareRunIDStandsBehindTheItemsThatHoldIt(t *testing.T) {
	t.Parallel()
	const liftedTitle, liftedSpec = "Kestrel mapping effort", "Survey crew notes."
	const nearTitle, nearSpec = "Heron census", "Count the nests."
	embedder := &fakeEmbedder{vectors: map[string][]float32{
		searchedRunID: queryVector(),
		issueEmbeddingText(liftedTitle, liftedSpec): angledVector(0.4, 2),
		issueEmbeddingText(nearTitle, nearSpec):     angledVector(0.95, 3),
	}}
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{embedder: embedder, searchAddedIssues: true})
	w := runIDWorld{handler: handler, names: map[string]string{}}
	document := func(name, issue, body string) {
		w.names[issue] = name
		filename := "notes.md"
		if name == "literal" {
			filename = searchedRunID + ".md"
		}
		w.names[uploadSearchDocument(t, handler, issue, filename, body).ID] = name + "'s document"
	}
	document("added", createInteractionIssue(t, handler, "RUNS", "Pelican roster duties", "Weekly crew notes.").Key,
		"# Rollout\n\nRun "+searchedRunID+" and again "+searchedRunID+".\n")
	document("lifted", createSearchIssue(t, handler, "RUNS", liftedTitle, liftedSpec),
		"# Mapping\n\nThe crews mapped the whole north shore, from the quay to the far lighthouse, in run "+searchedRunID+" last autumn.\n")
	document("found by meaning", createSearchIssue(t, handler, "RUNS", nearTitle, nearSpec),
		"# Census\n\nThe nests by the quay, counted at dawn.\n")
	document("literal", createSearchIssue(t, handler, "RUNS",
		"Sanderling crew assignments for run "+searchedRunID+" along the coast from the harbour to the headland during the annual survey of the islands",
		"Evening crew duties."), "# Roster\n\n"+searchedRunID+" "+searchedRunID+"\n")
	processAllPending(t, database, embedder)

	holders := []string{"literal", "literal's document", "added's document", "lifted's document"}
	for _, row := range []struct {
		name, keywordsOnly string
		nonholders         []string
		total, reachable   int
	}{
		{"by words and meaning", "false", []string{"lifted", "added", "found by meaning"}, 6, 7},
		{"by keywords alone", "true", []string{"added", "lifted"}, 4, 6},
	} {
		t.Run(row.name, func(t *testing.T) {
			query := url.Values{"q": {searchedRunID}, "keywords_only": {row.keywordsOnly}}
			answer := w.search(t, query)
			got := w.named(answer)
			if len(got) < len(holders) || !slices.Equal(got[:len(holders)], holders) {
				t.Errorf("results = %q, want literal prefix %q with the literal issue directly above its document", got, holders)
			}
			withoutHolders := func(names []string) []string {
				return slices.DeleteFunc(names, func(name string) bool { return slices.Contains(holders, name) })
			}
			nonholders := withoutHolders(slices.Clone(got))
			members := slices.Clone(nonholders)
			wantMembers := slices.Clone(row.nonholders)
			slices.Sort(members)
			slices.Sort(wantMembers)
			if !slices.Equal(members, wantMembers) {
				t.Errorf("nonholders = %q, want membership %q", nonholders, row.nonholders)
			}
			query["kind"] = []string{"issue", "document", "comment", "ask", "message"}
			control := w.search(t, query)
			if want := withoutHolders(w.named(control)); !slices.Equal(nonholders, want) {
				t.Errorf("nonholders = %q, want unchanged order %q from the explicitly named kinds", nonholders, want)
			}
			if answer.Total != row.total || answer.Reachable != row.reachable || answer.TotalCapped {
				t.Errorf("total=%d reachable=%d total_capped=%t, want %d, %d and false", answer.Total, answer.Reachable, answer.TotalCapped, row.total, row.reachable)
			}
		})
	}

	ranking, err := database.SearchRead(t.Context(), database.Pool)
	if err != nil {
		t.Fatalf("read how the database ranks: %v", err)
	}
	if ranking.Builtin {
		return
	}
	t.Run("by its document alone while the issue keyword index is missing", func(t *testing.T) {
		held := createSearchIssue(t, handler, "RUNS", "Turnstone watch notes",
			strings.Repeat("The watch logged wind, tide and visibility at each marker. ", 12)+"Run "+searchedRunID+" closed the survey.")
		w.names[held] = "held"
		w.names[readTestIssue(t, handler, held).PrimaryArtifactID] = "held's document"
		drainSearchItems(t, t.Context(), database)
		var holds bool
		if err := database.Pool.QueryRow(t.Context(), `select position($1 in text) > 0 from search_items where kind = 'issue' and id = $2`,
			searchedRunID, held).Scan(&holds); err != nil {
			t.Fatal(err)
		}
		if !holds {
			t.Fatalf("the indexed text of issue %s lacks the number of its spec", held)
		}
		dropSearchIndex(t, database, searchBM25KindIndex("issue"))
		served.searchReadSettled.Store(nil)
		search := func(query url.Values) displaymodel.SearchResponse {
			t.Helper()
			answer := searchResponseOn(t, handler, "/api/v1/search/results", query.Encode())
			if answer.Degraded != contracts.SearchDegradedIndexesBuilding {
				t.Fatalf("%v answered degraded %q, want %q", query, answer.Degraded, contracts.SearchDegradedIndexesBuilding)
			}
			return answer
		}
		query := url.Values{"q": {searchedRunID}, "author": {"alice"}, "keywords_only": {"true"}, "kind": {"issue"}}
		if got, want := w.named(search(query)), []string{"literal"}; !slices.Equal(got, want) {
			t.Fatalf("issues alone = %q, want %q: the held issue must come from its document", got, want)
		}
		delete(query, "kind")
		holders := []string{"literal", "literal's document", "added's document", "lifted's document", "held", "held's document"}
		answer := search(query)
		got := w.named(answer)
		if want := append(slices.Clone(holders), "added", "lifted"); !slices.Equal(got, want) {
			t.Errorf("results = %q, want %q", got, want)
		}
		requireHeldCounts := func(answer displaymodel.SearchResponse) {
			t.Helper()
			if answer.Total != 6 || answer.Reachable != 8 || answer.TotalCapped {
				t.Errorf("total=%d reachable=%d total_capped=%t, want 6, 8 and false", answer.Total, answer.Reachable, answer.TotalCapped)
			}
		}
		requireHeldCounts(answer)
		query.Set("limit", "6")
		page := search(query)
		if got := w.named(page); !slices.Equal(got, holders) {
			t.Errorf("first page = %q, want %q", got, holders)
		}
		requireHeldCounts(page)
		delete(query, "limit")
		query["kind"] = []string{"issue", "document", "comment", "ask", "message"}
		withoutHolders := func(names []string) []string {
			return slices.DeleteFunc(names, func(name string) bool { return slices.Contains(holders, name) })
		}
		if got, want := withoutHolders(got), withoutHolders(w.named(search(query))); !slices.Equal(got, want) {
			t.Errorf("nonholders = %q, want unchanged order %q from the explicitly named kinds", got, want)
		}
	})
}

func TestABareRunIDLeadsOnlyForTextOutsideLinkAddresses(t *testing.T) {
	t.Parallel()
	embedder := &fakeEmbedder{vectors: map[string][]float32{
		searchedRunID:             queryVector(),
		`"` + searchedRunID + `"`: queryVector(),
	}}
	handler, database, _ := newTestServer(t, testServerOptions{embedder: embedder})
	w := runIDWorld{handler: handler, names: map[string]string{}}
	host := createInteractionIssue(t, handler, "LINKS", "Harbour logbook", "Daily entries.").Key
	for at, row := range []struct {
		name, kind, body string
		similarity       float64
	}{
		{"meaning alone", "message", "The quay is quiet.", 0.99},
		{"larger number", "message", "Attempt 470110015221 passed.", 0.98},
		{"inside a word", "message", "Attempt x" + searchedRunID + "y passed.", 0.97},
		{"decimal", "message", "Attempt " + searchedRunID + ".5 passed.", 0.96},
		{"query address", "comment", "https://ci.example.org?run=" + searchedRunID, 0},
		{"split address", "comment", "https://ci.example.org/daily_build_for_linux_arm64_debug_with_all_optional_checks_enabled_for_the_merge_train_run_" + searchedRunID, 0},
		{"literal", "comment", "Run " + searchedRunID + " passed. " + searchedRunID, 0},
		{"numeric label", "comment", "[" + searchedRunID + "](https://ci.example.org/build) [" + searchedRunID + "](https://ci.example.org/receipt)", 0},
		{"underscored", "comment", "run_" + searchedRunID, 0},
		{"italic", "comment", "_" + searchedRunID + "_", 0},
		{"after an address", "comment", "https://ci.example.org/build_ " + searchedRunID, 0},
		{"code call", "comment", "`handlers[0](" + searchedRunID + ")`", 0},
		{"parenthesized words", "comment", "[ci](run " + searchedRunID + " passed)", 0},
	} {
		var id string
		if row.kind == "message" {
			id = searchIssueMessage(t, handler, host, "alice", row.body)
		} else {
			id = searchComment(t, handler, host, "alice", row.body)
		}
		w.names[id] = row.name
		if row.similarity > 0 {
			embedWindowsAs(t, database, embedder, row.kind+"_block", row.kind+"/"+id, angledVector(row.similarity, at+2))
		}
	}
	processAllPending(t, database, embedder)
	drainSearchItems(t, t.Context(), database)
	var splitText string
	for id, name := range w.names {
		if name == "split address" {
			if err := database.Pool.QueryRow(t.Context(), `select text from search_items where kind = 'comment' and id = $1`, id).Scan(&splitText); err != nil {
				t.Fatal(err)
			}
		}
	}
	if !strings.Contains(splitText, "_ ") {
		t.Fatalf("split-address fixture has no search_text split: %q", splitText)
	}
	holders := []string{"after an address", "code call", "italic", "literal", "numeric label", "parenthesized words", "underscored"}
	for route, search := range map[string]func(*testing.T, url.Values) displaymodel.SearchResponse{"/api/v1": w.search, "/api/v2": w.searchV2} {
		t.Run(route, func(t *testing.T) {
			query := url.Values{"q": {searchedRunID}}
			answer := search(t, query)
			got := w.named(answer)
			if len(got) != 13 {
				t.Fatalf("results = %q, want thirteen returned candidates", got)
			}
			first := slices.Clone(got[:len(holders)])
			slices.Sort(first)
			if !slices.Equal(first, holders) {
				t.Errorf("results = %q, want the quoted-number holders %q first", got, holders)
			}
			requireCounts(t, answer, 13)
			query["kind"] = []string{"issue", "document", "comment", "ask", "message"}
			control := search(t, query)
			controlNames := w.named(control)
			for _, address := range []string{"query address", "split address", "decimal"} {
				if before, linked := slices.Index(controlNames, "meaning alone"), slices.Index(controlNames, address); before < 0 || linked <= before {
					t.Fatalf("control = %q, want meaning alone before %q", controlNames, address)
				}
				if before, linked := slices.Index(got, "meaning alone"), slices.Index(got, address); before < 0 || linked <= before {
					t.Errorf("results = %q, want meaning alone to stay before %q", got, address)
				}
			}
			nonholders := func(names []string) []string {
				return slices.DeleteFunc(names, func(name string) bool { return slices.Contains(holders, name) })
			}
			if got, want := nonholders(slices.Clone(got)), nonholders(w.named(control)); !slices.Equal(got, want) {
				t.Errorf("nonholders = %q, want unchanged order %q", got, want)
			}
			delete(query, "kind")
			query.Set("limit", "7")
			page := search(t, query)
			first = w.named(page)
			slices.Sort(first)
			if !slices.Equal(first, holders) {
				t.Errorf("first page = %q, want %q", first, holders)
			}
			requireCounts(t, page, 13)
			delete(query, "limit")
			query.Set("q", `"`+searchedRunID+`"`)
			quoted := search(t, query)
			requireCounts(t, quoted, 9)
			query["kind"] = []string{"issue", "document", "comment", "ask", "message"}
			quotedControl := search(t, query)
			if got, want := w.named(quoted), w.named(quotedControl); !slices.Equal(got, want) {
				t.Errorf("quoted results = %q, want unchanged order %q", got, want)
			}
			if quoted.Total != quotedControl.Total || quoted.Reachable != quotedControl.Reachable || quoted.TotalCapped != quotedControl.TotalCapped {
				t.Errorf("quoted counts = %d/%d/%t, want %d/%d/%t", quoted.Total, quoted.Reachable, quoted.TotalCapped,
					quotedControl.Total, quotedControl.Reachable, quotedControl.TotalCapped)
			}
		})
	}
}

func TestABareRunIDLeadsFromMeaningWhileTheMessageKeywordIndexIsMissing(t *testing.T) {
	t.Parallel()
	embedder := &fakeEmbedder{vectors: map[string][]float32{
		searchedRunID:             queryVector(),
		`"` + searchedRunID + `"`: queryVector(),
	}}
	handler, database, _ := newTestServer(t, testServerOptions{embedder: embedder})
	w := runIDWorld{handler: handler, names: map[string]string{}}
	host := createInteractionIssue(t, handler, "MISSING", "Harbour logbook", "Daily entries.").Key
	literal := searchIssueMessage(t, handler, host, "alice", "Run "+searchedRunID+" passed.")
	near := searchIssueMessage(t, handler, host, "alice", "The quay is quiet.")
	w.names[literal], w.names[near] = "literal", "meaning alone"
	embedWindowsAs(t, database, embedder, "message_block", "message/"+literal, angledVector(0.8, 2))
	embedWindowsAs(t, database, embedder, "message_block", "message/"+near, angledVector(0.95, 3))
	processAllPending(t, database, embedder)
	dropSearchIndex(t, database, searchBM25KindIndex("message"))
	search := func(query url.Values) displaymodel.SearchResponse {
		t.Helper()
		answer := searchResponseOn(t, handler, "/api/v1/search/results", query.Encode())
		if answer.Degraded != contracts.SearchDegradedIndexesBuilding {
			t.Errorf("%v answered degraded %q, want %q", query, answer.Degraded, contracts.SearchDegradedIndexesBuilding)
		}
		return answer
	}
	query := url.Values{"q": {searchedRunID}, "author": {"alice"}, "keywords_only": {"true"}}
	if got := w.named(search(query)); len(got) != 0 {
		t.Fatalf("keyword results = %q, want no message through its missing index", got)
	}
	query.Set("keywords_only", "false")
	answer := search(query)
	if got, want := w.named(answer), []string{"literal", "meaning alone"}; !slices.Equal(got, want) {
		t.Errorf("meaning results = %q, want %q", got, want)
	}
	requireCounts(t, answer, 2)
	query.Set("limit", "1")
	page := search(query)
	if got, want := w.named(page), []string{"literal"}; !slices.Equal(got, want) {
		t.Errorf("first page = %q, want %q", got, want)
	}
	requireCounts(t, page, 2)
	delete(query, "limit")
	query["kind"] = []string{"issue", "document", "comment", "ask", "message"}
	if got, want := w.named(search(query)), []string{"meaning alone", "literal"}; !slices.Equal(got, want) {
		t.Errorf("explicitly named kinds = %q, want unchanged meaning order %q", got, want)
	}
	delete(query, "kind")
	query.Set("q", `"`+searchedRunID+`"`)
	quoted := search(query)
	if got, want := w.named(quoted), []string{"literal"}; !slices.Equal(got, want) {
		t.Errorf("quoted results = %q, want %q", got, want)
	}
	requireCounts(t, quoted, 1)
}

func TestABareRunIDLeadsOnlyFromVisibleStatusCommentText(t *testing.T) {
	t.Parallel()
	embedder := &fakeEmbedder{vectors: map[string][]float32{searchedRunID: queryVector()}}
	rig := newPrivateProjectRig(t, testServerOptions{embedder: embedder})
	parent := rig.issue(t, brokerTestProject, "Harbour logbook", nil)
	hidden := rig.issue(t, privateTestProject, "Private crew notes", nil)
	status := storeLegacyStatusComment(t, rig, parent,
		"Dispatch changed the issues below.\n\n- "+hidden+" moved from `run "+searchedRunID+"` to `done` (`include_children`)\n"+
			"- "+parent+" moved from `https://ci.example.org?run="+searchedRunID+"` to `done` (`include_children`)")
	literal := searchComment(t, rig.handler, parent, "alice", "Run "+searchedRunID+" passed. "+searchedRunID)
	near := searchIssueMessage(t, rig.handler, parent, "alice", "The quay is quiet.")
	embedWindowsAs(t, rig.database, embedder, "message_block", "message/"+near, angledVector(0.95, 4))
	processAllPending(t, rig.database, embedder)
	rig.makePrivate(t)
	query := url.Values{"q": {searchedRunID}, "limit": {"10"}}
	w := runIDWorld{names: map[string]string{status: "hidden text", literal: "literal", near: "meaning alone"}}
	search := func() displaymodel.SearchResponse {
		t.Helper()
		response := rig.send(t, scopedToken, http.MethodGet, "/api/v1/search/results?"+query.Encode(), nil)
		requireTaken(t, "search visible literal text", response, http.StatusOK)
		answer := decodeBody[displaymodel.SearchResponse](t, response)
		if answer.Degraded != "" {
			t.Fatalf("visible literal search answered degraded %q", answer.Degraded)
		}
		return answer
	}
	answer := search()
	names := w.named(answer)
	if len(names) != 3 || names[0] != "literal" {
		t.Fatalf("restricted results = %q, want the literal holder before both nonholders", names)
	}
	if chosen, status := slices.Index(names, "meaning alone"), slices.Index(names, "hidden text"); chosen < 0 || status <= chosen {
		t.Errorf("restricted results = %q, want the chosen nonholder present before the status comment", names)
	}
	requireCounts(t, answer, 3)
	query["kind"] = []string{"issue", "document", "comment", "ask", "message"}
	control := search()
	controlNames := w.named(control)
	if chosen, status := slices.Index(controlNames, "meaning alone"), slices.Index(controlNames, "hidden text"); chosen < 0 || status <= chosen {
		t.Errorf("restricted explicit kinds = %q, want the chosen nonholder present before the status comment", controlNames)
	}
	nonholders := func(names []string) []string {
		return slices.DeleteFunc(names, func(name string) bool { return name == "literal" })
	}
	if got, want := nonholders(names), nonholders(controlNames); !slices.Equal(got, want) {
		t.Errorf("restricted nonholders = %q, want unchanged order %q", got, want)
	}
	requireCounts(t, control, 3)
}
