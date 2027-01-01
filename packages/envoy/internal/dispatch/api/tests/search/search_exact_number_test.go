//go:build testhooks

package search_test

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	apiMoveSearch "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/files/filestest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/searchtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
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
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{}}
	for _, query := range []string{searchedRunID, `"` + searchedRunID + `"`, nineDigitNumber, proseWithRunID, proseAlone, proseOfDocuments} {
		embedder.Vectors[query] = apitest.QueryVector()
	}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{SearchTestOptions: apitest.SearchTestOptions{Embedder: embedder}})
	w := runIDWorld{handler: handler, names: map[string]string{}}

	host := apitest.CreateInteractionIssue(t, handler, "RUNS", "Harbour logbook", "Daily entries.").Key
	comment := func(name, body string) string {
		id := apitest.SearchComment(t, handler, host, "alice", body)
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
	apitest.EmbedWindowsAs(t, database, embedder, "comment_block", "comment/"+mention, apitest.AngledVector(0.5, 2))

	issue := func(name, title, spec string, vector []float32) string {
		embedder.Vectors[apitest.IssueEmbeddingText(title, spec)] = vector
		key := apitest.CreateSearchIssue(t, handler, "RUNS", title, spec)
		w.names[key] = name
		w.names[apitest.ReadIssue(t, handler, key, "alice").PrimaryArtifactID] = name + "'s spec"
		return key
	}
	issue("chosen 1", "Heron census", "Tide tables for the north quay.", apitest.AngledVector(0.95, 3))
	last := issue("chosen 2", "Osprey census", "The tide reaches the south quay at noon.", apitest.AngledVector(0.9, 4))
	message := searchIssueMessage(t, handler, last, "alice", "Ring the chicks.")
	w.names[message] = "chosen 3"
	apitest.EmbedWindowsAs(t, database, embedder, "message_block", "message/"+message, apitest.AngledVector(0.85, 5))
	ask := apitest.CreateSearchAsk(t, handler, last, "Which ring colour?", "Blue", "Green")
	w.names[ask] = "chosen 4"
	apitest.EmbedWindowsAs(t, database, embedder, "ask_part", "ask/"+ask, apitest.AngledVector(0.8, 6))
	apitest.ProcessAllPending(t, database, embedder)
	return w
}

func (w runIDWorld) search(t *testing.T, query url.Values) displaymodel.SearchResponse {
	t.Helper()
	answer := apitest.SearchResponseOn(t, w.handler, "/api/v1/search/results", query.Encode())
	if answer.Degraded != "" {
		t.Fatalf("%v answered degraded %q, so its meaning list decides nothing", query, answer.Degraded)
	}
	return answer
}

