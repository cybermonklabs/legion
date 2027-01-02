//go:build testhooks

package search_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestASearchReadsHowItsProjectsAreReachedWhileItsQueryIsEmbedded holds the embedding of a search's
// query until the search has read, on its own connection, how each project is reached. Until the
// vector is there no helper opens a connection. Once it is, a helper takes its share of the items,
// for which conn 0 waits at its first one, and the search answers what conn 0 alone answers. Where
// the vector never comes, no helper opens one at all and the words answer. Where the read fails, the
// words still answer, and the answer is marked. The comment holds the word searched for; only the
// arms find the document.
func TestASearchReadsHowItsProjectsAreReachedWhileItsQueryIsEmbedded(t *testing.T) {
	t.Parallel()
	const words = "varnish"
	trace := &apitest.StatementTrace{}
	w := newArmsWorld(t, "PEAR", testserver.TestServerOptions{Tracer: trace})
	target := armsTarget("/api/v1/search/results", url.Values{"q": {words}, "project": {"PEAR"}})
	embedder := newGatedQueryEmbedder(words, nil)
	close(embedder.gate)
	api.ServerDepsForTest(w.served).Embedder = embedder
	hits := func(t *testing.T, response *httptest.ResponseRecorder) ([]string, string) {
		t.Helper()
		answer := apitest.DecodeBody[displaymodel.SearchResponse](t, apitest.WantStatus(t, "the search", response, http.StatusOK))
		var ids []string
		for _, hit := range answer.Results {
			ids = append(ids, hit.ID)
		}
		return ids, answer.Degraded
	}
	search := func() *httptest.ResponseRecorder {
		return apitest.ServeSearch(w.handler, apitest.SearchAs(target, "alice", ""))
	}
	w.served.Hooks.MeaningArmsInline = true
	reference, _ := hits(t, search())
	api.ServerDetachedForTest(w.served).Wait()
	w.served.Hooks.MeaningArmsInline = false
	if !slices.Contains(reference, w.comment) || !slices.Contains(reference, w.document) {
		t.Fatalf("control: conn 0 alone finds %q, want the comment %s and the document %s among them", reference, w.comment, w.document)
	}
	for _, row := range []struct {
		name            string
		embeds, fails   bool
		degraded, cause string
	}{
		{name: "the vector comes", embeds: true},
		{name: "the vector never comes", degraded: contracts.SearchDegradedEmbedderUnavailable},
		{name: "the read fails", embeds: true, fails: true, degraded: contracts.SearchDegradedMeaningPartial, cause: searchkit.SearchCauseReachFailed},
	} {
		t.Run(row.name, func(t *testing.T) {
			if row.fails {
				apitest.SeedExec(t, w.database, "take away the function that names a partition",
					`alter function public.meaning_vectors_partition_name(text) rename to meaning_vectors_partition_name_away`)
			}
			budget := api.ServerEmbedBudgetForTest(w.served)
			if before := *budget; !row.embeds {
				*budget = 100 * time.Millisecond
				defer func() { *budget = before }()
			}
			var opened atomic.Int64
			helped := make(chan struct{})
			helps := sync.OnceFunc(func() { close(helped) })
			w.served.Hooks.BeforeMeaningArmsOpen = func(snapshot, settings string) (string, string) {
				opened.Add(1)
				return snapshot, settings
			}
			w.served.Hooks.BeforeMeaningItem = func(_ context.Context, seen core.MeaningItemSeen) []string {
				if seen.Conn != 0 {
					helps()
					return nil
				}
				testwait.Received(t, helped)
				return nil
			}
			w.warmPool(t)
			embedder.gate = make(chan struct{})
			mark := len(trace.Recorded())
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() { answered <- search() }()
			testwait.Until(t, "the search to read how its projects are reached while its query is embedded", func() (int, bool) {
				sent := trace.Recorded()[mark:]
				return len(sent), slices.ContainsFunc(sent, func(event apitest.StatementTraceEvent) bool {
					return event.Ended && strings.Contains(event.Sql, "as k(key, kind, bound)")
				})
			})
			if early := opened.Load(); early != 0 {
				t.Errorf("%d helpers opened a connection before the vector was there, want none", early)
			}
			if row.embeds {
				close(embedder.gate)
			}
			response := testwait.Receive(t, "the search to answer", answered)
			api.ServerDetachedForTest(w.served).Wait()
			w.served.Hooks.BeforeMeaningArmsOpen, w.served.Hooks.BeforeMeaningItem = nil, nil
			if row.degraded == "" {
				select {
				case <-helped:
				default:
					t.Errorf("no helper took an item once the vector was there, want one beside conn 0")
				}
			}
			found, degraded := hits(t, response)
			if degraded != row.degraded || !slices.Contains(found, w.comment) {
				t.Errorf("the search finds %q, marked %q, want the comment %s among them, marked %q", found, degraded, w.comment, row.degraded)
			}
			if row.degraded == "" && !slices.Equal(found, reference) {
				t.Errorf("the search finds %q, want what conn 0 alone finds, %q", found, reference)
			}
			if late := opened.Load(); !row.embeds && late != 0 {
				t.Errorf("%d helpers opened a connection for a search without a vector, want none", late)
			}
			if row.cause != "" {
				record := oneSearchRecord(t, w.database, "id = $1::uuid", apitest.SearchIDOf(t, "the search", response))
				if cause := core.DerefForTest(record.DegradedCause); cause != row.cause {
					t.Errorf("the search's record gives the cause %q, want %q", cause, row.cause)
				}
			}
		})
	}
}
