package api

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/explaintest"
)

func TestAFullPastTimeDocumentSearchKeepsMainsCandidateJoinReads(t *testing.T) {
	t.Parallel()
	fixture := newDocumentSearchFixture(t)
	database := fixture.database
	ctx := t.Context()
	if _, err := database.Pool.Exec(ctx, `update public.artifact_versions
		set markdown = '# Survey' || chr(10) || repeat('survey notes ', 600)
		where artifact_id in (select id from public.artifacts where slug like 'sheet-%')`); err != nil {
		t.Fatal(err)
	}
	cut := cutReadsCutNow(t, database)
	statements := &statementCounter{}
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{
		store: database, tracer: statements, embedder: fixture.embedder,
	})
	defer served.detached.Wait()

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
		plan, _ := explainSearchSamples(t, database, statement, scan, "analyze, buffers", label, 1, 2)
		tree := newSearchPlanTree(t, plan)
		arms := map[int]struct{}{}
		for at, node := range tree.nodes {
			if node.Relation != "document_search" {
				continue
			}
			for arm, input := at, at; tree.nodes[arm].Parent >= 0 && tree.nodes[arm].SubplanName == ""; arm, input = tree.nodes[arm].Parent, arm {
				parent := tree.nodes[tree.nodes[arm].Parent].Type
				if parent == "Append" || parent == "Merge Append" {
					if tree.nodes[arm].Type == "Subquery Scan" {
						arm = input
					}
					arms[arm] = struct{}{}
					break
				}
			}
		}
		var artifacts float64
		for arm := range arms {
			for _, at := range explaintest.Subtree(tree.nodes, arm) {
				node := tree.nodes[at]
				if node.Relation != "artifacts" {
					continue
				}
				own := node.SharedHitBlocks + node.SharedReadBlocks
				for _, child := range tree.children[at] {
					node := tree.nodes[child]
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
		return artifacts, tree.nodes[0].SharedHitBlocks + tree.nodes[0].SharedReadBlocks
	}

	for _, project := range []string{"", fixture.project} {
		for _, kind := range []struct {
			names []string
			set   searchKinds
			full  bool
		}{
			{[]string{"document"}, searchNoKind &^ (1 << searchDocumentKind), true},
			{[]string{"document", "comment"}, searchNoKind &^ searchMeaningUnindexedKinds, false},
		} {
			t.Run(fmt.Sprintf("project=%s/kinds=%s", project, strings.Join(kind.names, "+")), func(t *testing.T) {
				var oldKeyword explaintest.Statement
				var mainArtifacts, mainTotal, oldArtifacts, oldTotal float64
				for _, explicit := range []bool{false, true} {
					if !explicit && !kind.full {
						continue
					}
					query := url.Values{"q": {"survey"}, "kind": kind.names}
					if project != "" {
						query.Set("project", project)
					}
					if explicit {
						query.Set("keywords_only", "true")
					}
					target := withAsOf(t, "/api/v1/search/results?"+query.Encode(), cut)
					live := searchStatementSent(t, statements, handler, target, cut.String(), "historical keyword statement",
						func(sql string) bool {
							return strings.Contains(sql, "ranked_page as") && strings.Contains(sql, "document_search")
						}, cutRoutedPageCheck(0))
					set := uint8(kind.set)
					if oldKeyword.SQL == "" {
						oldKeyword = explaintest.Statement{
							SQL:  bind(mainAt8853AsOfStatement(mainAt8853AsOfText(false, true, false, set), false, cut.Time(), set)),
							Args: slices.Clone(live.Args),
						}
						oldArtifacts, oldTotal = artifactReads(oldKeyword, searchKeywordScan, target+" frozen main keyword")
					}
					if !explicit {
						meaningArgs := append(slices.Clone(live.Args[:8]), embed.Literal(queryVector()), searchMeaningFloor, fixture.embedder.Identity())
						meaningArgs = append(meaningArgs, live.Args[8:]...)
						mainMeaning := explaintest.Statement{
							SQL:  bind(mainAt8853AsOfStatement(mainAt8853AsOfText(true, true, project != "", set), true, cut.Time(), set)),
							Args: meaningArgs,
						}
						mainArtifacts, mainTotal = artifactReads(mainMeaning, searchMeaningScan, target+" frozen main full")
						if oldArtifacts <= mainArtifacts {
							t.Fatalf("the control reads %.0f artifact buffers, not more than main full's %.0f; the corpus does not expose repeated candidate probes", oldArtifacts, mainArtifacts)
						}
					}
					want := readStatementAnswer(t, context.Background(), database, oldKeyword.SQL, oldKeyword.Args, searchScanSettings(searchKeywordScan, time.Minute))
					got := readStatementAnswer(t, context.Background(), database, live.SQL, live.Args, searchScanSettings(searchKeywordScan, time.Minute))
					if !slices.Equal(got.asMain, want.rows) {
						t.Errorf("%s changed ordered rows, scores or totals from main's keyword answer", target)
					}
					artifacts, total := artifactReads(live, searchKeywordScan, target)
					artifactBound, totalBound := mainArtifacts, mainTotal
					if explicit {
						artifactBound, totalBound = oldArtifacts, oldTotal
					}
					if artifacts > artifactBound {
						t.Errorf("%s reads %.0f artifact buffers, over its unchanged baseline %.0f", target, artifacts, artifactBound)
					}
					if total > totalBound {
						t.Errorf("%s reads %.0f total buffers, over its unchanged baseline %.0f", target, total, totalBound)
					}
				}
			})
		}
	}
}