func (w runIDWorld) searchV2(t *testing.T, query url.Values) displaymodel.SearchResponse {
	t.Helper()
	response := apitest.DispatchRequest(t, w.handler, http.MethodGet, "/api/v2/search-results?"+query.Encode(), nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET /api/v2/search-results?%s: status=%d body=%s", query.Encode(), response.Code, response.Body)
	}
	answer := apitest.DecodeBody[apiMoveSearch.SearchResultsV2ForTest](t, response)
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
	t.Run("more holders than a list can take", func(t *testing.T) {
		embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{searchedRunID: apitest.QueryVector()}}
		handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{SearchTestOptions: apitest.SearchTestOptions{Embedder: embedder}})
		host := apitest.CreateInteractionIssue(t, handler, "DEPTH", "Harbour logbook", "Daily entries.").Key
		holders := seedSearchMessages(t, database, host, contracts.SearchKindDepth+7)
		if written, err := database.Pool.Exec(t.Context(), `update messages set body = $2 where id::text = any($1::text[])`,
			holders, "Run "+searchedRunID+" passed."); err != nil || written.RowsAffected() != int64(len(holders)) {
			t.Fatalf("write the holders: %v, %d rows; want %d", err, written.RowsAffected(), len(holders))
		}
		near := searchIssueMessage(t, handler, host, "alice", "The quay is quiet.")
		apitest.EmbedWindowsAs(t, database, embedder, "message_block", "message/"+near, apitest.AngledVector(0.99, 2))
		apitest.ProcessAllPending(t, database, embedder)
		w := runIDWorld{handler: handler}
		for route, search := range map[string]func(*testing.T, url.Values) displaymodel.SearchResponse{"/api/v1": w.search, "/api/v2": w.searchV2} {
			t.Run(route, func(t *testing.T) {
				for _, keywordsOnly := range []string{"false", "true"} {
					t.Run("keywords_only="+keywordsOnly, func(t *testing.T) {
						total, reachable := contracts.SearchKindDepth+8, contracts.SearchKindDepth+1
						if keywordsOnly == "true" {
							total, reachable = contracts.SearchKindDepth+7, contracts.SearchKindDepth
						}
						page := func(offset int) []string {
							t.Helper()
							answer := search(t, url.Values{"q": {searchedRunID}, "keywords_only": {keywordsOnly},
								"limit": {"50"}, "offset": {strconv.Itoa(offset)}})
							if answer.Total != total || answer.Reachable != reachable || answer.TotalCapped {
								t.Fatalf("offset %d: total=%d reachable=%d total_capped=%t, want %d, %d and false",
									offset, answer.Total, answer.Reachable, answer.TotalCapped, total, reachable)
							}
							ids := make([]string, 0, len(answer.Results))
							for _, result := range answer.Results {
								ids = append(ids, result.ID)
							}
							return ids
						}
						first, second, tail := page(0), page(50), page(100)
						if len(first) != 50 || len(second) != 50 || len(tail) != reachable-100 {
							t.Fatalf("page lengths = %d, %d, %d, want 50, 50, %d", len(first), len(second), len(tail), reachable-100)
						}
						all := slices.Concat(first, second, tail)
						for at, id := range all {
							if at < contracts.SearchKindDepth && !slices.Contains(holders, id) {
								t.Errorf("result %d is %s, want every reachable holder before meaning alone", at, id)
							}
							if slices.Contains(all[:at], id) {
								t.Errorf("result %s appears on more than one page", id)
							}
						}
						if keywordsOnly == "false" && all[len(all)-1] != near {
							t.Errorf("last result = %s, want meaning alone %s", all[len(all)-1], near)
						}
						if overlap := page(25); !slices.Equal(overlap, all[25:75]) {
							t.Errorf("offset 25 = %q, want the same fused order %q", overlap, all[25:75])
						}
						for _, past := range []int{reachable, 1 << 31} {
							if got := page(past); len(got) != 0 {
								t.Errorf("offset %d = %q, want no results", past, got)
							}
						}
					})
				}
			})
		}
	})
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
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{
		searchedRunID: apitest.QueryVector(),
		apitest.IssueEmbeddingText(liftedTitle, liftedSpec): apitest.AngledVector(0.4, 2),
		apitest.IssueEmbeddingText(nearTitle, nearSpec):     apitest.AngledVector(0.95, 3),
	}}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{SearchTestOptions: apitest.SearchTestOptions{Embedder: embedder, SearchAddedIssues: true}})
	w := runIDWorld{handler: handler, names: map[string]string{}}
	document := func(name, issue, body string) {
		w.names[issue] = name
		filename := "notes.md"
		if name == "literal" {
			filename = searchedRunID + ".md"
		}
		w.names[testserver.UploadSearchDocument(t, handler, issue, filename, body).ID] = name + "'s document"
	}
	document("added", apitest.CreateInteractionIssue(t, handler, "RUNS", "Pelican roster duties", "Weekly crew notes.").Key,
		"# Rollout\n\nRun "+searchedRunID+" and again "+searchedRunID+".\n")
	document("lifted", apitest.CreateSearchIssue(t, handler, "RUNS", liftedTitle, liftedSpec),
		"# Mapping\n\nThe crews mapped the whole north shore, from the quay to the far lighthouse, in run "+searchedRunID+" last autumn.\n")
	document("found by meaning", apitest.CreateSearchIssue(t, handler, "RUNS", nearTitle, nearSpec),
		"# Census\n\nThe nests by the quay, counted at dawn.\n")
	document("literal", apitest.CreateSearchIssue(t, handler, "RUNS",
		"Sanderling crew assignments for run "+searchedRunID+" along the coast from the harbour to the headland during the annual survey of the islands",
		"Evening crew duties."), "# Roster\n\n"+searchedRunID+" "+searchedRunID+"\n")
	apitest.ProcessAllPending(t, database, embedder)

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
		held := apitest.CreateSearchIssue(t, handler, "RUNS", "Turnstone watch notes",
			strings.Repeat("The watch logged wind, tide and visibility at each marker. ", 12)+"Run "+searchedRunID+" closed the survey.")
		w.names[held] = "held"
		w.names[apitest.ReadIssue(t, handler, held, "alice").PrimaryArtifactID] = "held's document"
		apitest.DrainSearchItems(t, t.Context(), database)
		var holds bool
		if err := database.Pool.QueryRow(t.Context(), `select position($1 in text) > 0 from search_items where kind = 'issue' and id = $2`,
			searchedRunID, held).Scan(&holds); err != nil {
			t.Fatal(err)
		}
		if !holds {
			t.Fatalf("the indexed text of issue %s lacks the number of its spec", held)
		}
		dropSearchIndex(t, database, searchkit.SearchBM25KindIndexForTest("issue"))
		served.SearchReadSettled.Store(nil)
		search := func(query url.Values) displaymodel.SearchResponse {
			t.Helper()
			answer := apitest.SearchResponseOn(t, handler, "/api/v1/search/results", query.Encode())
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
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{
		searchedRunID:             apitest.QueryVector(),
		`"` + searchedRunID + `"`: apitest.QueryVector(),
	}}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{SearchTestOptions: apitest.SearchTestOptions{Embedder: embedder}})
	w := runIDWorld{handler: handler, names: map[string]string{}}
	host := apitest.CreateInteractionIssue(t, handler, "LINKS", "Harbour logbook", "Daily entries.").Key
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
		{"dotted code call", "comment", "`handlers[0](" + searchedRunID + ",opts.foo)`", 0},
		{"questioned code call", "comment", "`handlers[0](" + searchedRunID + ",opts?ready)`", 0},
		{"compact table", "comment", "|link|run|\n|---|---|\n|https://ci.example.org/build|" + searchedRunID + "|", 0},
		{"angle destination", "comment", "[build](<https://ci.example.org/a b?run=" + searchedRunID + ">)", 0},
		{"relative reference destination", "comment", "[build][receipt]\n\n[receipt]: ../runs?run=" + searchedRunID, 0},
		{"address and decimal", "comment", "https://ci.example.org?run=" + searchedRunID + "\n\nAttempt " + searchedRunID + ".5 passed.", 0},
		{"address and signed number", "comment", "https://ci.example.org?run=" + searchedRunID + "\n\nAttempt -" + searchedRunID + " passed.", 0},
		{"address and dotted word", "comment", "https://ci.example.org?run=" + searchedRunID + "\n\nAttempt " + searchedRunID + ".foo passed.", 0},
		{"address and prefixed number", "comment", "https://ci.example.org?run=" + searchedRunID + "\n\nAttempt x" + searchedRunID + " passed.", 0},
		{"address and formatted fragments", "comment", "47011**001522** https://ci.example.org?run=" + searchedRunID, 0},
		{"bracketed query", "comment", "`curl https://ci.example.org?filter[run_id]=" + searchedRunID + "`", 0},
		{"array query", "comment", "`curl https://ci.example.org?run_ids[]=" + searchedRunID + "`", 0},
		{"after a bracketed query", "comment", "`curl https://ci.example.org?filter[run_id]=7 " + searchedRunID + "`", 0},
		{"code link shape", "comment", "`[https://ci.example.org](" + searchedRunID + ")`", 0},
		{"address and HTML attribute", "comment", "https://ci.example.org?run=" + searchedRunID + "\n\n<span\n data-run=" + searchedRunID + ">label</span>", 0},
		{"HTML text", "comment", "<b>" + searchedRunID + "</b>", 0},
		{"between underscores", "comment", "build_" + searchedRunID + "_linux", 0},
		{"after code containing a tag opener", "comment", "`a <b` in run " + searchedRunID + " -> passed", 0},
		{"address in a tag", "comment", "<a href=https://ci.example.org/x data-run=" + searchedRunID + "> https://ci.example.org?run=" + searchedRunID, 0},
		{"bracketed address in a tag", "comment", "<a href=https://ci.example.org/x?f[a]=1 data-run=" + searchedRunID + "> https://ci.example.org?run=" + searchedRunID, 0},
	} {
		var id string
		if row.kind == "message" {
			id = searchIssueMessage(t, handler, host, "alice", row.body)
		} else {
			id = apitest.SearchComment(t, handler, host, "alice", row.body)
		}
		w.names[id] = row.name
		if row.similarity > 0 {
			apitest.EmbedWindowsAs(t, database, embedder, row.kind+"_block", row.kind+"/"+id, apitest.AngledVector(row.similarity, at+2))
		}
	}
	referenceBody := "[receipt]: ../runs?run=" + searchedRunID + "\n\n[build][receipt]"
	askReferenceBody := "[run]: /jobs?run=" + searchedRunID + "\n\n[build][run]"
	askResponse := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+host+"/asks", map[string]any{
		"question": "Choose.",
		"options":  []map[string]string{{"label": "Build", "description": askReferenceBody}},
	}, "alice")
	if askResponse.Code != http.StatusCreated {
		t.Fatalf("create an ask with a reference description: status=%d body=%s", askResponse.Code, askResponse.Body.String())
	}
	referenceAsk := apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, askResponse).ID
	w.names[referenceAsk] = "reference description ask"
	referenceIssue := apitest.CreateSearchIssue(t, handler, "LINKS", "Sandpiper\nreference ledger", "Daily entries.")
	referenceDocument := apitest.ReadIssue(t, handler, referenceIssue, "alice").PrimaryArtifactID
	w.names[referenceIssue], w.names[referenceDocument] = "leading reference issue", "leading reference document"
	documents, ok := testserver.DocumentServiceOf(served.Deps.Docs)
	if !ok {
		t.Fatalf("the server's document service is a %T, want *docs.Service", served.Deps.Docs)
	}
	storeVersion := func(document, markdown string) {
		t.Helper()
		apitest.SettleNow(t, documents, database, document)
		if written, err := database.Pool.Exec(t.Context(), `
			insert into artifact_versions (artifact_id, number, markdown, authors)
			select artifact_id, max(number) + 1, $2, '[]'::jsonb
			  from artifact_versions where artifact_id = $1 group by artifact_id
		`, document, markdown); err != nil || written.RowsAffected() != 1 {
			t.Fatalf("store a version of document %s: %v, %d rows; want one", document, err, written.RowsAffected())
		}
	}
	storeVersion(referenceDocument, referenceBody)
	quotedAsks := "> :::ask{#first}\n> Run " + searchedRunID + " passed?\n>\n> - Keep\n> - Drop\n> :::\n>\n" +
		"> :::ask{#second}\n> Another question?\n>\n> [^source]: A note.\n> :::\n>\n> See this[^source].\n"
	var documentGates []struct {
		issue, document string
		matches         bool
	}
	for _, row := range []struct{ name, markdown string }{
		{"fenced ask fragments", "```text\n47011:::ask{}:::001522\n```\n"},
		{"fenced ask example", "```markdown\n:::ask{}\nRun " + searchedRunID + " passed.\n:::\n```\n"},
		{"indented ask example", "    :::ask{}\n    Run " + searchedRunID + " passed.\n    :::\n"},
		{"actual ask between fragments", "47011\n\n:::ask{#choice}\nRun " + searchedRunID + " passed?\n\n- Keep\n- Drop\n:::\n\n001522\n"},
		{"plan task text", ":::plan_task{#choice needs=\"dispatch://LINKS-1/spec#b-" + searchedRunID + "\" issue=\"dispatch://LINKS-1\"}\nRun " + searchedRunID + " passed.\n:::\n"},
		{"plan binding examples", "```markdown\n:::plan_task{#choice needs=\"" + searchedRunID + "\"}\nKeep the harbour log.\n:::\n```\n\n    :::plan_task{#choice needs=\"" + searchedRunID + "\"}\n    Keep the harbour log.\n    :::\n"},
		{"quoted asks with a footnote", quotedAsks},
		{"ask without an address", ":::ask{#choice}\nRun " + searchedRunID + " passed?\n\n- Keep\n- Drop\n:::\n"},
	} {
		issue := apitest.CreateSearchIssue(t, handler, "LINKS", row.name+" ledger", "Daily entries.")
		document := apitest.ReadIssue(t, handler, issue, "alice").PrimaryArtifactID
		w.names[issue], w.names[document] = row.name+" issue", row.name+" document"
		matches := row.name != "ask without an address"
		markdown := row.markdown
		if matches {
			markdown += "\nhttps://ci.example.org?run=" + searchedRunID
		}
		storeVersion(document, markdown)
		documentGates = append(documentGates, struct {
			issue, document string
			matches         bool
		}{issue, document, matches})
	}
	apitest.ProcessAllPending(t, database, embedder)
	apitest.DrainSearchItems(t, t.Context(), database)
	for _, row := range documentGates {
		for kind, id := range map[string]string{"issue": row.issue, "document": row.document} {
			var matches bool
			if err := database.Pool.QueryRow(t.Context(), `
				select search @@ phraseto_tsquery('english', $3) from search_items where kind = $1 and id = $2
			`, kind, id, searchedRunID).Scan(&matches); err != nil || matches != row.matches {
				t.Fatalf("%s indexed quoted-number match=%t, %v; want %t", w.names[id], matches, err, row.matches)
			}
		}
	}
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
	for _, row := range []struct{ kind, id string }{{"issue", referenceIssue}, {"document", referenceDocument}} {
		var indexed string
		if err := database.Pool.QueryRow(t.Context(), `select text from search_items where kind = $1 and id = $2`, row.kind, row.id).Scan(&indexed); err != nil {
			t.Fatal(err)
		}
		if !strings.HasSuffix(indexed, "\n"+referenceBody) || indexed == "\n"+referenceBody {
			t.Fatalf("%s indexed text = %q, want metadata and one newline before %q", row.kind, indexed, referenceBody)
		}
	}
	const returned, indexed = 50, 46
	t.Run("a token reads the number where the quoted match does", func(t *testing.T) {
		var quoted int
		var differing []string
		if err := database.Pool.QueryRow(t.Context(), `
			select count(*) filter (where word.quoted),
			       coalesce(array_agg(s.id) filter (where word.quoted is distinct from word.token), '{}')
			  from search_items s
			 cross join lateral (
			   select s.search @@ phraseto_tsquery('english', $1) as quoted,
			          exists (select from ts_parse('default', s.text) parsed where parsed.token = $1) as token) word
		`, searchedRunID).Scan(&quoted, &differing); err != nil {
			t.Fatal(err)
		}
		if quoted != indexed {
			t.Errorf("%d items match the quoted number, want %d", quoted, indexed)
		}
		for _, id := range differing {
			t.Errorf("the two readings differ on %q", w.names[id])
		}
	})
	holders := []string{"HTML text", "after a bracketed query", "after an address", "after code containing a tag opener", "between underscores", "bracketed address in a tag", "code call", "code link shape", "compact table", "dotted code call", "italic", "literal", "numeric label", "parenthesized words", "questioned code call", "underscored"}
	holders = append(holders, "fenced ask example document", "fenced ask example issue",
		"indented ask example document", "indented ask example issue", "actual ask between fragments document", "actual ask between fragments issue",
		"plan task text document", "plan task text issue", "plan binding examples document", "plan binding examples issue",
		"quoted asks with a footnote document", "quoted asks with a footnote issue")
	slices.Sort(holders)
	for route, search := range map[string]func(*testing.T, url.Values) displaymodel.SearchResponse{"/api/v1": w.search, "/api/v2": w.searchV2} {
		t.Run(route, func(t *testing.T) {
			query := url.Values{"q": {searchedRunID}, "limit": {"50"}}
			answer := search(t, query)
			got := w.named(answer)
			if len(got) != returned {
				t.Fatalf("results = %q, want %d returned candidates", got, returned)
			}
			for _, absent := range []string{"ask without an address document", "ask without an address issue"} {
				if slices.Contains(got, absent) {
					t.Errorf("results = %q, want no item whose only number is inside an unindexed ask: %q", got, absent)
				}
			}
			first := slices.Clone(got[:len(holders)])
			slices.Sort(first)
			if !slices.Equal(first, holders) {
				t.Errorf("results = %q, want the quoted-number holders %q first", got, holders)
			}
			requireCounts(t, answer, returned)
			query["kind"] = []string{"issue", "document", "comment", "ask", "message"}
			control := search(t, query)
			controlNames := w.named(control)
			for _, address := range []string{"query address", "split address", "decimal", "angle destination", "relative reference destination",
				"address and decimal", "address and signed number", "address and dotted word", "address and prefixed number", "address and formatted fragments", "reference description ask",
				"bracketed query", "array query", "address and HTML attribute", "address in a tag"} {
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
			query.Set("limit", strconv.Itoa(len(holders)))
			page := search(t, query)
			first = w.named(page)
			slices.Sort(first)
			if !slices.Equal(first, holders) {
				t.Errorf("first page = %q, want %q", first, holders)
			}
			requireCounts(t, page, returned)
			query.Set("limit", "50")
			query.Set("q", `"`+searchedRunID+`"`)
			quoted := search(t, query)
			requireCounts(t, quoted, indexed)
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
	served.Deps.SearchItemsWorkerRuns = true
	t.Run("an edited ask uses its current field boundaries", func(t *testing.T) {
		for _, row := range []struct {
			name, question, label, description string
			holder, sameText                   bool
		}{
			{"only the question changed", "Choose again.", "Build", askReferenceBody, false, false},
			{"the same flat text has different boundaries", "Choose.", "Build [run]:", "/jobs?run=" + searchedRunID + "\n\n[build][run]", true, true},
		} {
			t.Run(row.name, func(t *testing.T) {
				update := func(question, label, description string) {
					t.Helper()
					if written, err := database.Pool.Exec(t.Context(), `
						update asks set question = $2,
						                options = jsonb_build_array(jsonb_build_object('label', $3::text, 'description', $4::text)),
						                edited_at = now()
						 where id = $1::uuid
					`, referenceAsk, question, label, description); err != nil || written.RowsAffected() != 1 {
						t.Fatalf("edit the ask fields: %v, %d rows; want one", err, written.RowsAffected())
					}
				}
				update("Choose.", "Build", askReferenceBody)
				apitest.DrainSearchItems(t, t.Context(), database)
				var indexed string
				if err := database.Pool.QueryRow(t.Context(), `select text from search_items where kind = 'ask' and id = $1`, referenceAsk).Scan(&indexed); err != nil {
					t.Fatal(err)
				}
				update(row.question, row.label, row.description)
				var unchanged, sameText bool
				if err := database.Pool.QueryRow(t.Context(), `
					select s.text = $2, public.search_text(a.question || ' ' || ask_search_suffix(a.options, a.answer)) = s.text
					  from search_items s join asks a on a.id::text = s.id
					 where s.kind = 'ask' and s.id = $1
				`, referenceAsk, indexed).Scan(&unchanged, &sameText); err != nil || !unchanged || sameText != row.sameText {
					t.Fatalf("pending ask edit: %v, indexed unchanged=%t, current flat text matches=%t; want true, %t", err, unchanged, sameText, row.sameText)
				}
				want := slices.Clone(holders)
				if row.holder {
					want = append(want, "reference description ask")
					slices.Sort(want)
				}
				answer := w.search(t, url.Values{"q": {searchedRunID}, "limit": {"50"}})
				got := w.named(answer)
				if len(got) < len(want) {
					t.Fatalf("results = %q, want holders %q first", got, want)
				}
				first := slices.Clone(got[:len(want)])
				slices.Sort(first)
				if !slices.Equal(first, want) {
					t.Errorf("results = %q, want current-field holders %q first", got, want)
				}
				if !row.holder {
					if before, ask := slices.Index(got, "meaning alone"), slices.Index(got, "reference description ask"); before < 0 || ask <= before {
						t.Errorf("results = %q, want meaning alone before the address-only ask", got)
					}
				}
				requireCounts(t, answer, returned)
			})
		}
	})
	t.Run("a message edited after the window opens leads while its index row is old", func(t *testing.T) {
		embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{searchedRunID: apitest.QueryVector()}}
		handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{SearchTestOptions: apitest.SearchTestOptions{Embedder: embedder}})
		served.Deps.SearchItemsWorkerRuns = true
		host := apitest.CreateInteractionIssue(t, handler, "LINKS", "Harbour logbook", "Daily entries.").Key
		w := runIDWorld{handler: handler, names: map[string]string{}}
		edited := searchIssueMessage(t, handler, host, "alice", "Run "+searchedRunID+" started.")
		apitest.DrainSearchItems(t, t.Context(), database)
		var since time.Time
		if err := database.Pool.QueryRow(t.Context(), `
			select written_at + interval '1 microsecond' from search_items where kind = 'message' and id = $1
		`, edited).Scan(&since); err != nil {
			t.Fatal(err)
		}
		response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/messages/"+edited,
			map[string]any{"body": "Run " + searchedRunID + " finished."}, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("edit the message: status=%d body=%s", response.Code, response.Body.String())
		}
		nearer := searchIssueMessage(t, handler, host, "alice", "The pier is quiet.")
		w.names[edited], w.names[nearer] = "edited", "nearer"
		apitest.EmbedWindowsAs(t, database, embedder, "message_block", "message/"+edited, apitest.AngledVector(0.9, 2))
		apitest.EmbedWindowsAs(t, database, embedder, "message_block", "message/"+nearer, apitest.AngledVector(0.95, 3))
		apitest.ProcessAllPending(t, database, embedder)
		var pending, matches bool
		if err := database.Pool.QueryRow(t.Context(), `
			select s.written_at < $2 and m.edited_at >= $2, s.search @@ phraseto_tsquery('english', $3)
			  from search_items s join messages m on m.id::text = s.id
			 where s.kind = 'message' and s.id = $1
		`, edited, since, searchedRunID).Scan(&pending, &matches); err != nil || !pending || !matches {
			t.Fatalf("pending message edit: %v, only the message is inside the window=%t, its index row matches=%t; want true, true", err, pending, matches)
		}
		for _, row := range []struct {
			name    string
			cleared bool
			filters url.Values
		}{
			{"by its time", false, nil},
			{"by its project, issue and author", true, url.Values{"project": {"LINKS"}, "author": {"alice"}, "status": {apitest.ReadIssue(t, handler, host, "alice").Status}}},
		} {
			t.Run(row.name, func(t *testing.T) {
				if row.cleared {
					if written, err := database.Pool.Exec(t.Context(), `
						update search_items set project_key = null, issue_key = null, author = null where kind = 'message' and id = $1
					`, edited); err != nil || written.RowsAffected() != 1 {
						t.Fatalf("clear the index row's fields: %v, %d rows; want one", err, written.RowsAffected())
					}
				}
				search := func(more url.Values) displaymodel.SearchResponse {
					t.Helper()
					query := url.Values{"q": {searchedRunID}, "updated_since": {since.UTC().Format(time.RFC3339Nano)}}
					maps.Copy(query, row.filters)
					maps.Copy(query, more)
					return w.search(t, query)
				}
				if got := w.named(search(url.Values{"keywords_only": {"true"}})); len(got) != 0 {
					t.Fatalf("keyword results = %q, want none: meaning alone selects the edited message", got)
				}
				control := search(url.Values{"kind": {"issue", "document", "comment", "ask", "message"}})
				if got, want := w.named(control), []string{"nearer", "edited"}; !slices.Equal(got, want) {
					t.Fatalf("explicitly named kinds = %q, want both by meaning, %q", got, want)
				}
				answer := search(nil)
				if got, want := w.named(answer), []string{"edited", "nearer"}; !slices.Equal(got, want) {
					t.Errorf("results = %q, want %q", got, want)
				}
				if answer.Total != control.Total || answer.Reachable != control.Reachable || answer.TotalCapped != control.TotalCapped {
					t.Errorf("counts = %d/%d/%t, want %d/%d/%t as with the kinds named", answer.Total, answer.Reachable, answer.TotalCapped,
						control.Total, control.Reachable, control.TotalCapped)
				}
			})
		}
	})
	t.Run("a document at the vector limit keeps the number at its end", func(t *testing.T) {
		const wordsAtTheLimit = 87_379
		document := testserver.UploadSearchDocument(t, handler, host, "tide-tables-for-the-north-quay.md", "# Draft\n").ID
		w.names[document] = "long document"
		markdown := searchtest.DistinctWords(wordsAtTheLimit, "\n") + searchedRunID
		storeVersion(document, markdown)
		apitest.DrainSearchItems(t, t.Context(), database)
		var held, joined bool
		if err := database.Pool.QueryRow(t.Context(), `
			select s.search @@ phraseto_tsquery('english', $3),
			       public.search_vector('', a.name || E'\n' || a.slug || E'\n' || $2::text) @@ phraseto_tsquery('english', $3)
			  from search_items s join artifacts a on a.id::text = s.id
			 where s.kind = 'document' and s.id = $1
		`, document, markdown, searchedRunID).Scan(&held, &joined); err != nil || !held || joined {
			t.Fatalf("document at the limit: %v, indexed number=%t, number beside its name and slug=%t; want true, false", err, held, joined)
		}
		got := w.named(w.search(t, url.Values{"q": {searchedRunID}, "limit": {"50"}}))
		if long, near := slices.Index(got, "long document"), slices.Index(got, "meaning alone"); long < 0 || near < 0 || long >= near {
			t.Errorf("results = %q, want the long document before meaning alone", got)
		}
	})
}

