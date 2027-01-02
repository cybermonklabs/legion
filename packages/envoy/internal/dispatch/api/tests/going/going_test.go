//go:build testhooks

package going_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apigoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testwait"
)

var signedInAsker = model.Actor{Kind: "user", ID: apitest.GoingAsker.ID, Credential: core.PersonCredentialForTest, Proven: true}

func newGoingRig(t *testing.T) testserver.GoingRig {
	t.Helper()
	_, database, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	return testserver.GoingRig{Server: testserver.DirectServer(deps), Database: database}
}

func TestAGoingRequestRecordsItsWindowAndReadsBack(t *testing.T) {
	t.Parallel()
	rig := newGoingRig(t)
	recorded := rig.Record(t, "what is going on?")
	if lease := recorded.EndsAt.Sub(recorded.CreatedAt); lease != apigoing.GoingRunLeaseForTest {
		t.Fatalf("the run's lease is %v (created_at %v, ends_at %v), want %v",
			lease, recorded.CreatedAt, recorded.EndsAt, apigoing.GoingRunLeaseForTest)
	}
	const earlierWindow = 20 * time.Minute
	var stored string
	var holds bool
	if err := rig.Database.Pool.QueryRow(context.Background(), `
		select format('row %s, node %s, lease %s', r.ends_at - r.created_at, n.ends_at - r.created_at, coalesce((r.lease_ends_at - r.created_at)::text, 'none')),
		       coalesce(r.ends_at - r.created_at = make_interval(secs => $2) and n.ends_at - r.created_at = make_interval(secs => $2)
		                and r.lease_ends_at - r.created_at = make_interval(secs => $3), false)
		from going_requests r join going_request_facts n on n.id = r.id::text where r.id = $1::uuid`,
		recorded.ID, earlierWindow.Seconds(), apigoing.GoingRunLeaseForTest.Seconds()).Scan(&stored, &holds); err != nil {
		t.Fatalf("read the stored ends of run %s: %v", recorded.ID, err)
	}
	if !holds {
		t.Fatalf("the start stores %s after created_at, want the row's and the node's ends_at %v, the window a server of the earlier build reads, and lease_ends_at %v",
			stored, earlierWindow, apigoing.GoingRunLeaseForTest)
	}
	read, err := api.ServerReadGoingRequestForTest(rig.Server, context.Background(), recorded.ID, signedInAsker)
	if err != nil {
		t.Fatalf("read the run back: %v", err)
	}
	if !read.Author.SameAs(apitest.GoingAsker) || read.Project != "TEST" || read.Words != "what is going on?" {
		t.Fatalf("read back author %+v project %q words %q, want alice's TEST question", read.Author, read.Project, read.Words)
	}
	if !read.CreatedAt.Equal(recorded.CreatedAt) || !read.EndsAt.Equal(recorded.EndsAt) || read.ID != recorded.ID {
		t.Fatalf("read back %+v, want the row the POST stored %+v", read, recorded)
	}
	_, err = api.ServerReadGoingRequestForTest(rig.Server, context.Background(), "00000000-0000-4000-8000-00000000000a", signedInAsker)
	if !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("reading a run nobody asked for: %v, want pgx.ErrNoRows", err)
	}
}

func TestGoingEventsAppendInSequenceAndReadAfterOne(t *testing.T) {
	t.Parallel()
	rig := newGoingRig(t)
	run := rig.Record(t, "who closed INFRA-1?")
	ctx := context.Background()
	for number, event := range []going.Event{going.Text("Nobody "), going.Text("has."), going.Item(going.Hit{Kind: "issue", ID: "INFRA-1", Title: "One", Href: "/issues/INFRA-1"})} {
		sequence, err := apigoing.AppendGoingEventForTest(ctx, rig.Database.Pool, run.ID, event)
		if err != nil {
			t.Fatalf("append %s: %v", event.Name, err)
		}
		if sequence != number+1 {
			t.Fatalf("%s took sequence %d, want %d: the frames follow one another", event.Name, sequence, number+1)
		}
	}
	ended, err := apigoing.EndGoingRunForTest(ctx, rig.Database.Pool, run.ID, going.End(2, 1))
	if err != nil {
		t.Fatalf("end the run: %v", err)
	}
	if ended.Sequence != 4 {
		t.Fatalf("the end took sequence %d, want 4", ended.Sequence)
	}

	after, _, err := api.ServerReadGoingStreamForTest(rig.Server, ctx, run.ID, 2)
	if err != nil {
		t.Fatalf("read the frames after 2: %v", err)
	}
	if len(after) != 2 || after[0].Sequence != 3 || after[0].Event.Name != contracts.GoingEventItem ||
		after[1].Sequence != 4 || after[1].Event.Name != contracts.GoingEventEnd {
		t.Fatalf("the frames after 2 are %+v, want the item then the end", after)
	}
	data, ok := after[0].Event.Data.(json.RawMessage)
	if !ok {
		t.Fatalf("the item's payload is %T, want the JSON the row holds", after[0].Event.Data)
	}
	if !apitest.JsonEqual(t, data, `{"kind":"issue","id":"INFRA-1","title":"One","href":"/issues/INFRA-1"}`) {
		t.Fatalf("the item frame carries %s, want the hit it named", data)
	}
	if frames := rig.Frames(t, run.ID); len(frames) != 4 {
		t.Fatalf("the stream holds %v, want four frames from sequence 1", frames)
	}
}

