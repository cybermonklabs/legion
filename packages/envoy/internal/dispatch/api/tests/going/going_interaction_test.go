//go:build testhooks

package going_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	apigoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

func runWritesSeen(t *testing.T, database *store.Store) {
	t.Helper()
	for _, statement := range []string{
		`create table run_writes_seen (
			run text not null, node boolean not null, authored boolean not null, author boolean not null, xid bigint not null)`,
		`create function run_writes_seen() returns trigger language plpgsql as $$
		begin
			insert into run_writes_seen (run, node, authored, author, xid) values (
				new.id::text,
				exists (select 1 from graph_nodes where kind = 'interaction' and id = new.id::text),
				exists (select 1 from graph_tuples where from_kind = 'interaction' and from_id = new.id::text
					and kind = 'authored_by' and asserted),
				exists (select 1 from graph_tuples a join graph_nodes p on p.kind = a.to_kind and p.id = a.to_id
					where a.from_kind = 'interaction' and a.from_id = new.id::text and a.kind = 'authored_by'),
				txid_current());
			return new;
		end $$`,
		`create trigger run_writes_seen before insert on going_requests for each row execute function run_writes_seen()`,
	} {
		if _, err := database.Pool.Exec(context.Background(), statement); err != nil {
			t.Fatalf("install the trigger that reads what a run's row finds: %v", err)
		}
	}
}

func writtenBy(t *testing.T, database *store.Store, what, table, where string, args ...any) int64 {
	t.Helper()
	var xid int64
	if err := database.Pool.QueryRow(context.Background(), `select xmin::text::bigint from `+table+` where `+where, args...).Scan(&xid); err != nil {
		t.Fatalf("read the transaction that wrote %s: %v", what, err)
	}
	return xid
}

// If this test fails because it is brittle, delete it.
func TestARunIsAnInteractionNodeWrittenBeforeItsRowInOneTransaction(t *testing.T) {
	t.Parallel()
	rig := newGoingRig(t)
	runWritesSeen(t, rig.Database)
	ctx := context.Background()
	asker := model.Actor{Kind: "user", ID: "run-asker@example.com"}
	run, err := api.ServerRecordGoingRequestForTest(rig.Server, ctx, asker, "TEST", "who asked this?")
	if err != nil {
		t.Fatalf("record the run: %v", err)
	}
	for _, event := range []going.Event{going.Text("Somebody "), going.Text("did.")} {
		if _, err := apigoing.AppendGoingEventForTest(ctx, rig.Database.Pool, run.ID, event); err != nil {
			t.Fatalf("append %s: %v", event.Name, err)
		}
	}
	if _, err := apigoing.EndGoingRunForTest(ctx, rig.Database.Pool, run.ID, going.End(2, 0)); err != nil {
		t.Fatalf("end the run: %v", err)
	}

	var node, authored, author bool
	var recorded int64
	if err := rig.Database.Pool.QueryRow(ctx, `
		select node, authored, author, xid % 4294967296 from run_writes_seen where run = $1`, run.ID).
		Scan(&node, &authored, &author, &recorded); err != nil {
		t.Fatalf("read what the run's row found: %v", err)
	}
	if !node || !authored || !author {
		t.Fatalf("the going_requests row found node %t, authored_by %t and its author's node %t: the node and its tuples come first",
			node, authored, author)
	}
	for _, written := range []struct {
		what, table, where string
		args               []any
	}{
		{"the interaction node", "graph_nodes", "kind = $1 and id = $2", []any{graphstore.KindInteraction, run.ID}},
		{"its authored_by tuple", "graph_tuples", "from_kind = $1 and from_id = $2 and kind = $3",
			[]any{graphstore.KindInteraction, run.ID, graphstore.TupleAuthoredBy}},
		{"its words value", "graph_tuples", "from_kind = $1 and from_id = $2 and kind = $3",
			[]any{graphstore.KindInteraction, run.ID, graphstore.AttributeWords}},
		{"its author's node", "graph_nodes", "kind = $1 and id = $2", []any{graphstore.KindPerson, asker.ID}},
		{"the going_requests row", "going_requests", "id = $1::uuid", []any{run.ID}},
	} {
		if xid := writtenBy(t, rig.Database, written.what, written.table, written.where, written.args...); xid != recorded {
			t.Errorf("%s was written by transaction %d and the going_requests row by %d: one transaction writes both", written.what, xid, recorded)
		}
	}
	apitest.RequireFramesHeldAsValues(t, rig.Database, run.ID, 3)
	writers := map[int64]bool{recorded: true}
	for sequence := 1; sequence <= 3; sequence++ {
		writers[writtenBy(t, rig.Database, "the frame value", "graph_tuples",
			"from_kind = $1 and from_id = $2 and kind = $3 and (to_id::jsonb ->> 'sequence')::integer = $4",
			graphstore.KindInteraction, run.ID, graphstore.AttributeFrame, sequence)] = true
	}
	if len(writers) != 4 {
		t.Errorf("the run and its three frames were written by the transactions %v, want one for each", writers)
	}

	stored, held, err := graphstore.ReadNode[graphstore.InteractionAttributes](ctx, rig.Database.Pool, graphstore.KindInteraction, run.ID)
	if err != nil || !held {
		t.Fatalf("read the run's interaction node: held %t, %v", held, err)
	}
	if !stored.MadeBy.SameCredential(run.Author) || stored.Project != "TEST" || stored.Visibility != graphstore.VisibilityAuthor ||
		stored.State != graphstore.StateLive || stored.Attributes.(graphstore.InteractionAttributes).Words != run.Words ||
		stored.Attributes.(graphstore.InteractionAttributes).EndsAt != run.EndsAt.UTC().Format(time.RFC3339Nano) {
		t.Fatalf("the run's node is %+v, want the run %+v reserved for its author", stored, run)
	}
}

