//go:build testhooks

package search_test

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph/graphkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// TestAKeyedRepeatOfAnUncheckedCreateNamesNoNearCopyItsCallerMayNoLongerRead: a create the gate
// would have refused, let in unchecked because the refusal's record could not be written, keeps a
// near_copy_check note that names the near copy (NearCopyCheckUnrecorded). bob makes such a create
// under a key while another transaction holds near_copy_checks, as
// TestNearCopyChecksARefusalThatCannotBeRecordedRefusesNothing makes one. The repeat with nothing
// changed is the first answer byte for byte. Once alice keeps the near copy to herself, with its
// spec, a repeat under the key is still the kept create, and names the near copy's key nowhere,
// its note included.
func TestAKeyedRepeatOfAnUncheckedCreateNamesNoNearCopyItsCallerMayNoLongerRead(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(apitest.FakeClockEpoch)
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Clock: fake, DuplicateBound: apitest.NearCopyVerdictBound(t)})
	apitest.CreateDuplicateTestProject(t, handler, "TEST")
	testserver.SeedMember(t, database, deps, hiddenRowsReader, "full", "")
	const title = "Astrolabe calibration drifts after a reseat"
	body := map[string]any{"project": "TEST", "title": title, "spec": apitest.DuplicateSpecAstrolabe}
	first := apitest.RequireCreatedIssue(t, apitest.CreateIssueRequest(t, handler, body))
	const key = "unchecked-near-copy-replay"

	lockTx, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin the lock transaction: %v", err)
	}
	testcleanup.Add(t, func() { _ = lockTx.Rollback(context.Background()) })
	if _, err := lockTx.Exec(context.Background(), "lock table near_copy_checks in access exclusive mode"); err != nil {
		t.Fatalf("lock near_copy_checks: %v", err)
	}
	request := apitest.NewDispatchRequest(t, http.MethodPost, "/api/v1/issues", body, hiddenRowsReader).WithContext(t.Context())
	request.Header.Set(contracts.IdempotencyKeyHeader, key)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		answered <- response
	}()
	firstWrite := apitest.AwaitNearCopyInsert(t, database)
	end := fake.Now().Add(graphkit.NearCopyRecordTimeoutForTest)
	fake.AwaitArmedAt(t, "the refusal record's bound", end)
	fake.Set(end)
	apitest.AwaitNearCopyInsertCancelled(t, database, firstWrite)
	ctx := testwait.Context(t)
	testwait.Until(t, "the create's transaction to wait for near_copy_checks", func() (bool, bool) {
		waiting := createWaitsForNearCopyChecks(t, ctx, database)
		return waiting, waiting
	})
	if err := lockTx.Rollback(context.Background()); err != nil {
		t.Fatalf("release near_copy_checks: %v", err)
	}
	response := testwait.Receive(t, "the keyed create's answer once near_copy_checks is released", answered)
	created := apitest.RequireCreatedIssue(t, response)
	if note := testserver.CreatedSuggestions(t, response).NearCopyCheck; note != graphkit.NearCopyCheckUnrecordedForTest(model.DuplicateCandidate{Key: first.Key, Title: title}) {
		t.Fatalf("create %s's near_copy_check = %q, want the unrecorded refusal naming %s", created.Key, note, first.Key)
	}
	kept := response.Body.Bytes()

	send := func(what string) *httptest.ResponseRecorder {
		t.Helper()
		repeat := apitest.KeyedRequest(t, handler, http.MethodPost, "/api/v1/issues", body, hiddenRowsReader, key)
		if !apitest.Replayed(repeat) || repeat.Code != http.StatusCreated {
			t.Fatalf("%s: status=%d replayed=%t body=%s, want the kept 201 replayed", what, repeat.Code, apitest.Replayed(repeat), repeat.Body.String())
		}
		return repeat
	}
	if again := send("the repeat with nothing changed"); !bytes.Equal(again.Body.Bytes(), kept) {
		t.Fatalf("the repeat with nothing changed answers\n  %s\nwant the first answer byte for byte\n  %s", again.Body.String(), kept)
	}

	apitest.ReserveForItsAuthor(t, database, graphstore.KindIssue, first.Key)
	var refKey string
	if err := database.Pool.QueryRow(t.Context(), `select ref_key from artifacts where id = $1`, first.PrimaryArtifactID).Scan(&refKey); err != nil {
		t.Fatalf("read the ref_key of %s's spec: %v", first.Key, err)
	}
	apitest.ReserveForItsAuthor(t, database, graphstore.KindArtifact, refKey)
	replay := send("the repeat once " + first.Key + " is kept to its author")
	if namesID(replay.Body.String(), first.Key) {
		t.Errorf("the replay names %s, which bob may no longer read: %s", first.Key, replay.Body.String())
	}
	if replayedKey := apitest.DecodeBody[model.Issue](t, replay).Key; replayedKey != created.Key {
		t.Errorf("the replay answers the issue %s, want the kept create %s", replayedKey, created.Key)
	}
}