func TestASecondTerminalWriteOfAGoingRunAnswersTheStoredFrame(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct{ first, second going.Event }{
		"the answer ends, then the deadline": {going.End(12, 2), going.Fault(contracts.GoingErrorAnswerDidNotArrive)},
		"the deadline ends, then the answer": {going.Fault(contracts.GoingErrorAnswerFailed), going.End(3, 0)},
	} {
		t.Run(name, func(t *testing.T) {
			rig := newGoingRig(t)
			run := rig.Record(t, "what happened?")
			ctx := context.Background()
			if _, err := apigoing.AppendGoingEventForTest(ctx, rig.Database.Pool, run.ID, going.Text("Something")); err != nil {
				t.Fatalf("append the answer's first frame: %v", err)
			}
			first, err := apigoing.EndGoingRunForTest(ctx, rig.Database.Pool, run.ID, test.first)
			if err != nil {
				t.Fatalf("end the run with %s: %v", test.first.Name, err)
			}
			if first.Sequence != 2 || first.Event.Name != test.first.Name {
				t.Fatalf("the first ending is %+v, want %s at sequence 2", first, test.first.Name)
			}
			stored := rig.Frames(t, run.ID)

			second, err := apigoing.EndGoingRunForTest(ctx, rig.Database.Pool, run.ID, test.second)
			if err != nil {
				t.Fatalf("the second ending (%s): %v", test.second.Name, err)
			}
			if second.Sequence != first.Sequence || second.Event.Name != test.first.Name {
				t.Fatalf("the second ending answered %+v, want the stored %s at sequence %d",
					second, test.first.Name, first.Sequence)
			}
			data, err := json.Marshal(second.Event.Data)
			if err != nil {
				t.Fatalf("marshal the answered payload: %v", err)
			}
			wanted, err := json.Marshal(test.first.Data)
			if err != nil {
				t.Fatalf("marshal the stored payload: %v", err)
			}
			if !apitest.JsonEqual(t, data, string(wanted)) {
				t.Fatalf("the second ending answered the payload %s, want the stored %s", data, wanted)
			}
			if frames := rig.Frames(t, run.ID); !apitest.EqualStrings(frames, stored) {
				t.Fatalf("the second ending left %v, want the stream it found %v", frames, stored)
			}
		})
	}
}

func TestAGoingRunTakesNoFrameOnceItHasEnded(t *testing.T) {
	t.Parallel()
	rig := newGoingRig(t)
	ctx := context.Background()
	run := rig.Record(t, "is it over?")
	if _, err := apigoing.EndGoingRunForTest(ctx, rig.Database.Pool, run.ID, going.Fault(contracts.GoingErrorAnswerFailed)); err != nil {
		t.Fatalf("end the run: %v", err)
	}
	ended := rig.Frames(t, run.ID)
	if _, err := apigoing.AppendGoingEventForTest(ctx, rig.Database.Pool, run.ID, going.Text("more")); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("appending to an ended run: %v, want pgx.ErrNoRows", err)
	}
	if _, err := apigoing.EndGoingRunForTest(ctx, rig.Database.Pool, run.ID, going.Text("more")); err == nil {
		t.Fatal("ending a run with a text frame was accepted; only end and error end a run")
	}
	if frames := rig.Frames(t, run.ID); !apitest.EqualStrings(frames, ended) {
		t.Fatalf("the ended run holds %v, want the one ending %v", frames, ended)
	}
}

