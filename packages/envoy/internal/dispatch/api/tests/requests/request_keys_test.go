//go:build testhooks

package requests_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/platform"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestARepeatUnderAKeyReplaysTheFirstAnswerAndRunsOnce(t *testing.T) {
	t.Parallel()
	rig := testserver.NewKeyedRig(t, testserver.AnswerRun)
	first := rig.Send(t, "a", map[string]any{"n": 1}, "alice", "press-1")
	if first.Code != http.StatusCreated || apitest.Replayed(first) {
		t.Fatalf("first: status=%d replayed=%v body=%s, want 201 run fresh", first.Code, apitest.Replayed(first), first.Body.String())
	}
	for _, key := range []string{"press-1", `"press-1"`} {
		repeat := rig.Send(t, "a", map[string]any{"n": 1}, "alice", key)
		if repeat.Code != http.StatusCreated || !apitest.Replayed(repeat) || repeat.Body.String() != first.Body.String() ||
			repeat.Header().Get("Content-Type") != "application/json" {
			t.Fatalf("repeat under %s: status=%d replayed=%v type=%q body=%s, want the first answer replayed",
				key, repeat.Code, apitest.Replayed(repeat), repeat.Header().Get("Content-Type"), repeat.Body.String())
		}
	}
	if runs := rig.Runs.Load(); runs != 1 {
		t.Fatalf("the handler ran %d times, want once", runs)
	}
}

// If this test fails because it is brittle, delete it.
func TestAKeyReusedForAnotherRequestIsRefused(t *testing.T) {
	t.Parallel()
	rig := testserver.NewKeyedRig(t, testserver.AnswerRun)
	if first := rig.Send(t, "a", map[string]any{"n": 1}, "alice", "reused"); first.Code != http.StatusCreated {
		t.Fatalf("first: status=%d body=%s", first.Code, first.Body.String())
	}
	before := apitest.DatabaseFingerprint(t, rig.Database)
	want := contracts.IdempotencyKeyHeader + ` "reused" was already used for a different request; this request was not run: a changed request needs a new key`
	for name, request := range map[string]struct {
		target string
		body   any
	}{
		"another body":       {"/test/a/writes", map[string]any{"n": 2}},
		"another path value": {"/test/b/writes", map[string]any{"n": 1}},
		"another query":      {"/test/a/writes?dry_run=true", map[string]any{"n": 1}},
	} {
		t.Run(name, func(t *testing.T) {
			response := apitest.KeyedRequest(t, rig.Handler, http.MethodPost, request.target, request.body, "alice", "reused")
			code, text := testserver.RefusalOf(t, response)
			if response.Code != http.StatusUnprocessableEntity || code != contracts.IdempotencyKeyReused || text != want {
				t.Fatalf("status=%d code=%s error=%q, want 422 %s and %q, which name nothing of the first request",
					response.Code, code, text, contracts.IdempotencyKeyReused, want)
			}
		})
	}
	apitest.AssertUnchanged(t, "a reused key", before, apitest.DatabaseFingerprint(t, rig.Database))
	if runs := rig.Runs.Load(); runs != 1 {
		t.Fatalf("the handler ran %d times, want once", runs)
	}
}

func TestARepeatWhileTheFirstRunsIsInFlight(t *testing.T) {
	t.Parallel()
	running := make(chan struct{})
	release, releaseOnce := apitest.HeldUntilReleased(t)
	rig := testserver.NewKeyedRig(t, func(run int32, w http.ResponseWriter, r *http.Request) {
		if run == 1 {
			close(running)
			<-release
		}
		testserver.AnswerRun(run, w, r)
	})
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- rig.Send(t, "a", map[string]any{"n": 1}, "alice", "slow") }()
	testwait.Receive(t, "the held keyed handler to run", running)

	repeat := rig.Send(t, "a", map[string]any{"n": 1}, "alice", "slow")
	if code, _ := testserver.RefusalOf(t, repeat); repeat.Code != http.StatusConflict || code != contracts.IdempotencyKeyInFlight ||
		repeat.Header().Get("Retry-After") != "1" {
		t.Fatalf("a repeat in flight: status=%d code=%s retry-after=%q, want 409 %s with Retry-After: 1",
			repeat.Code, code, repeat.Header().Get("Retry-After"), contracts.IdempotencyKeyInFlight)
	}
	releaseOnce()
	first := apitest.AwaitResponse(t, answered)
	after := rig.Send(t, "a", map[string]any{"n": 1}, "alice", "slow")
	if after.Code != http.StatusCreated || !apitest.Replayed(after) || after.Body.String() != first.Body.String() {
		t.Fatalf("a repeat once answered: status=%d body=%s, want the first answer %s", after.Code, after.Body.String(), first.Body.String())
	}
	if runs := rig.Runs.Load(); runs != 1 {
		t.Fatalf("the handler ran %d times, want once", runs)
	}
}

func TestConcurrentAttemptsUnderOneKeyRunOnce(t *testing.T) {
	t.Parallel()
	release, releaseOnce := apitest.HeldUntilReleased(t)
	rig := testserver.NewKeyedRig(t, func(run int32, w http.ResponseWriter, r *http.Request) {
		if run == 1 {
			<-release
		}
		testserver.AnswerRun(run, w, r)
	})
	const attempts = 8
	responses := make(chan *httptest.ResponseRecorder, attempts)
	for range attempts {
		go func() { responses <- rig.Send(t, "a", map[string]any{"n": 1}, "alice", "race") }()
	}
	var answers [attempts]*httptest.ResponseRecorder
	for i := range answers[:attempts-1] {
		answers[i] = apitest.AwaitResponse(t, responses)
	}
	releaseOnce()
	answers[attempts-1] = apitest.AwaitResponse(t, responses)
	fresh := 0
	for _, response := range answers {
		switch {
		case response.Code == http.StatusCreated && !apitest.Replayed(response):
			fresh++
		case response.Code == http.StatusCreated && apitest.Replayed(response):
		case response.Code == http.StatusConflict:
			if code, _ := testserver.RefusalOf(t, response); code != contracts.IdempotencyKeyInFlight {
				t.Errorf("409 %s, want %s", code, contracts.IdempotencyKeyInFlight)
			}
		default:
			t.Errorf("status=%d body=%s", response.Code, response.Body.String())
		}
	}
	if fresh != 1 || rig.Runs.Load() != 1 {
		t.Fatalf("%d fresh answers and %d runs, want one of each", fresh, rig.Runs.Load())
	}
}

func TestOnlyAVerdictIsStored(t *testing.T) {
	t.Parallel()
	for _, status := range []int{
		http.StatusInternalServerError, http.StatusServiceUnavailable, http.StatusUnauthorized,
		http.StatusRequestTimeout, http.StatusTooManyRequests,
	} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			rig := testserver.NewKeyedRig(t, func(run int32, w http.ResponseWriter, r *http.Request) {
				if run == 1 {
					core.WriteJSON(w, status, apitest.RefusalAnswer{Code: "SOMETHING", Error: "this attempt"})
					return
				}
				testserver.AnswerRun(run, w, r)
			})
			if first := rig.Send(t, "a", nil, "alice", "k"); first.Code != status {
				t.Fatalf("first: status=%d, want %d", first.Code, status)
			}
			if rows := rig.Rows(t); rows != 0 {
				t.Fatalf("a %d left %d key rows, want none", status, rows)
			}
			again := rig.Send(t, "a", nil, "alice", "k")
			if again.Code != http.StatusCreated || apitest.Replayed(again) || rig.Runs.Load() != 2 {
				t.Fatalf("the next attempt: status=%d replayed=%v runs=%d, want the handler run again", again.Code, apitest.Replayed(again), rig.Runs.Load())
			}
		})
	}
	for _, status := range []int{http.StatusBadRequest, http.StatusForbidden, http.StatusNotFound, http.StatusConflict} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			rig := testserver.NewKeyedRig(t, func(_ int32, w http.ResponseWriter, _ *http.Request) {
				core.WriteJSON(w, status, apitest.RefusalAnswer{Code: "REFUSED", Error: "refused"})
			})
			first := rig.Send(t, "a", nil, "alice", "k")
			again := rig.Send(t, "a", nil, "alice", "k")
			if again.Code != status || !apitest.Replayed(again) || again.Body.String() != first.Body.String() || rig.Runs.Load() != 1 {
				t.Fatalf("a repeat of a %d: status=%d replayed=%v runs=%d, want the refusal replayed", status, again.Code, apitest.Replayed(again), rig.Runs.Load())
			}
		})
	}
	rig := testserver.NewKeyedRig(t, func(int32, http.ResponseWriter, *http.Request) {})
	rig.Send(t, "a", nil, "alice", "k")
	if again := rig.Send(t, "a", nil, "alice", "k"); again.Code != http.StatusOK || !apitest.Replayed(again) || again.Body.Len() != 0 || rig.Runs.Load() != 1 {
		t.Fatalf("a repeat of an empty answer: status=%d body=%q runs=%d", again.Code, again.Body.String(), rig.Runs.Load())
	}
}