func TestABareRunIDLeadsWithAnUploadedFileThatHoldsIt(t *testing.T) {
	t.Parallel()
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{searchedRunID: apitest.QueryVector()}}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Files: filestest.NewMemory(), SearchTestOptions: apitest.SearchTestOptions{Embedder: embedder}})
	w := runIDWorld{handler: handler, names: map[string]string{}}
	host := apitest.CreateInteractionIssue(t, handler, "FILES", "Harbour logbook", "Daily entries.").Key
	upload := func(name, body string) {
		id, _ := testserver.UploadFileVersion(t, handler, host, name, "text/plain", []byte(body))
		w.names[id] = name
	}
	upload("holds-it.log", "The crew signed the log.\nRun "+searchedRunID+" passed.\n")
	upload("links-to-it.log", "See https://ci.example.org?run="+searchedRunID+" for the crew's log.\n")
	near := searchIssueMessage(t, handler, host, "alice", "The quay is quiet.")
	w.names[near] = "meaning alone"
	apitest.EmbedWindowsAs(t, database, embedder, "message_block", "message/"+near, apitest.AngledVector(0.99, 2))
	apitest.ProcessAllPending(t, database, embedder)

	query := url.Values{"q": {searchedRunID}, "kind": {"issue", "document", "comment", "ask", "message"}}
	control := w.named(w.search(t, query))
	if at := slices.Index(control, "meaning alone"); at < 0 || slices.Index(control, "holds-it.log") <= at {
		t.Fatalf("explicitly named kinds = %q, want meaning alone before the file that holds the number", control)
	}
	delete(query, "kind")
	answer := w.search(t, query)
	want := append([]string{"holds-it.log"}, slices.DeleteFunc(slices.Clone(control), func(name string) bool { return name == "holds-it.log" })...)
	if got := w.named(answer); !slices.Equal(got, want) {
		t.Errorf("results = %q, want %q", got, want)
	}
	requireCounts(t, answer, 3)
}