func TestTheGoingSweepEndsARunPastItsWindowOnce(t *testing.T) {
	t.Parallel()
	rig := newGoingRig(t)
	ctx := context.Background()
	abandoned := rig.Record(t, "who is answering this?")
	if _, err := apigoing.AppendGoingEventForTest(ctx, rig.Database.Pool, abandoned.ID, going.Text("Half an ")); err != nil {
		t.Fatalf("append the abandoned run's frame: %v", err)
	}
	ended := rig.Record(t, "and this one?")
	if _, err := apigoing.EndGoingRunForTest(ctx, rig.Database.Pool, ended.ID, going.End(4, 1)); err != nil {
		t.Fatalf("end the finished run: %v", err)
	}
	live := rig.Record(t, "still thinking")

	cut := testserver.DatabaseNow(t, rig.Database.Pool)
	rig.Stage(t, abandoned.ID, cut.Add(-time.Minute), cut.Add(-time.Second))
	rig.Stage(t, ended.ID, cut.Add(-time.Minute), cut.Add(-time.Second))
	rig.Stage(t, live.ID, live.CreatedAt, cut.Add(-999*time.Millisecond))
	endedFrames := rig.Frames(t, ended.ID)

	if err := apigoing.SweepGoingRequestsForTest(ctx, rig.Database.Pool, &cut); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	deadline := fmt.Sprintf(`2 %s {"code":%q}`, contracts.GoingEventError, contracts.GoingErrorAnswerDidNotArrive)
	swept := rig.Frames(t, abandoned.ID)
	if len(swept) != 2 || swept[1] != deadline {
		t.Fatalf("the swept run holds %v, want its own frame and %s", swept, deadline)
	}
	if frames := rig.Frames(t, ended.ID); !apitest.EqualStrings(frames, endedFrames) {
		t.Fatalf("the sweep left the finished run holding %v, want %v", frames, endedFrames)
	}
	if frames := rig.Frames(t, live.ID); len(frames) != 0 {
		t.Fatalf("the sweep ended a run still inside its window: %v", frames)
	}

	if err := apigoing.SweepGoingRequestsForTest(ctx, rig.Database.Pool, &cut); err != nil {
		t.Fatalf("second sweep: %v", err)
	}
	if frames := rig.Frames(t, abandoned.ID); !apitest.EqualStrings(frames, swept) {
		t.Fatalf("a second sweep left %v, want the one ending %v", frames, swept)
	}

	_, state, err := api.ServerReadGoingStreamAtForTest(rig.Server, ctx, abandoned.ID, 0, &cut)
	if err != nil {
		t.Fatalf("read the swept run's state: %v", err)
	}
	if state.Terminal != 2 || !state.PastDeadline {
		t.Fatalf("the swept run reads %+v, want its ending at sequence 2 and past its deadline", state)
	}
	if _, state, err := api.ServerReadGoingStreamAtForTest(rig.Server, ctx, live.ID, 0, &cut); err != nil || state.Terminal != 0 || state.PastDeadline {
		t.Fatalf("the live run reads %+v (%v), want no ending stored and not past its deadline", state, err)
	}
	if _, err := apigoing.EndGoingRunForTest(ctx, rig.Database.Pool, live.ID, going.Fault(contracts.GoingErrorServerBusy)); err != nil {
		t.Fatalf("the live run's own ending was refused: %v", err)
	}
	busy := fmt.Sprintf(`1 %s {"code":%q}`, contracts.GoingEventError, contracts.GoingErrorServerBusy)
	if frames := rig.Frames(t, live.ID); len(frames) != 1 || frames[0] != busy {
		t.Fatalf("the live run holds %v, want its own ending %s", frames, busy)
	}
}

func TestTheGoingSweepEndsARunOverdueByMoreThanADay(t *testing.T) {
	t.Parallel()
	rig := newGoingRig(t)
	ctx := context.Background()
	const overdueBy = 25 * time.Hour
	older := rig.Record(t, "asked more than a day ago")
	rig.Age(t, older.ID, 30*time.Minute, overdueBy)
	live := rig.Record(t, "asked just now")

	if err := apigoing.SweepGoingRequestsForTest(ctx, rig.Database.Pool, nil); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	deadline := fmt.Sprintf(`1 %s {"code":%q}`, contracts.GoingEventError, contracts.GoingErrorAnswerDidNotArrive)
	if frames := rig.Frames(t, older.ID); len(frames) != 1 || frames[0] != deadline {
		t.Fatalf("run %s, past its deadline by %v, holds %v after the sweep, want the deadline's ending %s",
			older.ID, overdueBy, frames, deadline)
	}
	if _, state, err := api.ServerReadGoingStreamForTest(rig.Server, ctx, older.ID, 0); err != nil || state.Terminal != 1 || !state.PastDeadline {
		t.Fatalf("run %s reads %+v (%v) after the sweep, want its ending at sequence 1 and past its deadline", older.ID, state, err)
	}
	if frames := rig.Frames(t, live.ID); len(frames) != 0 {
		t.Fatalf("the sweep ended a run still inside its own window: %v", frames)
	}
}