func TestTheKeyedLayerKeeps503CheckStatesUnsettledAndReleasesAnyOther503(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		code string
		kept bool
	}{
		{contracts.CheckStatesUnsettled, true},
		{"DATABASE_UNAVAILABLE", false},
	} {
		rig := testserver.NewKeyedRig(t, func(run int32, w http.ResponseWriter, r *http.Request) {
			if run == 1 {
				core.WriteJSON(w, http.StatusServiceUnavailable, apitest.RefusalAnswer{Code: row.code, Error: "the first attempt"})
				return
			}
			testserver.AnswerRun(run, w, r)
		})
		first := rig.Send(t, "a", nil, "alice", "k")
		again := rig.Send(t, "a", nil, "alice", "k")
		switch {
		case first.Code != http.StatusServiceUnavailable:
			t.Fatalf("503 %s: the first attempt answered %d", row.code, first.Code)
		case row.kept && (again.Code != http.StatusServiceUnavailable || !apitest.Replayed(again) || again.Body.String() != first.Body.String() || rig.Runs.Load() != 1):
			t.Fatalf("503 %s: the repeat answered %d replayed=%v after %d runs, want the 503 replayed and one run", row.code, again.Code, apitest.Replayed(again), rig.Runs.Load())
		case !row.kept && (again.Code != http.StatusCreated || apitest.Replayed(again) || rig.Runs.Load() != 2):
			t.Fatalf("503 %s: the repeat answered %d replayed=%v after %d runs, want the key released and the request run again", row.code, again.Code, apitest.Replayed(again), rig.Runs.Load())
		}
	}
}

func TestAPanickingHandlerReleasesItsKey(t *testing.T) {
	t.Parallel()
	rig := testserver.NewKeyedRig(t, func(run int32, w http.ResponseWriter, r *http.Request) {
		if run == 1 {
			panic("the handler's own failure")
		}
		testserver.AnswerRun(run, w, r)
	})
	func() {
		defer func() {
			if recovered := recover(); recovered != "the handler's own failure" {
				t.Fatalf("recovered %v, want the handler's panic carried on to net/http", recovered)
			}
		}()
		rig.Send(t, "a", nil, "alice", "k")
	}()
	if rows := rig.Rows(t); rows != 0 {
		t.Fatalf("a panic left %d key rows, want none", rows)
	}
	if again := rig.Send(t, "a", nil, "alice", "k"); again.Code != http.StatusCreated || rig.Runs.Load() != 2 {
		t.Fatalf("the next attempt: status=%d runs=%d, want the request run again", again.Code, rig.Runs.Load())
	}
}

// If this test fails because it is brittle, delete it.
func TestAKeyBelongsToItsLogin(t *testing.T) {
	t.Parallel()
	rig := testserver.NewKeyedRig(t, testserver.AnswerRun)
	alices := rig.Send(t, "a", nil, "alice", "shared")
	if bobs := rig.Send(t, "a", nil, "bob", "shared"); bobs.Code != http.StatusCreated || apitest.Replayed(bobs) {
		t.Fatalf("bob under alice's key: status=%d replayed=%v, want a run of his own", bobs.Code, apitest.Replayed(bobs))
	}
	if again := rig.Send(t, "a", nil, "Alice", "shared"); !apitest.Replayed(again) || again.Body.String() != alices.Body.String() {
		t.Fatalf("Alice's repeat: replayed=%v body=%s, want alice's answer %s", apitest.Replayed(again), again.Body.String(), alices.Body.String())
	}
	request := httptest.NewRequest(http.MethodPost, "/test/a/writes", nil)
	request.Header.Set("Authorization", "Bearer agent-token")
	request.Header.Set(contracts.IdempotencyKeyHeader, "shared")
	agent := httptest.NewRecorder()
	rig.Handler.ServeHTTP(agent, request)
	if agent.Code != http.StatusCreated || apitest.Replayed(agent) {
		t.Fatalf("the shared agent token under the key: status=%d replayed=%v, want a run of its own", agent.Code, apitest.Replayed(agent))
	}
	if runs := rig.Runs.Load(); runs != 3 {
		t.Fatalf("the handler ran %d times, want alice's, bob's and the agent's", runs)
	}

	owner, service := "Carol@example.com", "system:serviceaccount:legion:worker"
	run := &cipheroauth.Run{Repository: "example-org/example-repo", CheckRun: 97}
	for name, test := range map[string]struct {
		actor model.Actor
		human bool
		want  string
	}{
		"a person":                {model.Actor{Kind: "user", ID: " Carol@Example.com "}, true, "carol@example.com"},
		"that person's own token": {model.Actor{Kind: "session", Owner: &owner}, false, "carol@example.com"},
		"a CI job's results token": {model.Actor{Kind: "session", Owner: &owner, Credential: &model.Credential{ResultsOnly: true, CI: run}},
			false, "ci-run:example-org/example-repo#97"},
		"a service token":        {model.Actor{Service: &service}, false, "service:" + service},
		"the shared agent token": {model.Actor{}, false, core.RequestKeyAgentTokenForTest},
	} {
		if got := core.RequestKeyLoginForTest(test.actor, test.human); got != test.want {
			t.Errorf("%s's keys belong to %q, want %q", name, got, test.want)
		}
	}
}

func TestAKeyPastItsWindowIsUnusedAgain(t *testing.T) {
	t.Parallel()
	rig := testserver.NewKeyedRig(t, testserver.AnswerRun)
	rig.Send(t, "a", nil, "alice", "old")
	rig.Send(t, "a", nil, "alice", "new")
	age := func(key string) {
		t.Helper()
		if _, err := rig.Database.Pool.Exec(context.Background(),
			`update request_keys set created_at = now() - interval '25 hours' where idempotency_key = $1`, key); err != nil {
			t.Fatalf("age %s: %v", key, err)
		}
	}
	age("old")
	if err := platform.SweepRequestKeysForTest(context.Background(), rig.Database.Pool); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	var kept []string
	rows, err := rig.Database.Pool.Query(context.Background(), `select idempotency_key from request_keys`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			t.Fatal(err)
		}
		kept = append(kept, key)
	}
	if !apitest.EqualStrings(kept, []string{"new"}) {
		t.Fatalf("after the sweep the keys are %v, want the one inside its window", kept)
	}
	if again := rig.Send(t, "a", nil, "alice", "old"); apitest.Replayed(again) || rig.Runs.Load() != 3 {
		t.Fatalf("a swept key: replayed=%v runs=%d, want the request run again", apitest.Replayed(again), rig.Runs.Load())
	}
	age("new")
	if again := rig.Send(t, "a", nil, "alice", "new"); apitest.Replayed(again) || rig.Runs.Load() != 4 {
		t.Fatalf("a key past its window, not yet swept: replayed=%v runs=%d, want the request run again", apitest.Replayed(again), rig.Runs.Load())
	}
}

func TestAWriteWithoutAKeyRunsEachTime(t *testing.T) {
	t.Parallel()
	rig := testserver.NewKeyedRig(t, testserver.AnswerRun)
	for range 2 {
		response := rig.Send(t, "a", map[string]any{"n": 1}, "alice", "")
		if response.Code != http.StatusCreated || apitest.Replayed(response) || response.Header().Get(contracts.IdempotencyKeyHeader) != "" {
			t.Fatalf("a keyless write: status=%d replayed=%v key=%q", response.Code, apitest.Replayed(response), response.Header().Get(contracts.IdempotencyKeyHeader))
		}
	}
	if runs, rows := rig.Runs.Load(), rig.Rows(t); runs != 2 || rows != 0 {
		t.Fatalf("two keyless writes ran %d times and left %d key rows, want 2 and none", runs, rows)
	}
}

func TestEveryKeyedAnswerNamesItsKey(t *testing.T) {
	t.Parallel()
	running := make(chan struct{})
	var slowRuns atomic.Int32
	release, releaseOnce := apitest.HeldUntilReleased(t)
	rig := testserver.NewKeyedRig(t, func(run int32, w http.ResponseWriter, r *http.Request) {
		switch {
		case r.PathValue("thing") == "broken":
			core.WriteJSON(w, http.StatusInternalServerError, apitest.RefusalAnswer{Code: "BROKEN", Error: "the handler's own failure"})
		case r.PathValue("thing") == "empty":
			w.WriteHeader(http.StatusNoContent)
		case r.PathValue("thing") == "large":
			w.Header().Set("Content-Type", "text/plain")
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, strings.Repeat("x", core.KeyedAnswerKeptForTest+10))
		case r.PathValue("thing") == "slow":
			if slowRuns.Add(1) == 1 {
				close(running)
				<-release
			}
			testserver.AnswerRun(run, w, r)
		default:
			testserver.AnswerRun(run, w, r)
		}
	})
	names := func(name string, response *httptest.ResponseRecorder, status int, key string) {
		t.Helper()
		if response.Code != status || response.Header().Get(contracts.IdempotencyKeyHeader) != key {
			t.Errorf("%s: status=%d key=%q, want %d naming %q", name, response.Code, response.Header().Get(contracts.IdempotencyKeyHeader), status, key)
		}
	}
	names("a run", rig.Send(t, "a", nil, "alice", "echo-1"), http.StatusCreated, "echo-1")
	names("a replay", rig.Send(t, "a", nil, "alice", `"echo-1"`), http.StatusCreated, "echo-1")
	names("a reused key", rig.Send(t, "b", nil, "alice", "echo-1"), http.StatusUnprocessableEntity, "echo-1")
	names("a 5xx", rig.Send(t, "broken", nil, "alice", "echo-2"), http.StatusInternalServerError, "echo-2")
	names("a 204", rig.Send(t, "empty", nil, "alice", "echo-4"), http.StatusNoContent, "echo-4")
	names("a 204 replayed", rig.Send(t, "empty", nil, "alice", "echo-4"), http.StatusNoContent, "echo-4")
	names("an answer past the kept size", rig.Send(t, "large", nil, "alice", "echo-5"), http.StatusCreated, "echo-5")
	names("its replay, its status alone", rig.Send(t, "large", nil, "alice", "echo-5"), http.StatusCreated, "echo-5")
	names("a quoted first request", rig.Send(t, "a", nil, "alice", `"echo-6"`), http.StatusCreated, "echo-6")
	names("legacy whitespace normalization", rig.Send(t, "a", nil, "alice", "\u00a0\"echo-7\"\u00a0"), http.StatusCreated, "echo-7")
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- rig.Send(t, "slow", nil, "alice", "echo-3") }()
	testwait.Receive(t, "the held keyed handler to run", running)
	names("a key in flight", rig.Send(t, "slow", nil, "alice", "echo-3"), http.StatusConflict, "echo-3")
	releaseOnce()
	names("the slow run", apitest.AwaitResponse(t, answered), http.StatusCreated, "echo-3")
}