func TestTwoWritersAppendingFramesOfOneRunTakeGaplessSequences(t *testing.T) {
	t.Parallel()
	rig := newGoingRig(t)
	ctx := context.Background()
	run := rig.Record(t, "how many frames can two writers append?")
	const each = 12
	start := make(chan struct{})
	var wait sync.WaitGroup
	taken := make([][]int, 2)
	failed := make(chan error, 2*each)
	for writer := range 2 {
		wait.Add(1)
		go func() {
			defer wait.Done()
			<-start
			for frame := range each {
				sequence, err := apigoing.AppendGoingEventForTest(ctx, rig.Database.Pool, run.ID, going.Text(fmt.Sprintf("writer %d frame %d ", writer, frame)))
				if err != nil {
					failed <- fmt.Errorf("writer %d frame %d: %w", writer, frame, err)
					return
				}
				taken[writer] = append(taken[writer], sequence)
			}
		}()
	}
	close(start)
	wait.Wait()
	close(failed)
	for err := range failed {
		t.Fatalf("append a frame: %v", err)
	}
	sequences := slices.Sorted(slices.Values(append(slices.Clone(taken[0]), taken[1]...)))
	for position, sequence := range sequences {
		if sequence != position+1 {
			t.Fatalf("the two writers took %v, want 1 to %d with no gap and no repeat", sequences, 2*each)
		}
	}
	for writer, own := range taken {
		if !slices.IsSorted(own) {
			t.Fatalf("writer %d took %v, out of the order it appended in", writer, own)
		}
	}
	apitest.RequireFramesHeldAsValues(t, rig.Database, run.ID, 2*each)
}

