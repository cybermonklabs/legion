//go:build testhooks

package going_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type goingEvidenceSnapshotKey struct{}

type goingEvidenceSnapshotTrace struct {
	mu    sync.Mutex
	at    func()
	fired bool
}

func (h *goingEvidenceSnapshotTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "select source.kind, source.id, source.post") {
		return context.WithValue(ctx, goingEvidenceSnapshotKey{}, true)
	}
	return ctx
}

func (h *goingEvidenceSnapshotTrace) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if ctx.Value(goingEvidenceSnapshotKey{}) == nil {
		return
	}
	h.mu.Lock()
	at := h.at
	h.at = nil
	if at != nil {
		h.fired = true
	}
	h.mu.Unlock()
	if at != nil {
		at()
	}
}

func (h *goingEvidenceSnapshotTrace) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, q := range data.Batch.QueuedQueries {
		ctx = h.TraceQueryStart(ctx, conn, pgx.TraceQueryStartData{SQL: q.SQL})
	}
	return ctx
}

func (*goingEvidenceSnapshotTrace) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {
}

func (h *goingEvidenceSnapshotTrace) TraceBatchEnd(ctx context.Context, conn *pgx.Conn, _ pgx.TraceBatchEndData) {
	h.TraceQueryEnd(ctx, conn, pgx.TraceQueryEndData{})
}

func TestGoingReplayDirectAndGraphSelectFramesInTheirEvidenceSnapshot(t *testing.T) {
	t.Parallel()
	hook := &goingEvidenceSnapshotTrace{}
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Tracer: hook})
	testserver.SeedMember(t, database, deps, "bob", "full", "")
	issue := apitest.CreateInteractionIssue(t, handler, "CUT", "original source", "source body")
	apitest.CreateTestProject(t, handler, "VAULT")
	apitest.SeedExec(t, database, "another project is private", `update projects set owner = 'alice', visibility = 'private' where key = 'VAULT'`)
	const old = "words selected before the source revoke"
	const late = "words committed after the authorization snapshot"
	for _, surface := range []string{"stream", "graph-v1", "graph-v2"} {
		t.Run(surface, func(t *testing.T) {
			apitest.SeedExec(t, database, "restore source", `update projects set visibility='public' where key='CUT'`)
			question, err := api.ServerRecordGoingRequestForTest(served, store.WithSystemWork(t.Context()), model.BrowserActor("bob").Recorded(), "", "same snapshot")
			if err != nil {
				t.Fatal(err)
			}
			if err := api.ServerRecordGoingSourcesForTest(served, store.WithSystemWork(t.Context()), question.ID, []going.Hit{{Kind: "issue", ID: issue.Key}}, nil, nil); err != nil {
				t.Fatal(err)
			}
			if _, err := api.AppendGoingEventForTest(t.Context(), database.Pool, question.ID, going.Text(old)); err != nil {
				t.Fatal(err)
			}
			hook.mu.Lock()
			hook.fired = false
			hook.at = func() {
				apitest.SeedExec(t, database, "revoke in another committed transaction", `update projects set visibility='private', owner='alice' where key='CUT'`)
				if _, err := api.AppendGoingEventForTest(t.Context(), database.Pool, question.ID, going.Text(late)); err != nil {
					t.Fatal(err)
				}
				if _, err := api.EndGoingRunForTest(t.Context(), database.Pool, question.ID, going.End(4, 0)); err != nil {
					t.Fatal(err)
				}
			}
			hook.mu.Unlock()
			path := "/api/v1/references?from=" + url.QueryEscape("dispatch://interaction/"+question.ID)
			if surface == "graph-v2" {
				path = "/api/v2/references?from=" + url.QueryEscape("dispatch://interaction/"+question.ID)
			}
			var body string
			if surface == "stream" {
				ctx := served.RequestContext(core.WithRequestViewer(t.Context(), model.BrowserActor("bob")))
				frames, state, err := api.ServerReadAdmittedShortCardStreamForTest(served, ctx, question, 0, model.BrowserActor("bob"))
				if err != nil || state.Withdrawn {
					t.Fatalf("same-snapshot stream state=%+v error=%v", state, err)
				}
				encoded, err := json.Marshal(frames)
				if err != nil {
					t.Fatal(err)
				}
				body = string(encoded)
			} else {
				body = apitest.WantStatus(t, "same-snapshot graph", apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "bob"), http.StatusOK).Body.String()
			}
			hook.mu.Lock()
			fired := hook.fired
			hook.mu.Unlock()
			if !fired || !strings.Contains(body, old) || strings.Contains(body, late) || strings.Contains(body, "ANSWER_WITHDRAWN") {
				t.Fatalf("evidence snapshot hook=%t surface=%s body=%s", fired, surface, body)
			}
			if surface == "stream" {
				ctx := served.RequestContext(core.WithRequestViewer(t.Context(), model.BrowserActor("bob")))
				frames, state, err := api.ServerReadAdmittedShortCardStreamForTest(served, ctx, question, 0, model.BrowserActor("bob"))
				if err != nil || !state.Withdrawn || len(frames) != 0 {
					t.Fatalf("next stream snapshot leaked frames=%+v state=%+v error=%v", frames, state, err)
				}
			} else {
				response := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "bob")
				if strings.Contains(response.Body.String(), old) || strings.Contains(response.Body.String(), late) {
					t.Fatalf("next graph snapshot returned denied words: %s", response.Body)
				}
			}
		})
	}
}