func TestABareRunIDLeadsFromMeaningWhileTheMessageKeywordIndexIsMissing(t *testing.T) {
	t.Parallel()
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{
		searchedRunID:             apitest.QueryVector(),
		`"` + searchedRunID + `"`: apitest.QueryVector(),
	}}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{SearchTestOptions: apitest.SearchTestOptions{Embedder: embedder}})
	w := runIDWorld{handler: handler, names: map[string]string{}}
	host := apitest.CreateInteractionIssue(t, handler, "MISSING", "Harbour logbook", "Daily entries.").Key
	literal := searchIssueMessage(t, handler, host, "alice", "Run "+searchedRunID+" passed.")
	near := searchIssueMessage(t, handler, host, "alice", "The quay is quiet.")
	w.names[literal], w.names[near] = "literal", "meaning alone"
	apitest.EmbedWindowsAs(t, database, embedder, "message_block", "message/"+literal, apitest.AngledVector(0.8, 2))
	apitest.EmbedWindowsAs(t, database, embedder, "message_block", "message/"+near, apitest.AngledVector(0.95, 3))
	apitest.ProcessAllPending(t, database, embedder)
	dropSearchIndex(t, database, searchkit.SearchBM25KindIndexForTest("message"))
	search := func(query url.Values) displaymodel.SearchResponse {
		t.Helper()
		answer := apitest.SearchResponseOn(t, handler, "/api/v1/search/results", query.Encode())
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
	served.Deps.SearchOneKeywordList = true
	if got, want := w.named(search(url.Values{"q": {searchedRunID}, "author": {"alice"}, "keywords_only": {"true"}})), []string{"literal"}; !slices.Equal(got, want) {
		t.Errorf("keyword results = %q from one keyword list, want %q from the index of every kind", got, want)
	}
}