func TestARunIsReadByTheWholeCredentialThatAskedIt(t *testing.T) {
	t.Parallel()
	rig := newGoingRig(t)
	ctx := context.Background()
	pool := rig.Database.Pool
	alice, bob := "run-reader-alice@example.com", "run-reader-bob@example.com"
	token := func(owner string) model.Actor {
		return model.Actor{Kind: "session", Owner: &owner, Credential: &model.Credential{TokenID: "token-of-" + owner}}
	}
	aliceToken, aliceCookie, bobToken := token(alice), model.Actor{Kind: "user", ID: alice}, token(bob)

	asked, err := api.ServerRecordGoingRequestForTest(rig.Server, ctx, aliceToken, "", "what did my token ask?")
	if err != nil {
		t.Fatalf("record the token's run: %v", err)
	}
	node, found, err := refs.Node(ctx, pool, apitest.RecordedReader(t, pool, aliceToken), graphstore.KindInteraction, asked.ID, true)
	if err != nil || !found {
		t.Fatalf("the token that asked reads its run: found %t, %v", found, err)
	}
	if node.Kind != graphstore.KindInteraction || node.Ref != "dispatch://interaction/"+asked.ID || node.IssueKey != nil ||
		node.Parent != nil || node.Visibility != graphstore.VisibilityAuthor || node.State != graphstore.StateLive {
		t.Fatalf("the token that asked reads %+v, want its interaction node at its own address, under no issue", node)
	}
	edges, err := refs.Edges(ctx, pool, apitest.RecordedReader(t, pool, aliceToken), refs.Query{Direction: "in", Kind: graphstore.KindPerson, ID: alice})
	if err != nil {
		t.Fatalf("read the edges into alice's person node as her token: %v", err)
	}
	authored := slices.IndexFunc(edges, func(edge refs.Edge) bool {
		return edge.Kind == graphstore.TupleAuthoredBy && edge.Node.Kind == graphstore.KindInteraction && edge.Node.ID == asked.ID
	})
	if authored < 0 || edges[authored].Excerpt == nil || edges[authored].Excerpt.Text != asked.Words {
		t.Fatalf("the edges into alice's person node as her token are %+v, want the run's authored_by with its words as the excerpt", edges)
	}
	for name, reader := range map[string]model.Actor{"alice's cookie": aliceCookie, "bob's token": bobToken, "the shared bearer": {}} {
		if node, found, err := refs.Node(ctx, pool, apitest.RecordedReader(t, pool, reader), graphstore.KindInteraction, asked.ID, true); err != nil || found {
			t.Errorf("%s reads the token's run: found %t (%+v), %v; want what an address nobody holds answers", name, found, node, err)
		}
		edges, err := refs.Edges(ctx, pool, apitest.RecordedReader(t, pool, reader), refs.Query{Direction: "in", Kind: graphstore.KindPerson, ID: alice})
		if err != nil {
			t.Fatalf("read the edges into alice's person node as %s: %v", name, err)
		}
		if slices.ContainsFunc(edges, func(edge refs.Edge) bool { return edge.Node.Kind == graphstore.KindInteraction }) {
			t.Errorf("%s reads an interaction among the edges into alice's person node: %+v", name, edges)
		}
	}

	nobodys, err := api.ServerRecordGoingRequestForTest(rig.Server, ctx, model.Actor{}, "", "whose run is this?")
	if err != nil {
		t.Fatalf("record a run whose author is nobody: %v", err)
	}
	for name, reader := range map[string]model.Actor{"alice's cookie": aliceCookie, "alice's token": aliceToken, "the shared bearer": {}} {
		if node, found, err := refs.Node(ctx, pool, apitest.RecordedReader(t, pool, reader), graphstore.KindInteraction, nobodys.ID, true); err != nil || found {
			t.Errorf("%s reads the run nobody asked: found %t (%+v), %v; want nobody to", name, found, node, err)
		}
	}
	authors, err := graphstore.CurrentOut(ctx, pool, graphstore.KindInteraction, nobodys.ID, []string{graphstore.TupleAuthoredBy})
	if err != nil {
		t.Fatalf("read the authored_by of the run nobody asked: %v", err)
	}
	if len(authors) != 0 {
		t.Fatalf("the run nobody asked states authored_by %+v, want none", authors)
	}
	if _, held, err := graphstore.ReadNode[graphstore.InteractionAttributes](ctx, pool, graphstore.KindInteraction, nobodys.ID); err != nil || !held {
		t.Fatalf("the run nobody asked holds its node %t (%v), want it written like any run", held, err)
	}
}

func TestARunWithNoNodeGetsNoneFromItsRow(t *testing.T) {
	t.Parallel()
	rig := newGoingRig(t)
	ctx := t.Context()
	pool := rig.Database.Pool
	var id string
	facts.RowWithoutFacts(t, pool, &id, `
		insert into going_requests (author, project, words, created_at, ends_at)
		values ('{"kind":"user","id":"alice@example.com"}'::jsonb, 'TEST', 'Who made this row?', now(), now() + interval '1 minute')
		returning id::text
	`)
	if _, err := apigoing.AppendGoingEventForTest(ctx, pool, id, going.Text("A word.")); !errors.Is(err, apigoing.ErrGoingRunGoneForTest) {
		t.Errorf("a frame of a run with no node: %v, want %v", err, apigoing.ErrGoingRunGoneForTest)
	}
	if _, err := apigoing.EndGoingRunForTest(ctx, pool, id, going.Fault(going.AnswerStopped)); !errors.Is(err, apigoing.ErrGoingRunGoneForTest) {
		t.Errorf("the ending of a run with no node: %v, want %v", err, apigoing.ErrGoingRunGoneForTest)
	}
	if done, err := apigoing.GoRunGoneForTest(ctx, pool, id); err != nil || apigoing.GoingRunGoneStatedForTest(&done) {
		t.Errorf("the sweep of a run with no node stated it gone %t, %v, want nothing stated", apigoing.GoingRunGoneStatedForTest(&done), err)
	}
	if _, held, err := graphstore.ReadNode[graphstore.InteractionAttributes](ctx, pool, graphstore.KindInteraction, id); err != nil || held {
		t.Errorf("the run has a node %t, %v, want none", held, err)
	}
	requireNoFrameOf(t, rig.Database, id, "a run with no node")
}
