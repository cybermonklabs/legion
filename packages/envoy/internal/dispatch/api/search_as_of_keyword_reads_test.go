package api

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// If this test fails because it is brittle, delete it.
func TestAFullPastTimeDocumentSearchKeepsMainsCandidateJoinReads(t *testing.T) {
	t.Parallel()
	// The cut reads keyword versions, so this fixture needs no present-only index drain.
	fixture := seedDocumentSearchFixture(t, "# Survey\n"+strings.Repeat("survey notes ", 600))
	database := fixture.database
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
	artifactReads := func(statement explaintest.Statement, scan []string, label string) (artifacts, total, judged float64) {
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
		for _, node := range tree.nodes {
			if node.FunctionName == "dispatch_document_search_keys" {
				judged += node.SharedHitBlocks + node.SharedReadBlocks
			}
		}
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
		return artifacts, tree.nodes[0].SharedHitBlocks + tree.nodes[0].SharedReadBlocks, judged
	}

	var foundPages float64
	if err := database.Pool.QueryRow(t.Context(), `select count(distinct (ctid::text::point)[0])::float8 from document_search
		where search @@ websearch_to_tsquery('english', 'survey')`).Scan(&foundPages); err != nil {
		t.Fatal(err)
	}
	if foundPages == 0 {
		t.Fatal("no page of document_search holds a document that the search finds")
	}
	for _, project := range []string{"", fixture.project} {
		for _, kind := range []struct {
			names []string
			set   searchKinds
		}{
			{[]string{"document"}, searchNoKind &^ (1 << searchDocumentKind)},
			{[]string{"document", "comment"}, searchNoKind &^ searchMeaningUnindexedKinds},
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
						meaningArgs := append(slices.Clone(live.Args[:8]), embed.Literal(queryVector()), searchMeaningFloor, fixture.embedder.Identity())
						meaningArgs = append(meaningArgs, live.Args[8:]...)
						mainMeaning := explaintest.Statement{
							SQL:  bind(mainAt8853AsOfStatement(mainAt8853AsOfText(true, true, project != "", set), true, cut.Time(), set)),
							Args: meaningArgs,
						}
						mainArtifacts, mainTotal, _ = artifactReads(mainMeaning, searchMeaningScan, target+" frozen main full")
						oldArtifacts, oldTotal, _ = artifactReads(oldKeyword, searchKeywordScan, target+" frozen main keyword")
						if oldArtifacts <= mainArtifacts {
							t.Fatalf("the control reads %.0f artifact buffers, not more than main full's %.0f; the corpus does not expose repeated candidate probes", oldArtifacts, mainArtifacts)
						}
					}
					requireNoStoredProtection(t, handler, target)
					want := readStatementAnswer(t, context.Background(), database, oldKeyword.SQL, oldKeyword.Args, searchScanSettings(searchKeywordScan, time.Minute))
					got := readStatementAnswer(t, context.Background(), database, live.SQL, live.Args, searchScanSettings(searchKeywordScan, time.Minute))
					if slices.Equal(got.rows, got.mainRows) {
						t.Errorf("%s reads no stored protection, so its answer without any proves nothing", target)
					}
					if !slices.Equal(got.mainRows, want.rows) {
						t.Errorf("%s changed ordered rows, scores or totals from main's keyword answer:\ngot\n%s\nwant\n%s",
							target, strings.Join(got.mainRows, "\n"), strings.Join(want.rows, "\n"))
					}
					artifacts, total, judged := artifactReads(live, searchKeywordScan, target)
					artifactBound, totalBound, readTwice := mainArtifacts, mainTotal, foundPages
					if explicit {
						artifactBound, totalBound, readTwice = oldArtifacts, oldTotal, 0
					}
					if artifacts > artifactBound {
						t.Errorf("%s reads %.0f artifact buffers, over its unchanged baseline %.0f", target, artifacts, artifactBound)
					}
					if total > totalBound+readTwice {
						t.Errorf("%s reads %.0f total buffers, over main's %.0f and %.0f pages of document_search that hold a found document: "+
							"dispatch_document_search_keys reads each found document to judge it (%.0f buffers in this plan), and the statement then reads the found documents again",
							target, total, totalBound, readTwice, judged)
					}
				}
			})
		}
	}
}

func requireNoStoredProtection(t *testing.T, handler http.Handler, target string) {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%.600s", target, response.Code, response.Body.String())
	}
	answer := decodeBody[map[string]any](t, response)
	if results, _ := answer["results"].([]any); len(results) == 0 {
		t.Fatalf("GET %s answers no hit, so it can show no hit's stored protection: %.600s", target, response.Body.String())
	}
	stored := []string{
		"source_project", "source_owner", "source_parties", "source_targets", "source_owner_required", "source_target_parties",
		"protection", "parties", "target_project_keys", "target_owner_required", "target_parties",
	}
	plain := func(name string) string { return strings.ToLower(strings.ReplaceAll(name, "_", "")) }
	var walk func(path string, value any)
	walk = func(path string, value any) {
		switch value := value.(type) {
		case map[string]any:
			for name, held := range value {
				if slices.ContainsFunc(stored, func(field string) bool { return plain(field) == plain(name) }) {
					t.Errorf("GET %s answers the stored protection %s.%s: %v", target, path, name, held)
				}
				walk(path+"."+name, held)
			}
		case []any:
			for index, held := range value {
				walk(fmt.Sprintf("%s[%d]", path, index), held)
			}
		}
	}
	walk("answer", answer)
}
