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

const typedAddressIndex = "graph_nodes_typed_address"

func TestAnEditReadsTheTypedNodesOfItsDocumentAlone(t *testing.T) {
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

	var links int
	if err := database.Pool.QueryRow(ctx, `select count(*) from block_refs where artifact_id = $1`, document.artifact).Scan(&links); err != nil {
		t.Fatalf("count the links of the document: %v", err)
	}
	if links < targets*paragraphs {
		t.Fatalf("the document holds %d links, want at least %d", links, targets*paragraphs)
	}

	recorder := &statementRecorder{Queryer: database.Pool}
	if _, err := unheldTypedNodes(ctx, recorder, document.artifact, IndexedVersion{RefKey: document.refKey}, time.Now(), versionNodes{refKey: document.refKey}, nil); err != nil {
		t.Fatalf("read the typed nodes: %v", err)
	}
	if len(recorder.statements) != 1 {
		t.Fatalf("the read sent %d statements, want 1", len(recorder.statements))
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
	for _, statistics := range []struct {
		name     string
		settings []string
	}{{"fresh statistics", analyzed}, {"no statistics", cleared}} {
		t.Run(statistics.name, func(t *testing.T) {
			planned := func(settings ...string) json.RawMessage {
				return explaintest.AnalyzedGenericPlan(t, ctx, connection, "typed_read", recorder.statements[0].sql,
					[]string{"uuid", "text"}, []string{"'" + document.artifact + "'", "'" + document.refKey + "'"},
					append(settings, statistics.settings...)...)
			}
			check := func(plan json.RawMessage) func(testing.TB) {
				return func(t testing.TB) {
					t.Helper()
					requireOneTypedNodeRead(t, plan)
				}
			}
			check(planned())(t)
			absent := planned("drop index " + typedAddressIndex)
			explaintest.RequireControlFails(t, "the read of the typed nodes", "without its index",
				"a read of the document's rows from one of the table's", absent, check(absent))
		})
	}
}

func requireOneTypedNodeRead(t testing.TB, plan json.RawMessage) {
	t.Helper()
	taken, read := false, map[string]float64{}
	for _, node := range explaintest.Nodes(t, plan) {
		taken = taken || node.Index == typedAddressIndex
		read[node.Relation] += (node.Rows + node.RowsRemovedByFilter + node.RowsRemovedByIndexRecheck) * node.Loops
	}
	if links, nodes := read["block_refs"], read["graph_nodes"]; !taken || links > 1 || nodes > 1 {
		t.Errorf("the plan takes %s: %t, and reads %g links and %g nodes, want at most one of each:\n%s", typedAddressIndex, taken, links, nodes, explaintest.Outline(t, plan))
	}
}
