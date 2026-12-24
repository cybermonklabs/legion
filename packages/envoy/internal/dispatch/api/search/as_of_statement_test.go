package search_test

import (
	"testing"

	searchroutes "github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/sqltest"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// TestASearchAtACutReadsNoMoreThanMainWhenNearestItemsFail holds each meaning arm of a search of
// one project at a past time, on newCutReadsCorpus's fixture without its tie group, to main's,
// the frozen oracle (cutMainMeaningQuery) of the same scope with the same arguments, at the same
// cut: its walk by rules 1 to 4 of the walk's acceptance (cutWalksHold), and its reads by rule 6,
// no more blocks under the head's statement than under main's (cutReadsHold). It reads both
// statements in the same database, in the same run and under the same scan settings
// (cutReadsArmBlocks). Counting whole arms includes both the ordered walk and the tests of windows
// that fail before the LIMIT. It runs the cases of cutReadsEachCase: no item, one in twenty and one
// in two changed after the cut, each for every reader and for a reader who may see few. With
// nothing changed and every reader, it plants the two controls of rule 6 that read every arm
// (cutControlReadsMainAsHead, with its own control of a read of one block planted in each arm,
// cutControlReadsPlantedRead; cutControlReadsExtraScan), and in each case the control that makes
// the issue arm's check twice (cutControlReadsDoubledCheck).
// If this test fails because it is brittle, delete it.
func TestASearchAtACutReadsNoMoreThanMainWhenNearestItemsFail(t *testing.T) {
	t.Parallel()
	built := sqltest.NewCutReadsCorpus(t, sqltest.CutReadsCounts, false)
	database, cut := built.Database, built.Cut
	args := searchroutes.SearchMeaningQueryArguments(asof.WithCut(t.Context(), cut), searchroutes.SearchParameters{Text: sqltest.SearchAtCutQuery, Project: built.Project, Limit: searchroutes.SearchDefaultLimit,
		Who: model.Actor{Kind: "user", ID: "alice"}, Viewer: sqltest.EveryProjectViewer}, sqltest.QueryVector(), (&sqltest.FakeEmbedder{}).Identity())
	liveSQL, err := asof.Bind(searchroutes.SearchAsOfMeaningScopedQuery(store.TextVersions{Cut: cut.Time()}, true, 0), cut)
	if err != nil {
		t.Fatal(err)
	}
	mainSQL, err := asof.Bind(sqltest.CutMainMeaningQuery(store.TextVersions{Cut: cut.Time()}, true, searchroutes.MeaningOneProject), cut)
	if err != nil {
		t.Fatal(err)
	}
	live, main := explaintest.Statement{SQL: liveSQL, Args: args}, explaintest.Statement{SQL: mainSQL, Args: args}
	raw := sqltest.CutWalkRawCounts(t, database, cut, live)
	sqltest.CutReadsEachCase(t, database, func(t *testing.T, c sqltest.CutReadsCase) {
		label := c.Label()
		kinds := sqltest.SearchKindsAsked(searchroutes.SearchMeaningUnindexedKinds)
		sqltest.CutWalksHold(t, database, raw, main, sqltest.CutWalkSides(t, database, live, kinds), sqltest.CutWalkSides(t, database, main, kinds), label)
		headReads, mainReads := sqltest.CutReadsHold(t, database, live, main, label)
		if c.Every == 0 && !c.Few {
			sqltest.CutControlReadsMainAsHead(t, database, main, mainReads, label)
			sqltest.CutControlReadsExtraScan(t, database, live, mainReads, label)
		}
		sqltest.CutControlReadsDoubledCheck(t, database, live, headReads, label)
	})
}
