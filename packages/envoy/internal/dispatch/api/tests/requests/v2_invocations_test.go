//go:build testhooks

package requests_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/platform"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAnInvocationBindsItsFirstDigestAtomically(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := testserver.CreateTestIssue(t, handler, "INVOKE", "Atomic invocation binding")
	target := "/api/v2/issues/" + issue + "/comments"
	body := map[string]any{"body": "The first invocation write."}
	start := make(chan struct{})
	answers := make(chan *httptest.ResponseRecorder, 2)
	for range 2 {
		go func() {
			<-start
			answers <- apitest.InvocationRequest(t, handler, http.MethodPost, target, body, "alice", "first-race", strings.Repeat("a", 64), "note")
		}()
	}
	close(start)
	fresh := 0
	for range 2 {
		response := apitest.AwaitResponse(t, answers)
		switch {
		case response.Code == http.StatusCreated:
			if !apitest.Replayed(response) {
				fresh++
			}
		case response.Code == http.StatusConflict:
			if code, _ := testserver.RefusalOf(t, response); code != "KEY_IN_FLIGHT" {
				t.Fatalf("racing first step: %d %s", response.Code, response.Body)
			}
		default:
			t.Fatalf("racing first step: %d %s", response.Code, response.Body)
		}
	}
	if fresh != 1 || apitest.CountRows(t, database, `select count(*) from comments where issue_key = $1`, issue) != 1 {
		t.Fatalf("first step had %d fresh answers; want one write", fresh)
	}
	other := apitest.InvocationRequest(t, handler, http.MethodPost, target, map[string]any{"body": "Must not be posted."}, "alice", "first-race", strings.Repeat("b", 64), "another-step")
	if code, _ := testserver.RefusalOf(t, other); other.Code != http.StatusUnprocessableEntity || code != "KEY_REUSED" {
		t.Fatalf("another invocation digest: %d %s, want 422 KEY_REUSED", other.Code, other.Body)
	}
	if apitest.CountRows(t, database, `select count(*) from comments where issue_key = $1`, issue) != 1 {
		t.Fatal("a conflicting invocation digest posted a second comment")
	}

	conflicting := make(chan *httptest.ResponseRecorder, 2)
	gate := make(chan struct{})
	for _, digest := range []string{strings.Repeat("c", 64), strings.Repeat("d", 64)} {
		go func() {
			<-gate
			conflicting <- apitest.InvocationRequest(t, handler, http.MethodPost, target, body, "alice", "digest-race", digest, digest[:1])
		}()
	}
	close(gate)
	var codes []int
	for range 2 {
		response := apitest.AwaitResponse(t, conflicting)
		codes = append(codes, response.Code)
		if response.Code == http.StatusUnprocessableEntity {
			if code, _ := testserver.RefusalOf(t, response); code != "KEY_REUSED" {
				t.Fatalf("conflicting first digest: %s", response.Body)
			}
		}
	}
	slices.Sort(codes)
	if !slices.Equal(codes, []int{http.StatusCreated, http.StatusUnprocessableEntity}) {
		t.Fatalf("conflicting first digests answered %v, want [201 422]", codes)
	}
	title := apitest.InvocationRequest(t, handler, http.MethodPatch, "/api/v2/issues/"+issue, map[string]any{"title": "The bound title"}, "alice", "title-then-note", strings.Repeat("e", 64), "title")
	if title.Code != http.StatusOK {
		t.Fatalf("first title step: %d %s", title.Code, title.Body)
	}
	note := apitest.InvocationRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue+"/messages", map[string]any{"body": "A mismatched invocation must post no note."}, "alice", "title-then-note", strings.Repeat("f", 64), "note")
	if code, _ := testserver.RefusalOf(t, note); note.Code != http.StatusUnprocessableEntity || code != "KEY_REUSED" {
		t.Fatalf("mismatched invocation after title: %d %s, want 422 KEY_REUSED", note.Code, note.Body)
	}
	if apitest.CountRows(t, database, `select count(*) from comments where issue_key = $1`, issue) != 2 {
		t.Fatal("a changed invocation posted a note before its digest refusal")
	}
}

