package graphstore

import (
	"context"
	"fmt"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

type step struct {
	value string
	far   string
	at    time.Time
	who   model.Actor
	event int64
}

type loggedTuple struct {
	seq                    int64
	fromKind, fromID, kind string
	toKind, toID           string
	at                     time.Time
	who                    string
	sourceEvent            int64
	legacySourceSeq        *int64
	asserted               bool
}

type historyShape struct {
	fromKind, fromID string
	at               time.Time
	who              model.Actor
	sourceEvent      int64
	legacySourceSeq  *int64
	asserted         bool
	farEndSet        bool
}

func shapeOf(tuple Tuple) historyShape {
	return historyShape{
		fromKind:        tuple.FromKind,
		fromID:          tuple.FromID,
		at:              tuple.At.UTC(),
		who:             tuple.Who,
		sourceEvent:     tuple.SourceEvent,
		legacySourceSeq: tuple.LegacySourceSeq,
		asserted:        tuple.Asserted,
		farEndSet:       tuple.ToKind != "" && tuple.ToID != "",
	}
}

// An attribute's history and a relation's are one read: History serves both, and a caller cannot
// tell from the answer which of the two it asked for. The test changes one attribute of one node
// three times and one relation of that node three times, each pair in one write, then reads both
// histories and compares them field by field. It also holds the two rules the store rests on: the
// node row carries the newest value of the attribute, and no statement of the run ever rewrote or
// removed a tuple.
func TestAnAttributeHistoryReadsBackAsARelationHistoryDoes(t *testing.T) {
	ctx := context.Background()
	pool := storetest.Open(t).Pool

	const (
		nodeKind  = "block"
		nodeID    = "CORE/plan#b1"
		attribute = "text"
		relation  = "in_document"
	)
	start := time.Now().UTC().Truncate(time.Microsecond)
	steps := []step{
		{value: "the block as it was first written", far: "CORE/plan", at: start,
			who: model.Actor{Kind: "user", ID: "alice"}, event: 11},
		{value: "the block after Bob rewrote its first line", far: "CORE/plan-v2", at: start.Add(time.Minute),
			who: model.Actor{Kind: "user", ID: "bob"}, event: 12},
		{value: "the block as the agent left it", far: "CORE/plan-v3", at: start.Add(2 * time.Minute),
			who: model.Actor{Kind: "session", ID: "session-0123456789abcdef"}, event: 13},
	}
	var document string
	if _, err := pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice')`); err != nil {
		t.Fatalf("write project CORE: %v", err)
	}
	if err := pool.QueryRow(ctx, `
		insert into artifacts (project_key, slug, name, kind, created_by)
		values ('CORE', 'plan', 'plan.md', 'doc', '{"kind":"user","id":"alice"}')
		returning id::text
	`).Scan(&document); err != nil {
		t.Fatalf("write the document CORE/plan: %v", err)
	}

	before := readTupleLog(t, ctx, pool)
	for number, written := range steps {
		projectedIn := ""
		if number == 0 {
			projectedIn = document
		}
		writeStep(t, ctx, pool, nodeKind, nodeID, attribute, relation, written, projectedIn)
		after := readTupleLog(t, ctx, pool)
		stated := 2
		if number == 0 {
			stated = 4
		}
		if len(after) != len(before)+stated {
			t.Fatalf("step %d: the log holds %d tuples, want %d", number+1, len(after), len(before)+stated)
		}
		if highestSeq(after) <= highestSeq(before) {
			t.Fatalf("step %d: the highest sequence is %d, want it above %d",
				number+1, highestSeq(after), highestSeq(before))
		}
		if len(before) > 0 && !reflect.DeepEqual(after[:len(before)], before) {
			t.Fatalf("step %d: the tuples written before it changed:\nbefore %+v\nafter  %+v",
				number+1, before, after[:len(before)])
		}
		before = after
	}

	attributeHistory, err := History(ctx, pool, nodeKind, nodeID, attribute)
	if err != nil {
		t.Fatalf("read the attribute's history: %v", err)
	}
	relationHistory, err := History(ctx, pool, nodeKind, nodeID, relation)
	if err != nil {
		t.Fatalf("read the relation's history: %v", err)
	}
	if len(attributeHistory) != len(steps) || len(relationHistory) != len(steps) {
		t.Fatalf("the histories hold %d values and %d far ends, want %d of each",
			len(attributeHistory), len(relationHistory), len(steps))
	}
	for number, written := range steps {
		value, far := attributeHistory[number], relationHistory[number]
		if value.ToKind != KindValue || value.ToID != written.value {
			t.Errorf("value %d is %s/%q, want %s/%q", number+1, value.ToKind, value.ToID, KindValue, written.value)
		}
		if !value.At.Equal(written.at) || !value.Who.SameAs(written.who) || value.SourceEvent != written.event {
			t.Errorf("value %d was written at %s by %+v under event %d, want %s, %+v and %d",
				number+1, value.At, value.Who, value.SourceEvent, written.at, written.who, written.event)
		}
		if far.ToKind != "artifact" || far.ToID != written.far {
			t.Errorf("far end %d is %s/%q, want artifact/%q", number+1, far.ToKind, far.ToID, written.far)
		}
		if valueShape, farShape := shapeOf(value), shapeOf(far); !reflect.DeepEqual(valueShape, farShape) {
			t.Errorf("tuple %d reads back differently as an attribute and as a relation:\nattribute %+v\nrelation  %+v",
				number+1, valueShape, farShape)
		}
	}

	newest := steps[len(steps)-1].value
	var projected string
	if err := pool.QueryRow(ctx,
		`select attributes->>$3 from graph_nodes where kind = $1 and id = $2`,
		nodeKind, nodeID, attribute).Scan(&projected); err != nil {
		t.Fatalf("read the node's attributes column: %v", err)
	}
	if projected != newest {
		t.Errorf("graph_nodes.attributes holds %q for %s, want the newest value %q", projected, attribute, newest)
	}
	node, found, err := ReadNode[testBlockAttributes](ctx, pool, nodeKind, nodeID)
	if err != nil || !found {
		t.Fatalf("read the node: found %v, %v", found, err)
	}
	if got := node.Attributes.(testBlockAttributes).Text; got != newest {
		t.Errorf("the node reads back with %s %q, want %q", attribute, got, newest)
	}

	for _, written := range steps {
		var edges int
		if err := pool.QueryRow(ctx, `
			select count(*) from graph_edges
			where from_kind = $1 and from_id = $2 and kind = 'part_of' and to_kind = 'artifact' and to_id = $3`,
			nodeKind, nodeID, written.far).Scan(&edges); err != nil {
			t.Fatalf("read graph_edges for the far end %q: %v", written.far, err)
		}
		if edges != 1 {
			t.Errorf("graph_edges holds %d part_of edges from %s/%s to artifact/%q, want the one its %s tuple states: the tuple arm answers that relation",
				edges, nodeKind, nodeID, written.far, relation)
		}
	}
	for _, written := range steps {
		var edges int
		if err := pool.QueryRow(ctx, `select count(*) from graph_edges where to_id = $1`, written.value).Scan(&edges); err != nil {
			t.Fatalf("read graph_edges for the value %q: %v", written.value, err)
		}
		if edges != 0 {
			t.Errorf("graph_edges holds %d edges whose far end is the value %q, want none: the tuple arm excludes a literal far end",
				edges, written.value)
		}
	}
}

