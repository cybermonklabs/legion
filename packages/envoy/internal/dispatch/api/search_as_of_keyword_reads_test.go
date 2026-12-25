package api

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/explaintest"
)

func documentCutPhase(t *testing.T, name string) func() {
	t.Helper()
	start := time.Now()
	t.Logf("DOCUMENT_CUT_BEGIN %s", name)
	return func() {
		peak, err := os.ReadFile("/sys/fs/cgroup/memory.peak")
		if err != nil {
			t.Logf("DOCUMENT_CUT %s elapsed=%s memory=UNKNOWN: %v", name, time.Since(start), err)
			return
		}
		stat, err := os.ReadFile("/sys/fs/cgroup/memory.stat")
		if err != nil {
			t.Logf("DOCUMENT_CUT %s elapsed=%s peak_bytes=%s composition=UNKNOWN: %v",
				name, time.Since(start), strings.TrimSpace(string(peak)), err)
			return
		}
		var totals []string
		for _, line := range strings.Split(string(stat), "\n") {
			if key, value, ok := strings.Cut(line, " "); ok && slices.Contains([]string{"anon", "file", "shmem", "kernel"}, key) {
				totals = append(totals, key+"="+value)
			}
		}
		t.Logf("DOCUMENT_CUT %s elapsed=%s peak_bytes=%s %s", name, time.Since(start).Round(time.Millisecond),
			strings.TrimSpace(string(peak)), strings.Join(totals, " "))
	}
}

// If this test fails because it is brittle, delete it.
func TestAFullPastTimeDocumentSearchKeepsMainsCandidateJoinReads(t *testing.T) {
	t.Parallel()
	setup := documentCutPhase(t, "build survey corpus and open fixture")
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
	setup()
	defer served.detached.Wait()

	bind := func(sql string) string {
		t.Helper()
		bound, err := asof.Bind(sql, cut)
		if err != nil {
			t.Fatal(err)
		}
		return bound
	}
	// Give each document keyword scan its own alias so the plan need not deparse projections.
	aliasRefs := regexp.MustCompile(`\ba\.`)
	tagDocumentReads := func(t *testing.T, sql string) string {
		t.Helper()
		const start = "select 'document' as kind, 'keyword', a.issue_key"
		const finish = "and (q.updated_since is null or v.created_at >= q.updated_since)"
		var tagged strings.Builder
		for _, alias := range []string{"counted_document_current", "counted_document_history"} {
			before, rest, found := strings.Cut(sql, start)
			if !found {
				t.Fatal("missing a document keyword branch in the explained statement")
			}
			body, spare, found := strings.Cut(start+rest, finish)
			if !found || strings.Count(body, "join artifacts a on a.id") != 1 {
				t.Fatal("cannot distinguish the document keyword branch's artifact alias")
			}
			tagged.WriteString(before)
			body = strings.Replace(body, "join artifacts a on a.id", "join artifacts "+alias+" on a.id", 1)
			tagged.WriteString(aliasRefs.ReplaceAllString(body, alias+"."))
			tagged.WriteString(finish)
			sql = spare
		}
		if strings.Contains(sql, start) {
			t.Fatal("an unexpected document keyword arm is missing its scan alias")
		}
		tagged.WriteString(sql)
		return tagged.String()
	}
	artifactReads := func(statement explaintest.Statement, scan []string, label string) (float64, float64) {
		t.Helper()
		defer documentCutPhase(t, "count buffers for "+label)()
		statement.SQL = tagDocumentReads(t, statement.SQL)
		plan, _ := explainSearchSamples(t, database, statement, scan, "analyze, buffers, timing off", label, 1, 2)
		nodes := explaintest.Nodes(t, plan)
		var artifacts float64
		for at, node := range nodes {
			if node.Relation != "artifacts" || !strings.HasPrefix(node.Alias, "counted_document_") {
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
					request := documentCutPhase(t, "HTTP "+target)
					live := searchStatementSent(t, statements, handler, target, cut.String(), "historical keyword statement",
						func(sql string) bool {
							return strings.Contains(sql, "ranked_page as") && strings.Contains(sql, "document_search")
						}, cutRoutedPageCheck(0))
					request()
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
						mainArtifacts, mainTotal = artifactReads(mainMeaning, searchMeaningScan, target+" frozen main full")
						oldArtifacts, oldTotal = artifactReads(oldKeyword, searchKeywordScan, target+" frozen main keyword")
						if oldArtifacts <= mainArtifacts {
							t.Fatalf("the control reads %.0f artifact buffers, not more than main full's %.0f; the corpus does not expose repeated candidate probes", oldArtifacts, mainArtifacts)
						}
					}
					answers := documentCutPhase(t, "compare ordered answers "+target)
					want := readStatementAnswer(t, context.Background(), database, oldKeyword.SQL, oldKeyword.Args, searchScanSettings(searchKeywordScan, time.Minute))
					got := readStatementAnswer(t, context.Background(), database, live.SQL, live.Args, searchScanSettings(searchKeywordScan, time.Minute))
					answers()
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
