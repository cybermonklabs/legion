package docs

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	historyFirst = ":::callout{#holder kind=\"note\" title=\"\"}\nThe block that later holds the subject.\n:::\n\n" +
		":::callout{#subject kind=\"note\" title=\"\"}\nThe block whose history this test reads.\n:::\n"
	historyDropped = ":::callout{#holder kind=\"note\" title=\"\"}\nThe block that later holds the subject.\n:::\n"
	historyMoved   = "::::callout{#holder kind=\"note\" title=\"\"}\nThe block that later holds the subject.\n\n" +
		":::callout{#subject kind=\"note\" title=\"\"}\nThe block whose history this test reads.\n:::\n\n::::\n"
	historyLeaver   = "\n:::callout{#leaver kind=\"note\" title=\"\"}\nThe block that the last version drops.\n:::\n"
	historyReturner = "\n:::callout{#returner kind=\"note\" title=\"\"}\nThe block that a version drops and the next one brings back.\n:::\n"
)

type storedTuple struct {
	seq                    int64
	fromKind, fromID, kind string
	toKind, toID           string
	at                     time.Time
	who                    string
	sourceEvent            int64
	legacySourceSeq        *int64
	asserted               bool
	xmin                   string
}

func storedTupleLog(t *testing.T, database *store.Store) []storedTuple {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select seq, from_kind, from_id, kind, to_kind, to_id, at, coalesce(who::text, ''), source_event, legacy_source_seq, asserted, xmin::text
		from graph_tuples order by seq`)
	if err != nil {
		t.Fatalf("read the tuple log: %v", err)
	}
	defer rows.Close()
	var log []storedTuple
	for rows.Next() {
		var row storedTuple
		if err := rows.Scan(&row.seq, &row.fromKind, &row.fromID, &row.kind, &row.toKind, &row.toID,
			&row.at, &row.who, &row.sourceEvent, &row.legacySourceSeq, &row.asserted, &row.xmin); err != nil {
			t.Fatalf("read the tuple log: %v", err)
		}
		log = append(log, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the tuple log: %v", err)
	}
	return log
}

func requireOnlyAppended(t *testing.T, step string, before, after []storedTuple) {
	t.Helper()
	highest := func(log []storedTuple) int64 {
		if len(log) == 0 {
			return 0
		}
		return log[len(log)-1].seq
	}
	if len(after) < len(before) || highest(after) < highest(before) {
		t.Fatalf("%s: the tuple log went from %d rows up to sequence %d to %d rows up to sequence %d: a row was deleted",
			step, len(before), highest(before), len(after), highest(after))
	}
	for index := range before {
		if !reflect.DeepEqual(after[index], before[index]) {
			t.Fatalf("%s: tuple %d was rewritten from %+v to %+v: no statement may update or delete a tuple row",
				step, before[index].seq, before[index], after[index])
		}
	}
	t.Logf("%s appended %d tuples, up to sequence %d", step, len(after)-len(before), highest(after))
}

type versionCause struct {
	number int
	at     time.Time
	writer model.Actor
	event  int64
}

func causeOfVersion(t *testing.T, database *store.Store, artifactID string, number int, event int64) versionCause {
	t.Helper()
	cause := versionCause{number: number, event: event}
	var authors []byte
	if err := database.Pool.QueryRow(context.Background(), `
		select created_at, authors from artifact_versions where artifact_id = $1 and number = $2
	`, artifactID, number).Scan(&cause.at, &authors); err != nil {
		t.Fatalf("read version %d of %s: %v", number, artifactID, err)
	}
	var writers []model.Actor
	if err := json.Unmarshal(authors, &writers); err != nil || len(writers) == 0 {
		t.Fatalf("version %d of %s records the authors %s (%v), want a writer", number, artifactID, authors, err)
	}
	cause.writer = writers[0]
	return cause
}

type tupleShape struct {
	fromKind, fromID string
	farEndSet        bool
	atSet            bool
	writerSet        bool
	causeSet         bool
	legacySeqSet     bool
}

func shapeOfTuple(tuple graphstore.Tuple) tupleShape {
	return tupleShape{
		fromKind:     tuple.FromKind,
		fromID:       tuple.FromID,
		farEndSet:    tuple.ToKind != "" && tuple.ToID != "",
		atSet:        !tuple.At.IsZero(),
		writerSet:    tuple.Who.Kind != "" && tuple.Who.ID != "",
		causeSet:     tuple.SourceEvent != graphstore.NoEvent,
		legacySeqSet: tuple.LegacySourceSeq != nil,
	}
}

func requireStatedBy(t *testing.T, what string, tuple graphstore.Tuple, cause versionCause) {
	t.Helper()
	if !tuple.At.Equal(cause.at) || !tuple.Who.SameAs(cause.writer) || tuple.SourceEvent != cause.event {
		t.Errorf("%s was stated at %s by %+v under event %d, want version %d's time %s, writer %+v and event %d",
			what, tuple.At, tuple.Who, tuple.SourceEvent, cause.number, cause.at, cause.writer, cause.event)
	}
}

func TestAnAttributeHistoryWrittenByTheBlockIndexReadsBackAsARelationHistoryDoes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, service := blockIndexService(t)

	log := storedTupleLog(t, database)
	document := writeDocumentThroughTheRequestPath(t, service, database, "history", historyFirst)
	settle(t, database, document)
	after := storedTupleLog(t, database)
	requireOnlyAppended(t, "the request that writes version 1", log, after)
	log = after
	var created int64
	if err := database.Pool.QueryRow(ctx, `
		select id from events where type = 'artifact.created' and payload->'artifact'->>'id' = $1
	`, document).Scan(&created); err != nil {
		t.Fatalf("read the event that recorded version 1: %v", err)
	}
	causes := []versionCause{causeOfVersion(t, database, document, 1, created)}
	if stands := blockIndexAt(t, database, document); stands == nil || *stands != 1 {
		t.Fatalf("the request left the document's blocks at %s, want version 1 indexed in the request", standsText(stands))
	}
	subject, holder := blockAddress(t, database, document, "subject"), blockAddress(t, database, document, "holder")
	var refKey string
	if err := database.Pool.QueryRow(ctx, `select ref_key from artifacts where id = $1`, document).Scan(&refKey); err != nil {
		t.Fatalf("read the document's address: %v", err)
	}

	for _, step := range []struct{ what, markdown string }{
		{"version 2, which drops subject", historyDropped},
		{"version 3, which brings subject back", historyFirst},
		{"version 4, which moves subject under holder", historyMoved},
	} {
		if _, err := joinedReplaceText(service, document, step.markdown, model.Actor{Kind: "user", ID: "alice"}); err != nil {
			t.Fatalf("edit the document %s records: %v", step.what, err)
		}
		written, event := writeVersionThroughTheRealPath(t, service, document, step.what)
		after := storedTupleLog(t, database)
		requireOnlyAppended(t, step.what, log, after)
		log = after
		causes = append(causes, causeOfVersion(t, database, document, written.Version.Number, event))
	}
	if causes[3].number != 4 {
		t.Fatalf("the last version written is %d, want 4", causes[3].number)
	}

	attribute, err := graphstore.History(ctx, database.Pool, refs.BlockNodeKind, subject, "state")
	if err != nil {
		t.Fatalf("read the history of %s's state: %v", subject, err)
	}
	relation, err := graphstore.History(ctx, database.Pool, refs.BlockNodeKind, subject, graphstore.TuplePartOf)
	if err != nil {
		t.Fatalf("read the history of %s's part_of: %v", subject, err)
	}
	if len(attribute) != 2 || len(relation) != 3 {
		t.Fatalf("%s's histories hold %d state values and %d part_of tuples, want two, none of them version 1's, and three:\nstate   %+v\npart_of %+v",
			subject, len(attribute), len(relation), attribute, relation)
	}

	for index, want := range []struct {
		value string
		cause versionCause
	}{
		{graphstore.StateGone, causes[1]},
		{graphstore.StateLive, causes[2]},
	} {
		value := attribute[index]
		if value.ToKind != graphstore.KindValue || value.ToID != want.value || !value.Asserted {
			t.Errorf("state value %d of %s is %s/%q (asserted %t), want the value %q", index+1, subject, value.ToKind, value.ToID, value.Asserted, want.value)
		}
		requireStatedBy(t, "state value "+want.value+" of "+subject, value, want.cause)
	}
	for index, want := range []struct {
		toKind, toID string
		asserted     bool
		cause        versionCause
	}{
		{"artifact", refKey, true, causes[0]},
		{"artifact", refKey, false, causes[3]},
		{refs.BlockNodeKind, holder, true, causes[3]},
	} {
		far := relation[index]
		if far.ToKind != want.toKind || far.ToID != want.toID || far.Asserted != want.asserted {
			t.Errorf("part_of tuple %d of %s is %s/%s (asserted %t), want %s/%s (asserted %t)",
				index+1, subject, far.ToKind, far.ToID, far.Asserted, want.toKind, want.toID, want.asserted)
		}
		requireStatedBy(t, "part_of tuple of "+subject+" to "+want.toKind+"/"+want.toID, far, want.cause)
	}
	for index := range attribute {
		if value, far := shapeOfTuple(attribute[index]), shapeOfTuple(relation[index]); value != far {
			t.Errorf("row %d reads back differently as an attribute and as a relation:\nattribute %+v\nrelation  %+v",
				index+1, value, far)
		}
	}
	for _, history := range [][]graphstore.Tuple{attribute, relation} {
		for index := 1; index < len(history); index++ {
			if history[index].Seq <= history[index-1].Seq || history[index].At.Before(history[index-1].At) {
				t.Errorf("%s history row %d (tuple %d at %s) does not follow row %d (tuple %d at %s)",
					history[index].Kind, index+1, history[index].Seq, history[index].At,
					index, history[index-1].Seq, history[index-1].At)
			}
		}
	}

	node, found, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, database.Pool, refs.BlockNodeKind, subject)
	if err != nil || !found {
		t.Fatalf("read the node of %s: found %t, %v", subject, found, err)
	}
	if newest := attribute[len(attribute)-1].ToID; node.State != newest {
		t.Errorf("graph_nodes.state holds %q for %s, want the newest value %q", node.State, subject, newest)
	}

	var edges, literals int
	if err := database.Pool.QueryRow(ctx, `
		select count(*) filter (where kind = 'part_of' and to_kind = 'artifact' and to_id = $3),
		       count(*) filter (where to_kind = $4 or to_id = any($5))
		from graph_edges where from_kind = $1 and from_id = $2
	`, refs.BlockNodeKind, subject, refKey, graphstore.KindValue,
		[]string{graphstore.StateLive, graphstore.StateGone, graphstore.VisibilityProject}).Scan(&edges, &literals); err != nil {
		t.Fatalf("read the edges of %s: %v", subject, err)
	}
	if edges != 1 {
		t.Errorf("graph_edges holds %d edges from %s to its document %s, want the one its document_blocks row holds",
			edges, subject, refKey)
	}
	if literals != 0 {
		t.Errorf("graph_edges holds %d edges from %s whose far end is a value, want none: the tuple arm excludes a literal far end", literals, subject)
	}
}

// The versions store their rows in the shorter form. The store is read with each row in full, then with some rows of
// each document in the shorter form, and then without each row that another row holds: the first in_document of a
// block whose first part_of has the same event, time and writer, its first state, live, and the writer of a tuple
// whose event has the same actor. Every read answers the same, to a reader of the private project and to one who may
// not see it, over a block that moved, two that came back, one that is gone and a document whose blocks a tick
// indexed after its version was written. The census finds no difference, and the backfill writes nothing back. At
// last a version reads the blocks that the store holds, with and without a join.
func TestEveryReadAnswersAStoreWithoutTheRowsThatAnotherRowHolds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, service := blockIndexService(t)
	late := createOwedDocument(t, database, service, "CORE-1", "", "late", historyFirst, "")
	settle(t, database, late)
	if _, err := recordIssueEvent(ctx, database.Pool, "CORE-1", "artifact.version", aliceActor, versionEventPayload(t, late, "late.md", 1)); err != nil {
		t.Fatal(err)
	}
	if tick := reconcileBlockIndex(t, service, ""); tick.Documents != 1 {
		t.Fatalf("the tick indexed %d documents, want the late one", tick.Documents)
	}
	document := writeDocumentThroughTheRequestPath(t, service, database, "history", historyFirst+historyLeaver+historyReturner)
	settle(t, database, document)
	blocks := []refs.DocumentBlock{
		{ArtifactID: document, BlockID: "holder"}, {ArtifactID: document, BlockID: "subject"},
		{ArtifactID: document, BlockID: "leaver"}, {ArtifactID: document, BlockID: "returner"},
		{ArtifactID: late, BlockID: "holder"}, {ArtifactID: late, BlockID: "subject"},
	}
	addresses := make([]string, len(blocks))
	for index, block := range blocks {
		addresses[index] = blockAddress(t, database, block.ArtifactID, block.BlockID)
	}
	documents := []string{"CORE-1/history", "CORE-1/late"}
	for _, step := range []struct{ what, markdown string }{
		{"version 2, which drops subject and returner", historyDropped + historyLeaver},
		{"version 3, which brings both back", historyFirst + historyLeaver + historyReturner},
		{"version 4, which moves subject under holder and drops leaver", historyMoved + historyReturner},
	} {
		if _, err := joinedReplaceText(service, document, step.markdown, model.Actor{Kind: "user", ID: "alice"}); err != nil {
			t.Fatalf("edit the document %s records: %v", step.what, err)
		}
		writeVersionThroughTheRealPath(t, service, document, step.what)
	}
	if _, err := database.Pool.Exec(ctx, `update projects set owner = 'alice', visibility = 'private' where key = 'CORE'`); err != nil {
		t.Fatalf("make the document's project private: %v", err)
	}
	insider := model.Actor{Kind: "user", ID: "alice", Viewer: &model.Viewer{Person: "alice", AtOwnSignIn: true, Open: true, AnyPrivate: true, Sees: []string{"CORE"}}}
	outsider := model.Actor{Kind: "user", ID: "bob", Viewer: &model.Viewer{Person: "bob", AtOwnSignIn: true, Open: true, AnyPrivate: true, Sees: []string{"OTHER"}}}

	read := func() map[string]string {
		t.Helper()
		answers := map[string]string{}
		record := func(what string, answer any, err error) {
			t.Helper()
			if err != nil {
				t.Fatalf("read %s: %v", what, err)
			}
			text, err := json.Marshal(answer)
			if err != nil {
				t.Fatalf("write down %s: %v", what, err)
			}
			answers[what] = string(text)
		}
		tuples := func(what string, held []graphstore.Tuple, err error) {
			t.Helper()
			stated := []graphstore.Tuple{}
			for _, tuple := range held {
				if tuple.Kind != refs.TupleInDocument {
					stated = append(stated, tuple)
				}
			}
			record(what, stated, err)
		}
		for index, address := range addresses {
			held, err := graphstore.CurrentOut(ctx, database.Pool, refs.BlockNodeKind, address, nil)
			tuples("the current tuples out of "+address, held, err)
			held, err = graphstore.History(ctx, database.Pool, refs.BlockNodeKind, address, graphstore.TuplePartOf)
			tuples("the part_of history of "+address, held, err)
			held, err = graphstore.History(ctx, database.Pool, refs.BlockNodeKind, address, graphstore.AttributeState)
			if len(held) > 0 && held[0].ToID == graphstore.StateLive {
				held = held[1:]
			}
			tuples("the state history of "+address+" after its first live", held, err)
			for version := 1; version <= 4; version++ {
				text, inside, stated, err := refs.OutermostContainerAt(ctx, database.Pool, blocks[index], version)
				record(fmt.Sprintf("the container of %s at version %d", address, version), []any{text, inside, stated}, err)
			}
		}
		for _, refKey := range documents {
			held, err := graphstore.CurrentIn(ctx, database.Pool, graphstore.KindArtifact, refKey, nil)
			tuples("the current tuples into "+refKey, held, err)
		}
		var edges []string
		for _, row := range graphEdgeRows(t, database, "graph_edges") {
			edges = append(edges, row.String())
		}
		record("graph_edges", edges, nil)
		for _, reader := range []model.Actor{insider, outsider} {
			counts, err := refs.BacklinkCounts(ctx, database.Pool, reader, graphstore.KindArtifact, documents, nil)
			record("the documents' backlink counts for "+reader.ID, counts, err)
			for _, refKey := range documents {
				into, err := refs.Edges(ctx, database.Pool, reader, refs.Query{Direction: "in", Kind: graphstore.KindArtifact, ID: refKey})
				record("the edges into "+refKey+" for "+reader.ID, into, err)
			}
			for _, address := range addresses {
				out, err := refs.Edges(ctx, database.Pool, reader, refs.Query{Direction: "out", Kind: refs.BlockNodeKind, ID: address})
				record("the edges out of "+address+" for "+reader.ID, out, err)
			}
		}
		for _, kind := range takeStoreCensus(t, database).Kinds {
			if kind.RowDifferences+kind.NodeDifferences != 0 && kind.Kind == refs.BlockNodeKind {
				t.Errorf("the census finds differences of kind %s: %+v and %+v", kind.Kind, kind.ReportedRows, kind.ReportedNodes)
			}
			record("the census of "+kind.Kind, []int64{kind.Rows, kind.Nodes, kind.RowDifferences, kind.NodeDifferences}, nil)
		}
		return answers
	}

	backfill := func() {
		t.Helper()
		if _, err := graphcensus.Backfill(ctx, database, io.Discard); err != nil {
			t.Fatalf("backfill the store: %v", err)
		}
	}
	requireTheShorterForm := func(written string) {
		t.Helper()
		for _, keeps := range []struct {
			kind, which string
			want        []int
		}{
			{refs.TupleInDocument, "each return, and each join whose time is not its part_of's", []int{0, 1, 0, 1, 1, 1}},
			{graphstore.AttributeState, "each state gone and each return", []int{0, 2, 1, 2, 0, 0}},
		} {
			kept := make([]int, len(addresses))
			for index, address := range addresses {
				held, err := graphstore.History(ctx, database.Pool, refs.BlockNodeKind, address, keeps.kind)
				if err != nil {
					t.Fatalf("read the %s tuples of %s: %v", keeps.kind, address, err)
				}
				kept[index] = len(held)
			}
			if !slices.Equal(kept, keeps.want) {
				t.Fatalf("the blocks %v keep %v %s tuples %s, want %v: %s", addresses, kept, keeps.kind, written, keeps.want, keeps.which)
			}
		}
	}
	requireTheShorterForm("as the versions wrote them")
	storetest.StoreRowsWhole(t, database)
	backfill()
	whole := read()
	for _, proof := range []struct{ read, answer string }{
		{"the documents' backlink counts for alice", `{"CORE-1/history":6,"CORE-1/late":4}`},
		{"the container of " + addresses[1] + " at version 3", `["",false,true]`},
	} {
		if whole[proof.read] != proof.answer {
			t.Errorf("%s is %s, want %s", proof.read, whole[proof.read], proof.answer)
		}
	}
	for _, refKey := range documents {
		if hers, his := whole["the edges into "+refKey+" for alice"], whole["the edges into "+refKey+" for bob"]; hers == "[]" || his != "[]" {
			t.Errorf("the edges into %s are %s for alice and %s for bob, want some for alice and none for bob, who may not see the project", refKey, hers, his)
		}
	}
	for _, want := range []struct {
		document, blocks    string
		placed              int
		joinedLater         string
		afterTheirPlacement int
	}{
		{"CORE-1/history", "holder, subject and returner, each with its paragraph", 3 * 2, "subject and returner, whose paragraphs come back as new blocks", 2},
		{"CORE-1/late", "holder and subject, each with its paragraph", 2 * 2, "all of them, which a later tick indexed", 2 * 2},
	} {
		var placed, atTheirJoin, afterTheirPlacement int
		if err := database.Pool.QueryRow(ctx, `
			select count(*),
			       count(*) filter (where edge.created_at = (select max(j.at) from graph_tuples j where j.from_kind = 'block' and j.from_id = edge.from_id and j.kind = 'in_document')),
			       count(*) filter (where edge.created_at > (select min(p.at) from graph_tuples p where p.from_kind = 'block' and p.from_id = edge.from_id and p.kind = 'part_of'))
			from graph_edges edge where edge.from_kind = 'block' and edge.kind = 'part_of' and edge.to_kind = 'artifact' and edge.to_id = $1
		`, want.document).Scan(&placed, &atTheirJoin, &afterTheirPlacement); err != nil || placed != want.placed || atTheirJoin != placed || afterTheirPlacement != want.afterTheirPlacement {
			t.Errorf("the view places %d blocks in %s, %d at the time of their newest join and %d after their first part_of (%v), want %d (%s), each at its newest join, and %d after its first part_of (%s)",
				placed, want.document, atTheirJoin, afterTheirPlacement, err, want.placed, want.blocks, want.afterTheirPlacement, want.joinedLater)
		}
	}
	requireTheSame := func(form string, answers map[string]string) {
		t.Helper()
		for _, what := range slices.Sorted(maps.Keys(whole)) {
			if answers[what] != whole[what] {
				t.Errorf("%s is\n%s\n%s, want it as with every row whole\n%s", what, answers[what], form, whole[what])
			}
		}
	}

	storetest.LeaveWritersToEvents(t, database)
	storetest.ReturnEverySecondWriter(t, database)
	storetest.LeaveFirstRowsToPlacements(t, database, addresses[0], addresses[3])
	requireTheSame("with whole and shorter rows in one document", read())

	storetest.LeaveWritersToEvents(t, database)
	storetest.LeaveFirstRowsToPlacements(t, database)
	requireTheShorterForm("once the rows that another row holds are taken away")
	shortened := storedTupleLog(t, database)
	requireTheSame("without the rows that another row holds", read())
	backfill()
	if after := storedTupleLog(t, database); !reflect.DeepEqual(after, shortened) {
		t.Errorf("the census and the backfill left %d tuples where %d stood, want the log as it was", len(after), len(shortened))
	}

	for _, drop := range []struct {
		document, markdown string
		blocks             []string
	}{
		{document, historyReturner, []string{"holder", "subject"}},
		{late, historyDropped, []string{"subject"}},
	} {
		if tag, err := database.Pool.Exec(ctx, `delete from document_blocks where artifact_id = $1 and block_id = any($2)`,
			drop.document, drop.blocks); err != nil || tag.RowsAffected() != int64(len(drop.blocks)) {
			t.Fatalf("drop the rows of %v and leave their nodes: %d rows, %v", drop.blocks, tag.RowsAffected(), err)
		}
		oweTheNewerRule(t, database, drop.document)
		writeNextVersionAsThisBuild(t, service, drop.document, drop.markdown)
		for index, block := range blocks {
			if block.ArtifactID != drop.document || !slices.Contains(drop.blocks, block.BlockID) {
				continue
			}
			if state := nodeState(t, database, addresses[index]); state != graphstore.StateGone {
				t.Errorf("the node of %s is %q after a version without it, want it gone: the store still held it", addresses[index], state)
			}
		}
	}
}
