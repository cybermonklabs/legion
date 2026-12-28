package api

import (
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// TestAPhraseSearchAtACutReadsItsKeywordLegsWithinTheBoundOfThePresent runs in the plain build,
// in api_phrase_bound_test, so the race detector does not see the paths it runs. This copy runs
// them in api_test's race build: the same writes, texts and searches, with fewer of each. It
// leaves out the EXPLAIN of the keyword legs and their bound, which run SQL alone through the
// test's own pool and need the full corpus.
const (
	phraseRaceChaff      = 4
	phraseRaceEditsAfter = 1
	phraseRaceFiller     = 20
)

func TestThePhraseBoundCasesWritesAndSearchesAtACutRunInTheRaceBuild(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	statements := &statementCounter{}
	w := newSearchAtCutWorldWith(t, testServerOptions{tracer: statements}, "PHRASER", "Survey the canal locks", "The lock keeper's log.")
	random := rand.New(rand.NewPCG(phraseBoundSeed, 1))
	for range phraseRaceFiller {
		w.comment(t, phraseBoundText(random, phraseBoundFillerChars, phraseBoundNone))
	}
	posts := make([]string, 0, phraseRaceChaff+phraseBoundNeedles)
	holds := map[string]phraseBoundHolds{}
	needles := map[string]bool{}
	for index := range phraseRaceChaff + phraseBoundNeedles {
		holding := phraseBoundApart
		if index >= phraseRaceChaff {
			holding = phraseBoundTogether
		}
		id := w.comment(t, phraseBoundText(random, phraseBoundChars, holding))
		if index%phraseBoundReplacedEvery == 0 {
			w.edit(t, "/api/v1/comments/"+id, phraseBoundText(random, phraseBoundChars, holding))
		}
		posts, holds[id], needles[id] = append(posts, id), holding, holding == phraseBoundTogether
	}
	cut := w.cut(t)
	awaitDatabasePast(t, w.database, cut.Time())
	for range phraseRaceEditsAfter {
		for _, id := range posts {
			w.edit(t, "/api/v1/comments/"+id, phraseBoundText(random, phraseBoundChars, holds[id]))
		}
	}
	w.fill(t, cut)
	if err := testdb.ExecSetupMaintenance(ctx, w.database.Pool, "vacuum analyze"); err != nil {
		t.Fatalf("vacuum the database: %v", err)
	}
	settleKeywordTable(t, w.database)
	phraseBoundCorpus(t, w.database, cut)

	phrase := `"` + strings.Join(phraseBoundWords[:], " ") + `"`
	target := "/api/v1/search/results?" + keywords(phrase).Encode()
	atTheCut, err := asof.Bind(searchAsOfQuery(store.TextVersions{Cut: cut.Time()}, true, searchKinds(0)), cut)
	if err != nil {
		t.Fatalf("bind searchAsOfQuery to the cut: %v", err)
	}
	phraseKeywordStatement(t, statements, w.handler, target, "", searchKinds(0).statements().keyword, needles)
	phraseKeywordStatement(t, statements, w.handler, withAsOf(t, target, cut), cut.String(), atTheCut, needles)
}
