package graphstore

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A new tuple leaves its writer to its event only where the event is stored, has the same actor and names the project
// of the tuple's node, and of its far end, as its only one. Each row of the table but the first ones breaks one of these.
func TestANewTupleHoldsItsWriterWhereItsEventAloneDoesNotAnswerForIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	alice, bob := model.Actor{Kind: "user", ID: "alice"}, model.Actor{Kind: "user", ID: "bob"}
	if _, err := database.Pool.Exec(ctx, `alter table events disable trigger user`); err != nil {
		t.Fatalf("let the test state the project of an event: %v", err)
	}
	eventOf := func(subject any, targets []string, ofAnOwner bool) (id int64) {
		t.Helper()
		if err := database.Pool.QueryRow(ctx, `
			insert into events (seq, type, actor, payload, notify, subject_project, target_project_keys, target_owner_required)
			values (0, 'test.tuple', $1, '{}', false, $2, $3, $4) returning id
		`, alice, subject, targets, ofAnOwner).Scan(&id); err != nil {
			t.Fatalf("write alice's event of %v: %v", subject, err)
		}
		return id
	}
	own := eventOf("CORE", []string{"CORE"}, false)
	nodeOf := func(id, project string) {
		t.Helper()
		writeNode(t, ctx, database, blockValuesNode(id, project))
	}
	const inCore, inOther, inNone = "comment/" + blockValuesUUID + "#core", "comment/" + blockValuesUUID + "#other", "comment/" + blockValuesUUID + "#none"
	nodeOf(inCore, "CORE")
	nodeOf(inOther, "OTHER")
	nodeOf(inNone, "")
	for number, row := range []struct {
		name         string
		who          model.Actor
		event        int64
		node         string
		toKind, toID string
		holds        bool
	}{
		{"a value under its writer's own event", alice, own, inCore, KindValue, "one", false},
		{"a value under an event that names no other project", alice, eventOf("CORE", []string{}, false), inCore, KindValue, "one", false},
		{"a relation to a node of the event's project", alice, own, inCore, blockKind, inCore, false},
		{"a writer who is not the event's actor", bob, own, inCore, KindValue, "one", true},
		{"no event", alice, NoEvent, inCore, KindValue, "one", true},
		{"an event that is not stored", alice, own + 1000000, inCore, KindValue, "one", true},
		{"an event of no project", alice, eventOf(nil, []string{}, false), inCore, KindValue, "one", true},
		{"an event that names a second project", alice, eventOf("CORE", []string{"CORE", "OTHER"}, false), inCore, KindValue, "one", true},
		{"an event that names an item of an owner", alice, eventOf("CORE", []string{"CORE"}, true), inCore, KindValue, "one", true},
		{"a node of another project", alice, own, inOther, KindValue, "one", true},
		{"a node of no project", alice, own, inNone, KindValue, "one", true},
		{"a far end in another project", alice, own, inCore, blockKind, inOther, true},
		{"a far end in no project", alice, own, inCore, blockKind, inNone, true},
		{"a far end that the store does not hold", alice, own, inCore, KindIssue, "CORE-1", true},
	} {
		kind := fmt.Sprintf("probe_%d", number)
		tuple := Tuple{
			FromKind: blockKind, FromID: row.node, Kind: kind, ToKind: row.toKind, ToID: row.toID,
			At: blockValuesAt, Who: row.who, SourceEvent: row.event, Asserted: true,
		}
		runInOneTransaction(t, database, row.name, func(ctx context.Context, tx pgx.Tx) error {
			return Write(ctx, tx, nil, []Tuple{tuple})
		})
		requireWriterHeld(t, database, row.name, row.node, kind, row.holds)
		if row.holds {
			continue
		}
		held, err := History(ctx, database.Pool, blockKind, row.node, kind)
		if err != nil || len(held) != 1 || !held[0].Who.SameAs(row.who) {
			t.Errorf("%s reads back as %+v (%v), want one tuple of %+v", row.name, held, err, row.who)
		}
	}

	for number, write := range []struct {
		name string
		run  func(ctx context.Context, tx pgx.Tx, node Node) error
		kind string
	}{
		{"the arms of a caller's statement", func(ctx context.Context, tx pgx.Tx, node Node) error {
			arms, params, err := WriteArms(1, []Node{node}, nil, nil)
			if err != nil {
				return err
			}
			_, err = tx.Exec(ctx, "with "+arms+" select 1", params...)
			return err
		}, AttributeState},
		{"a fill of its project", func(ctx context.Context, tx pgx.Tx, node Node) error {
			scope := Scope{Kind: node.Kind, ID: node.ID, Project: node.Project}
			node.Project = ""
			if err := Write(ctx, tx, []Node{node}, nil); err != nil {
				return err
			}
			_, err := FillScopes(ctx, tx, []Scope{scope})
			return err
		}, AttributeProject},
		{"a move that keeps its cause", func(ctx context.Context, tx pgx.Tx, node Node) error {
			project := node.Project
			node.Project = ""
			if err := Write(ctx, tx, []Node{node}, nil); err != nil {
				return err
			}
			node.Project, node.KeepsCause = project, true
			return Write(ctx, tx, []Node{node}, nil)
		}, AttributeProject},
	} {
		for project, holds := range map[string]bool{"CORE": false, "OTHER": true} {
			node := blockValuesNode(fmt.Sprintf("comment/%s#%s-%d", blockValuesUUID, project, number), project)
			node.MadeBy, node.SourceEvent = alice, own
			what := fmt.Sprintf("%s, for a node of %s", write.name, project)
			runInOneTransaction(t, database, what, func(ctx context.Context, tx pgx.Tx) error { return write.run(ctx, tx, node) })
			requireWriterHeld(t, database, what, node.ID, write.kind, holds)
		}
	}
}

