package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// slotProbingEmbedder is relatedWordsEmbedder that notes, of each query it embeds, whether a
// meaning slot of served was held while it ran: an embedding called under no slot is meaning work
// the process's bound (meaningSlots) does not count.
type slotProbingEmbedder struct {
	*relatedWordsEmbedder
	served atomic.Pointer[server]

	mu      sync.Mutex
	queries []slotProbe
}

// slotProbe is one query an embedder embedded, and whether a meaning slot was held meanwhile.
type slotProbe struct {
	text string
	held bool
}

func (e *slotProbingEmbedder) Embed(ctx context.Context, texts []string, input embed.InputType) ([][]float32, error) {
	if input == embed.InputQuery {
		held := false
		if served := e.served.Load(); served != nil {
			slots := served.meaningSearchSlots().shared
			if held = !slots.TryAcquire(meaningSearchLimit); !held {
				slots.Release(meaningSearchLimit)
			}
		}
		e.mu.Lock()
		for _, text := range texts {
			e.queries = append(e.queries, slotProbe{text: text, held: held})
		}
		e.mu.Unlock()
	}
	return e.relatedWordsEmbedder.Embed(ctx, texts, input)
}

// probesOf is each embedding of the query text since the last call, which drops every probe kept.
func (e *slotProbingEmbedder) probesOf(text string) []slotProbe {
	e.mu.Lock()
	defer e.mu.Unlock()
	probes := slices.DeleteFunc(e.queries, func(probe slotProbe) bool { return probe.text != text })
	e.queries = nil
	return probes
}

// TestACommentSearchRunsTheMovedPostsArm holds the slot rule of a search whose kinds hold comments
// (hasMeaningArm, wordsAloneAtACut), since such a search runs the moved posts' arm
// (searchMovedCommentArm, searchAsOfMovedCommentArm): a search of comments alone, of comments and
// documents, and of messages, which this build reads as comments, at the present and at a cut,
// takes a meaning slot, calls the embedder under it and finds by meaning a moved post, written as
// the base writes one, that shares no word with the query. A search of documents alone at a cut,
// every slot held, answers its document's words at once, unmarked, with no wait for a slot and no
// embedding call. With no embedder, a search of comments alone at a cut is answered by its words,
// marked embedder_unavailable. At the present with every slot held, a search of comments alone
// waits in line for a slot (busySlotWait), then answers by its words, marked as a busy search is,
// rather than taking the route of a set with no meaning arm, which answers by words at once.
//
// Negative controls, each shown once: hasMeaningArm leaving comments out, and the search of
// comments alone at a cut is answered by its words and misses the moved post, and at the present
// with every slot held it answers by its words with no wait.
func TestACommentSearchRunsTheMovedPostsArm(t *testing.T) {
	t.Parallel()
	const project, query = "MOVS", "bobcat"
	embedder := &slotProbingEmbedder{relatedWordsEmbedder: &relatedWordsEmbedder{}}
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{embedder: embedder, slotWait: busySlotWait})
	embedder.served.Store(served)
	database.TextVersionsReachMargin = asOfReachMargin
	issue := createInteractionIssue(t, handler, project, "Survey gear", "Notes of the survey.").Key
	const movedBody = "The lynx crossed the survey line at dawn."
	moved := baseIssueMessage(t, database, issue, "alice", movedBody)
	embedMovedPostAs(t, database, moved, embedder.Identity(), project, relatedWordsVector(movedBody))
	comment := decodeBody[model.Comment](t, asOfWrite(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
		map[string]any{"body": "A bobcat was seen near the camp."}, "alice")).ID
	document := asOfUpload(t, handler, "/api/v1/issues/"+issue, "survey.md", "# Notes\n\nA bobcat was seen near the camp.\n").ID
	awaitBackgroundWrites(t, served)
	safeHorizon(t, served)
	cut := databaseCut(t, database)
	fillTextVersionsPast(t, database, cut)
	embedder.probesOf(query)

	search := func(on http.Handler, kinds []string, at *asof.Cut) (string, *httptest.ResponseRecorder) {
		t.Helper()
		target := "/api/v1/search/results?" + url.Values{"q": {query}, "project": {project}, "kind": kinds, "limit": {"50"}}.Encode()
		if at != nil {
			target = withAsOf(t, target, *at)
		}
		return target, serveSearch(on, searchAs(target, "alice", ""))
	}
	answerOf := func(target string, response *httptest.ResponseRecorder) displaymodel.SearchResponse {
		t.Helper()
		if response.Code != http.StatusOK {
			t.Fatalf("%s answered %d %s, want 200", target, response.Code, response.Body.String())
		}
		return decodeBody[displaymodel.SearchResponse](t, response)
	}

	for _, kinds := range [][]string{{"comment"}, {"comment", "document"}, {"message"}} {
		for _, at := range []*asof.Cut{nil, &cut} {
			target, response := search(handler, kinds, at)
			answer := answerOf(target, response)
			if answer.Degraded != "" {
				t.Errorf("%s answered degraded %q, want its meaning statement's answer", target, answer.Degraded)
			}
			requireFoundByMeaning(t, target, answer, moved)
			if probes := embedder.probesOf(query); len(probes) != 1 || !probes[0].held {
				t.Errorf("%s embedded its query %v (held: whether a meaning slot was held), want once under a slot", target, probes)
			}
		}
	}

	release := holdEverySlot(t, served)
	target, response := search(handler, []string{"document"}, &cut)
	record := searchIDOf(t, target, response)
	answer := answerOf(target, response)
	release()
	if hit := found(answer, document); answer.Degraded != "" || hit == nil || hit.Kind != "document" {
		t.Errorf("%s, every meaning slot held, answered %+v degraded %q, want the document %s by its words and no mark", target, answer.Results, answer.Degraded, document)
	}
	if probes := embedder.probesOf(query); len(probes) != 0 {
		t.Errorf("%s embedded its query %v, want no embedding call", target, probes)
	}
	served.detached.Wait()
	if stored := oneSearchRecord(t, database, "id = $1::uuid", record); stored.Shape != searchShapeKeyword ||
		slices.Contains(searchStepNames(stored.Steps), searchStepMeaningSlot) {
		t.Errorf("%s, every meaning slot held, records the shape %q and the steps %v, want %q and no wait for a slot",
			target, stored.Shape, searchStepNames(stored.Steps), searchShapeKeyword)
	}

	bare, _, _, _ := newRegisteredTestServer(t, testServerOptions{store: database})
	target, response = search(bare, []string{"comment"}, &cut)
	if answer := answerOf(target, response); answer.Degraded != contracts.SearchDegradedEmbedderUnavailable || found(answer, comment) == nil {
		t.Errorf("%s on a server with no embedder answered %+v degraded %q, want the comment %s by its words, marked %q",
			target, answer.Results, answer.Degraded, comment, contracts.SearchDegradedEmbedderUnavailable)
	}

	release = holdEverySlot(t, served)
	target, response = search(handler, []string{"comment"}, nil)
	record = searchIDOf(t, target, response)
	release()
	requireKeywordBusyRecord(t, served, database, target+", every meaning slot held", record, searchOutcomeOK)
}
