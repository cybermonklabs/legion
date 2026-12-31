//go:build testhooks

package search_test

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// If this test fails because it is brittle, delete it.
func TestAFullPastTimeDocumentSearchKeepsMainsCandidateJoinReads(t *testing.T) {
	t.Parallel()
	const boundBlocks = 4 * contracts.SearchKindDepth
	// The cut reads keyword versions, so this fixture needs no present-only index drain.
	seedStarted := time.Now()
	fixture := testserver.SeedDocumentSearchFixture(t, "# Survey\n"+strings.Repeat("survey notes ", 600))
	database := fixture.Database
	cut := cutReadsCutNow(t, database)
	statements := &apitest.StatementCounter{}
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Store: database, Tracer: statements, Embedder: fixture.Embedder,
	})
	defer api.ServerDetachedForTest(served).Wait()

	t.Logf("SEARCH PROFILE past-document-seed wall=%s", time.Since(seedStarted))
	fenceStarted := time.Now()
	sampler := holdCutPlannerInputs(t, database)
	t.Logf("SEARCH PROFILE past-document-planner-locks wall=%s", time.Since(fenceStarted))
	bind := func(sql string) string {
		t.Helper()
		bound, err := asof.Bind(sql, cut)
		if err != nil {
			t.Fatal(err)
		}
		return bound
	}
	artifactReads := func(statement explaintest.Statement, scan []string, label string) (float64, float64) {
		t.Helper()
		started := time.Now()
		defer func() { t.Logf("SEARCH PROFILE past-document-explain %s wall=%s", label, time.Since(started)) }()
		plan, _ := explainSearchSamplesWithPlannerFence(t, database, statement, scan, "analyze, buffers, timing off", label, 1, 2, sampler.inputsHeld)
		tree := apitest.NewSearchPlanTree(t, plan)
		arms := map[int]struct{}{}
		for at, node := range tree.Nodes {
			if node.Relation != "document_search" {
				continue
			}
			for arm, input := at, at; tree.Nodes[arm].Parent >= 0 && tree.Nodes[arm].SubplanName == ""; arm, input = tree.Nodes[arm].Parent, arm {
				parent := tree.Nodes[tree.Nodes[arm].Parent].Type
				if parent == "Append" || parent == "Merge Append" {
					if tree.Nodes[arm].Type == "Subquery Scan" {
						arm = input
					}
					arms[arm] = struct{}{}
					break
				}
			}
		}
		var artifacts float64
		for arm := range arms {
			for _, at := range explaintest.Subtree(tree.Nodes, arm) {
				node := tree.Nodes[at]
				if node.Relation != "artifacts" {
					continue
				}
				own := node.SharedHitBlocks + node.SharedReadBlocks
				for _, child := range tree.Children[at] {
					node := tree.Nodes[child]
					if !strings.HasPrefix(node.SubplanName, "CTE ") {
						own -= node.SharedHitBlocks + node.SharedReadBlocks
					}
				}
				artifacts += own
			}
		}
		if artifacts == 0 {
			t.Fatalf("%s reads no document candidate artifacts, so the comparison is empty", label)
		}
		return artifacts, tree.Nodes[0].SharedHitBlocks + tree.Nodes[0].SharedReadBlocks
	}

	for _, project := range []string{"", fixture.Project} {
		for _, kind := range []struct {
			names []string
			set   core.SearchKindsForTest
		}{
			{[]string{"document"}, core.SearchNoKindForTest &^ (1 << core.SearchDocumentKindForTest)},
			{[]string{"document", "comment"}, core.SearchNoKindForTest &^ core.SearchMeaningUnindexedKindsForTest},
		} {
			t.Run(fmt.Sprintf("project=%s/kinds=%s", project, strings.Join(kind.names, "+")), func(t *testing.T) {
				var oldKeyword explaintest.Statement
				var mainArtifacts, mainTotal, oldArtifacts, oldTotal float64
				for _, explicit := range []bool{false, true} {
					query := url.Values{"q": {"survey"}, "kind": kind.names}
					if project != "" {
						query.Set("project", project)
					}
					if explicit {
						query.Set("keywords_only", "true")
					}
					target := testserver.WithAsOf(t, "/api/v1/search/results?"+query.Encode(), cut)
					live := searchStatementSent(t, statements, handler, target, cut.String(), "historical keyword statement",
						func(sql string) bool {
							return strings.Contains(sql, "ranked_page as") && strings.Contains(sql, "document_search")
						}, cutRoutedPageCheck(0))
					if !explicit {
						set := uint8(kind.set)
						oldKeyword = explaintest.Statement{
							SQL:  bind(mainAt8853AsOfStatement(mainAt8853AsOfText(false, true, false, set), false, cut.Time(), set)),
							Args: slices.Clone(live.Args),
						}
						meaningArgs := append(slices.Clone(live.Args[:8]), embed.Literal(apitest.QueryVector()), core.SearchMeaningFloorForTest, fixture.Embedder.Identity())
						meaningArgs = append(meaningArgs, live.Args[8:]...)
						mainMeaning := explaintest.Statement{
							SQL:  bind(mainAt8853AsOfStatement(mainAt8853AsOfText(true, true, project != "", set), true, cut.Time(), set)),
							Args: meaningArgs,
						}
						mainArtifacts, mainTotal = artifactReads(mainMeaning, (*core.SearchMeaningScanForTest), target+" frozen main full")
						oldArtifacts, oldTotal = artifactReads(oldKeyword, (*core.SearchKeywordScanForTest), target+" frozen main keyword")
						if oldArtifacts <= mainArtifacts {
							t.Fatalf("the control reads %.0f artifact buffers, not more than main full's %.0f; the corpus does not expose repeated candidate probes", oldArtifacts, mainArtifacts)
						}
					}
					want := apitest.ReadStatementAnswer(t, context.Background(), database, oldKeyword.SQL, oldKeyword.Args, core.SearchScanSettingsForTest((*core.SearchKeywordScanForTest), time.Minute))
					got := apitest.ReadStatementAnswer(t, context.Background(), database, live.SQL, live.Args, core.SearchScanSettingsForTest((*core.SearchKeywordScanForTest), time.Minute))
					if !slices.Equal(got.Rows, want.Rows) {
						t.Errorf("%s changed ordered rows, scores or totals from main's keyword answer", target)
					}
					artifacts, total := artifactReads(live, (*core.SearchKeywordScanForTest), target)
					artifactBound, totalBound := mainArtifacts, mainTotal
					if explicit {
						artifactBound, totalBound = oldArtifacts, oldTotal
					}
					totalBound += boundBlocks
					if artifacts > artifactBound {
						t.Errorf("%s reads %.0f artifact buffers, over its unchanged baseline %.0f", target, artifacts, artifactBound)
					}
					if total > totalBound {
						t.Errorf("%s reads %.0f total buffers, over %.0f, its baseline and %d for whether the reader may see each of the best %d documents", target, total, totalBound, boundBlocks, contracts.SearchKindDepth)
					}
				}
			})
		}
	}
}