func TestV2KeyOutcomesEchoTheCurrentRequest(t *testing.T) {
	t.Parallel()
	running := make(chan struct{})
	release, releaseOnce := apitest.HeldUntilReleased(t)
	rig := testserver.NewWritingRig(t, func(run int32, w http.ResponseWriter, r *http.Request, write testserver.RigWrite) {
		if r.PathValue("thing") == "slow" {
			close(running)
			<-release
		}
		if err := write(r.Context(), nil); err != nil {
			t.Errorf("write: %v", err)
			return
		}
		if r.PathValue("thing") == "large" {
			w.Header().Set("Content-Type", "text/plain")
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, strings.Repeat("x", core.KeyedAnswerKeptForTest+1))
			return
		}
		testserver.AnswerRun(run, w, r)
	})
	rig.Handler = api.WithAPIVersionForTest(core.ApiV2ForTest, rig.Handler.ServeHTTP)
	names := func(name string, response *httptest.ResponseRecorder, status int, code, key string) {
		t.Helper()
		if response.Code != status || response.Header().Get(contracts.IdempotencyKeyHeader) != key {
			t.Errorf("%s: status=%d key=%q body=%s, want %d naming %q", name, response.Code, response.Header().Get(contracts.IdempotencyKeyHeader), response.Body.String(), status, key)
		}
		if code != "" && apitest.DecodeBody[apitest.RefusalAnswer](t, response).Code != code {
			t.Errorf("%s: body=%s, want %s", name, response.Body.String(), code)
		}
	}
	names("a run", rig.Send(t, "a", nil, "alice", "echo-1"), http.StatusCreated, "", "echo-1")
	names("a different request", rig.Send(t, "b", nil, "alice", `"echo-1"`), http.StatusUnprocessableEntity, "KEY_REUSED", `"echo-1"`)
	apitest.LoseAnswer(t, rig.Database, "echo-1")
	names("a committed write", rig.Send(t, "a", nil, "alice", `"echo-1"`), http.StatusConflict, "KEY_COMMITTED", `"echo-1"`)
	large := rig.Send(t, "large", nil, "alice", `"echo-large"`)
	names("a streamed answer", large, http.StatusCreated, "", `"echo-large"`)
	if large.Body.Len() != core.KeyedAnswerKeptForTest+1 {
		t.Fatalf("streamed answer: %d bytes, want %d", large.Body.Len(), core.KeyedAnswerKeptForTest+1)
	}
	names("an answer not kept", rig.Send(t, "large", nil, "alice", "echo-large"), http.StatusCreated, "ANSWER_NOT_KEPT", "echo-large")

	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- rig.Send(t, "slow", nil, "alice", "echo-2") }()
	testwait.Receive(t, "the first v2 keyed write to run", running)
	names("a drained repeat", rig.Send(t, "slow", nil, "alice", `"echo-2"`), http.StatusConflict, "KEY_IN_FLIGHT", `"echo-2"`)
	request := apitest.JsonRequest(t, http.MethodPost, "/test/slow/writes", map[string]any{"not": "read"}, nil)
	request.Header.Set("X-Dispatch-User", "alice")
	request.Header.Set(contracts.IdempotencyKeyHeader, `"echo-2"`)
	request.Header.Set("Expect", "100-continue")
	response := httptest.NewRecorder()
	rig.Handler.ServeHTTP(response, request)
	names("an Expect-continue repeat", response, http.StatusConflict, "KEY_IN_FLIGHT", `"echo-2"`)
	releaseOnce()
	names("the first slow write", apitest.AwaitResponse(t, answered), http.StatusCreated, "", "echo-2")
	if runs, writes := rig.Runs.Load(), rig.Writes(t); runs != 3 || len(writes) != 3 {
		t.Fatalf("the handlers ran %d times and wrote %v, want the three original writes", runs, writes)
	}
}

func TestV2PreKeyLookupFailureEchoesTheCurrentRequest(t *testing.T) {
	t.Parallel()
	rig := testserver.NewKeyedRig(t, testserver.AnswerRun)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	request := core.AdmitCallerForTest(httptest.NewRequestWithContext(ctx, http.MethodPost, "/test/a/writes", nil), *core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{
		Actor: model.Actor{Kind: "user", ID: "alice"}, Human: true,
	}))
	request.Header.Set(contracts.IdempotencyKeyHeader, `"lookup-1"`)
	request.Header.Set(contracts.GoingRunHeader, "not-a-run")
	response := httptest.NewRecorder()
	api.WithAPIVersionForTest(core.ApiV2ForTest, api.ServerWithinGoingRunForTest(rig.Server, rig.Handler.ServeHTTP, true))(response, request)
	if response.Code != http.StatusInternalServerError || response.Header().Get(contracts.IdempotencyKeyHeader) != `"lookup-1"` {
		t.Fatalf("lookup failure: status=%d key=%q body=%s, want 500 naming the current quoted key", response.Code, response.Header().Get(contracts.IdempotencyKeyHeader), response.Body.String())
	}
	if runs, rows := rig.Runs.Load(), rig.Rows(t); runs != 0 || rows != 0 {
		t.Fatalf("lookup failure ran %d handlers and left %d keys, want none", runs, rows)
	}
}

