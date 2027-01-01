package graphcensus

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func olderPodRun(t *testing.T, database *store.Store, author model.Actor, project, words string, frames ...string) string {
	t.Helper()
	ctx := context.Background()
	recorded, err := json.Marshal(author.Recorded())
	if err != nil {
		t.Fatalf("encode the author of %q: %v", words, err)
	}
	var id string
	if err := database.Pool.QueryRow(ctx, `
		insert into going_requests (author, project, words, ends_at)
		values ($1::jsonb, $2, $3, now() + interval '30 seconds')
		returning id::text
	`, recorded, project, words).Scan(&id); err != nil {
		t.Fatalf("record the run %q as an older pod does: %v", words, err)
	}
	for index, text := range frames {
		appendOlderPodFrame(t, database, id, index+1, text)
	}
	return id
}

func appendOlderPodFrame(t *testing.T, database *store.Store, run string, sequence int, text string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into going_events (request_id, sequence, name, data) values ($1::uuid, $2, 'text', to_jsonb($3::text))
	`, run, sequence, text); err != nil {
		t.Fatalf("append frame %d of run %s as an older pod does: %v", sequence, run, err)
	}
}

func giveRunItsNode(t *testing.T, database *store.Store, run string) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the node of run %s: %v", run, err)
	}
	defer tx.Rollback(ctx)
	if held, err := graphstore.WriteRun(ctx, tx, run); err != nil || !held {
		t.Fatalf("write the node of run %s: held %t, %v", run, held, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the node of run %s: %v", run, err)
	}
}

func TestTheCensusNamesWhatAnOlderPodWroteOfARun(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	alice := model.Actor{Kind: "user", ID: "alice"}
	carol := model.Actor{Kind: "user", ID: "Carol"}

	recorded := olderPodRun(t, database, alice, "CORE", "who answers this?", "Half an ", "answer.")
	framed := olderPodRun(t, database, alice, "", "and this one?", "One ")
	giveRunItsNode(t, database, framed)
	appendOlderPodFrame(t, database, framed, 2, "two.")
	deleted := olderPodRun(t, database, carol, "", "asked and deleted an hour on", "Gone ")
	giveRunItsNode(t, database, deleted)
	if _, err := database.Pool.Exec(ctx, `delete from going_requests where id = $1::uuid`, deleted); err != nil {
		t.Fatalf("delete run %s as an older pod's sweep does: %v", deleted, err)
	}

	found := storeCensusOf(t, database)
	interactions, frames := censusKind(t, found, graphstore.KindInteraction), censusKind(t, found, "frame")
	t.Logf("interaction %d row difference(s) %+v, %d node difference(s) %+v; frame %d row difference(s) %+v",
		interactions.RowDifferences, interactions.ReportedRows, interactions.NodeDifferences, interactions.ReportedNodes,
		frames.RowDifferences, frames.ReportedRows)
	if !hasDifference(interactions.ReportedRows, "interaction "+recorded, "the row names a node the store does not hold") {
		t.Errorf("the census reads no row of run %s with no node: %+v", recorded, interactions.ReportedRows)
	}
	if !hasDifference(interactions.ReportedNodes, "interaction "+deleted, "a live node no row projects") {
		t.Errorf("the census reads no node of run %s with no row: %+v", deleted, interactions.ReportedNodes)
	}
	if !hasDifference(frames.ReportedRows, "frame "+framed+" 2", "the row and its node disagree") {
		t.Errorf("the census reads no frame of run %s with no value: %+v", framed, frames.ReportedRows)
	}
}

func TestTheCensusNamesAFrameValueNoRowHolds(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	alice := model.Actor{Kind: "user", ID: "alice"}
	framed := olderPodRun(t, database, alice, "", "and this one?", "One ", "two.")
	giveRunItsNode(t, database, framed)
	unframed := olderPodRun(t, database, alice, "", "and one no frame answers?")
	giveRunItsNode(t, database, unframed)
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		const value = `{"data": "In no row.", "name": "text", "sequence": 3}`
		at := time.Now().UTC()
		return graphstore.Write(ctx, tx, nil, []graphstore.Tuple{
			graphstore.FrameTuple(framed, value, at), graphstore.FrameTuple(unframed, value, at),
		})
	}); err != nil {
		t.Fatalf("state a frame no going_events row holds of runs %s and %s: %v", framed, unframed, err)
	}
	planted := storeCensusOf(t, database)
	extra := censusKind(t, planted, graphstore.AttributeFrame)
	for _, row := range []string{"frame " + framed + " 1", "frame " + framed + " 2"} {
		if !hasDifference(extra.ReportedRows, row, "the row and its node disagree") {
			t.Errorf("the census reads no difference at %s, whose run's node holds a frame no row does: %+v", row, extra.ReportedRows)
		}
	}
	if !hasDifference(extra.ReportedNodes, "interaction "+unframed, "a live node no row projects") {
		t.Errorf("the census reads no difference at run %s, whose node holds a frame and which has no row of one: %+v", unframed, extra.ReportedNodes)
	}
	if extra.RowDifferences != 2 || extra.NodeDifferences != 1 || planted.Differences() != 3 {
		t.Errorf("the census reads %d row and %d node differences of frame and %d in all, want 2, 1 and 3: the two planted frames and nothing else",
			extra.RowDifferences, extra.NodeDifferences, planted.Differences())
	}
}

func hasDifference(found []Difference, at, cause string) bool {
	for _, difference := range found {
		if difference.At == at && strings.HasPrefix(difference.Cause, cause) {
			return true
		}
	}
	return false
}

type checkedKind struct {
	name        string
	rows, nodes int64
}

func requireTheCensusChecked(t *testing.T, database *store.Store, kinds []checkedKind) {
	t.Helper()
	census := storeCensusOf(t, database)
	for _, kind := range census.Kinds {
		for _, difference := range append(append([]Difference{}, kind.ReportedRows...), kind.ReportedNodes...) {
			t.Errorf("the census reads a difference of kind %s at %s: %s", kind.Kind, difference.At, difference.Cause)
		}
	}
	if census.Differences() != 0 {
		t.Errorf("the census reads %d difference(s), want none", census.Differences())
	}
	for _, kind := range kinds {
		if held := censusKind(t, census, kind.name); held.Rows != kind.rows || held.Nodes != kind.nodes {
			t.Errorf("the census checked %d rows and %d nodes of %s, want %d and %d",
				held.Rows, held.Nodes, kind.name, kind.rows, kind.nodes)
		}
	}
}

func TestWriteRunGivesEveryRunRecordedBeforeThisReleaseItsNode(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()

	carol, dave := "Carol", "dave"
	type run struct {
		name       string
		author     model.Actor
		project    string
		frames     []string
		authoredBy string
	}
	runs := []run{
		{"a person's cookie", model.Actor{Kind: "user", ID: "Alice"}, "CORE", []string{"Half an ", "answer."}, "person:alice"},
		{"a session proved its owner's", model.Actor{Kind: "session", ID: "sess-carol", Owner: &carol,
			Act: &model.ActorAct{Session: "sess-carol"}}, "", []string{"One."}, "session:sess-carol"},
		{"a personal token", model.Actor{Kind: "session", Owner: &dave,
			Act: &model.ActorAct{Session: "claimed-in-a-body", TokenID: "tok-1"}}, "", nil, "person:dave"},
		{"a person whose act names a session the server proved", model.Actor{Kind: "user", ID: "erin",
			Act: &model.ActorAct{Session: "sess-erin"}}, "", []string{"Two."}, "person:erin"},
		{"nobody", model.Actor{}, "", []string{"Three."}, ""},
		{"a login padded and in mixed case", model.Actor{Kind: "user", ID: "  CaRoL  "}, "", nil, "person:carol"},
		{"a login one letter from carol's", model.Actor{Kind: "user", ID: "karol"}, "", nil, "person:karol"},
	}
	ids := make([]string, len(runs))
	for index, written := range runs {
		ids[index] = olderPodRun(t, database, written.author, written.project, "What does "+written.name+" ask?", written.frames...)
		giveRunItsNode(t, database, ids[index])
	}

	for index, written := range runs {
		id := ids[index]
		node, held, err := graphstore.ReadNode[graphstore.InteractionAttributes](ctx, database.Pool, graphstore.KindInteraction, id)
		if err != nil || !held {
			t.Fatalf("the run of %s reads no node (held %t, %v)", written.name, held, err)
		}
		var endsAt time.Time
		if err := database.Pool.QueryRow(ctx, `select ends_at from going_requests where id = $1::uuid`, id).Scan(&endsAt); err != nil {
			t.Fatalf("read the ends_at of the run of %s: %v", written.name, err)
		}
		if node.Visibility != graphstore.VisibilityAuthor || node.State != graphstore.StateLive || node.Project != written.project ||
			node.Attributes.(graphstore.InteractionAttributes).EndsAt != endsAt.UTC().Format(time.RFC3339Nano) ||
			node.Attributes.(graphstore.InteractionAttributes).Words != "What does "+written.name+" ask?" {
			t.Errorf("the run of %s reads node %+v, want it reserved for its author, live, in %q, ending %s", written.name, node,
				written.project, endsAt.UTC().Format(time.RFC3339Nano))
		}
		authors, err := graphstore.CurrentOut(ctx, database.Pool, graphstore.KindInteraction, id, []string{graphstore.TupleAuthoredBy})
		if err != nil {
			t.Fatalf("read the authored_by of the run of %s: %v", written.name, err)
		}
		var named []string
		for _, author := range authors {
			named = append(named, author.ToKind+":"+author.ToID)
		}
		if want := slices.DeleteFunc([]string{written.authoredBy}, func(s string) bool { return s == "" }); !slices.Equal(named, want) {
			t.Errorf("the run of %s states authored_by %v, want %v", written.name, named, want)
		}
		var frames, values int
		if err := database.Pool.QueryRow(ctx, `
			select (select count(*) from going_events where request_id = $1::uuid),
			       (select count(*) from going_events e where e.request_id = $1::uuid and exists (
			          select 1 from graph_tuples v where v.from_kind = $2 and v.from_id = $5 and v.kind = $3 and v.to_kind = $4
			            and v.to_id = jsonb_build_object('sequence', e.sequence, 'name', e.name, 'data', e.data)::text
			            and v.at = e.created_at and v.who = '{"kind": "system", "id": "going"}'::jsonb))
		`, id, graphstore.KindInteraction, graphstore.AttributeFrame, graphstore.KindValue, id).Scan(&frames, &values); err != nil {
			t.Fatalf("count the frames of the run of %s: %v", written.name, err)
		}
		if frames != len(written.frames) || values != frames {
			t.Errorf("the run of %s holds %d frames and %d frame values stating them, want %d of each", written.name, frames, values, len(written.frames))
		}
	}

	rows, err := database.Pool.Query(ctx, `
		select from_kind || ':' || from_id || ' ' || kind || ' ' || to_kind || ':' || to_id from graph_tuples
		where kind in ($1, $2) order by 1`, graphstore.TupleAliasOf, graphstore.TupleRecordedAs)
	if err != nil {
		t.Fatalf("read the alias tuples: %v", err)
	}
	facts, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the alias tuples: %v", err)
	}
	want := []string{"person:alice recorded_as value:Alice", "person:carol recorded_as value:  CaRoL  ",
		"session:sess-carol alias_of person:carol", "session:sess-erin alias_of person:erin"}
	if !slices.Equal(facts, want) {
		t.Errorf("the runs state the aliases %q, want %q", facts, want)
	}
	var people, sessions []string
	for kind, into := range map[string]*[]string{graphstore.KindPerson: &people, graphstore.KindSession: &sessions} {
		nodes, err := graphstore.NodesOfKind[graphstore.NoAttributes](ctx, database.Pool, kind)
		if err != nil {
			t.Fatalf("read the %s nodes: %v", kind, err)
		}
		for _, node := range nodes {
			*into = append(*into, node.ID)
		}
	}
	if !slices.Equal(people, []string{"alice", "carol", "dave", "erin", "karol"}) || !slices.Equal(sessions, []string{"sess-carol"}) {
		t.Errorf("the runs made person nodes %q and session nodes %q, want alice, carol, dave, erin and karol, and sess-carol", people, sessions)
	}

	requireTheCensusChecked(t, database, []checkedKind{
		{graphstore.KindInteraction, 7, 7},
		{"frame", 5, 4},
		{graphstore.KindInteraction + "_visibility_state", 7, 7},
		{graphstore.KindPerson, 5, 5},
		{graphstore.KindSession, 1, 1},
	})
}
