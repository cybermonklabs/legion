package refs

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// TestAnEditReadsTheTypedLinksAndNodesOfItsDocumentAlone holds the two reads that an edit of a large document makes
// under the owner's lock while the block index is owed. Postgres makes one plan for every value from the sixth run of a
// statement on a connection, and it can hold no statistics of a table that was just filled.
func TestAnEditReadsTheTypedLinksAndNodesOfItsDocumentAlone(t *testing.T) {
	t.Parallel()
	const targets, paragraphs, others = 40, 100, 400
	database := parentDatabase(t)
	ctx := context.Background()
	alice := model.Actor{Kind: "user", ID: "alice"}
	document := newParentDocument(t, database, "READS", "notes")
	var markdown strings.Builder
	cited := make([]string, targets)
	for index := range targets {
		fmt.Fprintf(&markdown, ":::requirement{#r%d}\nA requirement.\n:::\n\n", index)
		cited[index] = fmt.Sprintf("dispatch://%s/artifact/notes#b-r%d", document.issue, index)
	}
	for index := range paragraphs {
		fmt.Fprintf(&markdown, "Paragraph %d cites %s.\n\n", index, strings.Join(cited, " and "))
	}
	decision := ":::decision{#d1 shaped=\"" + cited[0] + "\"}\nWe chose it.\n:::\n\n"
	placed := renderTypedVersion(t, markdown.String()+decision)
	indexWhole(t, database, document, 1, placed, document.writeVersion(t, 1, placed.markdown, alice))

	other := newParentDocument(t, database, "OTHER", "notes")
	var decisions strings.Builder
	for index := range others {
		fmt.Fprintf(&decisions, ":::decision{#d%d}\nWe chose it.\n:::\n\n", index)
	}
	elsewhere := renderTypedVersion(t, decisions.String())
	indexWhole(t, database, other, 1, elsewhere, other.writeVersion(t, 1, elsewhere.markdown, alice))

	var links, typedLinks int
	if err := database.Pool.QueryRow(ctx, `
		select count(*), count(*) filter (where kind = any($2)) from block_refs where artifact_id = $1
	`, document.artifact, typedKinds).Scan(&links, &typedLinks); err != nil {
		t.Fatalf("count the links of the document: %v", err)
	}
	if links < targets*paragraphs || typedLinks == 0 || typedLinks > 5 {
		t.Fatalf("the document holds %d links, %d of them typed; want at least %d, and one to five", links, typedLinks, targets*paragraphs)
	}

	recorder := &statementRecorder{Queryer: database.Pool}
	if _, err := ReadTypedIndex(ctx, recorder, document.artifact); err != nil {
		t.Fatalf("read the typed index: %v", err)
	}
	if _, err := unheldTypedNodes(ctx, recorder, document.artifact, IndexedVersion{RefKey: document.refKey}, time.Now(), versionNodes{refKey: document.refKey}, nil); err != nil {
		t.Fatalf("read the typed nodes: %v", err)
	}
	if len(recorder.statements) != 2 {
		t.Fatalf("the two reads sent %d statements", len(recorder.statements))
	}
	connection, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("take a connection: %v", err)
	}
	defer connection.Release()

	analyzed := []string{"analyze block_refs, graph_nodes, graph_tuples, document_blocks, asks"}
	var cleared []string
	for _, table := range []string{"block_refs", "graph_nodes", "graph_tuples", "document_blocks", "asks"} {
		cleared = append(cleared,
			"select pg_clear_relation_stats('public', '"+table+"')",
			"select pg_clear_attribute_stats('public', '"+table+"', attname::text, false) from pg_attribute "+
				"where attrelid = 'public."+table+"'::regclass and attnum > 0 and not attisdropped")
	}
	for index, read := range []struct {
		name, index         string
		parameters, literal []string
		most                float64
	}{
		{"typed links", "block_refs_typed", []string{"uuid"}, []string{"'" + document.artifact + "'"}, float64(typedLinks)},
		{"typed nodes", "graph_nodes_typed_address", []string{"uuid", "text"}, []string{"'" + document.artifact + "'", "'" + document.refKey + "'"}, 1},
	} {
		for _, statistics := range []struct {
			name     string
			settings []string
		}{{"fresh statistics", analyzed}, {"no statistics", cleared}} {
			t.Run(read.name+" with "+statistics.name, func(t *testing.T) {
				planned := func(settings ...string) json.RawMessage {
					return explaintest.AnalyzedGenericPlan(t, ctx, connection, "typed_read", recorder.statements[index].sql,
						read.parameters, read.literal, append(settings, statistics.settings...)...)
				}
				check := func(plan json.RawMessage) func(testing.TB) {
					return func(t testing.TB) {
						t.Helper()
						requireReadThrough(t, plan, read.index, read.most)
					}
				}
				plan := planned()
				check(plan)(t)
				absent := planned("drop index " + read.index)
				explaintest.RequireControlFails(t, "the read of the "+read.name, "without its index",
					"a read of the document's rows from one of the table's", absent, check(absent))
			})
		}
	}
}

// requireReadThrough fails where plan does not take index, or reads more than most rows of the links or of the nodes.
func requireReadThrough(t testing.TB, plan json.RawMessage, index string, most float64) {
	t.Helper()
	taken, read := false, map[string]float64{}
	for _, node := range explaintest.Nodes(t, plan) {
		taken = taken || node.Index == index
		read[node.Relation] += (node.Rows + node.RowsRemovedByFilter + node.RowsRemovedByIndexRecheck) * node.Loops
	}
	if links, nodes := read["block_refs"], read["graph_nodes"]; !taken || links > most || nodes > most {
		t.Errorf("the plan takes %s: %t, and reads %g links and %g nodes, want at most %g of each:\n%s", index, taken, links, nodes, most, explaintest.Outline(t, plan))
	}
}
