package api

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/explaintest"
)

type historicalDocumentTraceKey struct{}

type historicalDocumentTrace struct{ statementCounter }

func (*historicalDocumentTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if trace, ok := ctx.Value(historicalDocumentTraceKey{}).(*statementCounter); ok {
		return trace.TraceQueryStart(ctx, conn, data)
	}
	return ctx
}

func (*historicalDocumentTrace) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	if trace, ok := ctx.Value(historicalDocumentTraceKey{}).(*statementCounter); ok {
		return trace.TraceBatchStart(ctx, conn, data)
	}
	return ctx
}

// If this test fails because it is brittle, delete it.
func TestAFullPastTimeDocumentSearchKeepsMainsCandidateJoinReads(t *testing.T) {
	t.Parallel()
	// The cut reads keyword versions, so this fixture needs no present-only index drain.
	fixture := seedDocumentSearchFixture(t, "# Survey\n"+strings.Repeat("survey notes ", 600))
	database := fixture.database
	cut := cutReadsCutNow(t, database)
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{
		store: database, tracer: &historicalDocumentTrace{}, embedder: fixture.embedder,
	})
	defer served.detached.Wait()
	fence := holdCutPlannerInputs(t, database)

	bind := func(t *testing.T, sql string) string {
		t.Helper()
		bound, err := asof.Bind(sql, cut)
		if err != nil {
			t.Fatal(err)
		}
		return bound
	}
	artifactReads := func(t *testing.T, statement explaintest.Statement, scan []string, label string) (float64, float64) {
		t.Helper()
		plan, _ := explainSearchSamplesWithPlannerFence(t, database, statement, scan, "analyze, buffers, verbose", label, 1, 2, fence.inputsHeld)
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

	verifyProject := func(project string) {
		for _, kind := range []struct {
			names []string
			set   searchKinds
		}{
			{[]string{"document"}, searchNoKind &^ (1 << searchDocumentKind)},
			{[]string{"document", "comment"}, searchNoKind &^ searchMeaningUnindexedKinds},
		} {
			t.Run(fmt.Sprintf("project=%s/kinds=%s", project, strings.Join(kind.names, "+")), func(t *testing.T) {
				var want statementAnswer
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
					statements := &statementCounter{}
					perRequest := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
						handler.ServeHTTP(w, req.WithContext(context.WithValue(req.Context(), historicalDocumentTraceKey{}, statements)))
					})
					live := searchStatementSent(t, statements, perRequest, target, cut.String(), "historical keyword statement",
						func(sql string) bool {
							return strings.Contains(sql, "ranked_page as") && strings.Contains(sql, "document_search")
						}, cutRoutedPageCheck(0))
					if !explicit {
						set := uint8(kind.set)
						oldKeyword := explaintest.Statement{
							SQL:  bind(t, mainAt8853AsOfStatement(mainAt8853AsOfText(false, true, false, set), false, cut.Time(), set)),
							Args: slices.Clone(live.Args),
						}
						meaningArgs := append(slices.Clone(live.Args[:8]), embed.Literal(queryVector()), searchMeaningFloor, fixture.embedder.Identity())
						meaningArgs = append(meaningArgs, live.Args[8:]...)
						mainMeaning := explaintest.Statement{
							SQL:  bind(t, mainAt8853AsOfStatement(mainAt8853AsOfText(true, true, project != "", set), true, cut.Time(), set)),
							Args: meaningArgs,
						}
						mainArtifacts, mainTotal = artifactReads(t, mainMeaning, searchMeaningScan, target+" frozen main full")
						oldArtifacts, oldTotal = artifactReads(t, oldKeyword, searchKeywordScan, target+" frozen main keyword")
						if oldArtifacts <= mainArtifacts {
							t.Fatalf("the control reads %.0f artifact buffers, not more than main full's %.0f; the corpus does not expose repeated candidate probes", oldArtifacts, mainArtifacts)
						}
						// Both requests compare with this same frozen keyword statement.
						want = readStatementAnswer(t, context.Background(), database, oldKeyword.SQL, oldKeyword.Args, searchScanSettings(searchKeywordScan, time.Minute))
					}
					got := readStatementAnswer(t, context.Background(), database, live.SQL, live.Args, searchScanSettings(searchKeywordScan, time.Minute))
					if !slices.Equal(got.rows, want.rows) {
						t.Errorf("%s changed ordered rows, scores or totals from main's keyword answer", target)
					}
					artifacts, total := artifactReads(t, live, searchKeywordScan, target)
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
	var work sync.WaitGroup
	for _, project := range []string{"", fixture.project} {
		work.Go(func() { verifyProject(project) })
	}
	work.Wait()
}
