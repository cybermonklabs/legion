//go:build testhooks

package going_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/connwait"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAnApprovedRowWaitsForAConnectionHoweverLongItTakes(t *testing.T) {
	t.Parallel()
	bounds := connwait.Bounds{First: 200 * time.Millisecond, Later: 400 * time.Millisecond}
	database := storetest.WithConnectionWaits(t, storetest.Open(t), bounds, 6)
	w := testserver.NewHeaderCommandWitnessWithOptions(t, testserver.TestServerOptions{Store: database})
	document := testserver.SeedCommandDocument(t, w)
	writes, held := w.HoldFirstWrite()
	path, client, calls := approvedSuggestions(t, w, document)
	testserver.AwaitSettled(t, w.Db, document.Artifact)
	ended := make(chan rowEnding, 1)
	go func() {
		answer, err := client.Call(t.Context(), calls[0])
		ended <- rowEnding{answer, err}
	}()
	proceed := testwait.Receive(t, "the row's write to begin", held)
	release := storetest.HoldConnections(t, w.Db.Pool, 1)
	proceed()
	select {
	case early := <-ended:
		t.Fatalf("the row ended while no connection was free: HTTP %d %s, %v", early.answer.Status, early.answer.Body, early.err)
	case <-time.After(4 * bounds.Later):
	}
	release()
	testwait.Receive(t, "the approved row to end", ended).requireCarriedOut(t)
	if sent := writes.Load(); sent != 1 {
		t.Errorf("the row was written by %d requests, want the first alone", sent)
	}
	if state := w.ReadPlan(t, path).Rows[0].State; state != "done" {
		t.Errorf("the row stands as %q, want done", state)
	}
	document.RequireSuggestions(t, 1, 1)
}

func TestAnAgentsReadWaitsForAConnectionHoweverLongItTakes(t *testing.T) {
	t.Parallel()
	bounds := connwait.Bounds{First: 200 * time.Millisecond, Later: 400 * time.Millisecond}
	database := storetest.WithConnectionWaits(t, storetest.Open(t), bounds, 6)
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: database})
	reads, reached, proceed := api.ServerAgentReadsForTest(served), make(chan struct{}, 1), make(chan struct{})
	routes := *reads
	*reads = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached <- struct{}{}
		<-proceed
		routes.ServeHTTP(w, r)
	})
	listener, err := api.ServerListenAgentAtItsDirectoryForTest(served, "")
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })
	client := agentwire.Client{Path: listener.Path(), Secret: listener.Secret()}
	run := apitest.StartCommandBarRun(t, handler, "alice")
	claim, err := client.Claim(t.Context(), agentwire.ClaimRequest{Instance: "a-waiting-read"})
	if err != nil || claim.Run == nil || claim.Run.ID != run {
		t.Fatalf("claim = %+v, %v; want %s", claim.Run, err, run)
	}
	ended := make(chan rowEnding, 1)
	go func() {
		answer, err := client.Call(t.Context(), agentwire.CallRequest{Run: run, LeaseToken: claim.Run.LeaseToken, Kind: agentwire.KindRoute,
			Tool: "dispatch_priorities"})
		ended <- rowEnding{answer, err}
	}()
	testwait.Receive(t, "the agent's read to begin", reached)
	release := storetest.HoldConnections(t, database.Pool, 0)
	close(proceed)
	select {
	case early := <-ended:
		t.Fatalf("the read ended while no connection was free: HTTP %d %s, %v", early.answer.Status, early.answer.Body, early.err)
	case <-time.After(4 * bounds.Later):
	}
	release()
	if read := testwait.Receive(t, "the agent's read to end", ended); read.err != nil || read.answer.Status != http.StatusOK {
		t.Errorf("the agent's read: HTTP %d %s, %v, want 200", read.answer.Status, read.answer.Body, read.err)
	}
}

