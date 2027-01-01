//go:build testhooks

package search_test

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/searchcorpus"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestAPhraseSearchAtACutReadsItsKeywordLegsWithinTheBoundOfThePresent runs in phrase_bound_test,
// in the race build, on a corpus a Bazel action wrote (//bazel/postgres:search_corpus_snapshot), so
// the race detector sees the paths the case runs but not the corpus's writes. This copy runs the
// writes in search_test's race build: the same writes (searchcorpus.WritePhrase), texts and
// searches, with fewer of each. It leaves out the EXPLAIN of the keyword legs and their bound, which
// the case runs in the race build on the full corpus.
var phraseRaceSizes = searchcorpus.PhraseSizes{Chaff: 4, Filler: 20, EditsAfter: 1}

func TestThePhraseBoundCasesWritesAndSearchesAtACutRunInTheRaceBuild(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	corpus, err := searchcorpus.WritePhrase(t.Context(), database, phraseServer(t), searchcorpus.WaitClock{}, phraseRaceSizes)
	if err != nil {
		t.Fatal(err)
	}
	cut, err := corpus.CutAt()
	if err != nil {
		t.Fatal(err)
	}
	t.Log(corpus.Census)
	statements := &apitest.StatementCounter{}
	w := searchAtCutWorldOn(t, testserver.TestServerOptions{Tracer: statements, Store: database}, corpus.Issue, corpus.Spec)

	phrase := `"` + strings.Join(searchcorpus.PhraseWords[:], " ") + `"`
	target := "/api/v1/search/results?" + apitest.Keywords(phrase).Encode()
	atTheCut, err := asof.Bind(searchkit.SearchAsOfQueryForTest(store.TextVersions{Cut: cut.Time()}, true, searchkit.SearchKindsForTest(0)), cut)
	if err != nil {
		t.Fatalf("bind searchAsOfQuery to the cut: %v", err)
	}
	phraseKeywordStatement(t, statements, w.handler, target, "", searchkit.SearchStatementsKeywordForTest(searchkit.SearchKindsStatementsForTest(searchkit.SearchKindsForTest(0))), corpus.Needles)
	phraseKeywordStatement(t, statements, w.handler, testserver.WithAsOf(t, target, cut), cut.String(), atTheCut, corpus.Needles)
}