func TestABareRunIDLeadsOnlyFromVisibleStatusCommentText(t *testing.T) {
	t.Parallel()
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{searchedRunID: apitest.QueryVector()}}
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{SearchTestOptions: apitest.SearchTestOptions{Embedder: embedder}})
	parent := rig.Issue(t, apitest.BrokerTestProject, "Harbour logbook", nil)
	hidden := rig.Issue(t, apitest.PrivateTestProject, "Private crew notes", nil)
	statusBody := func(hiddenState, visibleState string) string {
		return "Dispatch changed the issues below.\n\n- " + hidden + " moved from `" + hiddenState + "` to `done` (`include_children`)\n" +
			"- " + parent + " moved from `" + visibleState + "` to `done` (`include_children`)"
	}
	status := testserver.StoreLegacyStatusComment(t, rig, parent, statusBody("run "+searchedRunID, "https://ci.example.org?run="+searchedRunID))
	literal := apitest.SearchComment(t, rig.Handler, parent, "alice", "Run "+searchedRunID+" passed. "+searchedRunID)
	near := searchIssueMessage(t, rig.Handler, parent, "alice", "The quay is quiet.")
	apitest.EmbedWindowsAs(t, rig.Database, embedder, "message_block", "message/"+near, apitest.AngledVector(0.95, 4))
	apitest.ProcessAllPending(t, rig.Database, embedder)
	rig.MakePrivate(t)
	query := url.Values{"q": {searchedRunID}, "limit": {"10"}}
	w := runIDWorld{names: map[string]string{status: "hidden text", literal: "literal", near: "meaning alone"}}
	search := func() displaymodel.SearchResponse {
		t.Helper()
		response := rig.Send(t, apitest.ScopedToken, http.MethodGet, "/api/v1/search/results?"+query.Encode(), nil)
		apitest.RequireTaken(t, "search visible literal text", response, http.StatusOK)
		answer := apitest.DecodeBody[displaymodel.SearchResponse](t, response)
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
	t.Run("a pending edit is read as the reader now sees it", func(t *testing.T) {
		rig.Served.Deps.SearchItemsWorkerRuns = true
		update := func(hiddenState, visibleState string) {
			t.Helper()
			if written, err := rig.Database.Pool.Exec(t.Context(), `update comments set body = $2, edited_at = now() where id = $1`,
				status, statusBody(hiddenState, visibleState)); err != nil || written.RowsAffected() != 1 {
				t.Fatalf("edit the status comment: %v, %d rows; want one", err, written.RowsAffected())
			}
		}
		update("run "+searchedRunID, "review")
		apitest.DrainSearchItems(t, t.Context(), rig.Database)
		update("review", "run "+searchedRunID)
		w.names[status] = "visible text"
		delete(query, "kind")
		names := w.named(search())
		if len(names) != 3 {
			t.Fatalf("restricted results = %q, want three", names)
		}
		leading := slices.Clone(names[:2])
		slices.Sort(leading)
		if want := []string{"literal", "visible text"}; !slices.Equal(leading, want) {
			t.Errorf("restricted results = %q, want both holders %q before meaning alone", names, want)
		}
	})
}

