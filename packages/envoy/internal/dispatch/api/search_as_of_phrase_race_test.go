package api

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/searchcorpus"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestAPhraseSearchAtACutReadsItsKeywordLegsWithinTheBoundOfThePresent runs in the plain build,
// in api_phrase_bound_test, on a corpus a Bazel action wrote, so the race detector sees neither the
// corpus's writes nor the paths the case runs. This copy runs them in api_test's race build: the
// same writes (searchcorpus.WritePhrase), texts and searches, with fewer of each. It leaves out the
// EXPLAIN of the keyword legs and their bound, which run SQL alone through the test's own pool and
// need the full corpus. Its texts still pass the bound on the text one batch of the keyword
// table's fill reads (phraseFillBatchBytes), so the fill goes on past that bound under the race
// detector, as the full corpus's fill does.
var phraseRaceSizes = searchcorpus.PhraseSizes{Chaff: 8, Filler: 20, EditsAfter: 8}

// phraseFillBatchBytes is the most text one batch of the keyword table's fill reads: batchBytes in
// packages/envoy/internal/dispatch/textversions/fill.go.
const phraseFillBatchBytes = 2 << 20

func TestThePhraseBoundCasesWritesAndSearchesAtACutRunInTheRaceBuild(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	corpus, err := searchcorpus.WritePhrase(t.Context(), database, phraseServer(t), searchcorpus.WaitClock{}, phraseRaceSizes)
	if err != nil {
		t.Fatal(err)
	}
	if corpus.TextBytes <= phraseFillBatchBytes {
		t.Fatalf("the race copy wrote %d bytes of text; the keyword fill reads at most %d in one batch, and the copy must pass that bound", corpus.TextBytes, phraseFillBatchBytes)
	}
	cut, err := corpus.CutAt()
	if err != nil {
		t.Fatal(err)
	}
	t.Log(corpus.Census)
	statements := &statementCounter{}
	w := searchAtCutWorldOn(t, testServerOptions{tracer: statements, store: database}, corpus.Issue, corpus.Spec)

	phrase := `"` + strings.Join(searchcorpus.PhraseWords[:], " ") + `"`
	target := "/api/v1/search/results?" + keywords(phrase).Encode()
	atTheCut, err := asof.Bind(searchAsOfQuery(store.TextVersions{Cut: cut.Time()}, true, searchKinds(0)), cut)
	if err != nil {
		t.Fatalf("bind searchAsOfQuery to the cut: %v", err)
	}
	phraseKeywordStatement(t, statements, w.handler, target, "", searchKinds(0).statements().keyword, corpus.Needles)
	phraseKeywordStatement(t, statements, w.handler, withAsOf(t, target, cut), cut.String(), atTheCut, corpus.Needles)
}
