package graphcensus

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
)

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

func requireTheCensusAfterTheBackfill(t *testing.T, database *store.Store, kinds []checkedKind) {
	t.Helper()
	census := storeCensusOf(t, database)
	for _, kind := range census.Kinds {
		for _, difference := range append(append([]Difference{}, kind.ReportedRows...), kind.ReportedNodes...) {
			t.Errorf("the census after the backfill reads a difference of kind %s at %s: %s", kind.Kind, difference.At, difference.Cause)
		}
	}
	if census.Differences() != 0 {
		t.Errorf("the census after the backfill reads %d difference(s), want none", census.Differences())
	}
	for _, kind := range kinds {
		if held := censusKind(t, census, kind.name); held.Rows != kind.rows || held.Nodes != kind.nodes {
			t.Errorf("the census after the backfill checked %d rows and %d nodes of %s, want %d and %d",
				held.Rows, held.Nodes, kind.name, kind.rows, kind.nodes)
		}
	}
}

func storedRun(t *testing.T, database *store.Store, author model.Actor, words string) string {
	t.Helper()
	at := time.Now().UTC().Truncate(time.Microsecond)
	run := graphstore.Interaction{ID: uuid.NewString(), Author: author, Words: words, At: at, EndsAt: at.Add(time.Minute)}
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		nodes, tuples := graphstore.InteractionFacts(run)
		if err := graphstore.Write(t.Context(), tx, nodes, tuples); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), `insert into going_requests (id, author) select n.id::uuid, n.made_by from graph_nodes n where n.kind = $1 and n.id = $2`,
			graphstore.KindInteraction, run.ID)
		return err
	}); err != nil {
		t.Fatalf("store the run %q: %v", words, err)
	}
	return run.ID
}

func TestTheBackfillStatesARunGoneWhoseRowIsGone(t *testing.T) {
	database := storetest.Open(t)
	ctx := t.Context()
	stays := storedRun(t, database, model.Actor{Kind: "user", ID: "alice"}, "who answers this?")
	deleted := storedRun(t, database, model.Actor{Kind: "user", ID: "Carol"}, "asked and deleted an hour on")
	if _, err := database.Pool.Exec(ctx, `delete from going_requests where id = $1::uuid`, deleted); err != nil {
		t.Fatalf("delete the row of run %s as a sweep that leaves the node does: %v", deleted, err)
	}
	for run, rows := range []int64{1, 0} {
		report, err := Backfill(ctx, database, io.Discard)
		if err != nil {
			t.Fatalf("backfill the store: %v", err)
		}
		if done := reportedKind(t, report, "interaction_gone"); done.Rows != rows || !done.Complete || done.Remaining != 0 {
			t.Errorf("backfill %d reports %#v for the runs whose row is gone, want %d row and the kind complete", run+1, done, rows)
		}
	}
	for id, state := range map[string]string{stays: graphstore.StateLive, deleted: graphstore.StateGone} {
		if node, held, err := graphstore.ReadNode[graphstore.InteractionAttributes](ctx, database.Pool, graphstore.KindInteraction, id); err != nil || !held || node.State != state {
			t.Errorf("run %s reads node %+v (held %t, %v), want it %s", id, node, held, err, state)
		}
	}
	requireTheCensusAfterTheBackfill(t, database, []checkedKind{
		{graphstore.KindInteraction + "_visibility_state", 1, 1},
		{graphstore.KindPerson, 2, 2},
	})
}

func TestTheCensusHoldsTheAuthorOfEachRunToItsNode(t *testing.T) {
	database := storetest.Open(t)
	carol, dave := "Carol", "dave"
	for name, author := range map[string]model.Actor{
		"a person's cookie":             {Kind: "user", ID: "Alice"},
		"a session proved its owner's":  {Kind: "session", ID: "sess-carol", Owner: &carol, Act: &model.ActorAct{Session: "sess-carol"}},
		"a personal token":              {Kind: "session", Owner: &dave, Act: &model.ActorAct{Session: "claimed-in-a-body", TokenID: "tok-1"}},
		"a person whose act is proved":  {Kind: "user", ID: "erin", Act: &model.ActorAct{Session: "sess-erin"}},
		"nobody":                        {},
		"a login in mixed case":         {Kind: "user", ID: "  CaRoL  "},
		"a login one letter from carol": {Kind: "user", ID: "karol"},
	} {
		storedRun(t, database, author, name)
	}
	requireTheCensusAfterTheBackfill(t, database, []checkedKind{
		{graphstore.KindInteraction + "_visibility_state", 7, 7},
		{graphstore.KindPerson, 5, 5},
		{graphstore.KindSession, 1, 1},
	})

	if _, err := database.Pool.Exec(t.Context(), `delete from graph_nodes where kind = 'person' and id in ('karol', 'carol') or kind = 'session' and id = 'sess-carol'`); err != nil {
		t.Fatalf("take the nodes of three authors away: %v", err)
	}
	report := storeCensusOf(t, database)
	for kind, lost := range map[string][]string{graphstore.KindPerson: {"carol", "karol"}, graphstore.KindSession: {"sess-carol"}} {
		found := censusKind(t, report, kind)
		for _, id := range lost {
			if !hasDifference(found.ReportedRows, kind+" "+id, "the row names a node the store does not hold") {
				t.Errorf("the census of each %s reports %+v, which lacks the lost node of %s", kind, found.ReportedRows, id)
			}
		}
		if found.RowDifferences != int64(len(lost)) {
			t.Errorf("the census of each %s reads %d differences, want %d", kind, found.RowDifferences, len(lost))
		}
	}
}