func TestInvocationKeysAreSeparateAndExpireTogether(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := testserver.CreateTestIssue(t, handler, "INVEXP", "Invocation generations")
	target := "/api/v2/issues/" + issue + "/comments"
	digest := strings.Repeat("a", 64)
	body := map[string]any{"body": "A separate request."}
	plain := apitest.KeyedRequest(t, handler, http.MethodPost, target, body, "alice", "note")
	step := apitest.InvocationRequest(t, handler, http.MethodPost, target, body, "alice", "roll-1", digest, "note")
	prefixed := apitest.KeyedRequest(t, handler, http.MethodPost, target, body, "alice", "roll-1:note")
	for name, response := range map[string]*httptest.ResponseRecorder{"plain": plain, "step": step, "colon plain": prefixed} {
		if response.Code != http.StatusCreated || apitest.Replayed(response) {
			t.Fatalf("%s: %d replay=%t %s, want a separate fresh write", name, response.Code, apitest.Replayed(response), response.Body)
		}
	}
	if apitest.CountRows(t, database, `select count(*) from comments where issue_key = $1`, issue) != 3 {
		t.Fatal("equal plain and invocation step keys did not write three separate comments")
	}
	var oldGeneration string
	if err := database.Pool.QueryRow(t.Context(), `update request_invocations set created_at = now() - interval '25 hours' where login = 'alice' and invocation_id = 'roll-1' returning generation::text`).Scan(&oldGeneration); err != nil {
		t.Fatal(err)
	}
	newFirst := apitest.InvocationRequest(t, handler, http.MethodPost, target, body, "alice", "roll-1", strings.Repeat("b", 64), "new-first")
	newNote := apitest.InvocationRequest(t, handler, http.MethodPost, target, body, "alice", "roll-1", strings.Repeat("b", 64), "note")
	for _, response := range []*httptest.ResponseRecorder{newFirst, newNote} {
		if response.Code != http.StatusCreated || apitest.Replayed(response) {
			t.Fatalf("new generation replayed an old step: %d %s", response.Code, response.Body)
		}
	}
	if apitest.CountRows(t, database, `select count(*) from request_keys where login = 'alice' and idempotency_key = $1`, "/"+oldGeneration+"/note") != 1 {
		t.Fatal("logical expiry removed an old physical row before ordinary retention")
	}
}

func TestInvocationStepsKeepEveryKeyOutcome(t *testing.T) {
	t.Parallel()
	rig := testserver.NewKeyedRig(t, testserver.AnswerRun)
	if _, err := rig.Database.Pool.Exec(t.Context(), `create table invocation_outcome_writes (run integer not null)`); err != nil {
		t.Fatal(err)
	}
	release, releaseOnce := apitest.HeldUntilReleased(t)
	running := make(chan struct{}, 1)
	mux := rig.V2Writes(func(w http.ResponseWriter, r *http.Request) {
		run := rig.Runs.Add(1)
		if r.PathValue("thing") == "held" {
			running <- struct{}{}
			<-release
		}
		if r.PathValue("thing") == "refused" {
			core.WriteErrorForTest(w, r, platform.RequestKeyMalformedRefusalForTest.Code, "a stored refusal")
			return
		}
		if r.PathValue("thing") == "committed" {
			tx, err := rig.Database.Pool.Begin(r.Context())
			if err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			defer tx.Rollback(r.Context())
			if _, err := tx.Exec(r.Context(), `insert into invocation_outcome_writes values ($1)`, run); err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			if err := tx.Commit(r.Context()); err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
		}
		testserver.AnswerRun(run, w, r)
	})
	rig.Handler = mux
	send := func(thing, step string, body any) *httptest.ResponseRecorder {
		return apitest.InvocationRequest(t, rig.Handler, http.MethodPost, "/api/v2/test/"+thing+"/writes", body, "alice", "outcomes", strings.Repeat("a", 64), step)
	}
	first := send("answer", "answer", map[string]int{"n": 1})
	if first.Code != http.StatusCreated {
		t.Fatalf("first answer: %d %s", first.Code, first.Body)
	}
	if again := send("answer", "answer", map[string]int{"n": 1}); !apitest.Replayed(again) || again.Body.String() != first.Body.String() {
		t.Fatalf("stored answer: %d %s", again.Code, again.Body)
	}
	if changed := send("answer", "answer", map[string]int{"n": 2}); changed.Code != http.StatusUnprocessableEntity {
		t.Fatalf("changed step body: %d %s, want 422", changed.Code, changed.Body)
	}
	refused := send("refused", "refused", nil)
	if again := send("refused", "refused", nil); refused.Code != http.StatusBadRequest || again.Code != refused.Code || !apitest.Replayed(again) || again.Body.String() != refused.Body.String() {
		t.Fatalf("stored refusal: first=%d %s repeat=%d %s", refused.Code, refused.Body, again.Code, again.Body)
	}
	answers := make(chan *httptest.ResponseRecorder, 1)
	go func() { answers <- send("held", "held", nil) }()
	testwait.Receive(t, "the invocation step's holder", running)
	if again := send("held", "held", nil); again.Code != http.StatusConflict || again.Header().Get("Retry-After") != "1" {
		t.Fatalf("held step: %d %s, want KEY_IN_FLIGHT", again.Code, again.Body)
	}
	releaseOnce()
	if response := apitest.AwaitResponse(t, answers); response.Code != http.StatusCreated {
		t.Fatalf("held step's answer: %d %s", response.Code, response.Body)
	}
	if committed := send("committed", "committed", nil); committed.Code != http.StatusCreated {
		t.Fatalf("committed step: %d %s", committed.Code, committed.Body)
	}
	var physical string
	if err := rig.Database.Pool.QueryRow(t.Context(), `select physical_key from request_invocation_steps where login = 'alice' and step_key = 'committed'`).Scan(&physical); err != nil {
		t.Fatal(err)
	}
	apitest.LoseAnswer(t, rig.Database, physical)
	if again := send("committed", "committed", nil); again.Code != http.StatusConflict {
		t.Fatalf("committed step with lost answer: %d %s, want 409", again.Code, again.Body)
	} else if code, _ := testserver.RefusalOf(t, again); code != "KEY_COMMITTED" {
		t.Fatalf("committed step: %s, want KEY_COMMITTED", again.Body)
	}
	if apitest.CountRows(t, rig.Database, `select count(*) from invocation_outcome_writes`) != 1 {
		t.Fatal("a committed step ran twice after its answer was lost")
	}
}