type testBlockAttributes struct {
	Text string `json:"text"`
}

func (testBlockAttributes) HasSupertag(name string) bool { return name == "block" }

func writeStep(t *testing.T, ctx context.Context, pool *store.Pool, nodeKind, nodeID, attribute, relation string, written step, projectedIn string) {
	t.Helper()
	node := Node{
		Kind: nodeKind, ID: nodeID, Supertag: "block",
		Visibility: VisibilityProject, State: StateLive,
		Attributes: testBlockAttributes{Text: written.value},
		MadeAt:     written.at, MadeBy: written.who, SourceEvent: written.event,
	}
	tuples := []Tuple{
		{FromKind: nodeKind, FromID: nodeID, Kind: attribute, ToKind: KindValue, ToID: written.value,
			At: written.at, Who: written.who, SourceEvent: written.event, Asserted: true},
		{FromKind: nodeKind, FromID: nodeID, Kind: relation, ToKind: "artifact", ToID: written.far,
			At: written.at, Who: written.who, SourceEvent: written.event, Asserted: true},
	}
	what := fmt.Sprintf("the step written at %s", written.at)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin %s: %v", what, err)
	}
	defer tx.Rollback(ctx)
	if err := Write(ctx, tx, []Node{node}, tuples); err != nil {
		t.Fatalf("write %s: %v", what, err)
	}
	if projectedIn != "" {
		if _, err := tx.Exec(ctx, `
			insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at, node_kind, node_address)
			values ($1::uuid, 'b1', $2, 'paragraph', '', $3, 1, $4, $5, $2)
		`, projectedIn, nodeID, written.value, written.at, nodeKind); err != nil {
			t.Fatalf("write the document_blocks row of %s in %s: %v", nodeID, what, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit %s: %v", what, err)
	}
}

func readTupleLog(t *testing.T, ctx context.Context, pool *store.Pool) []loggedTuple {
	t.Helper()
	rows, err := pool.Query(ctx, `
		select seq, from_kind, from_id, kind, to_kind, to_id, at, who::text, source_event, legacy_source_seq, asserted
		from graph_tuples order by seq`)
	if err != nil {
		t.Fatalf("read the tuple log: %v", err)
	}
	defer rows.Close()
	var log []loggedTuple
	for rows.Next() {
		var row loggedTuple
		if err := rows.Scan(&row.seq, &row.fromKind, &row.fromID, &row.kind, &row.toKind, &row.toID,
			&row.at, &row.who, &row.sourceEvent, &row.legacySourceSeq, &row.asserted); err != nil {
			t.Fatalf("read the tuple log: %v", err)
		}
		log = append(log, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the tuple log: %v", err)
	}
	return log
}

func highestSeq(log []loggedTuple) int64 {
	if len(log) == 0 {
		return 0
	}
	return log[len(log)-1].seq
}