func TestAMalformedKeyIsRefusedBeforeAnythingRuns(t *testing.T) {
	t.Parallel()
	rig := testserver.NewKeyedRig(t, testserver.AnswerRun)
	for name, values := range map[string][]string{
		"a space":              {"press 1"},
		"a slash":              {"press/1"},
		"past 128 characters":  {strings.Repeat("k", contracts.IdempotencyKeyMax+1)},
		"empty":                {""},
		"empty quotes":         {`""`},
		"an unclosed quote":    {`"press-1`},
		"two headers":          {"press-1", "press-2"},
		"a quoted inner quote": {`"pre"ss"`},
	} {
		t.Run(name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, "/test/a/writes", nil)
			request.Header.Set("X-Dispatch-User", "alice")
			for _, value := range values {
				request.Header.Add(contracts.IdempotencyKeyHeader, value)
			}
			response := httptest.NewRecorder()
			rig.Handler.ServeHTTP(response, request)
			if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusBadRequest || code != contracts.IdempotencyKeyInvalid {
				t.Fatalf("status=%d code=%s, want 400 %s", response.Code, code, contracts.IdempotencyKeyInvalid)
			}
		})
	}
	if runs := rig.Runs.Load(); runs != 0 {
		t.Fatalf("the handler ran %d times for refused keys", runs)
	}
	for _, key := range []string{strings.Repeat("k", contracts.IdempotencyKeyMax), "A1._:-z", `"A1._:-y"`} {
		if response := rig.Send(t, "a", nil, "alice", key); response.Code != http.StatusCreated {
			t.Fatalf("key %q: status=%d body=%s, want 201", key, response.Code, response.Body.String())
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestALapsedHolderIsTakenOver(t *testing.T) {
	t.Parallel()
	running := make(chan struct{})
	release, releaseOnce := apitest.HeldUntilReleased(t)
	rig := testserver.NewKeyedRig(t, func(run int32, w http.ResponseWriter, r *http.Request) {
		if run == 1 {
			close(running)
			<-release
		}
		testserver.AnswerRun(run, w, r)
	})
	(*api.ServerRequestKeyRenewalForTest(rig.Server)) = apitest.PastTheRun
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- rig.Send(t, "a", nil, "alice", "stalled") }()
	testwait.Receive(t, "the held keyed handler to run", running)
	if _, err := rig.Database.Pool.Exec(context.Background(),
		`update request_keys set leased_at = now() - interval '2 minutes'`); err != nil {
		t.Fatalf("lapse the lease: %v", err)
	}
	takeover := rig.Send(t, "a", nil, "alice", "stalled")
	if takeover.Code != http.StatusCreated || apitest.Replayed(takeover) || !strings.Contains(takeover.Body.String(), `"run":2`) {
		t.Fatalf("the repeat past the lease: status=%d body=%s, want the request run as run 2", takeover.Code, takeover.Body.String())
	}
	releaseOnce()
	if first := apitest.AwaitResponse(t, answered); first.Code != http.StatusCreated || !strings.Contains(first.Body.String(), `"run":1`) {
		t.Fatalf("the slow holder's own answer: status=%d body=%s, want run 1", first.Code, first.Body.String())
	}
	if again := rig.Send(t, "a", nil, "alice", "stalled"); !apitest.Replayed(again) || again.Body.String() != takeover.Body.String() {
		t.Fatalf("a later repeat: replayed=%v body=%s, want the takeover's answer %s", apitest.Replayed(again), again.Body.String(), takeover.Body.String())
	}
}

func TestACommittedWriteWhoseAnswerWasLostIsNeverRunAgain(t *testing.T) {
	t.Parallel()
	rig := testserver.NewWritingRig(t, func(run int32, w http.ResponseWriter, r *http.Request, write testserver.RigWrite) {
		if err := write(r.Context(), nil); err != nil {
			t.Errorf("write: %v", err)
		}
		testserver.AnswerRun(run, w, r)
	})
	if first := rig.Send(t, "a", nil, "alice", "landed"); first.Code != http.StatusCreated {
		t.Fatalf("first: status=%d body=%s", first.Code, first.Body.String())
	}
	if !apitest.CommittedAt(t, rig.Database, "landed") {
		t.Fatal("the write committed, and its key is not marked committed")
	}
	apitest.LoseAnswer(t, rig.Database, "landed")

	repeat := rig.Send(t, "a", nil, "alice", "landed")
	code, text := testserver.RefusalOf(t, repeat)
	if repeat.Code != http.StatusConflict || code != contracts.IdempotencyKeyCommitted ||
		repeat.Header().Get(contracts.IdempotencyKeyHeader) != "landed" || repeat.Header().Get("Retry-After") != "" ||
		!strings.Contains(text, "landed") || !strings.Contains(text, "POST /test/a/writes") {
		t.Fatalf("a repeat after the lost answer: status=%d code=%s error=%q retry-after=%q, want 409 %s naming the key and the request",
			repeat.Code, code, text, repeat.Header().Get("Retry-After"), contracts.IdempotencyKeyCommitted)
	}
	if runs, writes := rig.Runs.Load(), rig.Writes(t); runs != 1 || len(writes) != 1 {
		t.Fatalf("the handler ran %d times and wrote %v, want once and one row", runs, writes)
	}
}

func TestAReadOnlyTransactionMarksNothing(t *testing.T) {
	t.Parallel()
	var database *store.Store
	rig := testserver.NewKeyedRig(t, func(run int32, w http.ResponseWriter, r *http.Request) {
		tx, err := database.Pool.Begin(r.Context())
		if err != nil {
			t.Errorf("begin: %v", err)
			return
		}
		defer tx.Rollback(r.Context())
		if err := tx.QueryRow(r.Context(), `select count(*) from request_keys`).Scan(new(int)); err != nil {
			t.Errorf("read: %v", err)
		}
		if err := tx.Commit(r.Context()); err != nil {
			t.Errorf("commit a read: %v", err)
		}
		testserver.AnswerRun(run, w, r)
	})
	database = rig.Database
	rig.Send(t, "a", nil, "alice", "read")
	if apitest.CommittedAt(t, database, "read") {
		t.Fatal("a transaction that only read marked its key committed")
	}
	apitest.LoseAnswer(t, database, "read")
	if again := rig.Send(t, "a", nil, "alice", "read"); again.Code != http.StatusCreated || apitest.Replayed(again) || rig.Runs.Load() != 2 {
		t.Fatalf("a repeat after a read-only request's lost answer: status=%d runs=%d, want the request run again", again.Code, rig.Runs.Load())
	}
}

func TestAFailureAfterACommittedWriteIsAnsweredCommitted(t *testing.T) {
	t.Parallel()
	rig := testserver.NewWritingRig(t, func(_ int32, w http.ResponseWriter, r *http.Request, write testserver.RigWrite) {
		if err := write(r.Context(), nil); err != nil {
			t.Errorf("write: %v", err)
		}
		core.WriteJSON(w, http.StatusInternalServerError, apitest.RefusalAnswer{Code: "AFTER_THE_WRITE", Error: "failed after the write"})
	})
	if first := rig.Send(t, "a", nil, "alice", "half"); first.Code != http.StatusInternalServerError {
		t.Fatalf("first: status=%d, want 500", first.Code)
	}
	again := rig.Send(t, "a", nil, "alice", "half")
	if code, _ := testserver.RefusalOf(t, again); again.Code != http.StatusConflict || code != contracts.IdempotencyKeyCommitted {
		t.Fatalf("the next attempt: status=%d body=%s, want 409 %s at once", again.Code, again.Body.String(), contracts.IdempotencyKeyCommitted)
	}
	if runs, writes := rig.Runs.Load(), rig.Writes(t); runs != 1 || len(writes) != 1 {
		t.Fatalf("the handler ran %d times and wrote %v, want once and one row", runs, writes)
	}
}

func TestAHolderThatLostItsKeyCommitsNoWrite(t *testing.T) {
	t.Parallel()
	holding := make(chan struct{})
	release, releaseOnce := apitest.HeldUntilReleased(t)
	slow := make(chan error, 1)
	rig := testserver.NewWritingRig(t, func(run int32, w http.ResponseWriter, r *http.Request, write testserver.RigWrite) {
		var held func()
		if run == 1 {
			held = func() {
				close(holding)
				<-release
			}
		}
		err := write(r.Context(), held)
		if run == 1 {
			slow <- err
		}
		if err != nil {
			s := &api.ServerForTest{Server: &core.Server{}}
			api.ServerWriteHandlerErrorForTest(s, w, r, err)
			return
		}
		testserver.AnswerRun(run, w, r)
	})
	(*api.ServerRequestKeyRenewalForTest(rig.Server)) = apitest.PastTheRun
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- rig.Send(t, "a", nil, "alice", "slow-write") }()
	testwait.Receive(t, "the keyed handler to hold its write", holding)
	if _, err := rig.Database.Pool.Exec(context.Background(),
		`update request_keys set leased_at = now() - interval '2 minutes'`); err != nil {
		t.Fatalf("lapse the lease: %v", err)
	}
	if takeover := rig.Send(t, "a", nil, "alice", "slow-write"); takeover.Code != http.StatusCreated || !strings.Contains(takeover.Body.String(), `"run":2`) {
		t.Fatalf("the repeat past the lease: status=%d body=%s, want run 2", takeover.Code, takeover.Body.String())
	}
	releaseOnce()
	if err := testwait.Receive(t, "the old holder's commit result", slow); !errors.Is(err, core.ErrRequestKeyTakenOverForTest) {
		t.Fatalf("the slow holder's commit = %v, want %v", err, core.ErrRequestKeyTakenOverForTest)
	}
	if first := apitest.AwaitResponse(t, answered); first.Code != http.StatusConflict || first.Header().Get("Retry-After") != "1" {
		t.Fatalf("the slow holder's answer: status=%d retry-after=%q body=%s, want 409 with Retry-After: 1", first.Code, first.Header().Get("Retry-After"), first.Body.String())
	}
	if writes := rig.Writes(t); len(writes) != 1 || writes[0] != 2 {
		t.Fatalf("the rig's writes = %v, want the takeover's alone", writes)
	}
}

func TestAHolderWhoseKeyWasReleasedSinceLeavesTheNextHolderAlone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		ends   func(s *api.ServerForTest, w http.ResponseWriter, r *http.Request, write testserver.RigWrite)
		status int
	}{
		{"it_commits_its_write", func(s *api.ServerForTest, w http.ResponseWriter, r *http.Request, write testserver.RigWrite) {
			if err := write(r.Context(), nil); err != nil {
				api.ServerWriteHandlerErrorForTest(s, w, r, err)
				return
			}
			testserver.AnswerRun(1, w, r)
		}, http.StatusConflict},
		{"it_says_that_it_lost_its_key", func(s *api.ServerForTest, w http.ResponseWriter, r *http.Request, _ testserver.RigWrite) {
			api.ServerWriteHandlerErrorForTest(s, w, r, core.ErrRequestKeyTakenOverForTest)
		}, http.StatusConflict},
		{"it_answers_a_refusal_of_its_own", func(_ *api.ServerForTest, w http.ResponseWriter, _ *http.Request, _ testserver.RigWrite) {
			core.WriteJSON(w, http.StatusBadRequest, apitest.RefusalAnswer{Code: "OF_THE_OLD_HOLDER", Error: "the old holder refuses"})
		}, http.StatusBadRequest},
		{"it_fails", func(s *api.ServerForTest, w http.ResponseWriter, r *http.Request, _ testserver.RigWrite) {
			api.ServerWriteHandlerErrorForTest(s, w, r, errors.New("the old holder fails"))
		}, http.StatusInternalServerError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const key = "released-since"
			oldRuns, newHolds := make(chan struct{}), make(chan struct{})
			endOld, letOldEnd := apitest.HeldUntilReleased(t)
			commitNew, letNewCommit := apitest.HeldUntilReleased(t)
			rig := testserver.NewWritingRig(t, func(run int32, w http.ResponseWriter, r *http.Request, write testserver.RigWrite) {
				s := &api.ServerForTest{Server: &core.Server{}}
				var err error
				switch run {
				case 1:
					close(oldRuns)
					<-endOld
					tc.ends(s, w, r, write)
					return
				case 2:
					err = errors.New("the repeat fails before it writes")
				case 3:
					err = write(r.Context(), func() {
						close(newHolds)
						<-commitNew
					})
				default:
					err = write(r.Context(), nil)
				}
				if err != nil {
					api.ServerWriteHandlerErrorForTest(s, w, r, err)
					return
				}
				testserver.AnswerRun(run, w, r)
			})
			(*api.ServerRequestKeyRenewalForTest(rig.Server)) = apitest.PastTheRun
			send := func() <-chan *httptest.ResponseRecorder {
				answered := make(chan *httptest.ResponseRecorder, 1)
				go func() { answered <- rig.Send(t, "a", nil, "alice", key) }()
				return answered
			}

			old := send()
			testwait.Receive(t, "the old holder to run", oldRuns)
			apitest.SeedExec(t, rig.Database, "lapse the old holder's lease", `update request_keys set leased_at = now() - interval '2 minutes'`)
			if repeat := apitest.AwaitResponse(t, send()); repeat.Code != http.StatusInternalServerError {
				t.Fatalf("the repeat that fails: HTTP %d %s, want 500", repeat.Code, repeat.Body)
			}
			if rows := apitest.CountRequestKeys(t, rig.Database); rows != 0 {
				t.Fatalf("the failed repeat left %d key rows, want its key released", rows)
			}
			next := send()
			testwait.Receive(t, "the next holder to hold its write", newHolds)
			letOldEnd()
			if ended := apitest.AwaitResponse(t, old); ended.Code != tc.status {
				t.Errorf("the old holder: HTTP %d %s, want %d", ended.Code, ended.Body, tc.status)
			}
			beside := apitest.AwaitResponse(t, send())
			if code, _ := testserver.RefusalOf(t, beside); beside.Code != http.StatusConflict || code != contracts.IdempotencyKeyInFlight {
				t.Errorf("a repeat beside the next holder: HTTP %d %s, want 409 %s", beside.Code, beside.Body, contracts.IdempotencyKeyInFlight)
			}
			letNewCommit()
			landed := apitest.AwaitResponse(t, next)
			if landed.Code != http.StatusCreated || !strings.Contains(landed.Body.String(), `"run":3`) {
				t.Errorf("the next holder: HTTP %d %s, want 201 of run 3", landed.Code, landed.Body)
			}
			again := apitest.AwaitResponse(t, send())
			if again.Code != http.StatusCreated || !apitest.Replayed(again) || !bytes.Equal(again.Body.Bytes(), landed.Body.Bytes()) {
				t.Errorf("a later repeat: HTTP %d %s (replayed=%t), want the next holder's answer replayed", again.Code, again.Body, apitest.Replayed(again))
			}
			if writes := rig.Writes(t); !slices.Equal(writes, []int32{3}) {
				t.Errorf("the rig's writes = %v, want the next holder's alone", writes)
			}
		})
	}
}

