//go:build testhooks

package search_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

type askChangedAfterTheCut struct {
	name, id, question, later string
	searchedNow               bool
}

// If this test fails because it is brittle, delete it.
func TestAPastTimeReadHoldsNoAskAnswerOrResolutionWrittenAfterTheCut(t *testing.T) {
	t.Parallel()
	const project = "ASAN"
	w := newSearchAtCutWorld(t, project, "Fit out the survey ship", "The instrument list.")
	asks := []askChangedAfterTheCut{
		{name: "A (answered by text)", question: "astrolabe", later: "theodolite", searchedNow: true,
			id: apitest.CreateSearchAsk(t, w.handler, w.issue, "Which astrolabe do we restore?", "Bronze", "Iron")},
		{name: "B (answered by an option and text)", question: "chronometer", later: "oilcloth", searchedNow: true,
			id: apitest.CreateSearchAsk(t, w.handler, w.issue, "Which chronometer goes aboard?", "Harrison", "Arnold")},
		{name: "C (resolved)", question: "planisphere", later: "hygrometer",
			id: apitest.CreateSearchAsk(t, w.handler, w.issue, "Do we reprint the planisphere?", "Reprint", "Keep")},
	}
	var later, all []string
	for index, ask := range asks {
		later = append(later, ask.later)
		all = append(all, ask.id)
		apitest.EmbedWindowsAs(t, w.database, w.embedder, "ask_part", "ask/"+ask.id, apitest.AngledVector(0.9-0.02*float64(index), index+2))
		w.embedder.Vectors[ask.question] = apitest.QueryVector()
		w.embedder.Vectors[ask.later] = apitest.QueryVector()
	}
	apitest.ProcessAllPending(t, w.database, w.embedder)
	before := searchAnswer{SearchResponse: w.searchNow(t, meaning(searchAtCutQuery))}
	if before.Degraded != "" {
		t.Fatalf("the meaning search before the cut is degraded (%s): its meaning arms did not run", before.Degraded)
	}
	for _, ask := range asks {
		if before.hit("ask", ask.id) == nil {
			t.Fatalf("before the cut the meaning search misses ask %s, whose windows were embedded: %+v", ask.name, before.Results)
		}
	}
	cut := w.Cut(t)
	apitest.AwaitDatabasePast(t, w.database, cut.Time())

	apitest.AnswerSearchAsk(t, w.handler, asks[0].id, map[string]any{"text": "Restore it after the theodolite."})
	chosen := apitest.AnswerSearchAsk(t, w.handler, asks[1].id, map[string]any{"selected": []string{"Harrison"}, "text": "Harrison, packed in oilcloth."})
	if !slices.Equal(chosen.Selected, []string{"Harrison"}) || chosen.Text == nil || !strings.Contains(*chosen.Text, asks[1].later) {
		t.Fatalf("ask B's answer is %+v, want the option Harrison and the text that holds %s", chosen, asks[1].later)
	}
	apitest.AsOfWrite(t, w.handler, http.MethodPost, "/api/v1/asks/"+asks[2].id+"/resolve",
		map[string]any{"kind": "resolved", "reason": "Settled by the hygrometer survey."}, "alice")
	w.Settle(t)

	for _, ask := range asks {
		found := searchAnswer{SearchResponse: w.searchNow(t, apitest.Keywords(ask.later))}.hit("ask", ask.id) != nil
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
		response := apitest.DispatchRequest(t, w.handler, http.MethodGet, read.target, nil, "alice")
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
	w.Fill(t, cut)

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
			}{{"keyword", apitest.Keywords, false}, {"meaning", meaning, true}} {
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

	type routeRead struct {
		name   string
		target string
		lists  []string
	}
	var reads []routeRead
	for _, ask := range asks {
		reads = append(reads, routeRead{name: "the ask's own read, " + ask.name, target: "/api/v1/asks/" + ask.id, lists: []string{ask.id}})
	}
	reads = append(reads,
		routeRead{name: "the issue's own read", target: "/api/v1/issues/" + w.issue, lists: all},
		routeRead{name: "the issue's asks", target: "/api/v1/issues/" + w.issue + "/asks?state=all", lists: all},
		routeRead{name: "the issue's asks with their threads", target: "/api/v1/issues/" + w.issue + "/asks?state=all&thread=1", lists: all},
		routeRead{name: "the project's open asks", target: "/api/v1/asks/open?project=" + project, lists: all},
		routeRead{name: "the inbox", target: "/api/v1/inbox", lists: all},
	)
	for _, read := range reads {
		t.Run(read.name, func(t *testing.T) {
			target := testserver.WithAsOf(t, read.target, cut)
			response := apitest.DispatchRequest(t, w.handler, http.MethodGet, target, nil, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
			}
			if named := response.Header().Get(contracts.DispatchAsOfHeader); named != cut.String() {
				t.Fatalf("GET %s: %s is %q, want the cut %s: the route answers the present", target, contracts.DispatchAsOfHeader, named, cut)
			}
			doc := apitest.DecodeAsOfAnswer(t, target, response)
			objects := apitest.AskObjects(doc)
			for _, id := range read.lists {
				if len(objects[id]) == 0 {
					t.Errorf("GET %s lists no ask %s, which was open at the cut: %s", target, id, apitest.AbbreviateValue(doc))
				}
			}
			held := 0
			for _, ask := range asks {
				held += len(objects[ask.id])
				for _, object := range objects[ask.id] {
					if state, stated := object.Object["state"]; stated && state != "open" {
						t.Errorf("GET %s: ask %s at %s is %v, want open, its state at the cut", target, ask.name, apitest.OrRoot(object.Path), state)
					}
					if answer := object.Object["answer"]; answer != nil {
						t.Errorf("GET %s: ask %s at %s carries the answer %s, given after the cut", target, ask.name, apitest.OrRoot(object.Path), apitest.AbbreviateValue(answer))
					}
					if resolution := object.Object["resolution"]; resolution != nil {
						t.Errorf("GET %s: ask %s at %s carries the resolution %s, written after the cut", target, ask.name, apitest.OrRoot(object.Path), apitest.AbbreviateValue(resolution))
					}
				}
			}
			if lists := nonEmptyAnswerLists(doc); len(lists) > 0 {
				t.Errorf("GET %s lists answers at %v, and no ask was answered at the cut", target, lists)
			}
			body := strings.ToLower(response.Body.String())
			for _, word := range later {
				if strings.Contains(body, word) {
					t.Errorf("GET %s holds %q, written after the cut, at %v", target, word, apitest.StringsHolding(doc, word))
				}
			}
			t.Logf("GET %s holds %d ask objects of the three", target, held)
		})
	}
}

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
			t.Errorf("%s: the ask hit %s carries the answer %s, given after the cut", why, hit.ID, apitest.AbbreviateValue(hit.Ask.Answer))
		}
		if hit.Ask.Resolution != nil {
			t.Errorf("%s: the ask hit %s carries the resolution %s, written after the cut", why, hit.ID, apitest.AbbreviateValue(hit.Ask.Resolution))
		}
	}
}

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
				t.Errorf("%s: result %d holds %q, written after the cut, at %v: %s", why, index, word, apitest.StringsHolding(result, word), apitest.AbbreviateValue(result))
			}
		}
	}
}

func nonEmptyAnswerLists(doc any) []string {
	var lists []string
	apitest.WalkOpenAPI(doc, "", func(path string, object map[string]any) {
		if list, _ := object["answers"].([]any); len(list) > 0 {
			lists = append(lists, path+"/answers")
		}
	})
	return lists
}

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
