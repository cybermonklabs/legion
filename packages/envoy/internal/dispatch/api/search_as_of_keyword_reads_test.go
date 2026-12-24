package api

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	searchroutes "github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/sqltest"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// If this test fails because it is brittle, delete it.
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
		plan, _ := sqltest.ExplainSearchSamples(t, database, statement, scan, "analyze, buffers, verbose", label, 1, 2)
		nodes := explaintest.Nodes(t, plan)
		var artifacts float64
		for at, node := range nodes {
			if node.Relation != "artifacts" {
				continue
			}
			keyword := false
			for parent := at; parent >= 0; parent = nodes[parent].Parent {
				output := nodes[parent].Output
				if len(output) >= 2 && output[0] == "'document'::text" && output[1] == "'keyword'::text" {
					keyword = true
					break
				}
			}
			if !keyword {
				continue
			}
			own := node.SharedHitBlocks + node.SharedReadBlocks
			for _, child := range nodes {
				if child.Parent == at && !strings.HasPrefix(child.SubplanName, "CTE ") {
					own -= child.SharedHitBlocks + child.SharedReadBlocks
				}
			}
			artifacts += own
		}
		if artifacts == 0 {
			t.Fatalf("%s reads no document candidate artifacts, so the comparison is empty", label)
		}
		return artifacts, nodes[0].SharedHitBlocks + nodes[0].SharedReadBlocks
	}

	for _, project := range []string{"", fixture.project} {
		for _, kind := range []struct {
			names []string
			set   searchroutes.SearchKinds
		}{
			{[]string{"document"}, searchroutes.SearchNoKind &^ (1 << searchroutes.SearchDocumentKind)},
			{[]string{"document", "comment"}, searchroutes.SearchNoKind &^ searchroutes.SearchMeaningUnindexedKinds},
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
					target := withAsOf(t, "/api/v1/search/results?"+query.Encode(), cut)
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
						meaningArgs := append(slices.Clone(live.Args[:8]), embed.Literal(sqltest.QueryVector()), searchroutes.SearchMeaningFloor, fixture.embedder.Identity())
						meaningArgs = append(meaningArgs, live.Args[8:]...)
						mainMeaning := explaintest.Statement{
							SQL:  bind(mainAt8853AsOfStatement(mainAt8853AsOfText(true, true, project != "", set), true, cut.Time(), set)),
							Args: meaningArgs,
						}
						mainArtifacts, mainTotal = artifactReads(mainMeaning, searchroutes.SearchMeaningScan, target+" frozen main full")
						oldArtifacts, oldTotal = artifactReads(oldKeyword, searchKeywordScan, target+" frozen main keyword")
						if oldArtifacts <= mainArtifacts {
							t.Fatalf("the control reads %.0f artifact buffers, not more than main full's %.0f; the corpus does not expose repeated candidate probes", oldArtifacts, mainArtifacts)
						}
					}
					want := readStatementAnswer(t, context.Background(), database, oldKeyword.SQL, oldKeyword.Args, searchroutes.SearchScanSettings(searchKeywordScan, time.Minute))
					got := readStatementAnswer(t, context.Background(), database, live.SQL, live.Args, searchroutes.SearchScanSettings(searchKeywordScan, time.Minute))
					if !slices.Equal(got.rows, want.rows) {
						t.Errorf("%s changed ordered rows, scores or totals from main's keyword answer", target)
					}
					artifacts, total := artifactReads(live, searchKeywordScan, target)
					artifactBound, totalBound := mainArtifacts, mainTotal
					if explicit {
						artifactBound, totalBound = oldArtifacts, oldTotal
					}
					if artifacts > artifactBound || total > totalBound {
						t.Errorf("%s reads artifact/total buffers %.0f/%.0f, over its unchanged baseline %.0f/%.0f", target, artifacts, total, artifactBound, totalBound)
					}
				}
			})
		}
	}
}