func TestASavepointRolledBackOverTheMarkingBatchLeavesTheKeyMarkedAtCommit(t *testing.T) {
	t.Parallel()
	var rig *testserver.KeyedRig
	rig = testserver.NewKeyedRig(t, func(run int32, w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		err := func() error {
			tx, err := rig.Database.Pool.Begin(ctx)
			if err != nil {
				return err
			}
			defer tx.Rollback(ctx)
			if _, err := tx.Exec(ctx, "insert into keyed_rig_writes values ($1)", run); err != nil {
				return err
			}
			savepoint, err := tx.Begin(ctx)
			if err != nil {
				return err
			}
			if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
				b.Queue("", "insert into keyed_rig_writes values (999)")
				return nil
			}); err != nil {
				return err
			}
			if err := savepoint.Rollback(ctx); err != nil {
				return err
			}
			return tx.Commit(ctx)
		}()
		if err != nil {
			api.ServerWriteHandlerErrorForTest(rig.Server, w, r, err)
			return
		}
		testserver.AnswerRun(run, w, r)
	})
	if _, err := rig.Database.Pool.Exec(t.Context(), "create table keyed_rig_writes (run integer not null)"); err != nil {
		t.Fatal(err)
	}
	const key = "savepoint-over-the-mark"
	if first := rig.Send(t, "a", nil, "alice", key); first.Code != http.StatusCreated {
		t.Fatalf("first request returned %d: %s", first.Code, first.Body.String())
	}
	if !apitest.CommittedAt(t, rig.Database, key) {
		t.Fatal("the savepoint's rollback took the key's mark with it, and the commit did not mark the key again")
	}
	if writes := rig.Writes(t); !slices.Equal(writes, []int32{1}) {
		t.Fatalf("first transaction persisted %v, want only the write before the savepoint", writes)
	}
	apitest.LoseAnswer(t, rig.Database, key)
	repeat := rig.Send(t, "a", nil, "alice", key)
	if code, _ := testserver.RefusalOf(t, repeat); repeat.Code != http.StatusConflict || code != contracts.IdempotencyKeyCommitted {
		t.Fatalf("repeat after the lost answer returned %d %q, want 409 %s", repeat.Code, code, contracts.IdempotencyKeyCommitted)
	}
	if writes := rig.Writes(t); !slices.Equal(writes, []int32{1}) {
		t.Fatalf("the repeat ran the write again: writes %v, want [1]", writes)
	}
}

func TestACommitHookAfterTheMarkingBatchLeavesTheKeyMarked(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		write func(ctx context.Context, tx pgx.Tx, run int32) (atCommit store.BeforeCommit, err error)
	}{
		{"it_rolls_back_the_savepoint_that_holds_the_batch", func(ctx context.Context, tx pgx.Tx, run int32) (store.BeforeCommit, error) {
			if _, err := tx.Exec(ctx, "insert into keyed_rig_writes values ($1)", run); err != nil {
				return nil, err
			}
			savepoint, err := tx.Begin(ctx)
			if err != nil {
				return nil, err
			}
			err = store.RunWrite(ctx, savepoint, func(b *store.WriteBatch) error {
				b.Queue("", "insert into keyed_rig_writes values (999)")
				return nil
			})
			return func(ctx context.Context, _ pgx.Tx) error { return savepoint.Rollback(ctx) }, err
		}},
		{"it_writes_after_a_batch_that_changed_no_row", func(ctx context.Context, tx pgx.Tx, run int32) (store.BeforeCommit, error) {
			err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
				b.Queue("", "update keyed_rig_writes set run = run where false")
				return nil
			})
			return func(ctx context.Context, tx pgx.Tx) error {
				_, err := tx.Exec(ctx, "insert into keyed_rig_writes values ($1)", run)
				return err
			}, err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var rig *testserver.KeyedRig
			rig = testserver.NewKeyedRig(t, func(run int32, w http.ResponseWriter, r *http.Request) {
				var atCommit store.BeforeCommit
				ctx := store.WithBeforeWrite(r.Context(), nil, func(ctx context.Context, tx pgx.Tx) error { return atCommit(ctx, tx) })
				err := func() error {
					tx, err := rig.Database.Pool.Begin(ctx)
					if err != nil {
						return err
					}
					defer tx.Rollback(ctx)
					if atCommit, err = tc.write(ctx, tx, run); err != nil {
						return err
					}
					return tx.Commit(ctx)
				}()
				if err != nil {
					api.ServerWriteHandlerErrorForTest(rig.Server, w, r, err)
					return
				}
				testserver.AnswerRun(run, w, r)
			})
			if _, err := rig.Database.Pool.Exec(t.Context(), "create table keyed_rig_writes (run integer not null)"); err != nil {
				t.Fatal(err)
			}
			const key = "hook-after-the-mark"
			if first := rig.Send(t, "a", nil, "alice", key); first.Code != http.StatusCreated {
				t.Fatalf("first request returned %d: %s", first.Code, first.Body.String())
			}
			if !apitest.CommittedAt(t, rig.Database, key) {
				t.Fatal("the commit kept the write and left the key unmarked")
			}
			if writes := rig.Writes(t); !slices.Equal(writes, []int32{1}) {
				t.Fatalf("first transaction persisted %v, want [1]", writes)
			}
			apitest.LoseAnswer(t, rig.Database, key)
			repeat := rig.Send(t, "a", nil, "alice", key)
			if code, _ := testserver.RefusalOf(t, repeat); repeat.Code != http.StatusConflict || code != contracts.IdempotencyKeyCommitted {
				t.Fatalf("repeat after the lost answer returned %d %q, want 409 %s", repeat.Code, code, contracts.IdempotencyKeyCommitted)
			}
			if writes := rig.Writes(t); !slices.Equal(writes, []int32{1}) {
				t.Fatalf("the repeat ran the write again: writes %v, want [1]", writes)
			}
		})
	}
}

func TestAnAnswerThatTheKeyWasLostIsNeverKept(t *testing.T) {
	t.Parallel()
	rig := testserver.NewKeyedRig(t, func(run int32, w http.ResponseWriter, r *http.Request) {
		if run == 1 {
			api.ServerWriteHandlerErrorForTest(&api.ServerForTest{Server: &core.Server{}}, w, r, core.ErrRequestKeyTakenOverForTest)
			return
		}
		testserver.AnswerRun(run, w, r)
	})
	if first := rig.Send(t, "a", nil, "alice", "said-lost"); first.Code != http.StatusConflict {
		t.Fatalf("the run that says its key was lost: HTTP %d %s, want 409", first.Code, first.Body)
	}
	again := rig.Send(t, "a", nil, "alice", "said-lost")
	if again.Code != http.StatusCreated || apitest.Replayed(again) || rig.Runs.Load() != 2 {
		t.Fatalf("a repeat: HTTP %d %s (replayed=%t) after %d runs, want the request run again", again.Code, again.Body, apitest.Replayed(again), rig.Runs.Load())
	}
}