func TestGoingReplayKeepsProjectlessPersonPartiesAndItemRestrictions(t *testing.T) {
	t.Parallel()
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	for _, person := range []string{"alice", "bob", "carol"} {
		testserver.SeedMember(t, database, deps, person, "restricted", "")
	}
	var source string
	if err := database.Pool.QueryRow(t.Context(), `insert into messages (author, target, body)
		values ('{"kind":"user","id":"alice"}', 'person:bob', 'person party input') returning id::text`).Scan(&source); err != nil {
		t.Fatal(err)
	}
	for _, person := range []string{"bob", "carol"} {
		question, err := api.ServerRecordGoingRequestForTest(served, store.WithSystemWork(t.Context()), model.BrowserActor(person).Recorded(), "", "party source")
		if err != nil {
			t.Fatal(err)
		}
		if err := api.ServerRecordGoingSourcesForTest(served, store.WithSystemWork(t.Context()), question.ID, []going.Hit{{Kind: "message", ID: source}}, nil, nil); err != nil {
			t.Fatal(err)
		}
		for _, event := range []going.Event{going.Text("person-party answer"), going.End(1, 0)} {
			if _, err := api.AppendGoingEventForTest(t.Context(), database.Pool, question.ID, event); err != nil {
				t.Fatal(err)
			}
		}
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/going-requests/"+question.ID+"/stream", nil, person)
		want := map[string]int{"bob": http.StatusOK, "carol": http.StatusNotFound}[person]
		if response.Code != want || strings.Contains(response.Body.String(), "person-party answer") != (person == "bob") {
			t.Fatalf("party %s got %d %s, want %d", person, response.Code, response.Body, want)
		}
	}
	question, err := api.ServerRecordGoingRequestForTest(served, store.WithSystemWork(t.Context()), model.BrowserActor("bob").Recorded(), "", "cancelled")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(served.RequestContext(core.WithRequestViewer(t.Context(), model.BrowserActor("bob"))))
	cancel()
	if frames, _, err := api.ServerReadAdmittedShortCardStreamForTest(served, ctx, question, 0, model.BrowserActor("bob")); len(frames) != 0 || !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled direct frames=%+v error=%v", frames, err)
	}
}

func TestGoingReplayAdmittedStreamWithdrawsWhenItsCopiedRunBecomesHidden(t *testing.T) {
	t.Parallel()
	polls := clocktest.New(time.Now())
	start := polls.Now()
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{GoingStreamPollClock: polls})
	testserver.SeedMember(t, database, deps, "alice", "full", "")
	testserver.SeedMember(t, database, deps, "bob", "full", "")
	issue := apitest.CreateInteractionIssue(t, handler, "ADMIT", "protected model input", "protected model input body")
	ctx := store.WithSystemWork(t.Context())
	question, err := api.ServerRecordGoingRequestForTest(served, ctx, model.BrowserActor("bob").Recorded(), "", "read the copied input")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := api.ServerGoingBodiesForTest(served, question.ID, model.BrowserActor("bob"))(ctx,
		[]going.Hit{{Kind: "issue", ID: issue.Key, Title: "protected model input"}}); err != nil {
		t.Fatal(err)
	}
	const opening = "words sent before the source was revoked"
	const denied = "stored words that must never reach the admitted stream"
	if _, err := api.AppendGoingEventForTest(ctx, database.Pool, question.ID, going.Text(opening)); err != nil {
		t.Fatal(err)
	}
	sink := &goingStreamSink{header: http.Header{}, flushed: make(chan struct{}, 4)}
	reading, cancel := context.WithCancel(t.Context())
	request := httptest.NewRequestWithContext(reading, http.MethodGet, "/api/v2/going-requests/"+question.ID+"/stream", nil)
	request.Header.Set("X-Dispatch-User", "bob")
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		handler.ServeHTTP(sink, request)
	}()
	t.Cleanup(func() {
		cancel()
		testwait.Until(t, "the admitted stream to stop", func() (bool, bool) {
			select {
			case <-finished:
				return true, true
			default:
				return false, false
			}
		})
	})
	polls.AwaitArmedAt(t, "the admitted stream after its opening frame", start.Add(api.GoingStreamPollForTest))
	if body := sink.text(); !strings.Contains(body, opening) || strings.Contains(body, contracts.GoingErrorAnswerWithdrawn) {
		t.Fatalf("authorized opening: %s", body)
	}
	apitest.SeedExec(t, database, "revoke the copied input", `update projects set visibility='private', owner='alice' where key='ADMIT'`)
	requests := storetest.Request(t, database)
	readCtx, _ := goingReplayReaderForTest(t, database.Pool, model.BrowserActor("bob"))
	var visible int
	if err := requests.Pool.QueryRow(readCtx, `select count(*) from going_requests where id=$1`, question.ID).Scan(&visible); err != nil || visible != 0 {
		t.Fatalf("revoked copied run rows=%d (%v), want none", visible, err)
	}
	if _, err := api.AppendGoingEventForTest(ctx, database.Pool, question.ID, going.Text(denied)); err != nil {
		t.Fatal(err)
	}
	polls.Advance(api.GoingStreamPollForTest)
	testwait.Until(t, "the admitted stream's withdrawal", func() (bool, bool) {
		select {
		case <-finished:
			return true, true
		default:
			return false, false
		}
	})
	body := sink.text()
	if strings.Count(body, opening) != 1 || strings.Contains(body, denied) || !strings.Contains(body, contracts.GoingErrorAnswerWithdrawn) {
		t.Fatalf("revoked admitted stream: %s", body)
	}
	apitest.WantStatus(t, "fresh admission of the hidden run", apitest.DispatchRequest(t, handler, http.MethodGet, request.URL.RequestURI(), nil, "bob"), http.StatusNotFound)
}
