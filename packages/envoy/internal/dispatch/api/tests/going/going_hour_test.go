//go:build testhooks

package going_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

const laterRunSource = "going_runs"

func requireRunSource(t *testing.T, database *store.Store, run, when string) {
	t.Helper()
	var attribute *string
	var values []string
	if err := database.Pool.QueryRow(context.Background(), `
		select (select n.attributes->>$3 from graph_nodes n where n.kind = $1 and n.id = $2),
		       array(select t.to_id from graph_tuples t
		             where t.from_kind = $1 and t.from_id = $2 and t.kind = $3 and t.to_kind = $4 order by t.seq)
	`, graphstore.KindInteraction, run, graphstore.AttributeSource, graphstore.KindValue).Scan(&attribute, &values); err != nil {
		t.Fatalf("%s, read the source of run %s: %v", when, run, err)
	}
	read := "no source attribute"
	if attribute != nil {
		read = fmt.Sprintf("the source attribute %q", *attribute)
	}
	if attribute == nil || *attribute != graphstore.SourceGoingRequests || !slices.Equal(values, []string{graphstore.SourceGoingRequests}) {
		t.Fatalf("%s, the interaction node of run %s holds %s and the source value tuples %q, want the source %q, as its attribute and as one value tuple",
			when, run, read, values, graphstore.SourceGoingRequests)
	}
}