func TestAnOpenAnswerStreamOutlivesAFullPool(t *testing.T) {
	t.Parallel()
	const phrase = "zarquonstreamed"
	bounds := connwait.Bounds{First: 200 * time.Millisecond, Later: 400 * time.Millisecond}
	answerer := &heldAnswerer{
		searches: phrase, first: going.Text("Before, "), rest: []going.Event{going.Text("after."), going.End(2, 0)},
		release: make(chan struct{}), stored: make(chan error, 1),
	}
	database := storetest.WithConnectionWaits(t, storetest.Open(t), bounds, 6)
	handler, _, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Answerer: answerer, Store: database})
	rig := testserver.GoingRoutesRig{Handler: handler, Server: testserver.DirectServer(deps), Database: database}
	apitest.CreateInteractionIssue(t, handler, "GWS", "Where the answer reads "+phrase, "The issue.")
	asked := rig.Ask(t, "alice", map[string]any{"words": "what does it say about " + phrase + "?", "project": "GWS"})
	apitest.WantStatus(t, "ask", asked, http.StatusCreated)
	run := apitest.DecodeBody[apitest.AskedRun](t, asked)
	finish := sync.OnceFunc(func() { close(answerer.release) })
	testcleanup.Add(t, finish)

	sink := &apitest.GoingStreamSink{HeaderField: http.Header{}, Flushed: make(chan struct{}, 8)}
	request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v2/going-requests/"+run.ID+"/stream", nil)
	request.Header.Set("X-Dispatch-User", "alice")
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		handler.ServeHTTP(sink, request)
	}()
	apitest.WaitUntil(t, "the answer's first frame", func() bool { return strings.Contains(sink.Text(), "Before, ") })
	release := storetest.HoldConnections(t, database.Pool, 0)
	select {
	case <-ended:
		t.Fatalf("the open stream ended while no connection was free, after\n%s", sink.Text())
	case <-time.After(4 * bounds.Later):
	}
	release()
	finish()
	if err := testwait.Receive(t, "the rest of the answer", answerer.stored); err != nil {
		t.Fatalf("store the rest of the answer: %v", err)
	}
	testwait.Receive(t, "the end of the stream", ended)
	if written := sink.Text(); !strings.Contains(written, "after.") || !strings.Contains(written, "event: end") {
		t.Errorf("the stream wrote\n%s\nwant the rest of the answer and its end", written)
	}
}

func TestAnUndoRefusedAConnectionSaysToTryAgainAndCanBeSentAgain(t *testing.T) {
	t.Parallel()
	f := testserver.SeedCommandDocument(t, newHeaderCommandWitness(t))
	plan := f.ApproveDocument(t, testserver.CommandDocumentWords, f.SuggestChange(t), 0)
	testserver.AwaitSettled(t, f.Db, f.Artifact)
	requireEachUndoRefusedOrDone(t, f.CommandWitness, plan.Run, 1)
	f.RequireSuggestions(t, 1, 0)
}

func TestAnUndoThatHasReversedARowIsNotRefused(t *testing.T) {
	t.Parallel()
	w := newHeaderCommandWitness(t)
	first := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "First chart")
	second := w.NewChild(t, "Second chart", first)
	path, client := w.Propose(t, "Publish the chart titles",
		apitest.E4Rename(t, first, "First public chart"), apitest.E4Rename(t, second, "Second public chart"))
	plan := w.ReadPlan(t, path)
	apitest.RequireCommandStatus(t, "approve both rows",
		w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}, apitest.CommandTick{Row: 1, Tick: true}), http.StatusOK)
	apitest.ApplyCommandRows(t, client, plan.Run, []int{0, 1})
	requireEachUndoRefusedOrDone(t, w, plan.Run, 2)
}

func requireEachUndoRefusedOrDone(t *testing.T, w testserver.CommandWitness, run string, rows int64) {
	t.Helper()
	refusals := 0
	apitest.RefuseEachWait(t, w.Alice, func(int) *http.Request {
		return httptest.NewRequestWithContext(t.Context(), http.MethodPut, apitest.CommandBarRuns+"/"+run+"/reversal", nil)
	}, func(what string, refused int, response *httptest.ResponseRecorder) {
		want := rows
		if refused == 0 {
			apitest.RequireCommandStatus(t, what, response, http.StatusOK)
		} else {
			refusals, want = refusals+1, 0
			apitest.RequireTryAgain(t, what, response.Result(), apitest.TryAgainCode(refused))
		}
		if reversed := apitest.CountRows(t, w.Db, `select count(*) from going_plan_landings where run_id = $1::uuid and reversal is not null`, run); reversed != want {
			t.Errorf("%s left %d rows reversed, want %d", what, reversed, want)
		}
	})
	if refusals < 2 {
		t.Errorf("the undo was refused %d waits, want its read and its write to wait", refusals)
	}
}
