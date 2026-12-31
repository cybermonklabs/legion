//go:build testhooks

package going_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store/connwait"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAnApprovedRowWaitsForAConnectionHoweverLongItTakes(t *testing.T) {
	t.Parallel()
	bounds := connwait.Bounds{First: 200 * time.Millisecond, Later: 400 * time.Millisecond}
	database := storetest.WithConnectionWaits(t, storetest.Open(t), bounds, 6)
	w := testserver.NewHeaderCommandWitnessWithOptions(t, testserver.TestServerOptions{Store: database})
	document := testserver.SeedCommandDocument(t, w)
	path, client, calls := approvedSuggestions(t, w, document)
	testserver.AwaitSettled(t, w.Db, document.Artifact)
	writes, held := w.HoldFirstWrite()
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

func TestAnUndoRefusedAConnectionSaysToTryAgainAndCanBeSentAgain(t *testing.T) {
	t.Parallel()
	f := testserver.SeedCommandDocument(t, newHeaderCommandWitness(t))
	plan := f.ApproveDocument(t, testserver.CommandDocumentWords, f.SuggestChange(t), 0)
	testserver.AwaitSettled(t, f.Db, f.Artifact)
	undo := func(nth int) (*httptest.ResponseRecorder, bool) {
		ctx, refused := connwait.RefuseWait(t.Context(), nth)
		response := httptest.NewRecorder()
		f.Alice.ServeHTTP(response, httptest.NewRequestWithContext(ctx, http.MethodPut, apitest.CommandBarRuns+"/"+plan.Run+"/reversal", nil))
		return response, refused.Reached()
	}
	for nth := 1; ; nth++ {
		response, reached := undo(nth)
		if !reached {
			if nth < 3 {
				t.Errorf("the undo waited for a connection %d times, want its read and its write to wait", nth-1)
			}
			apitest.RequireCommandStatus(t, "undo the run with no wait refused", response, http.StatusOK)
			break
		}
		apitest.RequireTryAgain(t, fmt.Sprintf("the undo whose wait %d was refused", nth), response.Result(), apitest.TryAgainCode(nth))
	}
	f.RequireSuggestions(t, 1, 0)
}