// If this test fails because it is brittle, delete it.
func TestTheNextFrameReadsTwoIndexProbes(t *testing.T) {
	t.Parallel()
	rig := newGoingRig(t)
	ctx := context.Background()
	run := rig.Record(t, "how many frames does this read?")
	custom := apitest.PlanWithoutSeqScans(t, rig.Database, apigoing.GoingNextFrameForTest, run.ID, contracts.GoingEventText, []byte(`{"text":"a"}`))
	connection, err := rig.Database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for the generic plan: %v", err)
	}
	defer connection.Release()
	generic := explaintest.GenericPlan(t, ctx, connection, "going_next_frame", apigoing.GoingNextFrameForTest,
		[]string{"text", "text", "jsonb"}, []string{"'" + run.ID + "'", "'" + contracts.GoingEventText + "'", `'{"text":"a"}'`},
		"set local enable_seqscan = off")
	for _, planned := range []struct {
		name string
		plan json.RawMessage
	}{{"the next frame's read", custom}, {"the next frame's read under a generic plan", generic}} {
		for _, relation := range []string{"graph_tuples", "going_requests"} {
			if explaintest.SeqScansRelation(t, planned.plan, relation) {
				t.Errorf("%s scans %s:\n%s", planned.name, relation, planned.plan)
			}
		}
		var probes int
		for _, scan := range explaintest.IndexScans(t, planned.plan) {
			if scan.Relation != "graph_tuples" {
				continue
			}
			probes++
			if scan.Index != "graph_tuples_values" || !strings.Contains(scan.Cond, "from_id") {
				t.Errorf("%s reads %s on `%s`, want a probe of graph_tuples_values keyed by the run:\n%s", planned.name, scan, scan.Cond, planned.plan)
			}
		}
		if probes != 2 {
			t.Errorf("%s reads graph_tuples %d times, want one probe for the next number and one for the ending:\n%s", planned.name, probes, planned.plan)
		}
		for _, node := range explaintest.Nodes(t, planned.plan) {
			if node.Type == "Aggregate" {
				t.Errorf("%s runs %s over the run's frames:\n%s", planned.name, node, planned.plan)
			}
		}
	}
}

func TestTheMaintenancePassEndsAGoingRunNobodyReads(t *testing.T) {
	t.Parallel()
	rig := newGoingRig(t)
	abandoned := rig.Record(t, "nobody is answering this")
	rig.Age(t, abandoned.ID, time.Minute, time.Second)
	usecases.MaintenancePassForTest(context.Background(), rig.Database.Pool)
	if _, state, err := api.ServerReadGoingStreamForTest(rig.Server, context.Background(), abandoned.ID, 0); err != nil || state.Terminal == 0 {
		t.Fatalf("after a maintenance pass the abandoned run reads %+v (%v), want it ended", state, err)
	}
	deadline := fmt.Sprintf(`1 %s {"code":%q}`, contracts.GoingEventError, contracts.GoingErrorAnswerDidNotArrive)
	if frames := rig.Frames(t, abandoned.ID); len(frames) != 1 || frames[0] != deadline {
		t.Fatalf("the maintenance pass left %v, want %s", frames, deadline)
	}
}

