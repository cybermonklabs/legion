package refs

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// The reads of the links into a node stay keyed on that node once refs_to_source and
// comment_block_refs_to_source are the only indexes by target of their tables. Neither index serves
// a comparison in the database's own order, and a scan then only filters by the target.
func TestTheLinksIntoANodeAreReadByTheIndexesThatHoldTheirSources(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedReferencesShape(t, database.Pool, "SHAPE-1", 1, referencesShape{
		name: "an issue that comments mention", documents: 5, documentBlocks: 5, comments: 20, commentBlocks: 2,
		asks: 5, messages: 5, citingComments: 200, citingDocuments: 10, citingDocumentBlocks: 2, nearIssues: 50,
	})
	if _, err := database.Pool.Exec(ctx, `
		insert into refs (from_kind, from_id, to_kind, to_id)
		select 'comment', 'elsewhere', 'block', 'OTHER-1/spec#b' || n from generate_series(1, 5000) n`); err != nil {
		t.Fatal(err)
	}
	if err := testdb.ExecSetupMaintenance(ctx, database.Pool, "analyze refs"); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `
		drop index refs_to, refs_to_block_range, comment_block_refs_to, comment_block_refs_to_block_range`); err != nil {
		t.Fatal(err)
	}
	var document, comment string
	if err := database.Pool.QueryRow(ctx, `
		select (select id::text from artifacts where ref_key = 'SHAPE-1/d1'),
		       (select id::text from comments where issue_key = 'SHAPE-1' order by id limit 1)`).Scan(&document, &comment); err != nil {
		t.Fatal(err)
	}
	reader := recordedReader(t, database.Pool, model.Actor{Kind: "user", ID: "alice"})
	recorder := &statementRecorder{Queryer: database.Pool}
	nodes := [][2]string{{"issue", "SHAPE-1"}, {"artifact", document}, {"comment", comment}}
	for _, node := range nodes {
		if _, err := Edges(ctx, recorder, reader, Query{Direction: "in", Kind: node[0], ID: node[1]}); err != nil {
			t.Fatalf("read the edges into %s %s: %v", node[0], node[1], err)
		}
	}
	for _, node := range [][2]string{{"issue", "SHAPE-1"}, {"artifact", "SHAPE-1/d1"}, {"comment", comment}} {
		if _, err := BacklinkCounts(ctx, recorder, reader, node[0], []string{node[1]}, nil); err != nil {
			t.Fatalf("count the links into %s %s: %v", node[0], node[1], err)
		}
	}
	if _, _, err := ClosureSummary(ctx, recorder, reader, "SHAPE-1", func(string) bool { return true }, 20, text.Origins{}); err != nil {
		t.Fatal(err)
	}
	if _, err := ReferencedByCount(ctx, recorder, reader, referencedByQueryFor("SHAPE-1", ReferencedByDetails,
		referencedByReader{who: reader, viewer: *reader.Viewer})); err != nil {
		t.Fatal(err)
	}
	if _, err := DocumentIsCited(ctx, recorder, document, "SHAPE-1/d1"); err != nil {
		t.Fatal(err)
	}
	if _, err := citedBlocks(ctx, recorder, document, []string{"b0"}); err != nil {
		t.Fatal(err)
	}
	keyed := 0
	for _, sent := range recorder.statements {
		if !strings.Contains(sent.sql, "to_id") {
			continue
		}
		plan := explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, sent.sql, []string{"set local enable_seqscan = off"}, sent.args...)
		for _, node := range explaintest.Nodes(t, plan) {
			if node.Relation != "refs" && node.Relation != "comment_block_refs" {
				continue
			}
			bound := strings.Contains(node.IndexCond+node.RecheckCond, "to_id")
			if bound {
				keyed++
			}
			if node.Type == "Seq Scan" || !bound && comparesTarget.MatchString(node.Filter) {
				t.Errorf("%s, Index Cond `%s`, Filter `%s`, in\n%s", node, node.IndexCond, node.Filter, firstLines(sent.sql, 3))
			}
		}
	}
	if keyed == 0 {
		t.Errorf("none of the %d statements reads a link by its target", len(recorder.statements))
	}
}

var comparesTarget = regexp.MustCompile(`\(to_id (=|~~) [^(]|\(to_id (=|~~) \(InitPlan`)

func firstLines(sql string, count int) string {
	lines := strings.SplitN(strings.TrimSpace(sql), "\n", count+1)
	return fmt.Sprint(strings.Join(lines[:min(count, len(lines))], "\n"))
}