func requireWriterHeld(t *testing.T, database *store.Store, what, node, kind string, want bool) {
	t.Helper()
	var held bool
	if err := database.Pool.QueryRow(context.Background(), `
		select who is not null from graph_tuples where from_kind = $1 and from_id = $2 and kind = $3
	`, blockKind, node, kind).Scan(&held); err != nil || held != want {
		t.Errorf("%s: the %s tuple holds its writer: %t (%v), want %t", what, kind, held, err, want)
	}
}

// A block's first live and its join of its document are left to its first part_of where the same write states all three
// under one event, the join too at one time by one writer. Each later gone, live and join is stored, but for the live
// and the join that come back under the event of that part_of, which the table would refuse beside the first ones. A row
// is later than that part_of by its order, never by its time, so each gone here has the time of the placement.
// What the tuples leave out reads as the block stated it.
func TestABlocksFirstStateAndJoinAreLeftToItsFirstPlacement(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	const document, other = "BVP-1/spec", "BVP-1/other"
	for _, address := range []string{document, other} {
		writeNode(t, ctx, database, ArtifactNode(address, "BVP", "", blockValuesWho, blockValuesAt))
	}
	bob, later := model.Actor{Kind: "user", ID: "bob"}, blockValuesAt.Add(time.Minute)
	const first, second, third = blockValuesCause, blockValuesCause + 1, blockValuesCause + 2

	type step struct {
		state  string
		event  int64
		tuples []Tuple
	}
	tuple := func(kind, to string, at time.Time, who model.Actor) Tuple {
		return Tuple{Kind: kind, ToKind: KindArtifact, ToID: to, At: at, Who: who, Asserted: true}
	}
	place := tuple(TuplePartOf, document, blockValuesAt, blockValuesWho)
	join := tuple(tupleInDocument, document, blockValuesAt, blockValuesWho)
	joinLater, joinByBob := tuple(tupleInDocument, document, later, blockValuesWho), tuple(tupleInDocument, document, blockValuesAt, bob)
	leave := place
	leave.Asserted = false
	stated := tuple(AttributeState, StateLive, blockValuesAt, blockValuesWho)
	stated.ToKind = KindValue
	rows := []struct {
		name         string
		block        string
		steps        []step
		stored, left []string
	}{
		{"placed and joined", "", []step{{StateLive, first, []Tuple{join, place}}},
			[]string{"part_of@1"}, []string{"in_document@1", "live@1"}},
		{"joined to another document beside its own", "", []step{{StateLive, first, []Tuple{join, tuple(tupleInDocument, other, blockValuesAt, blockValuesWho), place}}},
			[]string{"in_document@1", "part_of@1"}, []string{"in_document@1", "live@1"}},
		{"joined at another time than its placement", "", []step{{StateLive, first, []Tuple{joinLater, place}}},
			[]string{"in_document@1", "part_of@1"}, []string{"live@1"}},
		{"joined by another writer than its placement's", "", []step{{StateLive, first, []Tuple{joinByBob, place}}},
			[]string{"in_document@1", "part_of@1"}, []string{"live@1"}},
		{"first written proposed", "", []step{{StateProposed, first, []Tuple{join, place}}},
			[]string{"in_document@1", "part_of@1", "proposed@1"}, nil},
		{"first written with a state of its own", "", []step{{StateLive, first, []Tuple{join, place, stated}}},
			[]string{"in_document@1", "part_of@1", "live@1"}, nil},
		{"joined and never placed", "", []step{{StateLive, first, []Tuple{join}}},
			[]string{"in_document@1", "live@1"}, nil},
		{"placed by a write that only ends its placement", "", []step{{StateLive, first, []Tuple{join, leave}}},
			[]string{"in_document@1", "part_of@1", "live@1"}, nil},
		{"placed and joined without an event", "", []step{{StateLive, NoEvent, []Tuple{join, place}}},
			[]string{"in_document@0", "part_of@0", "live@0"}, nil},
		{"placed, and joined under a later event", "", []step{{StateLive, first, []Tuple{place}}, {StateLive, second, []Tuple{joinLater}}},
			[]string{"part_of@1", "live@1", "in_document@2"}, nil},
		{"placed, and joined later under the same event", "", []step{{StateLive, first, []Tuple{place}}, {StateLive, first, []Tuple{joinLater}}},
			[]string{"part_of@1", "live@1", "in_document@1"}, nil},
		{"joined before the store placed it", "", []step{{StateLive, NoEvent, []Tuple{join}}, {StateLive, first, []Tuple{place}}},
			[]string{"in_document@0", "live@0", "part_of@1"}, nil},
		{"gone, and back under a later event", "", []step{{StateLive, first, []Tuple{join, place}}, {StateGone, second, nil}, {StateLive, third, []Tuple{joinLater}}},
			[]string{"part_of@1", "gone@2", "in_document@3", "live@3"}, []string{"in_document@1", "live@1"}},
		{"gone, and back under the event of its placement", "", []step{{StateLive, first, []Tuple{join, place}}, {StateGone, first, nil}, {StateLive, first, []Tuple{joinLater}}},
			[]string{"part_of@1", "gone@1"}, []string{"in_document@1", "live@1"}},
		{"moved", "", []step{{StateLive, first, []Tuple{join, place}}, {StateLive, second, []Tuple{leave, tuple(TuplePartOf, other, later, bob)}}},
			[]string{"part_of@1", "part_of@2", "part_of@2"}, []string{"in_document@1", "live@1"}},
		{"joined to a document that is not its own", "BVP-1/other#", []step{{StateLive, first, []Tuple{join, place}}},
			[]string{"in_document@1", "part_of@1", "live@1"}, nil},
		{"of a comment", "comment/" + blockValuesUUID + "#", []step{{StateLive, first, []Tuple{join, place}}},
			[]string{"in_document@1", "part_of@1", "live@1"}, nil},
	}
	for path, write := range map[string]func(ctx context.Context, tx pgx.Tx, node Node, tuples []Tuple) error{
		"write": func(ctx context.Context, tx pgx.Tx, node Node, tuples []Tuple) error {
			return Write(ctx, tx, []Node{node}, tuples)
		},
		"caused": func(ctx context.Context, tx pgx.Tx, node Node, tuples []Tuple) error {
			event := node.SourceEvent
			for index := range tuples {
				tuples[index].SourceEvent = NoEvent
			}
			uncaused := PlanUncaused([]Node{node}, tuples)
			if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
				QueueNodes(b, uncaused)
				return nil
			}); err != nil {
				return err
			}
			return Caused(ctx, tx, uncaused, event)
		},
	} {
		for number, row := range rows {
			if row.block == "" {
				row.block = document + "#"
			}
			id := fmt.Sprintf("%s%s-%d", row.block, path, number)
			for index, step := range row.steps {
				node := blockValuesNode(id, "")
				node.State, node.SourceEvent = step.state, step.event
				if index > 0 && step.state != StateGone {
					node.MadeAt = later
				}
				tuples := slices.Clone(step.tuples)
				for at := range tuples {
					tuples[at].FromKind, tuples[at].FromID, tuples[at].SourceEvent = blockKind, id, step.event
				}
				runInOneTransaction(t, database, fmt.Sprintf("step %d of a block %s", index+1, row.name), func(ctx context.Context, tx pgx.Tx) error {
					return write(ctx, tx, node, tuples)
				})
			}
			for what, read := range map[string]struct {
				rows string
				want []string
			}{
				"stores":              {`select seq, from_id, kind, to_id, source_event from graph_tuples where from_kind = 'block'`, row.stored},
				"leaves to a part_of": {`select seq, from_id, kind, to_id, source_event from (` + storetest.PlacementRowsSQL + `) given`, row.left},
			} {
				got := blockRows(t, database, read.rows, id)
				if !slices.Equal(got, read.want) {
					t.Errorf("a block %s, written by %s, %s %v, want %v", row.name, path, what, got, read.want)
				}
			}
			if node, found, err := ReadAnyNode(ctx, database.Pool, blockKind, id); err != nil || !found || node.State != row.steps[len(row.steps)-1].state {
				t.Errorf("the row of a block %s, written by %s, reads %+v (found %t, %v), want the state of its last write", row.name, path, node, found, err)
			}
		}
	}
}

func blockRows(t *testing.T, database *store.Store, rows, id string) []string {
	t.Helper()
	read, err := database.Pool.Query(context.Background(), `
		select case kind when 'state' then to_id else kind end || '@' || case source_event when 0 then 0 else source_event - $2 + 1 end
		from (`+rows+`) held where from_id = $1 and kind in ('state', 'in_document', 'part_of') order by seq, kind
	`, id, blockValuesCause)
	if err != nil {
		t.Fatalf("read the rows of %s: %v", id, err)
	}
	held, err := pgx.CollectRows(read, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the rows of %s: %v", id, err)
	}
	return held
}