func requireTheGoneRunLockOrder(t *testing.T) {
	database := storetest.Open(t)
	run := storedRun(t, database, model.Actor{Kind: "user", ID: "carol"}, "asked and deleted an hour on")
	if _, err := database.Pool.Exec(context.Background(), `delete from going_requests where id = $1::uuid`, run); err != nil {
		t.Fatalf("delete run %s as an older pod's sweep does: %v", run, err)
	}
	node := lockstep.HoldRow(t, database, &lockstep.Hold{
		Name: "the run's interaction node row", Step: lockstep.StepNode, Taken: true,
		Kind: graphstore.KindInteraction, ID: run, Statement: graphstore.NodeRowLockSQL,
		Unlocked: []string{"graph_tuples"},
	}, `select 1 from graph_nodes where kind = $1 and id = $2 for update`, graphstore.KindInteraction, run)

	report := followTheBackfill(t, database, "writeGoneRun", []*lockstep.Hold{node})
	if done := reportedKind(t, report, "interaction_gone"); done.Rows != 1 || !done.Complete {
		t.Errorf("the backfill reports %#v for runs whose row is gone, want 1 and the kind complete", done)
	}
	if held, found, err := graphstore.ReadNode[graphstore.InteractionAttributes](context.Background(), database.Pool, graphstore.KindInteraction, run); err != nil || !found || held.State != graphstore.StateGone {
		t.Errorf("the run whose row is gone reads %+v (held %t, %v) after the backfill, want it gone: the run the test followed is not one that committed",
			held, found, err)
	}
}

// TestTheCensusComparesNoShortAnswerWithItsRow has one answer with the row of this release, which
// repeats neither the words nor the times, and one whose row and part differ from the graph.
func TestTheCensusComparesNoShortAnswerWithItsRow(t *testing.T) {
	database := storetest.Open(t)
	seedAgreeingStore(t, database)
	ctx := t.Context()
	at := time.Now().UTC().Truncate(time.Microsecond)
	now := graphstore.Interaction{ID: "70000000-0000-4000-8000-000000000001", Author: model.Actor{Kind: "user", ID: "alice"},
		Words: "What does this release store?", At: at, EndsAt: at.Add(time.Minute)}
	before := now
	before.ID = "70000000-0000-4000-8000-000000000002"
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		for _, run := range []graphstore.Interaction{now, before} {
			nodes, tuples := graphstore.InteractionFacts(run)
			tuples = append(tuples, graphstore.FrameTuple(run.ID, `{"data": {}, "name": "end", "sequence": 1}`, at))
			if err := graphstore.Write(ctx, tx, nodes, tuples); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `insert into going_requests (id) values ($1::uuid)`, now.ID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into going_requests (id, words, created_at, ends_at) values ($1::uuid, 'other words', 'epoch', 'epoch')`, before.ID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into going_events (request_id, sequence, name, data) values ($1::uuid, 2, 'text', '{}')`, before.ID)
		return err
	}); err != nil {
		t.Fatalf("store the two answers: %v", err)
	}

	report := storeCensusOf(t, database)
	requireTheCensusAgrees(t, "the census over two short answers", report)
	for _, kind := range report.Kinds {
		if kind.Kind == graphstore.KindInteraction || kind.Kind == graphstore.AttributeFrame {
			t.Errorf("the census compares the %s of a short answer with a row", kind.Kind)
		}
	}
	if runs := censusKind(t, report, graphstore.KindInteraction+"_visibility_state"); runs.Nodes != 2 {
		t.Errorf("the census checked the visibility and state of %d runs, want the 2 answers", runs.Nodes)
	}
}
