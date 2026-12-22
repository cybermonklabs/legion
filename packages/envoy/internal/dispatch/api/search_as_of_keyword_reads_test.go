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

// TestAFullPastTimeDocumentSearchKeepsMainsCandidateJoinReads holds a full document search at a
// cut, which runs a keyword statement where main ran a meaning statement, to main's rows and to no
// more artifact or total buffers than main's meaning statement read. The same search with
// keywords_only, and a document-and-comment search with keywords_only, keep main's keyword
// statement and its reads. A full document-and-comment search at a cut runs the moved posts'
// meaning arm (searchMovedCommentArm), a meaning statement, so it is not this test's. Its
// documents all hold a common word, so a plan that cannot see the word's frequency probes
// artifacts once for each match.
func TestAFullPastTimeDocumentSearchKeepsMainsCandidateJoinReads(t *testing.T) {
	t.Parallel()
	fixture := newDocumentSearchFixture(t)
	database := fixture.database
	ctx := t.Context()
	// Many matches must reach the document join: selective words do not expose a query
	// CTE that hides the term's frequency from the planner.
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
		plan, _ := explainSearchSamples(t, database, statement, scan, "analyze, buffers, verbose", label, 1, 2)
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
			set   searchKinds
			// full is whether a full search of the set at a cut runs a keyword statement.
			full bool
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
					// This build's page adds the covered-block pick's columns, which main's has none of.
					if !slices.Equal(got.asMain, want.rows) {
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
