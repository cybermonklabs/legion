package graphcensus

import (
	"context"
	"io"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
)

// olderPodTurn seeds only the projection an earlier build wrote, not its graph facts. An empty
// state or conversation leaves that column null, as rows predating background execution do.
func olderPodTurn(t *testing.T, database *store.Store, login, project, conversation, state string) string {
	t.Helper()
	id := uuid.NewString()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into going_runs (id, author_login, words, context, conversation_id, state, created_at)
		values ($1::uuid, $2, 'Private prompt, never graph history.', jsonb_build_object('project', $3::text),
		        nullif($4, '')::uuid, nullif($5, ''), '2026-11-25 09:30:00.123456+00')
	`, id, login, project, conversation, state); err != nil {
		t.Fatalf("seed turn %s without its graph node: %v", id, err)
	}
	return id
}

func backfillTurnStore(t *testing.T, database *store.Store) BackfillReport {
	t.Helper()
	report, err := Backfill(context.Background(), database, io.Discard)
	if err != nil {
		t.Fatalf("run the graph backfill: %v", err)
	}
	return report
}

func TestTheBackfillGivesEveryBackgroundTurnItsPrivateMetadataNode(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	first := olderPodTurn(t, database, "alice", "CORE", "", "done")
	second := olderPodTurn(t, database, "alice", "", first, "waiting")
	historical := olderPodTurn(t, database, "alice", "", "", "")
	// The completed and historical turns have no execution grant. The waiting turn has one,
	// and a stored frame, neither of which supplies the graph author or graph content.
	for _, statement := range []string{
		`insert into going_run_grants (run_id, kind, login) values ($1::uuid, 'header', 'alice')`,
		`insert into going_run_events (run_id, sequence, name, data) values ($1::uuid, 1, 'text', '"Private answer."')`,
	} {
		if _, err := database.Pool.Exec(ctx, statement, second); err != nil {
			t.Fatalf("seed the waiting turn's execution records: %v", err)
		}
	}
	before := censusKind(t, storeCensusOf(t, database), turnKind)
	if before.Rows != 3 || before.Nodes != 0 || before.RowDifferences != 3 {
		t.Fatalf("before backfill: %+v, want three rows missing their nodes", before)
	}
	done := reportedKind(t, backfillTurnStore(t, database), turnKind)
	if done.Rows != 3 || !done.Complete || done.Remaining != 0 {
		t.Fatalf("turn backfill reports %+v, want three written and none remaining", done)
	}
	for _, expected := range []struct{ id, project, conversation string }{
		{first, "CORE", first}, {second, "", first}, {historical, "", historical},
	} {
		node, found, err := graphstore.ReadNode[graphstore.InteractionAttributes](ctx, database.Pool, graphstore.KindInteraction, expected.id)
		if err != nil || !found {
			t.Fatalf("read backfilled turn %s: found %t, %v", expected.id, found, err)
		}
		if node.Visibility != graphstore.VisibilityAuthor || node.State != graphstore.StateLive || node.Project != expected.project ||
			node.MadeBy.Kind != "user" || node.MadeBy.ID != "alice" || !node.MadeBy.Proven ||
			!node.MadeAt.Equal(time.Date(2026, 11, 25, 9, 30, 0, 123456000, time.UTC)) || node.SourceEvent != graphstore.NoEvent {
			t.Errorf("turn %s has metadata %+v", expected.id, node)
		}
		if turn := (graphstore.InteractionAttributes{Source: graphstore.InteractionSourceAgentRun, Conversation: expected.conversation}); node.Attributes != turn {
			t.Errorf("turn %s has attributes %+v, want only going_runs source and conversation %s", expected.id, node.Attributes, expected.conversation)
		}
		authors, err := graphstore.CurrentOut(ctx, database.Pool, graphstore.KindInteraction, expected.id, []string{graphstore.TupleAuthoredBy})
		if err != nil || len(authors) != 1 || authors[0].ToKind != graphstore.KindPerson || authors[0].ToID != "alice" {
			t.Errorf("turn %s has authored_by %+v (%v), want person alice", expected.id, authors, err)
		}
		for _, value := range []struct{ kind, want string }{
			{graphstore.AttributeSource, graphstore.InteractionSourceAgentRun},
			{graphstore.AttributeConversation, expected.conversation},
		} {
			got, held, err := graphstore.CurrentValue(ctx, database.Pool, graphstore.KindInteraction, expected.id, value.kind)
			if err != nil || !held || got != value.want {
				t.Errorf("turn %s's %s tuple = %q, held %t (%v), want %q", expected.id, value.kind, got, held, err, value.want)
			}
		}
		tuples := turnHistory(t, database, expected.id)
		for _, tuple := range tuples {
			if slices.Contains(turnHoldsNone, tuple.Kind) {
				t.Errorf("turn %s leaked %s into graph history: %+v", expected.id, tuple.Kind, tuple)
			}
		}
	}

	for _, reader := range []struct {
		name  string
		actor model.Actor
		found bool
	}{
		{"alice's person-scoped credential", model.Actor{Kind: "user", ID: "alice", Credential: &model.Credential{Scopes: []string{model.ScopePerson}}}, true},
		{"bob's person-scoped credential", model.Actor{Kind: "user", ID: "bob", Credential: &model.Credential{Scopes: []string{model.ScopePerson}}}, false},
		{"alice's credential without person scope", model.Actor{Kind: "user", ID: "alice", Credential: &model.Credential{}}, false},
		{"the shared bearer", model.Actor{}, false},
	} {
		node, found, err := refs.Node(ctx, database.Pool, reader.actor, graphstore.KindInteraction, first, false)
		if err != nil || found != reader.found || (found && (node.Text != "" || len(node.Frames) != 0)) {
			t.Errorf("%s reads turn %+v, found %t (%v), want found %t with no prompt or frames", reader.name, node, found, err, reader.found)
		}
	}
	requireTheCensusAfterTheBackfill(t, database, []checkedKind{
		{turnKind, 3, 3}, {graphstore.KindInteraction, 0, 0}, {graphstore.AttributeFrame, 0, 0},
		{graphstore.KindPerson, 1, 1}, {graphstore.KindInteraction + "_visibility_state", 3, 3},
	})
	secondPass := reportedKind(t, backfillTurnStore(t, database), turnKind)
	if secondPass.Rows != 0 || secondPass.Nodes != 0 || secondPass.Tuples != 0 || !secondPass.Complete {
		t.Errorf("second turn backfill reports %+v, want no writes", secondPass)
	}
}

func TestTheTurnCensusFindsMetadataDriftAndPromptLeakage(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	correct := olderPodTurn(t, database, "alice", "", "", "done")
	// Seed each corruption on a different turn so one census proves it detects every case.
	controls := []struct{ name, statement, value string }{
		{"missing conversation", `update graph_nodes set attributes = attributes - 'conversation' where kind = 'interaction' and id = $1`, ""},
		{"wrong conversation", `update graph_nodes set attributes = jsonb_set(attributes, '{conversation}', to_jsonb($2::text)) where kind = 'interaction' and id = $1`, uuid.NewString()},
		{"missing source", `update graph_nodes set attributes = attributes - 'source' where kind = 'interaction' and id = $1`, ""},
		{"wrong source", `update graph_nodes set attributes = jsonb_set(attributes, '{source}', to_jsonb($2::text)) where kind = 'interaction' and id = $1`, "wrong-source"},
		{"prompt attribute", `update graph_nodes set attributes = attributes || jsonb_build_object('words', $2::text) where kind = 'interaction' and id = $1`, "Leaked prompt."},
		{"frame attribute", `update graph_nodes set attributes = attributes || jsonb_build_object('frame', $2::text) where kind = 'interaction' and id = $1`, "Leaked frame."},
		{"deadline attribute", `update graph_nodes set attributes = attributes || jsonb_build_object('ends_at', $2::text) where kind = 'interaction' and id = $1`, "2026-11-26T00:00:00Z"},
		{"wrong author", `update graph_nodes set made_by = jsonb_build_object('kind', 'user', 'id', $2::text, 'proven', true) where kind = 'interaction' and id = $1`, "bob"},
		{"wrong timestamp", `update graph_nodes set made_at = made_at + interval '1 second' where kind = 'interaction' and id = $1`, ""},
		{"wrong project", `update graph_nodes set project_key = $2 where kind = 'interaction' and id = $1`, "CORE"},
	}
	ids := make([]string, len(controls))
	for i := range controls {
		ids[i] = olderPodTurn(t, database, "alice", "", correct, "done")
	}
	tupleKinds := []string{graphstore.AttributeSource, graphstore.AttributeConversation, graphstore.AttributeWords, graphstore.AttributeFrame, graphstore.AttributeEndsAt}
	tupleIDs := make([]string, len(tupleKinds))
	for i := range tupleKinds {
		tupleIDs[i] = olderPodTurn(t, database, "alice", "", correct, "done")
	}
	backfillTurnStore(t, database)
	requireTheCensusAfterTheBackfill(t, database, []checkedKind{{turnKind, 16, 16}})
	missing := olderPodTurn(t, database, "alice", "", correct, "done")
	for i, control := range controls {
		args := []any{ids[i]}
		if control.value != "" {
			args = append(args, control.value)
		}
		if _, err := database.Pool.Exec(ctx, control.statement, args...); err != nil {
			t.Fatalf("plant %s: %v", control.name, err)
		}
	}
	for i, kind := range tupleKinds {
		// These are corruption controls, not a second writer: mutate only the stored tuples.
		if kind == graphstore.AttributeSource || kind == graphstore.AttributeConversation {
			if _, err := database.Pool.Exec(ctx, `delete from graph_tuples where from_kind = 'interaction' and from_id = $1 and kind = $2`, tupleIDs[i], kind); err != nil {
				t.Fatalf("remove the %s tuple: %v", kind, err)
			}
		} else if _, err := database.Pool.Exec(ctx, `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			values ('interaction', $1, $2, 'value', $3, now(), '{"kind":"user","id":"alice","proven":true}', 0, false)
		`, tupleIDs[i], kind, "A leaked value remains history even when retracted."); err != nil {
			t.Fatalf("plant a leaked %s tuple: %v", kind, err)
		}
	}
	report := storeCensusOf(t, database)
	turns := censusKind(t, report, turnKind)
	if turns.Rows != 17 || turns.RowDifferences != 16 {
		t.Errorf("turn census reads %+v, want 17 rows, 16 disagreements and the correct turn unchanged", turns)
	}
	if hasDifference(turns.ReportedRows, turnKind+" "+correct, "") {
		t.Errorf("the census reports the correct turn as different: %+v", turns.ReportedRows)
	}
	for i, control := range controls {
		if !hasDifference(turns.ReportedRows, turnKind+" "+ids[i], "the row and its node disagree") {
			t.Errorf("the census missed %s on turn %s: %+v", control.name, ids[i], turns.ReportedRows)
		}
	}
	for i, kind := range tupleKinds {
		if !hasDifference(turns.ReportedRows, turnKind+" "+tupleIDs[i], "the row and its node disagree") {
			t.Errorf("the census missed the %s tuple corruption on turn %s: %+v", kind, tupleIDs[i], turns.ReportedRows)
		}
	}
	if !hasDifference(turns.ReportedRows, turnKind+" "+missing, "the row names a node the store does not hold") {
		t.Errorf("the census missed turn %s's absent node: %+v", missing, turns.ReportedRows)
	}
}

func TestTheTurnBackfillKeepsGoneHistoryAndDoesNotRecreateDeletedRuns(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	run := olderPodTurn(t, database, "alice", "", "", "done")
	backfillTurnStore(t, database)
	node, held, err := graphstore.ReadNode[graphstore.InteractionAttributes](ctx, database.Pool, graphstore.KindInteraction, run)
	if err != nil || !held {
		t.Fatalf("read the turn before its sweep: %t, %v", held, err)
	}
	// Seed a swept turn: state and row removal commit together, as the API's sweep does.
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := graphstore.WriteState(ctx, tx, []graphstore.Node{node}, graphstore.StateGone, time.Now().UTC(), backfillActor); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `delete from going_runs where id = $1::uuid`, run)
		return err
	}); err != nil {
		t.Fatalf("seed the swept turn: %v", err)
	}
	history := turnHistory(t, database, run)
	if len(history) == 0 {
		t.Fatal("the swept turn lost its graph history")
	}
	stale := olderPodTurn(t, database, "bob", "", "", "done")
	if _, err := database.Pool.Exec(ctx, `delete from going_runs where id = $1::uuid`, stale); err != nil {
		t.Fatalf("remove a turn before backfill writes it: %v", err)
	}
	// The per-row runner also rechecks a key read before a sweep deleted the row.
	if written, err := writeOwedTurn(ctx, database, stale); err != nil || written.Held || written.Nodes != 0 || written.Tuples != 0 {
		t.Errorf("a stale batch key wrote %+v (%v), want nothing", written, err)
	}
	done := reportedKind(t, backfillTurnStore(t, database), turnKind)
	if done.Rows != 0 || done.Nodes != 0 || done.Tuples != 0 || !done.Complete {
		t.Errorf("backfilling swept turns wrote %+v, want nothing", done)
	}
	gone, held, err := graphstore.ReadNode[graphstore.InteractionAttributes](ctx, database.Pool, graphstore.KindInteraction, run)
	if err != nil || !held || gone.State != graphstore.StateGone {
		t.Errorf("swept turn reads %+v, held %t (%v), want its gone node kept", gone, held, err)
	}
	after := turnHistory(t, database, run)
	if !slices.EqualFunc(history, after, func(a, b graphstore.Tuple) bool { return a.Seq == b.Seq }) {
		t.Errorf("backfill changed swept history: before %+v, after %+v", history, after)
	}
	if _, held, err := graphstore.ReadNode[graphstore.InteractionAttributes](ctx, database.Pool, graphstore.KindInteraction, stale); err != nil || held {
		t.Errorf("deleted row got a node: held %t, %v", held, err)
	}
	requireTheCensusAfterTheBackfill(t, database, []checkedKind{{turnKind, 0, 0}, {graphstore.KindPerson, 1, 1}})
}

func TestTheTurnBackfillWalksPastItsFirstBatch(t *testing.T) {
	database := storetest.Open(t)
	const count = backfillBatch + 1
	if _, err := database.Pool.Exec(context.Background(), `
		insert into going_runs (id, author_login, words)
		select gen_random_uuid(), 'alice', 'Not graph history.' from generate_series(1, $1::int)
	`, count); err != nil {
		t.Fatalf("seed %d historical turns: %v", count, err)
	}
	done := reportedKind(t, backfillTurnStore(t, database), turnKind)
	if done.Rows != count || done.Remaining != 0 || !done.Complete {
		t.Errorf("batched turn backfill reports %+v, want all %d rows", done, count)
	}
	requireTheCensusAfterTheBackfill(t, database, []checkedKind{{turnKind, count, count}})
}

// This drives the missing-node writer's real lock sequence, not just the shape of its SQL.
func requireTheOwedTurnLockOrder(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	run := olderPodTurn(t, database, "alice", "", "", "done")
	row := lockstep.HoldRow(t, database, &lockstep.Hold{
		Name: "the turn's going_runs row", Step: lockstep.StepProjection, Taken: true,
		Statement: "select r.id::text, r.author_login, coalesce(r.context->>'project', ''), coalesce(r.conversation_id, r.id)::text, r.created_at from going_runs r",
		Unlocked:  []string{"graph_nodes", "graph_tuples", "going_run_grants", "going_run_events"},
	}, `select 1 from going_runs where id = $1::uuid for update`, run)
	author := graphstore.AgentRunAuthor("alice")
	at := time.Now().UTC()
	interaction := holdWrite(t, database, &lockstep.Hold{
		Name: "the turn's interaction node", Step: lockstep.StepNode, Taken: true,
		Kind: graphstore.KindInteraction, ID: run, Statement: "insert into graph_nodes (",
	}, []graphstore.Node{{
		Kind: graphstore.KindInteraction, ID: run, Supertag: graphstore.KindInteraction,
		Visibility: graphstore.VisibilityAuthor, State: graphstore.StateLive,
		MadeAt: at, MadeBy: author, SourceEvent: graphstore.NoEvent,
	}}, nil)
	person := holdWrite(t, database, &lockstep.Hold{
		Name: "alice's person node", Step: lockstep.StepNode, Taken: true,
		Kind: graphstore.KindPerson, ID: "alice", Statement: "insert into graph_nodes (",
	}, []graphstore.Node{graphstore.PersonNode("alice", author, at, graphstore.NoEvent)}, nil)
	report := followTheRun(t, database, "writeOwedTurn", func(ctx context.Context, database *store.Store) (BackfillReport, error) {
		done, err := backfillTurns(ctx, database)
		return BackfillReport{Kinds: []KindBackfill{done}}, err
	}, []*lockstep.Hold{row, interaction, person})
	if done := reportedKind(t, report, turnKind); done.Rows != 1 || !done.Complete {
		t.Errorf("the turn backfill reports %+v, want one completed turn", done)
	}
	node, held, err := graphstore.ReadNode[graphstore.InteractionAttributes](ctx, database.Pool, graphstore.KindInteraction, run)
	if err != nil || !held || node.MadeBy.ID != "alice" || node.Attributes.(graphstore.InteractionAttributes).Conversation != run {
		t.Errorf("the lock-followed turn did not commit its row's facts: %+v, held %t, %v", node, held, err)
	}
}

// turnBackfillDrive lets the sizing check run the same backfill writer with a new person.
func turnBackfillDrive(t *testing.T) StoreDrive {
	t.Helper()
	database := storetest.Open(t)
	return StoreDrive{
		Name:  "graphcensus/backfill_turns.go#writeOwedTurn",
		Sites: []string{"graphcensus/backfill_turns.go#writeOwedTurn", "graphstore/write.go#Write"}, Database: database,
		Ready: func(t *testing.T) { olderPodTurn(t, database, "alice", "CORE", "", "done") },
		Drive: func(t *testing.T) {
			if done, err := backfillTurns(context.Background(), database); err != nil || done.Rows != 1 {
				t.Fatalf("drive turn backfill: %+v, %v", done, err)
			}
		},
		Counts: map[StoredKind][]string{
			{graphstore.KindInteraction, graphstore.AttributeVisibility}:   {graphstore.KindInteraction},
			{graphstore.KindInteraction, graphstore.AttributeState}:        {graphstore.KindInteraction},
			{graphstore.KindInteraction, graphstore.AttributeProject}:      {graphstore.KindInteraction},
			{graphstore.KindInteraction, graphstore.AttributeSource}:       {graphstore.KindInteraction},
			{graphstore.KindInteraction, graphstore.AttributeConversation}: {graphstore.KindInteraction},
			{graphstore.KindInteraction, graphstore.TupleAuthoredBy}:       {graphstore.KindInteraction},
			{graphstore.KindPerson, graphstore.AttributeVisibility}:        {graphstore.KindPerson},
			{graphstore.KindPerson, graphstore.AttributeState}:             {graphstore.KindPerson},
		},
	}
}

// History is keyed by one tuple kind. Read all of this writer's kinds, including forbidden
// ones, so an empty-string kind cannot accidentally turn the no-leak assertion into an empty read.
func turnHistory(t *testing.T, database *store.Store, run string) []graphstore.Tuple {
	t.Helper()
	var history []graphstore.Tuple
	for _, kind := range []string{
		graphstore.AttributeSource, graphstore.AttributeConversation, graphstore.TupleAuthoredBy,
		graphstore.AttributeVisibility, graphstore.AttributeState, graphstore.AttributeProject,
		graphstore.AttributeWords, graphstore.AttributeEndsAt, graphstore.AttributeFrame,
	} {
		tuples, err := graphstore.History(context.Background(), database.Pool, graphstore.KindInteraction, run, kind)
		if err != nil {
			t.Fatalf("read turn %s's %s history: %v", run, kind, err)
		}
		history = append(history, tuples...)
	}
	return history
}