func TestAWriteDetachedPastTheAnswerCommits(t *testing.T) {
	t.Parallel()
	answeredSignal := make(chan struct{})
	detached := make(chan error, 1)
	rig := testserver.NewWritingRig(t, func(run int32, w http.ResponseWriter, r *http.Request, write testserver.RigWrite) {
		ctx := context.WithoutCancel(r.Context())
		go func() {
			select {
			case <-answeredSignal:
			case <-t.Context().Done():
				return
			}
			detached <- write(ctx, nil)
		}()
		testserver.AnswerRun(run, w, r)
	})
	if first := rig.Send(t, "a", nil, "alice", "detached"); first.Code != http.StatusCreated {
		t.Fatalf("first: status=%d", first.Code)
	}
	close(answeredSignal)
	if err := testwait.Receive(t, "the detached write after the answer to finish", detached); err != nil {
		t.Fatalf("the detached write after the answer = %v, want it committed", err)
	}
	if writes := rig.Writes(t); len(writes) != 1 {
		t.Fatalf("the rig's writes = %v, want the detached one", writes)
	}
}

func TestRealWritesAreMarkedCommittedAndNeverRunTwice(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	testserver.CreateTestIssue(t, handler, "KEYS", "Keyed writes")
	count := func(query string, args ...any) int {
		t.Helper()
		var n int
		if err := database.Pool.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
			t.Fatalf("count: %v", err)
		}
		return n
	}
	for name, write := range map[string]struct {
		target string
		body   any
		rows   string
	}{
		"an issue": {"/api/v1/issues", map[string]any{"project": "KEYS", "title": "Made once"}, `select count(*) from issues where title = 'Made once'`},
	} {
		t.Run(name, func(t *testing.T) {
			key := "lost-" + strings.ReplaceAll(name, " ", "-")
			if first := apitest.KeyedRequest(t, handler, http.MethodPost, write.target, write.body, "alice", key); first.Code != http.StatusCreated {
				t.Fatalf("first: status=%d body=%s", first.Code, first.Body.String())
			}
			if !apitest.CommittedAt(t, database, key) {
				t.Fatal("the write committed, and its key is not marked committed")
			}
			apitest.LoseAnswer(t, database, key)
			again := apitest.KeyedRequest(t, handler, http.MethodPost, write.target, write.body, "alice", key)
			if code, _ := testserver.RefusalOf(t, again); again.Code != http.StatusConflict || code != contracts.IdempotencyKeyCommitted {
				t.Fatalf("a repeat after the lost answer: status=%d body=%s, want 409 %s", again.Code, again.Body.String(), contracts.IdempotencyKeyCommitted)
			}
			if rows := count(write.rows); rows != 1 {
				t.Fatalf("the write was made %d times, want once", rows)
			}
		})
	}
	specced := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "KEYS", "title": "Specced", "spec": "before\n",
	}, "alice")
	artifactID := apitest.DecodeBody[struct {
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}](t, specced).PrimaryArtifactID
	edit := apitest.KeyedRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits",
		map[string]any{"ops": []map[string]any{{"op": "replace", "find": "before", "with": "after"}}}, "alice", "edit-1")
	if edit.Code != http.StatusOK {
		t.Fatalf("edit: status=%d body=%s", edit.Code, edit.Body.String())
	}
	if !apitest.CommittedAt(t, database, "edit-1") {
		t.Fatal("the document edit committed, and its key is not marked committed")
	}
}

// If this test fails because it is brittle, delete it.
func TestAnAnswerPastTheKeptSizeReplaysItsStatusAlone(t *testing.T) {
	t.Parallel()
	large := strings.Repeat("x", core.KeyedAnswerKeptForTest+10)
	rig := testserver.NewKeyedRig(t, func(_ int32, w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, large[:core.KeyedAnswerKeptForTest/2])
		_, _ = io.WriteString(w, large[core.KeyedAnswerKeptForTest/2:])
	})
	first := rig.Send(t, "a", nil, "alice", "large")
	if first.Code != http.StatusCreated || first.Body.String() != large {
		t.Fatalf("first: status=%d, %d bytes, want 201 with all %d", first.Code, first.Body.Len(), len(large))
	}
	again := rig.Send(t, "a", nil, "alice", "large")
	if code, text := testserver.RefusalOf(t, again); again.Code != http.StatusCreated || !apitest.Replayed(again) ||
		code != contracts.IdempotencyAnswerNotKept || !strings.Contains(text, "answered 201") {
		t.Fatalf("repeat: status=%d replayed=%v code=%s error=%q, want 201 %s", again.Code, apitest.Replayed(again), code, text, contracts.IdempotencyAnswerNotKept)
	}
	if runs := rig.Runs.Load(); runs != 1 {
		t.Fatalf("the handler ran %d times, want once", runs)
	}
}

func TestAMultipartRetryUnderANewBoundaryIsARepeat(t *testing.T) {
	t.Parallel()
	rig := testserver.NewKeyedRigAt(t, "/api/v1/issues/{key}/artifacts", func(run int32, w http.ResponseWriter, r *http.Request) {
		data, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read the body: %v", err)
		}
		core.WriteJSON(w, http.StatusCreated, map[string]any{"run": run, "bytes": len(data)})
	})
	content := bytes.Repeat([]byte("0123456789abcdef"), (requestkit.KeyedBodyInMemoryForTest/16)*2)
	upload := func(boundary string, file []byte) *httptest.ResponseRecorder {
		t.Helper()
		var body bytes.Buffer
		writer := multipart.NewWriter(&body)
		if err := writer.SetBoundary(boundary); err != nil {
			t.Fatal(err)
		}
		if err := writer.WriteField("name", "notes.bin"); err != nil {
			t.Fatal(err)
		}
		part, err := writer.CreateFormFile("file", "notes.bin")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = part.Write(file)
		_ = writer.Close()
		size := body.Len()
		request := httptest.NewRequest(http.MethodPost, "/api/v1/issues/KEYS-1/artifacts", &body)
		request.Header.Set("Content-Type", writer.FormDataContentType())
		request.Header.Set("X-Dispatch-User", "alice")
		request.Header.Set(contracts.IdempotencyKeyHeader, "upload-1")
		response := httptest.NewRecorder()
		rig.Handler.ServeHTTP(response, request)
		if response.Code == http.StatusCreated && !apitest.Replayed(response) && !strings.Contains(response.Body.String(), fmt.Sprintf(`"bytes":%d`, size)) {
			t.Fatalf("the handler read %s, want all %d bytes", response.Body.String(), size)
		}
		return response
	}
	first := upload("first-attempt-boundary", content)
	if first.Code != http.StatusCreated {
		t.Fatalf("first: status=%d body=%s", first.Code, first.Body.String())
	}
	if again := upload("second-attempt-boundary-0123456789", content); !apitest.Replayed(again) || again.Body.String() != first.Body.String() {
		t.Fatalf("a retry under a new boundary: status=%d replayed=%v body=%s, want the first answer", again.Code, apitest.Replayed(again), again.Body.String())
	}
	other := append(bytes.Clone(content), '!')
	if changed := upload("third", other); changed.Code != http.StatusUnprocessableEntity {
		t.Fatalf("another file under the key: status=%d body=%s, want 422", changed.Code, changed.Body.String())
	}
	if runs := rig.Runs.Load(); runs != 1 {
		t.Fatalf("the handler ran %d times, want once", runs)
	}
}

func TestAMultipartRepeatIsKnownByTheBoundaryItsFormIsReadWith(t *testing.T) {
	t.Parallel()
	form := func(boundary, name string) string {
		return "--" + boundary + "\r\nContent-Disposition: form-data; name=\"name\"\r\n\r\n" + name + "\r\n--" + boundary + "--\r\n"
	}
	type upload struct{ contentType, body string }
	for _, test := range []struct {
		name          string
		first, second upload
		repeats       bool
	}{
		{
			"the same form under a new boundary",
			upload{"multipart/form-data; boundary=first; boundary*=utf-8''other", form("first", "notes.bin")},
			upload{"multipart/form-data; boundary=second; boundary*=utf-8''other", form("second", "notes.bin")},
			true,
		},
		{
			"the same body under another boundary",
			upload{"multipart/form-data; boundary=first; boundary*=utf-8''first", form("first", "notes.bin") + form("second", "other.bin")},
			upload{"multipart/form-data; boundary=second; boundary*=utf-8''first", form("first", "notes.bin") + form("second", "other.bin")},
			false,
		},
		{
			"two files that each hold the boundary of their own form",
			upload{"multipart/form-data; boundary=first", form("first", "see first")},
			upload{"multipart/form-data; boundary=second", form("second", "see second")},
			false,
		},
		{
			"two files that each hold it as a delimiter after a line feed alone",
			upload{"multipart/form-data; boundary=first", form("first", "see\n--first\nthere")},
			upload{"multipart/form-data; boundary=second", form("second", "see\n--second\nthere")},
			false,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewKeyedRigAt(t, "/api/v1/issues/{key}/artifacts", func(run int32, w http.ResponseWriter, _ *http.Request) {
				core.WriteJSON(w, http.StatusCreated, map[string]any{"run": run})
			})
			send := func(sent upload) *httptest.ResponseRecorder {
				request := httptest.NewRequest(http.MethodPost, "/api/v1/issues/KEYS-1/artifacts", strings.NewReader(sent.body))
				request.Header.Set("Content-Type", sent.contentType)
				request.Header.Set("X-Dispatch-User", "alice")
				request.Header.Set(contracts.IdempotencyKeyHeader, "upload-1")
				response := httptest.NewRecorder()
				rig.Handler.ServeHTTP(response, request)
				return response
			}
			if first := send(test.first); first.Code != http.StatusCreated || apitest.Replayed(first) {
				t.Fatalf("first: status=%d replayed=%v body=%s, want a write", first.Code, apitest.Replayed(first), first.Body.String())
			}
			second := send(test.second)
			if test.repeats {
				if second.Code != http.StatusCreated || !apitest.Replayed(second) {
					t.Fatalf("second: status=%d replayed=%v body=%s, want the first answer", second.Code, apitest.Replayed(second), second.Body.String())
				}
				return
			}
			if code, _ := testserver.RefusalOf(t, second); second.Code != http.StatusUnprocessableEntity || code != contracts.IdempotencyKeyReused {
				t.Fatalf("second: status=%d body=%s, want 422 %s", second.Code, second.Body.String(), contracts.IdempotencyKeyReused)
			}
		})
	}
}

