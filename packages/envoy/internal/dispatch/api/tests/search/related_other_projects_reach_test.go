//go:build testhooks

package search_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

func TestCrossProjectMeaningWalkKeepsExactSortReach(t *testing.T) {
	t.Parallel()
	fixture := newSearchResultsFixture(t)
	ctx := context.Background()
	if apitest.RetiredGraphStands(t, fixture.database) {
		t.Fatal("embeddings_cosine stands on the fixture; want it retired, so the walk uses its kind's own index")
	}
	if _, err := fixture.database.Pool.Exec(ctx,
		`update asks set kind = 'question', state = 'answered', answer = '{"text":"A settled answer."}'`); err != nil {
		t.Fatal(err)
	}
	walkSettings := append(core.SearchScanSettingsForTest((*core.SearchMeaningScanForTest), core.SearchStatementBoundForTest), searchPlanSettings...)
	walkSettings = append(walkSettings, "set local jit = off", searchGenericPlanSetting)
	exactSettings := append(core.SearchScanSettingsForTest((*core.SearchMeaningScanForTest), core.SearchStatementBoundForTest), "set local statement_timeout = 0",
		"set local enable_indexscan = off", "set local enable_bitmapscan = off", "set local jit = off")
	arguments := core.RelatedOtherProjectsArgumentsForTest(fixture.embedder.Vectors["quokka"], "OTHER", fixture.embedder.Identity(), apitest.EveryProjectViewer)
	var raw []byte
	apitest.RunSearchStatement(t, ctx, fixture.database, "explain (analyze, verbose, format json) "+core.RelatedOtherProjectsSQLForTest, arguments, walkSettings,
		func(row pgx.CollectableRow) error { return row.Scan(&raw) })
	nodes := explaintest.Nodes(t, explaintest.OnePlan(t, raw))
	countMeaningDistanceReads(t, nodes)
	walked := false
	for _, node := range nodes {
		if node.Index == "embeddings_cosine_ask_part" && node.Loops > 0 {
			walked = true
		}
	}
	if !walked {
		t.Fatalf("candidate read never executed embeddings_cosine_ask_part:\n%s", raw)
	}

	countAsks := func(settings []string) int {
		n := 0
		apitest.RunSearchStatement(t, ctx, fixture.database, core.RelatedOtherProjectsSQLForTest, arguments, settings,
			func(row pgx.CollectableRow) error { n++; return nil })
		return n
	}
	want, got := countAsks(exactSettings), countAsks(walkSettings)
	if want != contracts.SearchKindDepth || got != want {
		t.Errorf("cross-project leg reaches %d asks, want exact sort's %d (depth %d)", got, want, contracts.SearchKindDepth)
	}
	t.Logf("cross-project asks: %d/%d", got, want)
}