func TestInvocationHeadersMustBeCompleteAndValid(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	issue := testserver.CreateTestIssue(t, handler, "INVHDR", "Invalid invocation headers")
	target := "/api/v2/issues/" + issue + "/comments"
	testserver.AwaitBackgroundWrites(t, served)
	before := apitest.DatabaseFingerprint(t, database)
	for _, row := range []struct {
		name            string
		id, digest, key []string
	}{
		{"only id", []string{"call"}, nil, []string{"note"}},
		{"only digest", nil, []string{strings.Repeat("a", 64)}, []string{"note"}},
		{"without key", []string{"call"}, []string{strings.Repeat("a", 64)}, nil},
		{"duplicate id", []string{"call", "call"}, []string{strings.Repeat("a", 64)}, []string{"note"}},
		{"duplicate digest", []string{"call"}, []string{strings.Repeat("a", 64), strings.Repeat("a", 64)}, []string{"note"}},
		{"empty id", []string{""}, []string{strings.Repeat("a", 64)}, []string{"note"}},
		{"empty digest", []string{"call"}, []string{""}, []string{"note"}},
		{"id contains slash", []string{"call/other"}, []string{strings.Repeat("a", 64)}, []string{"note"}},
		{"id contains space", []string{"call other"}, []string{strings.Repeat("a", 64)}, []string{"note"}},
		{"id over length", []string{strings.Repeat("a", 129)}, []string{strings.Repeat("a", 64)}, []string{"note"}},
		{"quoted id", []string{`"call"`}, []string{strings.Repeat("a", 64)}, []string{"note"}},
		{"digest prefix", []string{"call"}, []string{"sha256:" + strings.Repeat("a", 64)}, []string{"note"}},
		{"long digest", []string{"call"}, []string{strings.Repeat("a", 65)}, []string{"note"}},
		{"digest list", []string{"call"}, []string{strings.Repeat("a", 64) + "," + strings.Repeat("a", 64)}, []string{"note"}},
		{"duplicate key", []string{"call"}, []string{strings.Repeat("a", 64)}, []string{"note", "note"}},
		{"short digest", []string{"call"}, []string{strings.Repeat("a", 63)}, []string{"note"}},
		{"nonhex digest", []string{"call"}, []string{strings.Repeat("g", 64)}, []string{"note"}},
		{"malformed key", []string{"call"}, []string{strings.Repeat("a", 64)}, []string{"note/other"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			request := apitest.JsonRequest(t, http.MethodPost, target, map[string]any{"body": "Must not be posted."}, nil)
			request.Header.Set("X-Dispatch-User", "alice")
			for name, values := range map[string][]string{"Dispatch-Invocation-Id": row.id, "Dispatch-Invocation-Digest": row.digest, contracts.IdempotencyKeyHeader: row.key} {
				for _, value := range values {
					request.Header.Add(name, value)
				}
			}
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusBadRequest || code != "KEY_INVALID" {
				t.Errorf("invalid headers: %d %s, want 400 KEY_INVALID", response.Code, response.Body)
			}
		})
	}
	apitest.AssertUnchanged(t, "invalid invocation headers", before, apitest.DatabaseFingerprint(t, database))
}
