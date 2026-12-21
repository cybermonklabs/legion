package api

import (
	"encoding/json"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

// The lists a search's record keeps for each of its results (searchTrace.settle): its place in the
// body list, the title list and the meaning list a search of the present fuses
// (searchBM25FusedSQL), and each list's own score of it, read back through GET
// /api/v2/search-records as each result's lists, each null where the list does not hold the hit.

// searchRecordListsRead is what a record's result names of the lists that held it, as a client
// reads it.
type searchRecordListsRead struct {
	bodyPlace, titlePlace, meaningPlace *int
	bodyScore, titleScore, meaningScore *float64
}

// readSearchRecordLists is the lists item, a result of a record as the route answers it, names,
// failing t for a result with no lists or lists without a member: a list that does not hold the hit
// is named null.
func readSearchRecordLists(t *testing.T, what string, item map[string]json.RawMessage) searchRecordListsRead {
	t.Helper()
	var members map[string]json.RawMessage
	if err := json.Unmarshal(item["lists"], &members); err != nil || members == nil {
		t.Fatalf("%s names no lists (%v): %v", what, err, memberNames(item))
	}
	var lists searchRecordListsRead
	for name, target := range map[string]any{
		"body_place": &lists.bodyPlace, "title_place": &lists.titlePlace, "meaning_place": &lists.meaningPlace,
		"body_score": &lists.bodyScore, "title_score": &lists.titleScore, "meaning_score": &lists.meaningScore,
	} {
		raw, carried := members[name]
		if !carried {
			t.Fatalf("%s names no %s in its lists: %v", what, name, memberNames(members))
		}
		if err := json.Unmarshal(raw, target); err != nil {
			t.Fatalf("%s names %s %s: %v", what, name, raw, err)
		}
	}
	return lists
}

// wantedLists is the place a result should hold in each list, nil for a list that does not hold
// it, and the cosine similarity of its vector with the query where the meaning list holds it.
type wantedLists struct {
	body, title, meaning *int
	cosine               float64
}

// A search of the present records, for each result, the place the fusion gave it in each of its
// three lists and that list's own score of it. Three issues: one whose title and spec hold both
// words of the query and whose vector is 0.9 from the query's, so the body, the title and the
// meaning list hold it first; one whose title holds one of the words and whose vector is unrelated,
// so the body list alone holds it, second; and one that shares no word with the query and whose
// vector is 0.4 from it, so the meaning list alone holds it, second. The full search's record gives
// each those places, a BM25 score where a body or title place is given, higher for the better body
// place, and the cosine where a meaning place is given; and each result's rank in the answer is the
// sum of 1/(searchFusionK + place) over the places its record gives, so the record's places are the
// fusion's. The same words searched for keywords only record the body and title places alone: that
// search runs no meaning list, and the issue only meaning found is no result of it. Searched at a
// past time, after every issue was written and embedded, they record no list at all: a search at a
// past time ranks by one weighted score and no place, and its answer still holds results, so each
// null is a list it did not have and not a result it did not find.
func TestASearchRecordKeepsEachResultsPlaceAndScoreInEachList(t *testing.T) {
	t.Parallel()
	const words = "lantern inspection"
	const bothTitle, bothSpec = "Harbor lantern inspection report", "Body text one."
	const bodyOnlyTitle, bodyOnlySpec = "Lantern repair notes", "Body text two."
	const meaningOnlyTitle, meaningOnlySpec = "Unrelated maintenance budget request", "Body text three."
	embedder := &fakeEmbedder{vectors: map[string][]float32{
		issueEmbeddingText(bothTitle, bothSpec):               angledVector(0.9, 2),
		issueEmbeddingText(meaningOnlyTitle, meaningOnlySpec): angledVector(0.4, 3),
		words: queryVector(),
	}}
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{embedder: embedder})
	both := createInteractionIssue(t, handler, "LSTB", bothTitle, bothSpec).Key
	bodyOnly := createInteractionIssue(t, handler, "LSTK", bodyOnlyTitle, bodyOnlySpec).Key
	meaningOnly := createInteractionIssue(t, handler, "LSTM", meaningOnlyTitle, meaningOnlySpec).Key
	processAllPending(t, database, embedder)

	type searched struct {
		SearchID string                      `json:"search_id"`
		Degraded string                      `json:"degraded"`
		Results  []displaymodel.SearchResult `json:"results"`
	}
	search := func(query url.Values) searched {
		t.Helper()
		target := "/api/v1/search?" + query.Encode()
		response := serveSearch(handler, searchAs(target, "alice", "Bun/1.3.0"))
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s answered %d %s, want 200", target, response.Code, response.Body.String())
		}
		answer := decodeBody[searched](t, response)
		if answer.Degraded != "" {
			t.Fatalf("GET %s answered degraded %q, want the search it asked for", target, answer.Degraded)
		}
		return answer
	}
	full := search(url.Values{"q": {words}})
	keywords := search(url.Values{"q": {words}, "keywords_only": {"true"}})
	awaitBackgroundWrites(t, served)
	safeHorizon(t, served)
	cut := databaseCut(t, database)
	fillTextVersionsPast(t, database, cut)
	past := search(url.Values{"q": {words}, asOfParameter: {cut.String()}})
	served.detached.Wait()

	now := time.Now().UTC()
	read := readSearchRecords(t, handler, "/api/v2/search-records?"+url.Values{
		"from": {now.Add(-time.Hour).Format(time.RFC3339Nano)}, "to": {now.Add(time.Hour).Format(time.RFC3339Nano)}}.Encode(), "alice")
	records := map[string]searchRecordAnswer{}
	for _, item := range read.Items {
		records[item.ID] = item
	}

	require := func(t *testing.T, what string, answer searched, want map[string]wantedLists) {
		t.Helper()
		record, found := records[answer.SearchID]
		if !found {
			t.Fatalf("the records read %v, want the %s's record %s", searchRecordIDs(read), what, answer.SearchID)
		}
		if len(answer.Results) != len(want) || len(record.Results) != len(answer.Results) {
			t.Fatalf("the %s answered %d results and its record holds %d, want the %d issues %v", what, len(answer.Results), len(record.Results), len(want), want)
		}
		bodyScores := map[string]float64{}
		for index, result := range answer.Results {
			item := record.Results[index]
			hit := what + "'s result " + result.Kind + " " + result.ID
			var named struct {
				Kind string `json:"kind"`
				ID   string `json:"id"`
			}
			encoded, _ := json.Marshal(item)
			if err := json.Unmarshal(encoded, &named); err != nil || named.Kind != result.Kind || named.ID != result.ID {
				t.Fatalf("%s is recorded at its rank as %s %s, want the answer's", hit, named.Kind, named.ID)
			}
			wanted, known := want[result.ID]
			if result.Kind != "issue" || !known {
				t.Fatalf("the %s answered %s %s, want only the issues %v", what, result.Kind, result.ID, want)
			}
			lists := readSearchRecordLists(t, hit, item)
			sum := 0.0
			for _, list := range []struct {
				name        string
				got, wanted *int
				score       *float64
			}{
				{"body", lists.bodyPlace, wanted.body, lists.bodyScore},
				{"title", lists.titlePlace, wanted.title, lists.titleScore},
				{"meaning", lists.meaningPlace, wanted.meaning, lists.meaningScore},
			} {
				switch {
				case (list.got == nil) != (list.wanted == nil) || list.got != nil && *list.got != *list.wanted:
					t.Errorf("%s is recorded at %s place %s, want %s", hit, list.name, placeText(list.got), placeText(list.wanted))
				case list.got == nil && list.score != nil:
					t.Errorf("%s is recorded with a %s score %v and no %s place, want null for a list that does not hold it", hit, list.name, *list.score, list.name)
				case list.got == nil:
				case list.score == nil:
					t.Errorf("%s is recorded at %s place %d with no %s score, want that list's own score of it", hit, list.name, *list.got, list.name)
				case list.name == "meaning" && math.Abs(*list.score-wanted.cosine) > 1e-6:
					t.Errorf("%s is recorded with the meaning score %v, want its vector's cosine with the query's, %v", hit, *list.score, wanted.cosine)
				case list.name != "meaning" && *list.score <= 0:
					t.Errorf("%s is recorded with the %s score %v, want its BM25 score, above 0", hit, list.name, *list.score)
				}
				if list.got != nil {
					sum += 1.0 / float64(searchFusionK+*list.got)
				}
			}
			if math.Abs(result.Rank-sum) > 1e-12 {
				t.Errorf("%s ranks %v in the answer, want the sum of 1/(%d + place) over the places its record gives, %v", hit, result.Rank, searchFusionK, sum)
			}
			if lists.bodyScore != nil {
				bodyScores[result.ID] = *lists.bodyScore
			}
		}
		if bodyScores[both] <= bodyScores[bodyOnly] {
			t.Errorf("the %s records the body scores %v, want %s's, first in the body list, above %s's, second", what, bodyScores, both, bodyOnly)
		}
	}
	t.Run("full", func(t *testing.T) {
		require(t, "full search", full, map[string]wantedLists{
			both:        {body: new(1), title: new(1), meaning: new(1), cosine: 0.9},
			bodyOnly:    {body: new(2)},
			meaningOnly: {meaning: new(2), cosine: 0.4},
		})
	})
	t.Run("keywords only", func(t *testing.T) {
		require(t, "keyword-only search", keywords, map[string]wantedLists{
			both:     {body: new(1), title: new(1)},
			bodyOnly: {body: new(2)},
		})
	})
	t.Run("at a past time", func(t *testing.T) {
		record, found := records[past.SearchID]
		if !found {
			t.Fatalf("the records read %v, want the past-time search's record %s", searchRecordIDs(read), past.SearchID)
		}
		if len(past.Results) == 0 || len(record.Results) != len(past.Results) {
			t.Fatalf("the past-time search answered %d results and its record holds %d, want results to read", len(past.Results), len(record.Results))
		}
		for index, result := range past.Results {
			hit := "the past-time search's result " + result.Kind + " " + result.ID
			lists := readSearchRecordLists(t, hit, record.Results[index])
			for name, value := range map[string]bool{
				"body_place": lists.bodyPlace != nil, "title_place": lists.titlePlace != nil, "meaning_place": lists.meaningPlace != nil,
				"body_score": lists.bodyScore != nil, "title_score": lists.titleScore != nil, "meaning_score": lists.meaningScore != nil,
			} {
				if value {
					t.Errorf("%s is recorded with a %s, want null: a search at a past time ranks by no place", hit, name)
				}
			}
		}
	})
}

// placeText is a place as a failure names it: its number, or null.
func placeText(at *int) string {
	if at == nil {
		return "null"
	}
	return strconv.Itoa(*at)
}