func TestExactNumberProjectionUsesTheSearchesRemainingBound(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, time.December, 29, 12, 0, 0, 0, time.UTC)
	sources := []searchkit.SearchExactNumberSourceForTest{
		*searchkit.NewSearchExactNumberSourceForTest(core.SearchExactNumberSourceFieldsForTest{Kind: "issue", Id: "RUN-1", Fields: []string{"Harbour logbook", "Run " + searchedRunID}}),
		*searchkit.NewSearchExactNumberSourceForTest(core.SearchExactNumberSourceFieldsForTest{Kind: "comment", Id: "comment", Fields: []string{"Run " + searchedRunID}}),
	}
	for _, row := range []struct {
		name    string
		budget  time.Duration
		step    time.Duration
		wantErr bool
	}{
		{"time remains", time.Minute, 0, false},
		{"already expired", 0, 0, true},
		{"the fields consume the remaining time", 2 * time.Second, time.Second, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			fake := clocktest.New(start)
			parameters := searchkit.SearchParameters{Clock: clocktest.WithNow(fake, func() time.Time {
				now := fake.Now()
				fake.Advance(row.step)
				return now
			})}
			projected, err := searchkit.ProjectSearchExactNumberSourcesForTest(t.Context(), parameters, start.Add(row.budget), sources)
			if !row.wantErr {
				if err != nil || !slices.Equal(slices.Compact(slices.Clone(searchkit.SearchExactNumberProjectionIdsForTest(projected))), []string{"RUN-1", "comment"}) {
					t.Fatalf("projection = %+v, %v; want both sources within the existing bound", projected, err)
				}
				return
			}
			if !errors.Is(err, searchkit.ErrSearchOutOfTimeForTest) {
				t.Fatalf("projection error = %v, want the search out of time", err)
			}
			if len(searchkit.SearchExactNumberProjectionKindsForTest(projected)) != 0 || len(searchkit.SearchExactNumberProjectionIdsForTest(projected)) != 0 || len(searchkit.SearchExactNumberProjectionTextsForTest(projected)) != 0 {
				t.Fatalf("timed-out projection = %+v, want no partial classification", projected)
			}
			const bound = 15 * time.Second
			ended := searchkit.SearchFailedForTest(t.Context(), searchkit.SearchEndedAt(err, bound))
			var statement *searchkit.EndedSearchStatement
			if !errors.Is(ended, searchkit.ErrSearchTimedOutForTest) || !errors.As(ended, &statement) || statement.Bound != bound {
				t.Fatalf("ended search = %v, want a search timeout carrying the original %s bound", ended, bound)
			}
		})
	}
}