func tuplesOutOfRun(t *testing.T, database *store.Store, run, kind string) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from graph_tuples where from_kind = $1 and from_id = $2 and kind = $3
	`, graphstore.KindInteraction, run, kind).Scan(&count); err != nil {
		t.Fatalf("count the %s tuples out of run %s: %v", kind, run, err)
	}
	return count
}

func runRows(t *testing.T, database *store.Store, run string) (int, int) {
	t.Helper()
	var requests, events int
	if err := database.Pool.QueryRow(context.Background(), `
		select (select count(*) from going_requests where id = $1::uuid),
		       (select count(*) from going_events where request_id = $1::uuid)
	`, run).Scan(&requests, &events); err != nil {
		t.Fatalf("count the rows of run %s: %v", run, err)
	}
	return requests, events
}

func TestARunIsGoneAfterOneHour(t *testing.T) {
	t.Parallel()
	routes := newGoingRoutesRig(t, nil)
	rig := testserver.GoingRig{Server: routes.Server, Database: routes.Database}
	ctx := context.Background()
	pool := rig.Database.Pool
	author, other := apitest.GoingAsker.ID, "bob"
	issue := testserver.CreateTestIssue(t, routes.Handler, "HOUR", "The issue a run writes on")

	record := func(words string) api.GoingRequestForTest {
		t.Helper()
		run, err := api.ServerRecordGoingRequestForTest(rig.Server, ctx, apitest.GoingAsker, "", words)
		if err != nil {
			t.Fatalf("record the run asking %q: %v", words, err)
		}
		if _, err := api.AppendGoingEventForTest(ctx, pool, run.ID, going.Text("Half an ")); err != nil {
			t.Fatalf("append the frame of run %s: %v", run.ID, err)
		}
		return run
	}
	dateBack := func(run api.GoingRequestForTest, by time.Duration) {
		t.Helper()
		rig.Age(t, run.ID, by, by-contracts.GoingRunWindow)
		if _, err := pool.Exec(ctx, `update graph_nodes set made_at = now() - $3::interval where kind = $1 and id = $2`,
			graphstore.KindInteraction, run.ID, by.String()); err != nil {
			t.Fatalf("date the node of run %s back %v: %v", run.ID, by, err)
		}
	}
	interactionRef := func(run string) string { return "dispatch://interaction/" + run }
	readsAt := func(run, login string) (string, string) {
		t.Helper()
		address := apitest.ReferencesAt(t, routes.Handler, "from", interactionRef(run), login)
		stream := routes.Stream(t, run, login, "")
		return fmt.Sprintf("%d %s", address.Code, apitest.ResponseCode(t, address)), fmt.Sprintf("%d %s", stream.Code, apitest.ResponseCode(t, stream))
	}
	addressGone, streamGone := "404 NOT_FOUND", "404 "+apicode.GoingRequestNotFound.V1Name()
	namesRun := func(ref, login, run string) bool {
		t.Helper()
		response := apitest.ReferencesAt(t, routes.Handler, "from", ref, login)
		if response.Code != http.StatusOK {
			t.Fatalf("%s's references out of %s answer %d %s", login, ref, response.Code, response.Body.String())
		}
		return slices.ContainsFunc(apitest.DecodeBody[model.GraphReferences](t, response).Edges, func(edge model.GraphEdge) bool {
			return edge.Node.Kind == graphstore.KindInteraction && edge.Node.ID == run
		})
	}

	gone := record("asked an hour and a minute ago")
	written := apitest.RequestForRun(t, routes.Handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
		map[string]any{"body": "The run's comment on the issue."}, author, gone.ID)
	if written.Code != http.StatusCreated {
		t.Fatalf("write the comment under run %s's header: status=%d body=%s", gone.ID, written.Code, written.Body.String())
	}
	comment := apitest.DecodeBody[apitest.WrittenRecord](t, written).ID
	commentRef := "dispatch://" + issue + "/comment/" + comment
	if count := apitest.ChangedByRunCount(t, rig.Database, graphstore.KindComment, comment, gone.ID); count != 1 {
		t.Fatalf("the comment written under run %s holds %d changed_by_run tuples to it, want one", gone.ID, count)
	}
	live := record("asked fifty-nine minutes ago")
	rowless := record("asked an hour and a minute ago, its rows deleted by a process of the release before")
	dateBack(gone, time.Hour+time.Minute)
	dateBack(live, 59*time.Minute)
	dateBack(rowless, time.Hour+time.Minute)
	if _, err := pool.Exec(ctx, `delete from going_requests where id = $1::uuid`, rowless.ID); err != nil {
		t.Fatalf("delete the rows of run %s as a process of the release before does: %v", rowless.ID, err)
	}

	asked := time.Now().Add(-time.Hour - time.Minute).UTC()
	later := graphstore.Interaction{
		ID: uuid.NewString(), Author: apitest.GoingAsker.Recorded(), Words: "a History turn of a later release",
		At: asked, EndsAt: asked.Add(contracts.GoingRunWindow),
	}
	nodes, tuples := graphstore.InteractionFacts(later)
	attributes := nodes[0].Attributes.(graphstore.InteractionAttributes)
	attributes.Source = laterRunSource
	nodes[0].Attributes = attributes
	for index := range tuples {
		if tuples[index].Kind == graphstore.AttributeSource {
			tuples[index].ToID = laterRunSource
		}
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the later release's node: %v", err)
	}
	if err := graphstore.Write(ctx, tx, nodes, tuples); err != nil {
		t.Fatalf("write the later release's interaction node %s: %v", later.ID, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the later release's interaction node %s: %v", later.ID, err)
	}

	for _, run := range []api.GoingRequestForTest{gone, live, rowless} {
		requireRunSource(t, rig.Database, run.ID, "before the sweep")
		if address := apitest.ReferencesAt(t, routes.Handler, "from", interactionRef(run.ID), author).Code; address != http.StatusOK {
			t.Fatalf("before the sweep, run %s's address answers its author %d, want it read", run.ID, address)
		}
	}
	if !namesRun(commentRef, author, gone.ID) {
		t.Fatalf("before the sweep, the author's references of the comment %s name no run %s", comment, gone.ID)
	}
	if requests, events := runRows(t, rig.Database, gone.ID); requests != 1 || events != 1 {
		t.Fatalf("before the sweep, run %s holds %d going_requests and %d going_events rows, want one of each", gone.ID, requests, events)
	}
	ownFrame := apitest.RunFrameValues(t, rig.Database, gone.ID)
	if len(ownFrame) != 1 {
		t.Fatalf("before the sweep, run %s holds the frame values %+v, want its own one", gone.ID, ownFrame)
	}

	if err := api.SweepGoingRequestsForTest(ctx, pool, nil); err != nil {
		t.Fatalf("sweep: %v", err)
	}

	if node, held, err := graphstore.ReadNode[graphstore.InteractionAttributes](ctx, pool, graphstore.KindInteraction, gone.ID); err != nil || !held || node.State != graphstore.StateGone {
		t.Errorf("run %s, asked an hour and a minute ago, reads its node row held %t at state %q (%v) after the sweep, want its node row standing at state gone",
			gone.ID, held, node.State, err)
	}
	if address, stream := readsAt(gone.ID, author); address != addressGone || stream != streamGone {
		t.Errorf("run %s, asked an hour and a minute ago, still reads after the sweep: its address answers its author %q and its stream %q, want %q and %q",
			gone.ID, address, stream, addressGone, streamGone)
	}
	if namesRun(commentRef, author, gone.ID) {
		t.Errorf("after the sweep, the author's references of the comment %s still name run %s, which is gone", comment, gone.ID)
	}
	if requests, events := runRows(t, rig.Database, gone.ID); requests != 0 || events != 0 {
		t.Errorf("run %s, asked an hour and a minute ago, holds %d going_requests and %d going_events rows after the sweep, want none",
			gone.ID, requests, events)
	}
	var words []string
	if err := pool.QueryRow(ctx, `
		select array(select to_id from graph_tuples where from_kind = $1 and from_id = $2 and kind = $3 and to_kind = $4 order by seq)
	`, graphstore.KindInteraction, gone.ID, graphstore.AttributeWords, graphstore.KindValue).Scan(&words); err != nil {
		t.Fatalf("read the words of run %s: %v", gone.ID, err)
	}
	if !slices.Equal(words, []string{gone.Words}) {
		t.Errorf("run %s holds the words value tuples %q after the sweep, want its words %q kept", gone.ID, words, gone.Words)
	}
	frames := apitest.RunFrameValues(t, rig.Database, gone.ID)
	if len(frames) != 2 || frames[0].Sequence != ownFrame[0].Sequence || frames[0].Name != ownFrame[0].Name ||
		frames[1].Name != contracts.GoingEventError {
		t.Errorf("run %s holds the frame values %+v after the sweep, want its own frame %+v kept and the deadline's ending the sweep stored",
			gone.ID, frames, ownFrame[0])
	}
	if count := tuplesOutOfRun(t, rig.Database, gone.ID, graphstore.AttributeFrame); count != 2 {
		t.Errorf("graph_tuples holds %d frame tuples of run %s after the sweep, want its two kept", count, gone.ID)
	}
	if count := apitest.ChangedByRunCount(t, rig.Database, graphstore.KindComment, comment, gone.ID); count != 1 {
		t.Errorf("the comment %s holds %d changed_by_run tuples to run %s after the sweep, want its one kept", comment, count, gone.ID)
	}
	requireRunSource(t, rig.Database, gone.ID, "after the sweep")

	if node, held, err := graphstore.ReadNode[graphstore.InteractionAttributes](ctx, pool, graphstore.KindInteraction, live.ID); err != nil || !held || node.State != graphstore.StateLive {
		t.Errorf("run %s, asked fifty-nine minutes ago, reads its node held %t at state %q (%v) after the sweep, want it live",
			live.ID, held, node.State, err)
	}
	if requests, events := runRows(t, rig.Database, live.ID); requests != 1 || events != 2 {
		t.Errorf("run %s, asked fifty-nine minutes ago, holds %d going_requests and %d going_events rows after the sweep, want its row, its frame and the deadline's ending",
			live.ID, requests, events)
	}
	if address := apitest.ReferencesAt(t, routes.Handler, "from", interactionRef(live.ID), author).Code; address != http.StatusOK {
		t.Errorf("run %s, asked fifty-nine minutes ago, answers its author %d at its address after the sweep, want it read", live.ID, address)
	}
	streamed := routes.Stream(t, live.ID, author, "")
	wantStream := fmt.Sprintf("id: 1\nevent: %s\ndata: {\"text\":\"Half an \"}\n\nid: 2\nevent: %s\ndata: {\"code\":\"%s\"}\n\n",
		going.Text("").Name, contracts.GoingEventError, contracts.GoingErrorAnswerDidNotArrive)
	if streamed.Code != http.StatusOK || streamed.Body.String() != wantStream {
		t.Errorf("run %s, asked fifty-nine minutes ago, streams its author %d %q after the sweep, want 200 and %q",
			live.ID, streamed.Code, streamed.Body.String(), wantStream)
	}
	if address, stream := readsAt(live.ID, other); address != addressGone || stream != streamGone {
		t.Errorf("run %s, asked fifty-nine minutes ago, answers %s %q at its address and %q through its stream after the sweep, want %q and %q: it is its author's alone",
			live.ID, other, address, stream, addressGone, streamGone)
	}
	requireRunSource(t, rig.Database, live.ID, "after the sweep")

	if node, held, err := graphstore.ReadNode[graphstore.InteractionAttributes](ctx, pool, graphstore.KindInteraction, rowless.ID); err != nil || !held || node.State != graphstore.StateGone {
		t.Errorf("run %s, asked an hour and a minute ago and its rows deleted before the sweep, reads its node row held %t at state %q (%v) after the sweep, want its node row standing at state gone",
			rowless.ID, held, node.State, err)
	}
	if address, _ := readsAt(rowless.ID, author); address != addressGone {
		t.Errorf("run %s, its rows deleted before the sweep, still reads after the sweep: its address answers its author %q, want %q",
			rowless.ID, address, addressGone)
	}
	if count := tuplesOutOfRun(t, rig.Database, rowless.ID, graphstore.AttributeWords); count != 1 {
		t.Errorf("graph_tuples holds %d words tuples of run %s after the sweep, want its one kept", count, rowless.ID)
	}
	requireRunSource(t, rig.Database, rowless.ID, "after the sweep")

	if node, held, err := graphstore.ReadNode[graphstore.InteractionAttributes](ctx, pool, graphstore.KindInteraction, later.ID); err != nil || !held || node.State != graphstore.StateLive {
		t.Errorf("the interaction node %s of the source %s, made an hour and a minute ago, reads held %t at state %q (%v) after the sweep, want it live",
			later.ID, laterRunSource, held, node.State, err)
	}
}

// If this test fails because it is brittle, delete it.
func TestTheSweepReadsOfTheRunsPastTheHourAreBounded(t *testing.T) {
	t.Parallel()
	rig := newGoingRig(t)
	ctx := testwait.Context(t)
	if _, err := rig.Database.Pool.Exec(ctx, `
		insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		select $1, '00000000-0000-4000-8000-' || lpad(n::text, 12, '0'), $1, $2,
		       case when n <= 2048 then $3 else $4 end,
		       jsonb_build_object('source', $5::text),
		       now() - case
		         when n <= 2048 then interval '1 day'
		         when n <= 2056 then interval '2 hours'
		         else interval '30 minutes'
		       end,
		       '{"kind":"user","id":"alice"}'::jsonb, 0
		from generate_series(1, 2064) as history(n)`,
		graphstore.KindInteraction, graphstore.VisibilityAuthor, graphstore.StateGone, graphstore.StateLive, graphstore.SourceGoingRequests); err != nil {
		t.Fatalf("seed gone, expired live, and recent live run nodes: %v", err)
	}
	if err := testdb.ExecSetupMaintenance(ctx, rig.Database.Pool, `analyze graph_nodes`); err != nil {
		t.Fatalf("analyze the graph catalogue before planning the sweep: %v", err)
	}
	const index = "graph_nodes_interaction_live"
	apitest.SeedExec(t, rig.Database, "runs for the planner to weigh the index against", `
		insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		select $1, gen_random_uuid()::text, $1, $2, case when n % 10 = 0 then $3 else $4 end,
		       jsonb_build_object($5::text, $6::text), now() - n * interval '1 minute', '{"kind":"user","id":"alice"}', 0
		  from generate_series(1, 2000) n`,
		graphstore.KindInteraction, graphstore.VisibilityAuthor, graphstore.StateLive, graphstore.StateGone,
		graphstore.AttributeSource, graphstore.SourceGoingRequests)
	apitest.SeedExec(t, rig.Database, "read the runs' statistics", `analyze graph_nodes`)
	seedSweptInteractionNodes(t, rig.Database)
	connection, err := rig.Database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for the generic plans: %v", err)
	}
	defer connection.Release()
	keys := explaintest.NewIndexKeys(rig.Database.Pool)
	hour := contracts.GoingRequestTTL.Seconds()
	literals := []string{fmt.Sprint(hour), fmt.Sprint(api.GoingGoneBatchForTest), "null"}
	for _, read := range []struct {
		name, prepared, statement string
		keyed                     bool
	}{
		{"the read of the runs past the hour", "going_runs_past_the_hour", api.GoingRunsPastTheHourForTest, false},
		{"the read of the runs whose row is gone", "going_rowless_runs", api.GoingRowlessRunsForTest, true},
	} {
		custom := apitest.PlanWithoutSeqScans(t, rig.Database, read.statement, hour, api.GoingGoneBatchForTest, nil)
		generic := explaintest.GenericPlan(t, ctx, connection, read.prepared, read.statement,
			[]string{"double precision", "bigint", "timestamptz"}, literals, "set local enable_seqscan = off")
		for _, planned := range []struct {
			name string
			plan json.RawMessage
		}{{read.name, custom}, {read.name + " under a generic plan", generic}} {
			if explaintest.SeqScansRelation(t, planned.plan, "graph_nodes") {
				t.Errorf("%s scans graph_nodes:\n%s", planned.name, planned.plan)
			}
			if !read.keyed {
				probed := false
				for _, scan := range explaintest.IndexScans(t, planned.plan) {
					if scan.Relation != "graph_nodes" {
						continue
					}
					probed = true
					if !strings.Contains(scan.Cond, "r.id") {
						t.Errorf("%s reads %s on `%s`, want a probe of the run's node keyed by the run's id:\n%s",
							planned.name, scan, scan.Cond, planned.plan)
					}
				}
				if !probed {
					t.Errorf("%s probes graph_nodes nowhere:\n%s", planned.name, planned.plan)
				}
				continue
			}
			keys.RequireIndexKeyed(t, planned.plan, index, planned.name, explaintest.CondRequired)
			for _, scan := range explaintest.IndexScans(t, planned.plan) {
				if scan.Index == index && !strings.Contains(scan.Cond, "made_at <") {
					t.Errorf("%s reads %s on `%s`, want its bound of an hour back on made_at in the index condition:\n%s",
						planned.name, scan, scan.Cond, planned.plan)
				}
			}
		}
	}
}

func seedSweptInteractionNodes(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := testwait.Context(t)
	if _, err := database.Pool.Exec(ctx, `
		insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		select $1, gen_random_uuid()::text, $1, $2, case when n % 100 = 0 then $3 else $4 end,
			jsonb_build_object($5::text, $6::text), now() - make_interval(secs => n),
			jsonb_build_object('kind', 'system', 'id', 'going-sweep'), 0
		from generate_series(3600, 8599) as n`,
		graphstore.KindInteraction, graphstore.VisibilityAuthor, graphstore.StateLive, graphstore.StateGone,
		graphstore.AttributeSource, graphstore.SourceGoingRequests); err != nil {
		t.Fatalf("seed the interaction nodes of the runs the sweep has read: %v", err)
	}
	if err := testdb.ExecSetupMaintenance(ctx, database.Pool, "vacuum analyze public.graph_nodes"); err != nil {
		t.Fatalf("vacuum public.graph_nodes: %v", err)
	}
}
