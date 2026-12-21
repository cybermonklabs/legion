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

// TestAFullPastTimeDocumentSearchKeepsMainsCandidateJoinReads holds a full document or
// document-and-comment search at a cut, which runs a keyword statement where main ran a meaning
// statement, to main's rows and to no more artifact or total buffers than main's meaning
// statement read. The same search with keywords_only keeps main's keyword statement and its reads.
// Its documents all hold a common word, so a plan that cannot see the word's frequency probes
// artifacts once for each match.
//
// It runs before the fill of the document search chunks (migration 20261220224510), every document
// read from its document_search row as main reads it, under main's bounds; and after it, every
// document read from its complete chunk state, under main's artifact bound and main's total plus
// what the reading rule reads by design (fillAllowance).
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
	// The update rewrites the versions in place, which no save does: their document_search rows take
	// the same vectors, so main's statement and a reader of a document's state read the same bytes.
	if _, err := database.Pool.Exec(ctx, `update public.document_search d set search = v.search
		from public.artifact_versions v where v.artifact_id = d.artifact_id and v.number = d.number
			and d.artifact_id in (select id from public.artifacts where slug like 'sheet-%')`); err != nil {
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
	artifactReads := func(statement explaintest.Statement, scan []string, label string) (float64, float64, []explaintest.Node) {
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
		return artifacts, nodes[0].SharedHitBlocks + nodes[0].SharedReadBlocks, nodes
	}

	// fillAllowance is what the reading rule reads beyond main's statement in nodes, the plan of a
	// statement whose documents are read from their states: for each candidate one read of its version
	// by key and one probe of its document_search row, at the buffers a loop of each took, counted by the
	// candidates the version read served, and every read of the states, the chunks and the chunk GIN.
	fillAllowance := func(nodes []explaintest.Node) (float64, string) {
		children := explaintest.Children(nodes)
		own := func(at int) float64 {
			read := nodes[at].SharedHitBlocks + nodes[at].SharedReadBlocks
			for _, child := range children[at] {
				read -= nodes[child].SharedHitBlocks + nodes[child].SharedReadBlocks
			}
			return read
		}
		readsState := func(at int) bool {
			return slices.ContainsFunc(explaintest.Subtree(nodes, at), func(n int) bool { return nodes[n].Relation == "document_search_state" })
		}
		probe := func(relation, index string) (loops, perLoop float64) {
			for _, node := range nodes {
				if node.Relation != relation || node.Index != index || node.Loops == 0 || node.Loops <= loops {
					continue
				}
				join := node.Parent
				for join >= 0 && nodes[join].Type != "Nested Loop" && !strings.HasSuffix(nodes[join].Type, " Join") {
					join = nodes[join].Parent
				}
				if join >= 0 && readsState(join) {
					loops, perLoop = node.Loops, (node.SharedHitBlocks+node.SharedReadBlocks)/node.Loops
				}
			}
			return loops, perLoop
		}
		var states float64
		for at, node := range nodes {
			if node.Relation == "document_search_state" || node.Relation == "document_search_chunks" ||
				strings.HasPrefix(node.Index, "document_search_state") || strings.HasPrefix(node.Index, "document_search_chunks") {
				states += own(at)
			}
		}
		candidates, version := probe("artifact_versions", "artifact_versions_artifact_id_number_key")
		_, rule := probe("document_search", "document_search_pkey")
		return candidates*(version+rule) + states, fmt.Sprintf("%.0f candidates x (version %.1f + reading rule %.1f) + state and chunk reads %.0f",
			candidates, version, rule, states)
	}
	type reads struct {
		artifacts, total, artifactBound, totalBound, allowance float64
		allowanceOf                                            string
	}
	states := []string{"before the fill", "after the fill"}
	var targets []string
	figures := map[string]*[2]reads{}
	measure := func(state int) {
		for _, project := range []string{"", fixture.project} {
			for _, kind := range []struct {
				names []string
				set   searchKinds
			}{
				{[]string{"document"}, searchNoKind &^ (1 << searchDocumentKind)},
				{[]string{"document", "comment"}, searchNoKind &^ searchMeaningUnindexedKinds},
			} {
				t.Run(fmt.Sprintf("%s/project=%s/kinds=%s", states[state], project, strings.Join(kind.names, "+")), func(t *testing.T) {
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
						want := readStatementAnswer(t, context.Background(), database, oldKeyword.SQL, oldKeyword.Args, searchScanSettings(searchKeywordScan, time.Minute))
						got := readStatementAnswer(t, context.Background(), database, live.SQL, live.Args, searchScanSettings(searchKeywordScan, time.Minute))
						if !slices.Equal(got.rows, want.rows) {
							t.Errorf("%s changed ordered rows, scores or totals from main's keyword answer %s", target, states[state])
						}
						artifacts, total, nodes := artifactReads(live, searchKeywordScan, target)
						r := reads{artifacts: artifacts, total: total, artifactBound: mainArtifacts, totalBound: mainTotal}
						if explicit {
							r.artifactBound, r.totalBound = oldArtifacts, oldTotal
						}
						if state == 1 {
							r.allowance, r.allowanceOf = fillAllowance(nodes)
						}
						if figures[target] == nil {
							figures[target] = &[2]reads{}
							targets = append(targets, target)
						}
						figures[target][state] = r
					}
				})
			}
		}
	}
	measure(0)
	buildOwedDocumentSearch(t, database)
	if _, err := database.Pool.Exec(ctx, `analyze document_search_state, document_search_chunks, document_search_owed`); err != nil {
		t.Fatal(err)
	}
	measure(1)
	for _, target := range targets {
		before, after := figures[target][0], figures[target][1]
		both := fmt.Sprintf("before the fill artifact/total buffers %.0f/%.0f against main's %.0f/%.0f; after it %.0f/%.0f against main's %.0f/%.0f plus %.0f (%s)",
			before.artifacts, before.total, before.artifactBound, before.totalBound,
			after.artifacts, after.total, after.artifactBound, after.totalBound, after.allowance, after.allowanceOf)
		if before.artifacts > before.artifactBound || before.total > before.totalBound {
			t.Errorf("%s reads over main's buffers before the fill: %s", target, both)
		}
		if after.artifacts > after.artifactBound || after.total > after.totalBound+after.allowance {
			t.Errorf("%s reads over main's buffers and the reading rule's allowance after the fill: %s", target, both)
		}
	}
}