func TestExactNumberProjectionKeepsFieldBoundariesAndCallerCancellation(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, time.December, 29, 12, 0, 0, 0, time.UTC)
	parameters := searchkit.SearchParameters{Clock: clocktest.New(start)}
	sources := []searchkit.SearchExactNumberSourceForTest{
		*searchkit.NewSearchExactNumberSourceForTest(core.SearchExactNumberSourceFieldsForTest{Kind: "ask", Id: "ask", Fields: []string{"Choose.", "Build", "[run]: /jobs?run=" + searchedRunID + "\n\n[build][run]"}}),
		*searchkit.NewSearchExactNumberSourceForTest(core.SearchExactNumberSourceFieldsForTest{Kind: "ask", Id: "rearranged", Fields: []string{"Choose.", "Build [run]:", "/jobs?run=" + searchedRunID + "\n\n[build][run]"}}),
	}
	projected, err := searchkit.ProjectSearchExactNumberSourcesForTest(t.Context(), parameters, start.Add(time.Minute), sources)
	if err != nil {
		t.Fatal(err)
	}
	var holding []string
	for at, text := range searchkit.SearchExactNumberProjectionTextsForTest(projected) {
		if strings.Contains(text, searchedRunID) {
			holding = append(holding, searchkit.SearchExactNumberProjectionIdsForTest(projected)[at])
		}
	}
	if !slices.Equal(holding, []string{"rearranged"}) {
		t.Fatalf("projected fields = %q, want only the rearranged description to retain the number", searchkit.SearchExactNumberProjectionTextsForTest(projected))
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	projected, err = searchkit.ProjectSearchExactNumberSourcesForTest(ctx, parameters, start.Add(time.Minute), sources)
	if !errors.Is(err, context.Canceled) || len(searchkit.SearchExactNumberProjectionTextsForTest(projected)) != 0 {
		t.Fatalf("canceled projection = %+v, %v; want caller cancellation and no partial classification", projected, err)
	}
}

func TestExactNumberStatementsKeepTheirMeaningAndRemainingBounds(t *testing.T) {
	t.Parallel()
	const whole, spent, meaning = time.Hour, 20 * time.Minute, 10 * time.Minute
	for _, row := range []struct {
		name         string
		keywordsOnly bool
		statement    time.Duration
		wants        map[string]time.Duration
	}{
		{"the meaning statement has a shorter limit", false, meaning, map[string]time.Duration{
			"candidates": meaning, "sources": meaning, "page": meaning,
		}},
		{"the stage has less time than the statement limit", false, 2 * whole, map[string]time.Duration{
			"candidates": whole, "sources": whole - spent, "page": whole - 2*spent,
		}},
		{"keywords keep their own remaining time", true, meaning, map[string]time.Duration{
			"candidates": whole, "sources": whole - spent, "page": whole - 2*spent,
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			fake := clocktest.New(time.Now())
			statements := searchkit.SearchStatementsExactNumberForTest(searchkit.SearchKindsStatementsForTest(searchkit.SearchKindsForTest(0)))
			candidates := searchkit.SearchStatementsMeaningEveryForTest(statements)
			if row.keywordsOnly {
				candidates = searchkit.SearchStatementsKeywordForTest(statements)
			}
			trace := &observedSearchBounds{StatementTrace: &apitest.StatementTrace{}, targets: map[string]string{
				candidates: "candidates", searchkit.SearchExactNumberSourcesSQLForTest(): "sources", searchkit.SearchExactNumberPageSQLForTest: "page",
			}}
			embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{searchedRunID: apitest.QueryVector()}}
			handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Clock: fake, Tracer: trace, SearchTestOptions: apitest.SearchTestOptions{Embedder: embedder}})
			issue := apitest.CreateInteractionIssue(t, handler, "NBND", "Harbour logbook", "Daily entries.")
			literal := apitest.SearchComment(t, handler, issue.Key, "alice", "Run "+searchedRunID+" passed.")
			testserver.EndSearchStatementsAt(t, served, whole)
			served.MeaningStatementBound = row.statement
			candidateHeld := trace.HoldStart(t, candidates)
			sourceHeld := trace.HoldStart(t, searchkit.SearchExactNumberSourcesSQLForTest())
			query := url.Values{"q": {searchedRunID}, "keywords_only": {strconv.FormatBool(row.keywordsOnly)}}
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				answer := httptest.NewRecorder()
				handler.ServeHTTP(answer, apitest.AliceSearch(t.Context(), "/api/v1/search/results", query.Encode()))
				answered <- answer
			}()
			testwait.Receive(t, "the exact-number candidates to be ready", candidateHeld.Reached())
			fake.Advance(spent)
			candidateHeld.Release()
			testwait.Receive(t, "the exact-number sources to be ready", sourceHeld.Reached())
			fake.Advance(spent)
			sourceHeld.Release()
			response := testwait.Receive(t, "the exact-number page to answer", answered)
			if response.Code != http.StatusOK {
				t.Fatalf("the bounded search answered %d %s", response.Code, response.Body)
			}
			answer := apitest.DecodeBody[displaymodel.SearchResponse](t, response)
			if !answerHoldsHit(answer, "comment", literal) || answer.Degraded != "" {
				t.Errorf("the bounded search answered %+v marked %q, want its literal comment %s", answer.Results, answer.Degraded, literal)
			}
			trace.require(t, row.wants)
		})
	}
}