func TestAGoingTerminalWriteForAMissingRunFailsNoSweep(t *testing.T) {
	t.Parallel()
	rig := newGoingRig(t)
	ctx := context.Background()
	stale := rig.Record(t, "asked an age ago")
	rig.Age(t, stale.ID, 2*time.Hour+time.Minute, 2*time.Hour)
	deleted := rig.Record(t, "and this one, which is gone by the time it is ended")
	rig.Age(t, deleted.ID, 2*time.Minute, 2*time.Second)
	overdue := rig.Record(t, "who ends this one?")
	rig.Age(t, overdue.ID, time.Minute, time.Second)

	deleting, err := rig.Database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the delete of the run under the sweep: %v", err)
	}
	defer deleting.Rollback(ctx)
	if _, err := deleting.Exec(ctx, `delete from going_requests where id = $1::uuid`, deleted.ID); err != nil {
		t.Fatalf("delete the run under the sweep: %v", err)
	}
	var holder uint32
	if err := deleting.QueryRow(ctx, `select pg_backend_pid()`).Scan(&holder); err != nil {
		t.Fatalf("read the deleting backend: %v", err)
	}
	swept := make(chan error, 1)
	go func() { swept <- apigoing.SweepGoingRequestsForTest(ctx, rig.Database.Pool, nil) }()
	apitest.WaitUntil(t, "the sweep's write of the deleted run waiting on its row", func() bool {
		var waiting bool
		if err := rig.Database.Pool.QueryRow(ctx, `
			select exists (select 1 from pg_stat_activity where datname = current_database() and $1::integer = any(pg_blocking_pids(pid)))
		`, int64(holder)).Scan(&waiting); err != nil {
			t.Fatalf("read what waits on the delete: %v", err)
		}
		return waiting
	})
	if err := deleting.Commit(ctx); err != nil {
		t.Fatalf("commit the delete: %v", err)
	}
	if err := testwait.Receive(t, "the sweep to finish after the delete committed", swept); err != nil {
		t.Fatalf("the sweep failed over one run deleted under it: %v", err)
	}

	ending := fmt.Sprintf(`1 %s {"code":%q}`, contracts.GoingEventError, contracts.GoingErrorAnswerDidNotArrive)
	if frames := rig.Frames(t, overdue.ID); len(frames) != 1 || frames[0] != ending {
		t.Fatalf("the run read after the deleted one holds %v, want %s", frames, ending)
	}
	requireNoFrameOf(t, rig.Database, deleted.ID, "the run deleted under the sweep")
	if _, held, err := graphstore.ReadNode[graphstore.InteractionAttributes](ctx, rig.Database.Pool, graphstore.KindInteraction, deleted.ID); err != nil || !held {
		t.Fatalf("the deleted run's interaction node reads held %t (%v), want it standing: the delete removes the row alone", held, err)
	}
	staleNode, held, err := graphstore.ReadNode[graphstore.InteractionAttributes](ctx, rig.Database.Pool, graphstore.KindInteraction, stale.ID)
	if err != nil || !held || staleNode.State != graphstore.StateGone {
		t.Fatalf("the node of run %s, two hours old, reads held %t at state %q (%v) after the sweep, want it standing and gone",
			stale.ID, held, staleNode.State, err)
	}
	if _, err := api.ServerReadGoingRequestForTest(rig.Server, ctx, stale.ID, signedInAsker); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("run %s, two hours old, reads its row (%v) after the sweep, want it removed", stale.ID, err)
	}
	if values := apitest.RunFrameValues(t, rig.Database, stale.ID); len(values) != 1 || values[0].Sequence != 1 ||
		values[0].Name != contracts.GoingEventError {
		t.Fatalf("run %s, two hours old, holds the frame values %+v after the sweep, want its ending at sequence 1 kept", stale.ID, values)
	}

	const nobodys = "00000000-0000-4000-8000-00000000000b"
	if _, err := apigoing.AppendGoingEventForTest(ctx, rig.Database.Pool, nobodys, going.Text("to nobody")); !errors.Is(err, apigoing.ErrGoingRunGoneForTest) {
		t.Fatalf("a frame of a run nobody recorded: %v, want %v", err, apigoing.ErrGoingRunGoneForTest)
	}
	if _, err := apigoing.EndGoingRunForTest(ctx, rig.Database.Pool, nobodys, going.Fault(contracts.GoingErrorAnswerDidNotArrive)); !errors.Is(err, apigoing.ErrGoingRunGoneForTest) {
		t.Fatalf("ending a run nobody recorded: %v, want %v", err, apigoing.ErrGoingRunGoneForTest)
	}
	if _, held, err := graphstore.ReadNode[graphstore.InteractionAttributes](ctx, rig.Database.Pool, graphstore.KindInteraction, nobodys); err != nil || held {
		t.Fatalf("a run nobody recorded reads a node held %t (%v), want none", held, err)
	}
	requireNoFrameOf(t, rig.Database, nobodys, "a run nobody recorded")
}

func requireNoFrameOf(t *testing.T, database *store.Store, run, what string) {
	t.Helper()
	var rows, values int
	if err := database.Pool.QueryRow(context.Background(), `
		select (select count(*) from going_events where request_id = $1::uuid),
		       (select count(*) from graph_tuples where from_kind = $2 and from_id = $3 and kind = $4)
	`, run, graphstore.KindInteraction, run, graphstore.AttributeFrame).Scan(&rows, &values); err != nil {
		t.Fatalf("count the frames of %s: %v", what, err)
	}
	if rows != 0 || values != 0 {
		t.Fatalf("%s stored %d going_events rows and %d frame values, want none", what, rows, values)
	}
}