// Saved answers carry the digest that their upload had while the mask took every occurrence, so a form
// whose files do not hold its boundary keeps that digest.
func TestTheBoundaryIsMaskedWhereAFormEndsAPartOnly(t *testing.T) {
	t.Parallel()
	const boundary = "BOUNDARY"
	const part = "\r\nContent-Disposition: form-data; name=\"file\"\r\n\r\n"
	for _, row := range []struct {
		name string
		form string
	}{
		{"two parts", "--@" + part + "one\r\n--@" + part + "two\r\n--@--\r\n"},
		{"no line break at the end", "--@" + part + "one\r\n--@--"},
		{"an empty file", "--@" + part + "\r\n--@--\r\n"},
		{"blanks after a delimiter", "--@ \t" + part + "one\r\n--@\t" + part + "two\r\n--@-- \r\n"},
		{"line feeds alone", strings.ReplaceAll("--@"+part+"one\r\n--@"+part+"two\r\n--@--\r\n", "\r\n", "\n")},
		{"text before and after", "before\r\n--@" + part + "one\r\n--@--\r\nafter"},
		{"text before line feeds alone", strings.ReplaceAll("before\r\n--@"+part+"one\r\n--@--\r\n", "\r\n", "\n")},
		{"a file that holds the boundary", "--@" + part + "# --# \r\n-#\r\n#--\r\n--@--\r\n"},
		{"a file whose line goes on after the boundary", "--@" + part + "\r\n--#x\r\n--#-\r\n--#-x\r\n--@--\r\n"},
		{"a file with a delimiter after a line feed alone", "--@" + part + "one\n--~\r\ntwo\n--~--\n\r\n--@--\r\n"},
		{"such a file after text", "before\n--@" + part + "one\n--~\r\ntwo\r\n--@--\r\n"},
		{"a line before the first delimiter that a carriage return ends", "--@\rbefore\n" + strings.ReplaceAll("--@"+part+"one\r\n--@--\r\n", "\r\n", "\n")},
		{"a carriage return before the text that ends it", "--@ \r\r\n--@" + part + "one\n--~\n\r\n--@--\r\n"},
		{"a file with a line that reads as a masked delimiter", "--@" + part + "one\r\n--!\r\n--!--\n--!\r\n--@--\r\n"},
		{"text before that reads as one", "--!\r\n--@" + part + "one\r\n--@--\r\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			mask := string(requestkit.MaskedBoundaryForTest)
			body := strings.NewReplacer("@", boundary, "#", boundary, "~", boundary, "!", mask).Replace(row.form)
			want := strings.NewReplacer("@", mask, "#", boundary, "~", mask+"\x02"+boundary, "!", mask+"\x01").Replace(row.form)

			held := 0
			for parts := multipart.NewReader(strings.NewReader(body), boundary); ; {
				read, err := parts.NextPart()
				if errors.Is(err, io.EOF) {
					break
				}
				if err != nil {
					t.Fatalf("mime/multipart refuses the form: %v", err)
				}
				content, err := io.ReadAll(read)
				if err != nil {
					t.Fatal(err)
				}
				held += strings.Count(string(content), boundary)
			}
			if written := strings.Count(row.form, "#") + strings.Count(row.form, "~"); held != written {
				t.Fatalf("mime/multipart reads the boundary %d times in the files, and the row has %d", held, written)
			}

			for size := 1; size <= len(body); size++ {
				var out bytes.Buffer
				mask := requestkit.NewBoundaryMaskForTest(requestkit.BoundaryMaskFieldsForTest{W: &out, Boundary: []byte(boundary)})
				for at := 0; at < len(body); at += size {
					_, _ = mask.Write([]byte(body[at:min(at+size, len(body))]))
				}
				requestkit.BoundaryMaskFlushForTest(mask)
				if out.String() != want {
					t.Fatalf("writes of %d bytes masked %q, want %q", size, out.String(), want)
				}
			}
		})
	}
}

// A form sent again has another boundary and the same digest, so two forms with one digest must hold
// the same files, whatever mime/multipart takes for a delimiter.
func TestFormsWithOneDigestHoldTheSameFiles(t *testing.T) {
	t.Parallel()
	const first, second = "FIRST", "SECOND"
	masked := "--" + string(requestkit.MaskedBoundaryForTest)
	maskOf := func(form, boundary string) string {
		var out bytes.Buffer
		mask := requestkit.NewBoundaryMaskForTest(requestkit.BoundaryMaskFieldsForTest{W: &out, Boundary: []byte(boundary)})
		_, _ = mask.Write([]byte(form))
		requestkit.BoundaryMaskFlushForTest(mask)
		return out.String()
	}
	filesOf := func(form, boundary string) (files []string, err error) {
		for parts := multipart.NewReader(strings.NewReader(form), boundary); ; {
			part, err := parts.NextRawPart()
			if errors.Is(err, io.EOF) {
				return files, nil
			}
			if err != nil {
				return nil, err
			}
			content, err := io.ReadAll(part)
			if err != nil {
				return nil, err
			}
			files = append(files, string(content))
		}
	}
	pieces := []string{"--" + first, "--" + second, "--" + first + "--", "\r\n", "\n", "\r\n\r\n", "\n\n", "\r", " ", "-", "text"}
	random := rand.New(rand.NewPCG(7, 364))
	same, whole := 0, 0
	for range 200_000 {
		var written strings.Builder
		written.WriteString(pieces[0])
		for range 3 + random.IntN(12) {
			written.WriteString(pieces[random.IntN(len(pieces))])
		}
		one := written.String() + "\r\n--" + first + "--"
		if random.IntN(2) == 0 {
			one = written.String() + "\n--" + first + "--"
		}
		digest := maskOf(one, first)
		two := strings.ReplaceAll(digest, masked, "--"+second)
		if maskOf(two, second) != digest {
			continue
		}
		same++
		files, err := filesOf(one, first)
		again, againErr := filesOf(two, second)
		if (err == nil) != (againErr == nil) || !slices.Equal(files, again) {
			t.Fatalf("the forms %q and %q have one digest, and hold %q (%v) and %q (%v)", one, two, files, err, again, againErr)
		}
		if len(files) > 0 {
			whole++
		}
	}
	if whole < 1000 {
		t.Fatalf("%d pairs have one digest and %d of them hold files, want at least 1,000 that do", same, whole)
	}
}

