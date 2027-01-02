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

func TestAnEditReadsNoOtherLinkOfItsDocumentForTheTypedNodes(t *testing.T) {
	t.Parallel()
	const targets, paragraphs, others, plain = 40, 100, 40, 1000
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
	for index := range plain {
		fmt.Fprintf(&markdown, "Plain paragraph %d.\n\n", index)
	}
	for _, decision := range []string{"row", "link"} {
		fmt.Fprintf(&markdown, ":::decision{#%s shaped=%q}\nWe chose it.\n:::\n\n", decision, cited[0])
	}
	placed := renderTypedVersion(t, markdown.String())
	indexWhole(t, database, document, 1, placed, document.writeVersion(t, 1, placed.markdown, alice))

	other := newParentDocument(t, database, "OTHER", "notes")
	var decisions strings.Builder
	for index := range others {
		fmt.Fprintf(&decisions, ":::decision{#d%d}\nWe chose it.\n:::\n\n", index)
	}
	for index := range plain {
		fmt.Fprintf(&decisions, "Paragraph %d.\n\n", index)
	}
	elsewhere := renderTypedVersion(t, decisions.String())
	indexWhole(t, database, other, 1, elsewhere, other.writeVersion(t, 1, elsewhere.markdown, alice))

	if taken, err := database.Pool.Exec(ctx, `delete from document_blocks where artifact_id = $1::uuid and block_id = 'link'`, document.artifact); err != nil || taken.RowsAffected() != 1 {
		t.Fatalf("take the row of the decision that a link places: %v, want one row gone", err)
	}
	var links, placing, typed float64
	if err := database.Pool.QueryRow(ctx, `
		select (select count(*) from text_links where from_kind = 'artifact' and from_id = $1::uuid),
		       (select count(*) from text_links where from_kind = 'artifact' and from_id = $1::uuid and block_id = 'link'),
		       (select count(*) from graph_nodes where supertag in ('decision', 'reading'))
	`, document.artifact).Scan(&links, &placing, &typed); err != nil {
		t.Fatalf("count what the store holds: %v", err)
	}
	if links < targets*paragraphs || placing == 0 || typed < others+2 {
		t.Fatalf("the store holds %g links of the document, %g of the decision that a link places, and %g typed nodes, want at least %d, 1 and %d",
			links, placing, typed, targets*paragraphs, others+2)
	}

	recorder := &statementRecorder{Queryer: database.Pool}
	if _, err := unheldTypedNodes(ctx, recorder, document.artifact, IndexedVersion{RefKey: document.refKey}, time.Now(), versionNodes{refKey: document.refKey}, nil); err != nil {
		t.Fatalf("read the typed nodes: %v", err)
	}
	if len(recorder.statements) != 1 {
		t.Fatalf("the read sent %d statements, want 1", len(recorder.statements))
	}
	statement := recorder.statements[0].sql
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the plans' transaction: %v", err)
	}
	defer tx.Rollback(ctx)

	tables := []string{"text_links", "graph_nodes", "graph_tuples", "document_blocks", "asks"}
	var cleared []string
	for _, table := range tables {
		cleared = append(cleared,
			"select pg_clear_relation_stats('public', '"+table+"')",
			"select pg_clear_attribute_stats('public', '"+table+"', attname::text, false) from pg_attribute "+
				"where attrelid = 'public."+table+"'::regclass and attnum > 0 and not attisdropped")
	}
	for _, statistics := range []struct {
		name     string
		settings []string
	}{{"fresh statistics", []string{"analyze " + strings.Join(tables, ", ")}}, {"no statistics", cleared}} {
		t.Run(statistics.name, func(t *testing.T) {
			planned := func(sql string) json.RawMessage {
				return explaintest.AnalyzedGenericPlan(t, ctx, tx, "typed_read", sql,
					[]string{"uuid", "text"}, []string{"'" + document.artifact + "'", "'" + document.refKey + "'"},
					append([]string{"set local enable_seqscan = off"}, statistics.settings...)...)
			}
			check := func(plan json.RawMessage) func(testing.TB) {
				return func(t testing.TB) {
					t.Helper()
					requireTypedReads(t, plan, typed, placing)
				}
			}
			check(planned(statement))(t)
			for _, control := range []struct{ name, condition, hidden, cannotTell string }{
				{"with the links of the whole document", "l.block_id = substr(node.id, length($2) + 2)", "l.block_id || '' = substr(node.id, length($2) + 2)", "the links of one decision from those of the document"},
				{"with every node", "node.supertag in (", "node.supertag || '' in (", "the decisions and readings from every node"},
			} {
				if strings.Count(statement, control.condition) != 1 {
					t.Fatalf("the statement does not hold %q once", control.condition)
				}
				plan := planned(strings.Replace(statement, control.condition, control.hidden, 1))
				explaintest.RequireControlFails(t, "the read of the typed nodes", control.name, control.cannotTell, plan, check(plan))
			}
		})
	}
}

func requireTypedReads(t testing.TB, plan json.RawMessage, typed, placing float64) {
	t.Helper()
	const few, storedVersions = 100, 10
	read := map[string]float64{}
	for _, scan := range explaintest.ScanReads(t, plan) {
		read[scan.Relation] += scan.RowsRead
	}
	if links := read["text_links"]; links == 0 || links > storedVersions*placing {
		t.Errorf("the plan reads %g links, want those of the one decision that a link places, which has %g:\n%s", links, placing, explaintest.Outline(t, plan))
	}
	for table, most := range map[string]float64{"graph_nodes": storedVersions * typed, "document_blocks": few, "graph_tuples": few, "asks": few} {
		if rows := read[table]; rows > most {
			t.Errorf("the plan reads %g rows of %s, want at most %g:\n%s", rows, table, most, explaintest.Outline(t, plan))
		}
	}
}
