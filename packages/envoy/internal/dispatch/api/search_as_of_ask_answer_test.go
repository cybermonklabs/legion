// search_as_of_ask_answer_test.go holds a read at a past time (a cut) of asks that a person
// answered or resolved after it. It proves that no read at the cut shows a word of an answer or a
// resolution written after the cut, as the approved rule says a read at a cut "holds nothing made
// or edited after it, in its results and in their snippets": a search with as_of, by keywords and
// by meaning, finds no ask by such a word and shows none in a result or a snippet, and each ask
// read route with as_of answers each ask as it stood at the cut, open, with no answer and no
// resolution, in a body that holds none of the words.
package api

import (
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

// askChangedAfterTheCut is one ask of TestAPastTimeReadHoldsNoAskAnswerOrResolutionWrittenAfterTheCut:
// the name its log lines give it, its id, the word its question alone holds, the word only the
// text written after the cut holds, and whether the ask's search text at the present holds that
// word. An ask's search text is its question, a space and ask_search_suffix of its options and
// its answer (migration 0019), so it holds an answer and no resolution.
type askChangedAfterTheCut struct {
	name, id, question, later string
	searchedNow               bool
}

// TestAPastTimeReadHoldsNoAskAnswerOrResolutionWrittenAfterTheCut: three asks are opened before
// the cut, each with a question word of its own, and the windows of each are embedded before the
// cut, so the meaning arm can find each of them. After the cut, ask A is answered with text, ask B
// with an option and text, and ask C is resolved with a reason, each text holding a word of its
// own. At the cut:
//
//   - a keyword search and a meaning search for each word written after the cut answer no result
//     that holds one of the three words, and the keyword search finds no hit of its ask;
//   - a keyword search and a meaning search for each question word find its ask, and no result
//     holds one of the three words;
//   - a meaning-only query finds ask C, whose text the resolution left alone, and neither A nor
//     B: their answers changed their text after the cut, so the meaning arm keeps no window of
//     theirs;
//   - every ask hit stands as it stood at the cut: open, with no answer and no resolution;
//   - each ask read route with as_of lists each ask open, with no answer, no answer list and no
//     resolution, and its whole body holds none of the three words. /api/v2 takes no as_of (it
//     stands at main's freeze), so no /api/v2 read is among them.
//
// The present is the control: a keyword search finds A and B by their words written after the
// cut, and the read of each ask and the issue's ask list hold all three words. C's reason is in no
// search text at the present (askChangedAfterTheCut.searchedNow), which the test logs.
func TestAPastTimeReadHoldsNoAskAnswerOrResolutionWrittenAfterTheCut(t *testing.T) {
	t.Parallel()
	const project = "ASAN"
	w := newSearchAtCutWorld(t, project, "Fit out the survey ship", "The instrument list.")
	asks := []askChangedAfterTheCut{
		{name: "A (answered by text)", question: "astrolabe", later: "theodolite", searchedNow: true,
			id: createSearchAsk(t, w.handler, w.issue, "Which astrolabe do we restore?", "Bronze", "Iron")},
		{name: "B (answered by an option and text)", question: "chronometer", later: "oilcloth", searchedNow: true,
			id: createSearchAsk(t, w.handler, w.issue, "Which chronometer goes aboard?", "Harrison", "Arnold")},
		{name: "C (resolved)", question: "planisphere", later: "hygrometer",
			id: createSearchAsk(t, w.handler, w.issue, "Do we reprint the planisphere?", "Reprint", "Keep")},
	}
	var later, all []string
	for index, ask := range asks {
		later = append(later, ask.later)
		all = append(all, ask.id)
		embedWindowsAs(t, w.database, w.embedder, "ask_part", "ask/"+ask.id, angledVector(0.9-0.02*float64(index), index+2))
		w.embedder.vectors[ask.question] = queryVector()
		w.embedder.vectors[ask.later] = queryVector()
	}
	processAllPending(t, w.database, w.embedder)
	before := searchAnswer{SearchResponse: w.searchNow(t, meaning(searchAtCutQuery))}
	if before.Degraded != "" {
		t.Fatalf("the meaning search before the cut is degraded (%s): its meaning arms did not run", before.Degraded)
	}
	for _, ask := range asks {
		if before.hit("ask", ask.id) == nil {
			t.Fatalf("before the cut the meaning search misses ask %s, whose windows were embedded: %+v", ask.name, before.Results)
		}
	}
	cut := w.cut(t)
	awaitDatabasePast(t, w.database, cut.Time())

	answerSearchAsk(t, w.handler, asks[0].id, map[string]any{"text": "Restore it after the theodolite."})
	chosen := answerSearchAsk(t, w.handler, asks[1].id, map[string]any{"selected": []string{"Harrison"}, "text": "Harrison, packed in oilcloth."})
	if !slices.Equal(chosen.Selected, []string{"Harrison"}) || chosen.Text == nil || !strings.Contains(*chosen.Text, asks[1].later) {
		t.Fatalf("ask B's answer is %+v, want the option Harrison and the text that holds %s", chosen, asks[1].later)
	}
	asOfWrite(t, w.handler, http.MethodPost, "/api/v1/asks/"+asks[2].id+"/resolve",
		map[string]any{"kind": "resolved", "reason": "Settled by the hygrometer survey."}, "alice")
	w.settle(t)
	drainSearchItems(t, w.database)

	// The present holds each word, so its absence at the cut is the cut's.
	for _, ask := range asks {
		found := searchAnswer{SearchResponse: w.searchNow(t, keywords(ask.later))}.hit("ask", ask.id) != nil
		t.Logf("the present keyword search for %q finds ask %s: %t", ask.later, ask.name, found)
		if ask.searchedNow && !found {
			t.Errorf("the present keyword search for %q misses ask %s, whose answer holds it now", ask.later, ask.name)
		}
	}
	type presentRead struct {
		target string
		words  []string
	}
	presentReads := []presentRead{{"/api/v1/issues/" + w.issue + "/asks?state=all", later}}
	for _, ask := range asks {
		presentReads = append(presentReads, presentRead{"/api/v1/asks/" + ask.id, []string{ask.later}})
	}
	for _, read := range presentReads {
		response := dispatchRequest(t, w.handler, http.MethodGet, read.target, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s at the present: status=%d body=%s", read.target, response.Code, response.Body.String())
		}
		body := strings.ToLower(response.Body.String())
		for _, word := range read.words {
			if !strings.Contains(body, word) {
				t.Errorf("GET %s at the present holds no %q, which the write after the cut gave it", read.target, word)
			}
		}
	}
	// The present reads read no table of a search at a past time, so they run before the fill's wait
	// for its reach.
	w.fill(t, cut)

	// atTheCut is the search of query at the cut, failing t when a search by meaning ran no meaning
	// arm, when a result holds a word written after the cut, or when an ask hit does not stand as
	// it stood at the cut.
	atTheCut := func(t *testing.T, query url.Values, byMeaning bool, why string) searchAnswer {
		t.Helper()
		at := w.searchAt(t, query, cut)
		if byMeaning && at.Degraded != "" {
			t.Fatalf("%s is degraded (%s): its meaning arms did not run", why, at.Degraded)
		}
		requireResultsHoldNoWordAnywhere(t, at, later, why)
		requireAskHitsAtTheCut(t, at, why)
		t.Logf("%s answers %s", why, searchHitNames(at, asks))
		return at
	}
	for _, ask := range asks {
		t.Run("search for ask "+ask.name, func(t *testing.T) {
			for _, arm := range []struct {
				name      string
				query     func(string) url.Values
				byMeaning bool
			}{{"keyword", keywords, false}, {"meaning", meaning, true}} {
				why := "the " + arm.name + " search at the cut for " + ask.later
				at := atTheCut(t, arm.query(ask.later), arm.byMeaning, why)
				if !arm.byMeaning && at.hit("ask", ask.id) != nil {
					t.Errorf("%s, which only text written after the cut holds, finds ask %s", why, ask.name)
				}

				why = "the " + arm.name + " search at the cut for " + ask.question
				if at := atTheCut(t, arm.query(ask.question), arm.byMeaning, why); at.hit("ask", ask.id) == nil {
					t.Errorf("%s misses ask %s, whose question held it at the cut: %+v", why, ask.name, at.Results)
				}
			}
		})
	}
	t.Run("meaning-only search", func(t *testing.T) {
		why := "the meaning search at the cut for " + searchAtCutQuery
		at := atTheCut(t, meaning(searchAtCutQuery), true, why)
		if at.hit("ask", asks[2].id) == nil {
			t.Errorf("%s misses ask %s, whose text the resolution left alone and whose windows were embedded before the cut: %+v",
				why, asks[2].name, at.Results)
		}
		for _, ask := range asks[:2] {
			if at.hit("ask", ask.id) != nil {
				t.Errorf("%s finds ask %s, whose answer changed its text after the cut: the meaning arm kept its window", why, ask.name)
			}
		}
	})

	// The ask read routes at the cut.
	type routeRead struct {
		target string
		lists  []string
	}
	var reads []routeRead
	for _, ask := range asks {
		reads = append(reads, routeRead{target: "/api/v1/asks/" + ask.id, lists: []string{ask.id}})
	}
	reads = append(reads,
		routeRead{target: "/api/v1/issues/" + w.issue, lists: all},
		routeRead{target: "/api/v1/issues/" + w.issue + "/asks?state=all", lists: all},
		routeRead{target: "/api/v1/issues/" + w.issue + "/asks?state=all&thread=1", lists: all},
		routeRead{target: "/api/v1/asks/open?project=" + project, lists: all},
		routeRead{target: "/api/v1/inbox", lists: all},
	)
	for _, read := range reads {
		t.Run(read.target, func(t *testing.T) {
			target := withAsOf(t, read.target, cut)
			response := dispatchRequest(t, w.handler, http.MethodGet, target, nil, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
			}
			if named := response.Header().Get(contracts.DispatchAsOfHeader); named != cut.String() {
				t.Fatalf("GET %s: %s is %q, want the cut %s: the route answers the present", target, contracts.DispatchAsOfHeader, named, cut)
			}
			doc := decodeAsOfAnswer(t, target, response)
			objects := askObjects(doc)
			for _, id := range read.lists {
				if len(objects[id]) == 0 {
					t.Errorf("GET %s lists no ask %s, which was open at the cut: %s", target, id, abbreviateValue(doc))
				}
			}
			held := 0
			for _, ask := range asks {
				held += len(objects[ask.id])
				for _, object := range objects[ask.id] {
					if state, stated := object.object["state"]; stated && state != "open" {
						t.Errorf("GET %s: ask %s at %s is %v, want open, its state at the cut", target, ask.name, orRoot(object.path), state)
					}
					if answer := object.object["answer"]; answer != nil {
						t.Errorf("GET %s: ask %s at %s carries the answer %s, given after the cut", target, ask.name, orRoot(object.path), abbreviateValue(answer))
					}
					if resolution := object.object["resolution"]; resolution != nil {
						t.Errorf("GET %s: ask %s at %s carries the resolution %s, written after the cut", target, ask.name, orRoot(object.path), abbreviateValue(resolution))
					}
				}
			}
			if lists := nonEmptyAnswerLists(doc); len(lists) > 0 {
				t.Errorf("GET %s lists answers at %v, and no ask was answered at the cut", target, lists)
			}
			body := strings.ToLower(response.Body.String())
			for _, word := range later {
				if strings.Contains(body, word) {
					t.Errorf("GET %s holds %q, written after the cut, at %v", target, word, stringsHolding(doc, word))
				}
			}
			t.Logf("GET %s holds %d ask objects of the three", target, held)
		})
	}
}

// requireAskHitsAtTheCut fails t unless each ask hit of answer stands as every ask of the test
// stood at the cut: open, with no answer and no resolution.
func requireAskHitsAtTheCut(t *testing.T, answer searchAnswer, why string) {
	t.Helper()
	for _, hit := range answer.Results {
		if hit.Kind != "ask" {
			continue
		}
		if hit.Ask == nil {
			t.Errorf("%s: the ask hit %s carries no ask object", why, hit.ID)
			continue
		}
		if hit.Ask.State != "open" {
			t.Errorf("%s: the ask hit %s is %q, want open, its state at the cut", why, hit.ID, hit.Ask.State)
		}
		if hit.Ask.Answer != nil {
			t.Errorf("%s: the ask hit %s carries the answer %s, given after the cut", why, hit.ID, abbreviateValue(hit.Ask.Answer))
		}
		if hit.Ask.Resolution != nil {
			t.Errorf("%s: the ask hit %s carries the resolution %s, written after the cut", why, hit.ID, abbreviateValue(hit.Ask.Resolution))
		}
	}
}

// requireResultsHoldNoWordAnywhere fails t when any result of answer holds one of words anywhere
// in its JSON, in any case: its snippet, its owner, its ask object or any other member. The
// answer's query echoes the words searched for, so it reads the results alone.
func requireResultsHoldNoWordAnywhere(t *testing.T, answer searchAnswer, words []string, why string) {
	t.Helper()
	results, _ := answer.raw["results"].([]any)
	for index, result := range results {
		encoded, err := json.Marshal(result)
		if err != nil {
			t.Fatalf("%s: encode result %d: %v", why, index, err)
		}
		lowered := strings.ToLower(string(encoded))
		for _, word := range words {
			if strings.Contains(lowered, word) {
				t.Errorf("%s: result %d holds %q, written after the cut, at %v: %s", why, index, word, stringsHolding(result, word), abbreviateValue(result))
			}
		}
	}
}

// nonEmptyAnswerLists names the path of each answers list of doc that holds an answer: an ask's
// thread lists the answers its ask.answered events recorded (askThread.Answers).
func nonEmptyAnswerLists(doc any) []string {
	var lists []string
	walkOpenAPI(doc, "", func(path string, object map[string]any) {
		if list, _ := object["answers"].([]any); len(list) > 0 {
			lists = append(lists, path+"/answers")
		}
	})
	return lists
}

// searchHitNames is each hit of answer as a log line names it: an ask of asks by its name, any
// other hit by its kind and id.
func searchHitNames(answer searchAnswer, asks []askChangedAfterTheCut) []string {
	names := []string{}
	for _, hit := range answer.Results {
		name := hit.Kind + " " + hit.ID
		for _, ask := range asks {
			if hit.Kind == "ask" && hit.ID == ask.id {
				name = "ask " + ask.name
			}
		}
		names = append(names, name)
	}
	return names
}