func TestACommentPostedAgainUnderItsKeyLandsOnce(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := testserver.CreateTestIssue(t, handler, "KEYS", "Keyed comments")
	post := func() *httptest.ResponseRecorder {
		t.Helper()
		return apitest.KeyedRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
			map[string]any{"body": "Looks right to me."}, "alice", "comment-press-1")
	}
	first, again := post(), post()
	if first.Code != http.StatusCreated || again.Code != http.StatusCreated || !apitest.Replayed(again) {
		t.Fatalf("first=%d repeat=%d replayed=%v, want 201 and its replay", first.Code, again.Code, apitest.Replayed(again))
	}
	if apitest.DecodeBody[model.Comment](t, first).ID != apitest.DecodeBody[model.Comment](t, again).ID {
		t.Fatalf("the repeat answered another comment: %s vs %s", first.Body.String(), again.Body.String())
	}
	var comments int
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*) from comments where issue_key = $1 and body = 'Looks right to me.'`, issue).Scan(&comments); err != nil {
		t.Fatal(err)
	}
	if comments != 1 {
		t.Fatalf("the issue holds %d comments, want one", comments)
	}
}

func TestAKeyedCloseCanRetryAfterDiscoveryAndAnUnreadableCheck(t *testing.T) {
	t.Parallel()
	for _, unavailable := range []bool{true, false} {
		t.Run(fmt.Sprintf("GitHub unavailable %t", unavailable), func(t *testing.T) {
			t.Parallel()
			checks := apitest.NewCheckRunsFake()
			standIn := testserver.NewReadThroughStandInWithChecks(t, checks.Serve, apitest.CloseCheckRepo)
			handler, database, served := standIn.Process(t, nil)
			issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "Retry a refused close after head discovery").Key
			apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("manual", apitest.CiCheckOrdinary)+"\n"+apitest.CiCheckBlock("job", apitest.CiCheckKept))
			apitest.CloseCheckStoredMerge(t, database, issue)
			testserver.CloseCheckResult(t, handler, issue, "manual", "pass", apitest.HeadCommit)
			standIn.Fake.Answers(apitest.OpenPullAt(91, issue))
			testserver.ForgetCommitPullReads(t, served)
			const heldHead = `select count(*) from pull_request_heads where repo = $1 and number = 91 and issue_key = $2`
			if got := apitest.CountRows(t, database, heldHead, apitest.CloseCheckRepo, issue); got != 0 {
				t.Fatalf("the new head was already stored before the close")
			}

			close := apitest.KeyedSend(t, handler, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"status": "done"})
			const key = "retry-close-after-discovery"
			passed := apitest.CompletedRun(91, apitest.CiCheckRun, "success")
			if unavailable {
				checks.FailWith(http.StatusBadGateway)
			} else {
				checks.Set(apitest.HeadCommit, passed)
			}
			apitest.RequireRefused(t, close(key), http.StatusServiceUnavailable, apitest.CloseCheckUnreadable, "job (unknown, read_failed)")
			apitest.CloseCheckStatus(t, database, issue, "triage", false)
			if got := apitest.CountRows(t, database, heldHead, apitest.CloseCheckRepo, issue); got != 1 {
				t.Fatalf("refused close stored %d discovered heads, want one", got)
			}
			if !unavailable {
				if asked := apitest.CiReadWholeSHA(t, database, apitest.CloseCheckRepo, 91); asked != apitest.HeadCommit {
					t.Fatalf("refused close asked for a whole read of %q, want %s", asked, apitest.HeadCommit)
				}
			}
			if got := apitest.CountRows(t, database, `select count(*) from request_keys where idempotency_key = $1 and committed_at is not null`, key); got != 0 {
				t.Fatalf("discovery marked %d close keys committed, want none", got)
			}
			if !unavailable {
				apitest.SeedExec(t, database, "no whole-read request", `update pull_request_heads set ci_read_whole_sha = null where repo = $1 and number = 91`, apitest.CloseCheckRepo)
				preview := apitest.DispatchRequest(t, handler, http.MethodPost, apitest.LegionStatusChangePath(issue), map[string]any{"status": "done", "dry_run": true}, "alice")
				apitest.RequireRefused(t, preview, http.StatusServiceUnavailable, apitest.CloseCheckUnreadable, "job (unknown, read_failed)")
				if asked := apitest.CiReadWholeSHA(t, database, apitest.CloseCheckRepo, 91); asked != "" {
					t.Fatalf("the dry run asked for a whole read of %q, want none", asked)
				}
			}

			checks.FailWith(0)
			checks.Set(apitest.HeadCommit, passed)
			apitest.DeliverListenerCIRuns(t, standIn.Records, apitest.CloseCheckRepo, 91, apitest.HeadCommit, []map[string]any{passed})
			apitest.RequireTaken(t, "retry the close under the same key", close(key), http.StatusOK)
			apitest.CloseCheckStatus(t, database, issue, "done", true)
			apitest.RequireTaken(t, "replay the successful close under the same key", close(key), http.StatusOK)
			if got := apitest.CountRows(t, database, `select count(*) from request_keys where idempotency_key = $1 and committed_at is not null`, key); got != 1 {
				t.Errorf("the successful close marked %d keys committed, want one", got)
			}
		})
	}
}

func TestAReadErrorAfterCIDiscoveryKeepsTheRefresh(t *testing.T) {
	t.Parallel()
	for _, route := range []string{"results", "close preflight", "keyed close"} {
		t.Run(route, func(t *testing.T) {
			t.Parallel()
			checks := apitest.NewCheckRunsFake()
			standIn := testserver.NewReadThroughStandInWithChecks(t, checks.Serve, apitest.CloseCheckRepo)
			fault := &apitest.RestingFault{FailingStatement: apitest.FailingStatement{Marker: "select text from document_block_history where artifact_id = $1 and block_id = $2 and version = $3"}}
			database := storetest.Open(t)
			handler, database, served := standIn.Process(t, storetest.TracedStore(t, database, fault))
			issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "Keep the refresh after an answer error").Key
			apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("manual", apitest.CiCheckOrdinary)+"\n"+apitest.CiCheckBlock("job", apitest.CiCheckKept))
			apitest.CloseCheckStoredMerge(t, database, issue)
			testserver.CloseCheckResult(t, handler, issue, "manual", "pass", apitest.HeadCommit)
			apitest.SeedExec(t, database, "an earlier result stamp", `
				update check_results set check_version = check_version - 1, check_sha256 = repeat('0', 64)
				where issue_key = $1 and check_block_id = 'manual'
			`, issue)
			standIn.Fake.Answers(apitest.OpenPullAt(91, issue))
			testserver.ForgetCommitPullReads(t, served)
			checks.Set(apitest.HeadCommit, apitest.CompletedRun(91, apitest.CiCheckRun, "success"))
			fault.Armed.Store(true)
			ctx := t.Context()
			switch route {
			case "results":
				_, _, err := api.ServerReadIssueChecksForTest(served, ctx, issue, checkkit.NoCommitNamedForTest, nil)
				if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "read recorded text of block") {
					t.Fatalf("results read returned %v, want the original block-text query error", err)
				}
			case "close preflight":
				read, err := api.ServerReadCloseChecksForTest(served, ctx, issue, nil, false)
				if err != nil || read == nil || !errors.Is(core.CloseCheckReadRefusalForTest(read), context.Canceled) ||
					!strings.Contains(core.CloseCheckReadRefusalForTest(read).Error(), "read recorded text of block") {
					t.Fatalf("close preflight returned %+v, %v, want the original block-text query error", read, err)
				}
			case "keyed close":
				const key = "close-after-answer-error"
				close := apitest.KeyedSend(t, handler, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"status": "done"})
				apitest.RequireRefused(t, close(key), http.StatusInternalServerError, "INTERNAL")
				if got := apitest.CountRows(t, database, `select count(*) from request_keys where idempotency_key = $1 and committed_at is not null`, key); got != 0 {
					t.Fatalf("the failed close marked %d action keys committed, want none", got)
				}
			}
			if fault.Failed.Load() == 0 {
				t.Fatal("the read never reached the failing check-word query")
			}
			if asked := apitest.CiReadWholeSHA(t, database, apitest.CloseCheckRepo, 91); asked != apitest.HeadCommit {
				t.Errorf("the answer error left a whole-read request for %q, want %s", asked, apitest.HeadCommit)
			}
			apitest.CloseCheckStatus(t, database, issue, "triage", false)
		})
	}
}

func TestAKeyedCloseReplaysAConflict(t *testing.T) {
	t.Parallel()
	t.Run("checks not passing", func(t *testing.T) {
		handler, database, served, fake := testserver.ReadThroughGitHub(t, apitest.CloseCheckRepo)
		issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "Retry once a check passes").Key
		apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary)+"\n"+apitest.CiCheckBlock("manual", apitest.CiCheckOrdinary))
		apitest.CloseCheckStoredMerge(t, database, issue)
		testserver.CloseCheckResult(t, handler, issue, "manual", "pass", apitest.HeadCommit)
		fake.Answers(apitest.OpenPullAt(91, issue))
		testserver.ForgetCommitPullReads(t, served)
		close := apitest.KeyedSend(t, handler, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"status": "done"})
		const key = "retry-close-after-check-conflict"
		apitest.RequireRefused(t, close(key), http.StatusConflict, apitest.CloseCheckNotPassing, "k1 (no, no_result)")
		apitest.CloseCheckStatus(t, database, issue, "triage", false)
		if got := apitest.CountRows(t, database, `select count(*) from pull_request_heads where repo = $1 and number = 91 and issue_key = $2`, apitest.CloseCheckRepo, issue); got != 1 {
			t.Fatalf("conflict stored %d discovered heads, want one", got)
		}
		if got := apitest.CountRows(t, database, `select count(*) from request_keys where idempotency_key = $1 and committed_at is not null`, key); got != 0 {
			t.Errorf("discovery marked %d request keys committed before the conflict, want none", got)
		}
		testserver.CloseCheckResult(t, handler, issue, "k1", "pass", apitest.HeadCommit)
		apitest.RequireRefused(t, close(key), http.StatusConflict, apitest.CloseCheckNotPassing, "k1 (no, no_result)")
		apitest.RequireTaken(t, "new close after recording the check", close(key+"-new"), http.StatusOK)
		apitest.CloseCheckStatus(t, database, issue, "done", true)
	})
	t.Run("basis changed", func(t *testing.T) {
		handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
		issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "Retry once linked work is saved").Key
		apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary))
		apitest.WritePullRequestHeads(t, database, apitest.PullRequestHead{Repo: "acme/gadgets", Number: 5, State: "merged", MergedAt: &apitest.MergedHeadsAt})
		const url = "https://github.com/acme/gadgets/pull/5"
		close := apitest.KeyedSend(t, handler, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{
			"status": "done", "external_links": []map[string]string{{"url": url}},
		})
		const key = "retry-close-after-basis-conflict"
		apitest.RequireRefused(t, close(key), http.StatusConflict, "ISSUE_CLOSE_BASIS_CHANGED", "save the links")
		apitest.CloseCheckStatus(t, database, issue, "triage", false)
		apitest.LinkPullRequests(t, handler, issue, url)
		apitest.RequireRefused(t, close(key), http.StatusConflict, "ISSUE_CLOSE_BASIS_CHANGED", "save the links")
		apitest.RequireRefused(t, close(key+"-new"), http.StatusConflict, apitest.CloseCheckNotPassing, "k1 (no, no_result)")
		apitest.CloseCheckStatus(t, database, issue, "triage", false)
	})
}