// TestABareRunIDThatAsksForTheVectorArmsNamesNoHiddenItem holds a search for a run id that asks for
// the vector arms (searchkit.MeaningVectorArmsHeader), with and without a filter, to the order such a
// search has without them: each item that holds the number before the item that meaning alone finds.
// Items of a private project hold the number too and stand nearer, and a reader who may not read
// that project is answered none of them, in the results or in the counts.
func TestABareRunIDThatAsksForTheVectorArmsNamesNoHiddenItem(t *testing.T) {
	t.Parallel()
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{searchedRunID: apitest.QueryVector()}}
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{SearchTestOptions: apitest.SearchTestOptions{Embedder: embedder}})
	w := runIDWorld{names: map[string]string{}}
	post := func(issue, name, body string) string {
		t.Helper()
		id := apitest.SearchComment(t, rig.Handler, issue, "alice", body)
		w.names[id] = name
		return id
	}
	embed := func(comment string, vector []float32) {
		t.Helper()
		apitest.EmbedWindowsAs(t, rig.Database, embedder, "comment_block", "comment/"+comment, vector)
	}
	open := rig.Issue(t, apitest.BrokerTestProject, "Harbour logbook", nil)
	hidden := rig.Issue(t, apitest.PrivateTestProject, "Private crew notes", nil)
	post(open, "receipt", "The owner signed this receipt for run "+searchedRunID+" after a long night of repeated attempts at the quay.")
	post(open, "mention", "`"+searchedRunID+"` passed: "+searchedRunID+".")
	embed(post(open, "near", "The quay is quiet."), apitest.AngledVector(0.95, 3))
	embed(post(hidden, "hidden mention", searchedRunID+" passed, and "+searchedRunID+" again."), apitest.AngledVector(0.99, 4))
	embed(post(hidden, "hidden near", "The crew is asleep."), apitest.AngledVector(0.97, 5))
	apitest.ProcessAllPending(t, rig.Database, embedder)
	graphs(t, rig.Database)
	rig.MakePrivate(t)
	apitest.DrainSearchItems(t, t.Context(), rig.Database)

	search := func(t *testing.T, request *http.Request) displaymodel.SearchResponse {
		t.Helper()
		request.Header.Set(searchkit.MeaningVectorArmsHeader, "on")
		response := rig.Serve(request)
		apitest.RequireTaken(t, "search for a run id", response, http.StatusOK)
		answer := apitest.DecodeBody[displaymodel.SearchResponse](t, response)
		api.ServerDetachedForTest(rig.Served).Wait()
		shape := oneSearchRecord(t, rig.Database, "id = $1::uuid", answer.SearchID).Shape
		if answer.Degraded != "" || !strings.HasSuffix(shape, searchkit.SearchShapeVectorsForTest) {
			t.Fatalf("the search ran as %q, marked %q; want the vector arms and no mark", shape, answer.Degraded)
		}
		return answer
	}
	for _, row := range []struct {
		name   string
		filter url.Values
	}{
		{name: "with no filter"},
		{name: "in one project", filter: url.Values{"project": {apitest.BrokerTestProject}}},
		{name: "by one author", filter: url.Values{"author": {"alice"}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			query := url.Values{"q": {searchedRunID}}
			maps.Copy(query, row.filter)
			path := "/api/v1/search/results?" + query.Encode()
			answer := search(t, rig.Caller.Presenting(t, http.MethodGet, path, apitest.ScopedToken, nil))
			if got, want := w.named(answer), []string{"mention", "receipt", "near"}; !slices.Equal(got, want) {
				t.Errorf("a reader of %s alone is answered %q, want %q", apitest.BrokerTestProject, got, want)
			}
			requireCounts(t, answer, 3)
		})
	}
	t.Run("control: a reader of both projects finds the items of each", func(t *testing.T) {
		request := apitest.BrokerRequest(t, http.MethodGet, "/api/v1/search/results?q="+searchedRunID, nil, "", "")
		answer := search(t, apitest.WithPerson(request, apitest.BrokerTestPerson))
		names := w.named(answer)
		if len(names) != 5 {
			t.Fatalf("results = %q, want the five comments", names)
		}
		holders, others := slices.Sorted(slices.Values(names[:3])), slices.Sorted(slices.Values(names[3:]))
		if !slices.Equal(holders, []string{"hidden mention", "mention", "receipt"}) || !slices.Equal(others, []string{"hidden near", "near"}) {
			t.Errorf("results = %q, want the three holders before the two found by meaning alone", names)
		}
		requireCounts(t, answer, 5)
	})
}
