//go:build testhooks

package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	pgstate "github.com/sjawhar/envoy/internal/dispatch/sqlstate"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func armTestConflict(t *testing.T, handler http.Handler, method, path, sqlstate string, attempts any, place store.ConflictPlace, transaction int, statement string) string {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/writes/_test/conflicts", map[string]any{
		"method": method, "path": path, "sqlstate": sqlstate, "attempts": attempts,
		"place": place, "transaction": transaction, "statement": statement,
	}, "alice")
	if response.Code != 201 {
		t.Fatalf("arm conflict: %d %s", response.Code, response.Body.String())
	}
	id := decodeBody[struct {
		ID string `json:"id"`
	}](t, response).ID
	if id == "" {
		t.Fatal("conflict case has no ID")
	}
	return id
}

func readTestAttempts(t *testing.T, handler http.Handler, method, path string) []writeAttemptTrace {
	t.Helper()
	query := url.Values{"method": {method}, "path": {path}}
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/writes/_test/attempts?"+query.Encode(), nil, "alice")
	if response.Code != 200 {
		t.Fatalf("read attempts: %d %s", response.Code, response.Body.String())
	}
	return decodeBody[struct {
		Attempts []writeAttemptTrace `json:"attempts"`
	}](t, response).Attempts
}

func TestAReadWorkerStillRunningStopsASecondAttempt(t *testing.T) {
	t.Parallel()
	started, readEnded := make(chan struct{}), make(chan struct{})
	release, letGo := heldUntilReleased(t)
	var rig *keyedRig
	var attempt *store.Attempt
	rig = newWritingRigWith(t, testServerOptions{wrapWriteAttempts: true}, func(run int32, w http.ResponseWriter, r *http.Request, write rigWrite) {
		if run != 1 {
			t.Error("a second attempt ran while the first attempt's worker was still running")
			w.WriteHeader(204)
			return
		}
		ctx := r.Context()
		read, stop := context.WithCancel(ctx)
		defer stop()
		attempt = store.AttemptFrom(ctx)
		rig.server.goReadWorker(read, func() { close(started); <-release; close(readEnded) })
		testwait.Receive(t, "the read worker to start before the handler gives up waiting", started)
		stop()
		if err := attempt.SetConflictFault(store.ConflictFault{SQLState: pgerrcode.SerializationFailure, Place: store.BeforeFirstWrite}); err != nil {
			t.Fatal(err)
		}
		rig.server.writeHandlerError(w, r, write(ctx, nil))
	})
	response := rig.send(t, "a", nil, "alice", "read-worker")
	_, reasons := attempt.Durable()
	conflicts := attempt.Refusals()
	if response.Code != 500 || fmt.Sprint(reasons) != "[launch: goReadWorker]" ||
		len(conflicts) != 1 || !pgstate.SQLStateOf(conflicts[0].SQLState).Is(pgerrcode.SerializationFailure) || len(rig.writes(t)) != 0 {
		t.Fatalf("while the worker runs: status %d, reasons %q, conflicts %v", response.Code, reasons, conflicts)
	}
	letGo()
	testwait.Receive(t, "the read worker to return after the refused attempt", readEnded)
}

func TestTheCauseOfAnAttemptsAnswerDecidesARetry(t *testing.T) {
	t.Parallel()
	t.Run("optional claim read", func(t *testing.T) {
		handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{testHooks: true})
		path := "/api/v1/issues/" + claimIssueKey(t, handler, "todo") + "/claim"
		id := armTestConflict(t, handler, http.MethodPost, path, pgerrcode.SerializationFailure, 1, store.BeforeStatement, 0, legionManagedStatusSQL)
		response := dispatchRequest(t, handler, http.MethodPost, path, map[string]any{}, "alice")
		trace := readTestAttempts(t, handler, http.MethodPost, path)
		if response.Code != 200 || len(trace) != 1 || trace[0].CaseID != id || !pgstate.SQLStateOf(trace[0].SQLState).Is(pgerrcode.SerializationFailure) || trace[0].Place != store.AtRowRead {
			t.Fatalf("claim answered %d %s; attempts: %+v", response.Code, response.Body.String(), trace)
		}
	})
	t.Run("message reply answers the read as not found", func(t *testing.T) {
		handler, _, root, reply, _ := directConversationOn(t, "alice", testServerOptions{testHooks: true})
		path := "/api/v1/messages/" + root.ID + "/reply"
		id := armTestConflict(t, handler, http.MethodPost, path, pgerrcode.SerializationFailure, 1, store.BeforeStatement, 0,
			"from message_deliveries where message_id = $1 and attempt = $2 for update")
		response := reply("I am looking into it.")
		trace := readTestAttempts(t, handler, http.MethodPost, path)
		if response.Code != 404 || len(trace) != 1 || trace[0].CaseID != id || trace[0].Place != store.AtRowRead {
			t.Fatalf("reply answered %d %s; attempts: %+v", response.Code, response.Body.String(), trace)
		}
	})
	for _, result := range []string{"wrapped cause", "same SQLSTATE from elsewhere", "unrelated 500"} {
		t.Run(result, func(t *testing.T) {
			var rig *keyedRig
			rig = newKeyedRigWith(t, testServerOptions{wrapWriteAttempts: true}, keyedRigPattern, func(run int32, w http.ResponseWriter, r *http.Request) {
				if run > 1 {
					w.WriteHeader(204)
					return
				}
				ctx := r.Context()
				attempt := store.AttemptFrom(ctx)
				if err := attempt.SetConflictFault(store.ConflictFault{SQLState: pgerrcode.SerializationFailure, Place: store.BeforeStatement, Statement: "select 21"}); err != nil {
					t.Fatal(err)
				}
				tx, err := rig.database.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(ctx)
				var n int
				err = tx.QueryRow(ctx, "select 21").Scan(&n)
				if got := attempt.Refusals(); len(got) != 1 || !pgstate.SQLStateOf(got[0].SQLState).Is(pgerrcode.SerializationFailure) {
					t.Fatalf("read did not report the expected conflict: %v (%v)", got, err)
				}
				switch result {
				case "wrapped cause":
					rig.server.writeHandlerError(w, r, fmt.Errorf("read a row: %w", err))
				case "same SQLSTATE from elsewhere":
					rig.server.writeHandlerError(w, r, &pgconn.PgError{Code: pgerrcode.SerializationFailure})
				default:
					rig.server.writeHandlerError(w, r, errors.New("unrelated failure"))
				}
			})
			response := rig.send(t, "a", nil, "alice", "answer")
			wantStatus, wantRuns := 500, int32(1)
			if result == "wrapped cause" {
				wantStatus, wantRuns = 204, 2
			}
			if rig.runs.Load() != wantRuns || response.Code != wantStatus {
				t.Fatalf("attempts=%d, answer=%d %s; want %d attempts and %d", rig.runs.Load(), response.Code, response.Body.String(), wantRuns, wantStatus)
			}
		})
	}
}

func TestAConflictRunsAgainOnlyWhileNothingIsDurable(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"rollback", "committed write", "committed copy", "unanswered commit", "launch"} {
		t.Run(action, func(t *testing.T) {
			var rig *keyedRig
			var cut *store.Pool
			rig = newWritingRigWith(t, testServerOptions{wrapWriteAttempts: true}, func(run int32, w http.ResponseWriter, r *http.Request, write rigWrite) {
				if run > 1 {
					w.WriteHeader(204)
					return
				}
				ctx := r.Context()
				switch action {
				case "committed write":
					if err := write(ctx, nil); err != nil {
						t.Fatal(err)
					}
				case "committed copy", "unanswered commit":
					pool := rig.database.Pool
					if cut != nil {
						pool = cut
					}
					tx, err := pool.Begin(ctx)
					if err != nil {
						t.Fatal(err)
					}
					defer tx.Rollback(ctx)
					if _, err := tx.CopyFrom(ctx, pgx.Identifier{"keyed_rig_writes"}, []string{"run"}, pgx.CopyFromRows([][]any{{int32(1)}})); err != nil {
						t.Fatal(err)
					}
					err = tx.Commit(ctx)
					if (err != nil) != (cut != nil) {
						t.Fatalf("commit: %v", err)
					}
				case "launch":
					store.AttemptFrom(ctx).RecordLaunch("detached work")
					rig.server.detached.Go(func() {})
				case "rollback":
					if err := store.AttemptFrom(ctx).SetConflictFault(store.ConflictFault{SQLState: pgerrcode.SerializationFailure, Place: store.CommitConflict}); err != nil {
						t.Fatal(err)
					}
					if err := write(ctx, nil); err == nil {
						t.Fatal("commit was not refused")
					} else {
						rig.server.writeHandlerError(w, r, err)
						return
					}
				}
				err := storetest.SerializationFailure(ctx, rig.database.Pool)
				if !pgstate.ReadSQLState(err).Is(pgerrcode.SerializationFailure) {
					t.Fatalf("expected a PostgreSQL serialization failure after %s, got %v", action, err)
				}
				rig.server.writeHandlerError(w, r, err)
			})
			if action == "unanswered commit" {
				cut = storetest.CutAfterCommit(t, rig.database)
			}
			response := rig.send(t, "a", nil, "alice", "apply")
			wantStatus, wantRuns := 500, int32(1)
			if action == "rollback" {
				wantStatus, wantRuns = 204, 2
			}
			if response.Code != wantStatus || rig.runs.Load() != wantRuns {
				t.Fatalf("%s: response %d %s, ran %d times", action, response.Code, response.Body.String(), rig.runs.Load())
			}
			if action == "committed write" || action == "committed copy" || action == "unanswered commit" {
				if got := rig.writes(t); !slices.Equal(got, []int32{1}) {
					t.Fatalf("rows = %v, want one from attempt 1", got)
				}
			}
		})
	}
	t.Run("unconfirmed bare near-copy record", func(t *testing.T) {
		fake := clocktest.New(fakeClockEpoch)
		handler, database, _, _ := newRegisteredTestServer(t, testServerOptions{testHooks: true, clock: fake, duplicateBound: nearCopyVerdictBound(t)})
		createDuplicateTestProject(t, handler, "TEST")
		body := map[string]any{"project": "TEST", "title": "Astrolabe calibration drifts after a reseat", "spec": duplicateSpecAstrolabe}
		requireCreatedIssue(t, createIssueRequest(t, handler, body))
		const path = "/api/v1/issues"
		before := len(readTestAttempts(t, handler, http.MethodPost, path))
		id := armTestConflict(t, handler, http.MethodPost, path, pgerrcode.SerializationFailure, 1, store.BeforeFirstWrite, 1, "")
		tx, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(context.Background())
		if _, err := tx.Exec(t.Context(), "lock table near_copy_checks in access exclusive mode"); err != nil {
			t.Fatal(err)
		}
		answered := createIssueOnTheSide(t, handler, body)
		pid := awaitNearCopyInsert(t, database)
		end := fake.Now().Add(nearCopyRecordTimeout)
		fake.AwaitArmedAt(t, "the near-copy recorder's timeout", end)
		fake.Set(end)
		awaitNearCopyInsertCancelled(t, database, pid)
		response := testwait.Receive(t, "the conflicted write after the bare write timed out", answered)
		trace := readTestAttempts(t, handler, http.MethodPost, path)[before:]
		if response.Code != 500 || len(trace) != 1 || trace[0].CaseID != id || len(trace[0].Launches) != 0 ||
			!slices.ContainsFunc(trace[0].DurableReasons, func(s string) bool { return strings.Contains(s, "bare") }) {
			t.Fatalf("the timed-out bare write must stop retry: %d %s, trace %+v", response.Code, response.Body.String(), trace)
		}
	})
}

func TestOnlyTheLastAttemptsAnswerAndValuesReachTheClientAndTheKey(t *testing.T) {
	t.Parallel()
	var rig *keyedRig
	rig = newWritingRigWith(t, testServerOptions{wrapWriteAttempts: true}, func(run int32, w http.ResponseWriter, r *http.Request, write rigWrite) {
		successorValue(r, "id", fmt.Sprint(run))
		w.Header().Set("Location", fmt.Sprintf("/item/%d", run))
		if run == 1 {
			w.Header().Set("X-Losing-Answer", "not kept")
			rig.server.writeHandlerError(w, r, storetest.SerializationFailure(r.Context(), rig.database.Pool))
			return
		}
		if err := write(r.Context(), nil); err != nil {
			t.Fatal(err)
		}
		answerRun(run, w, r)
	})
	rig.handler = linkSuccessor(apiRoute{Successor: successorIs(http.MethodGet, "/items/{id}")}, rig.handler.ServeHTTP)
	for i := range 2 {
		response := rig.send(t, "a", nil, "alice", "winner")
		if response.Code != 201 || response.Header().Get("Location") != "/item/2" || response.Header().Get("X-Losing-Answer") != "" ||
			response.Header().Get("Link") != successorLinkOf("/api/v2/items/2") ||
			!strings.Contains(response.Body.String(), `"run":2`) || replayed(response) != (i == 1) {
			t.Fatalf("answer %d: %d %s %v", i, response.Code, response.Body.String(), response.Header())
		}
	}
	var kept http.Header
	if err := rig.database.Pool.QueryRow(t.Context(), `select headers from request_keys where idempotency_key = 'winner'`).Scan(&kept); err != nil {
		t.Fatal(err)
	}
	if values := takeSuccessorValues(kept); fmt.Sprint(values["id"]) != "[2]" || kept.Get("Location") != "/item/2" || kept.Get("X-Losing-Answer") != "" {
		t.Fatalf("stored key values: %v %v", values, kept)
	}
	if !slices.Equal(rig.writes(t), []int32{2}) || !committedAt(t, rig.database, "winner") {
		t.Fatal("winning write was not committed and marked once")
	}
}

func TestAttemptsShareOneClaimOfTheKey(t *testing.T) {
	t.Parallel()
	t.Run("claim, renewal, deadline and settlement", func(t *testing.T) {
		fake := clocktest.New(fakeClockEpoch)
		waiting := make(chan struct{})
		release, releaseOnce := heldUntilReleased(t)
		var rig *keyedRig
		var deadline time.Time
		rig = newKeyedRigWith(t, testServerOptions{wrapWriteAttempts: true, clock: fake}, keyedRigPattern, func(run int32, w http.ResponseWriter, r *http.Request) {
			got, _ := r.Context().Deadline()
			claim := r.Context().Value(requestKeyClaimKey{}).(requestKeyClaim)
			if claim.attempt != 1 {
				t.Errorf("claim generation %d in run %d", claim.attempt, run)
			}
			if run == 1 {
				deadline = got
				store.AttemptFrom(r.Context()).AddWait(func(ctx context.Context) error {
					close(waiting)
					select {
					case <-release:
						return nil
					case <-ctx.Done():
						return ctx.Err()
					}
				})
				rig.server.writeHandlerError(w, r, storetest.SerializationFailure(r.Context(), rig.database.Pool))
				return
			}
			if !got.Equal(deadline) {
				t.Errorf("the run's deadline restarted: %v then %v", deadline, got)
			}
			answerRun(run, w, r)
		})
		rig.server.hooks.writeAttemptDelay = func() time.Duration { return 0 }
		rig.server.requestKeyRenewal = time.Second
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() { answered <- rig.send(t, "a", nil, "alice", "same-claim") }()
		testwait.Receive(t, "the first attempt's recovery wait to begin", waiting)
		lapseRequestKeyLease(t, rig, "same-claim")
		fake.AwaitArmedAt(t, "the claimed key's renewal", fakeClockEpoch.Add(time.Second))
		fake.Set(fakeClockEpoch.Add(2 * time.Second))
		testwait.Eventually(t, "retry's wait to renew the first claim", func() bool {
			lease := requestKeyLeasedAt(t, t.Context(), rig, "same-claim")
			return lease != nil && time.Since(*lease) < time.Minute
		})
		if reply := rig.send(t, "a", nil, "alice", "same-claim"); reply.Code != 409 {
			t.Fatalf("a repeat during recovery = %d %s", reply.Code, reply.Body.String())
		}
		releaseOnce()
		if reply := testwait.Receive(t, "the same claim to settle", answered); reply.Code != 201 {
			t.Fatalf("final answer = %d %s", reply.Code, reply.Body.String())
		}
		var generation int
		var committed bool
		var status int
		if err := rig.database.Pool.QueryRow(t.Context(), `select attempt, committed_at is not null, status from request_keys where idempotency_key = 'same-claim'`).Scan(&generation, &committed, &status); err != nil {
			t.Fatal(err)
		}
		if rig.runs.Load() != 2 || generation != 1 || committed || status != 201 {
			t.Fatalf("generation=%d status=%d committed=%t runs=%d", generation, status, committed, rig.runs.Load())
		}
	})
	t.Run("unkeyed client goes away", checkCanceledAttempt)
	t.Run("unkeyed recovery shares the request's budget", checkRetryBudget)
}

func TestAConflictThatRunsOutOfAttemptsAnswersWriteConflict(t *testing.T) {
	t.Parallel()
	var rig *keyedRig
	rig = newKeyedRigWith(t, testServerOptions{wrapWriteAttempts: true}, keyedRigPattern, func(_ int32, w http.ResponseWriter, r *http.Request) {
		rig.server.writeHandlerError(w, r, storetest.SerializationFailure(r.Context(), rig.database.Pool))
	})
	for _, key := range []string{"free", ""} {
		before := rig.runs.Load()
		reply := rig.send(t, "a", nil, "alice", key)
		requireWriteConflict(t, reply, key)
		if runs := rig.runs.Load() - before; runs != 3 || rig.rows(t) != 0 {
			t.Fatalf("ran %d attempts and left %d key rows", runs, rig.rows(t))
		}
	}
	t.Run("previous holder's recovery point and mark", func(t *testing.T) {
		handler, database, _, served := newRegisteredTestServer(t, testServerOptions{testHooks: true})
		issue := createTestIssue(t, handler, "RCV", "Retried status change")
		path := "/api/v1/issues/" + issue + "/status-change"
		body := map[string]any{"status": "in_progress"}
		armTestConflict(t, handler, http.MethodPost, path, pgerrcode.DeadlockDetected, "every", store.BeforeFirstWrite, 1, "")
		for _, mark := range []bool{false, true} {
			key := "past-recovery"
			var point any = statusChangeRecovery{Changed: []statusChangeEntry{{Key: "OTHER-1", Status: "done"}}}
			if mark {
				key, point = "past-commit-mark", nil
			}
			request := jsonRequest(t, http.MethodPost, path, body, map[string]string{"key": issue})
			holdRequestKey(t, database, heldKey{login: "alice", key: key, request: request, pattern: "/api/v1/issues/{key}/status-change", leasedAgo: 3 * time.Minute, recovery: point})
			if mark {
				if _, err := database.Pool.Exec(t.Context(), `update request_keys set committed_at = now() where idempotency_key = $1`, key); err != nil {
					t.Fatal(err)
				}
			}
			reply := keyedRequest(t, handler, http.MethodPost, path, body, "alice", key)
			requireWriteConflict(t, reply, key)
			held, found, err := served.readHeldRequestKey(t.Context(), "alice", key)
			if err != nil || !found {
				t.Fatalf("read the key %s: found=%t, error=%v", key, found, err)
			}
			var released bool
			if err := database.Pool.QueryRow(t.Context(), `
				select leased_at is null from request_keys where login = 'alice' and idempotency_key = $1
			`, key).Scan(&released); err != nil {
				t.Fatal(err)
			}
			changed := decodeBody[statusChangeRefusal](t, reply).Changed
			if held.status != nil || (held.recovery != nil) == mark || held.committed != mark || !released ||
				(mark && len(changed) != 0) || (!mark && (len(changed) != 1 || changed[0].Key != "OTHER-1")) {
				t.Fatalf("%s did not preserve its earlier holder's result: %s", key, reply.Body.String())
			}
		}
	})
}

func TestTheConflictHookFailsTheTransactionItNames(t *testing.T) {
	t.Parallel()
	mux, database, _, served := newRegisteredTestServer(t, testServerOptions{testHooks: true})
	const path = "/writes/named-transaction"
	if _, err := database.Pool.Exec(t.Context(), `create table conflicting_transactions (name text not null)`); err != nil {
		t.Fatal(err)
	}
	testHandler := served.wrapWriteMount(http.MethodPost, path, func(w http.ResponseWriter, r *http.Request) {
		for _, value := range []string{"first", "second"} {
			if err := pgx.BeginFunc(r.Context(), database.Pool, func(tx pgx.Tx) error {
				_, err := tx.Exec(r.Context(), `insert into conflicting_transactions values ($1)`, value)
				return err
			}); err != nil {
				served.writeHandlerError(w, r, err)
				return
			}
		}
		w.WriteHeader(204)
	})
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == path {
			testHandler(w, r)
			return
		}
		mux.ServeHTTP(w, r)
	})
	id := armTestConflict(t, handler, http.MethodPost, path, pgerrcode.DeadlockDetected, "every", store.CommitConflict, 2, "")
	response := dispatchRequest(t, handler, http.MethodPost, path, nil, "alice")
	trace := readTestAttempts(t, handler, http.MethodPost, path)
	if response.Code != 500 || len(trace) != 1 || trace[0].CaseID != id || trace[0].WritingTransactions != 2 || !pgstate.SQLStateOf(trace[0].SQLState).Is(pgerrcode.DeadlockDetected) || trace[0].Place != store.AtCommit {
		t.Fatalf("answer=%d %s, trace=%+v", response.Code, response.Body.String(), trace)
	}
	var rows []string
	if err := database.Pool.QueryRow(t.Context(), `select array_agg(name order by name) from conflicting_transactions`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(rows, []string{"first"}) {
		t.Fatalf("committed rows = %v, want first alone", rows)
	}
	if clear := dispatchRequest(t, handler, http.MethodDelete, "/api/v1/writes/_test/conflicts/"+id, nil, "alice"); clear.Code != 204 {
		t.Fatalf("clear conflict: %d %s", clear.Code, clear.Body.String())
	}
	if reply := dispatchRequest(t, handler, http.MethodPost, path, nil, "alice"); reply.Code != 204 {
		t.Fatalf("disarmed write: %d %s", reply.Code, reply.Body.String())
	}
	if after := readTestAttempts(t, handler, http.MethodPost, path); len(after) != 2 || after[1].CaseID != "" || after[1].RequestID == after[0].RequestID {
		t.Fatalf("attempts before and after disarming: %+v", after)
	}
}

func TestAFailedAttemptsLedgerAndSlotAreReleasedBeforeTheNextJoins(t *testing.T) {
	t.Parallel()
	handler, _, deps, _ := newRegisteredTestServer(t, testServerOptions{
		testHooks: true, documentTestHooks: true, documentSocket: true, settle: time.Hour,
	})
	issue := createInteractionIssue(t, handler, "RM", "Live room retries", "before")
	document := issue.PrimaryArtifactID
	connectBrowserPeer(t, deps.Docs.(*docs.Service), document)
	path := "/api/v1/artifacts/" + document + "/edits"
	id := armTestConflict(t, handler, http.MethodPost, path, pgerrcode.SerializationFailure, 1, store.CommitConflict, 1, "")
	hold := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/_test/recovery-holds", map[string]any{"artifact_id": document, "delay_ms": 50}, "alice")
	if hold.Code != 204 {
		t.Fatalf("hold room recovery: %d %s", hold.Code, hold.Body.String())
	}
	response := keyedRequest(t, handler, http.MethodPost, path, map[string]any{"ops": []map[string]string{{"op": "replace", "find": "before", "with": "once"}}}, "alice", "room-recovery")
	trace := readTestAttempts(t, handler, http.MethodPost, path)
	if response.Code != 200 || len(trace) != 2 || trace[0].CaseID != id || trace[0].Place != store.AtCommit || len(trace[0].Rooms) != 1 {
		t.Fatalf("edit=%d %s, trace=%+v", response.Code, response.Body.String(), trace)
	}
	room := trace[0].Rooms[0]
	if room.ArtifactID != document || room.RecoveredAt == nil || room.RecoveredAt.Sub(room.FailedAt) < 50*time.Millisecond || room.RecoveredAt.After(trace[1].StartedAt) {
		t.Fatalf("attempt 2 began at %v; recovery was %+v", trace[1].StartedAt, room)
	}
	if read := readDocumentPrecondition(t, handler, document); read.Markdown != "once\n" {
		t.Fatalf("final document: %q", read.Markdown)
	}
}

func TestAnotherWritesCommitConflictDoesNotRetryThisWrite(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	handler, _, deps, _ := newRegisteredTestServer(t, testServerOptions{
		testHooks: true, documentTestHooks: true, documentSocket: true, settle: time.Hour, metrics: registry,
	})
	issue := createInteractionIssue(t, handler, "ROOM", "One failed room, two writers", "before")
	document := issue.PrimaryArtifactID
	service := deps.Docs.(*docs.Service)
	connectBrowserPeer(t, service, document)
	firstPath := "/api/v1/artifacts/" + document + "/edits"
	secondPath := "/api/v2/artifacts/" + document + "/edits"
	id := armTestConflict(t, handler, http.MethodPost, firstPath, pgerrcode.SerializationFailure, 1, store.CommitConflict, 1, "")
	evicting := make(chan struct{})
	release, recoverRoom := heldUntilReleased(t)
	if err := service.HoldFailedEviction(document, func() {
		close(evicting)
		<-release
	}); err != nil {
		t.Fatal(err)
	}
	body := `{"ops":[{"op":"replace","find":"before","with":"after"}]}`
	edit := func(path, login string) *http.Request {
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		r.Header.Set("X-Dispatch-User", login)
		r.Header.Set("Content-Type", "application/json")
		return r
	}
	first := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		handler.ServeHTTP(first, edit(firstPath, "alice"))
	}()
	testcleanup.Add(t, func() {
		recoverRoom()
		testwait.Receive(t, "the first writer to return after room recovery", done)
	})
	testwait.Receive(t, "the first writer's conflict to fail the room", evicting)

	second := httptest.NewRecorder()
	handler.ServeHTTP(second, edit(secondPath, "bob"))
	trace := readTestAttempts(t, handler, http.MethodPost, secondPath)
	if code, _ := refusalOf(t, second); second.Code != 503 || code != "DOC_SERVICE_UNAVAILABLE" ||
		len(trace) != 1 || trace[0].Status != 503 || len(trace[0].Refusals) != 0 {
		t.Errorf("second writer: %d %s; attempts %+v", second.Code, second.Body.String(), trace)
	}
	scrape := httptest.NewRecorder()
	registry.Handler().ServeHTTP(scrape, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	const noRetries = "\nenvoy_dispatch_write_attempts_retried_total{route=\"POST /api/v2/artifacts/{id}/edits\"} 0\n"
	if !strings.Contains(scrape.Body.String(), noRetries) {
		t.Errorf("second writer's route did not report zero retries")
	}

	recoverRoom()
	testwait.Receive(t, "the first writer to return after room recovery", done)
	trace = readTestAttempts(t, handler, http.MethodPost, firstPath)
	if first.Code != 200 || len(trace) != 2 || trace[0].CaseID != id || !pgstate.SQLStateOf(trace[0].SQLState).Is(pgerrcode.SerializationFailure) || trace[0].Place != store.AtCommit {
		t.Errorf("first writer: %d %s; attempts %+v", first.Code, first.Body.String(), trace)
	}
}

func TestAnAbandonedWriteAttemptIsLoggedAs499(t *testing.T) {
	// Not parallel: it swaps the default logger (captureLog, logtest.SetDefault).
	for _, key := range []string{"", "closed-client"} {
		t.Run("key="+key, func(t *testing.T) {
			ctx, closeClient := context.WithCancel(t.Context())
			defer closeClient()
			var rig *keyedRig
			rig = newKeyedRigWith(t, testServerOptions{wrapWriteAttempts: true}, keyedRigPattern, func(run int32, w http.ResponseWriter, r *http.Request) {
				if run != 1 {
					w.WriteHeader(http.StatusNoContent)
					return
				}
				store.AttemptFrom(r.Context()).AddWait(func(wait context.Context) error {
					closeClient()
					<-wait.Done()
					return wait.Err()
				})
				rig.server.writeHandlerError(w, r, storetest.SerializationFailure(r.Context(), rig.database.Pool))
			})
			logged := captureLog(t)
			request := httptest.NewRequest(http.MethodPost, "/test/a/writes", nil).WithContext(ctx)
			request.Header.Set("X-Dispatch-User", "alice")
			if key != "" {
				request.Header.Set(contracts.IdempotencyKeyHeader, key)
			}
			response := httptest.NewRecorder()
			accesslog.Handler(keyedRigPattern, rig.handler).ServeHTTP(response, request)
			lines := routeLines(t, logged, http.MethodPost, keyedRigPattern)
			if len(lines) != 1 || !strings.Contains(lines[0], " status=499 ") {
				t.Errorf("access log lines = %q, want one with status=499", lines)
			}
			if runs := rig.runs.Load(); runs != 1 {
				t.Errorf("abandoned write ran %d times, want 1", runs)
			}
			if faults := errorLines(logged); len(faults) != 0 {
				t.Errorf("abandoned write logged ERROR lines %q, want none", faults)
			}
			requireWriteConflict(t, response, key)
			if key != "" && rig.rows(t) != 0 {
				t.Error("abandoned write left its claimed key")
			}
		})
	}
}

func TestOnlyTheWriteConflictThatReachesTheClientLogsAnError(t *testing.T) {
	// Not parallel: it swaps the default logger (logtest.SetDefault).
	const privateText = "attempt-private-document-canary"
	for _, exhaust := range []bool{false, true} {
		t.Run(fmt.Sprintf("exhausted=%t", exhaust), func(t *testing.T) {
			var rig *keyedRig
			rig = newKeyedRigWith(t, testServerOptions{wrapWriteAttempts: true}, keyedRigPattern, func(run int32, w http.ResponseWriter, r *http.Request) {
				if !exhaust && run == 2 {
					w.WriteHeader(http.StatusNoContent)
					return
				}
				err := storetest.SerializationFailure(r.Context(), rig.database.Pool)
				rig.server.writeHandlerError(w, r, fmt.Errorf("write document %s: %w", privateText, err))
			})
			logged := &logtest.Recorder{}
			logtest.SetDefault(t, logged)
			reply := rig.send(t, "a", nil, "alice", "log-conflicts")
			var warnings, faults, namedConflicts int
			for _, record := range logged.Records() {
				if strings.Contains(record.Message, privateText) {
					t.Errorf("a log message holds document text: %q", record.Message)
				}
				var code, sqlstate string
				record.Attrs(func(attribute slog.Attr) bool {
					if strings.Contains(attribute.Value.String(), privateText) {
						t.Errorf("a log attribute holds document text: %s", attribute)
					}
					if attribute.Key == "code" {
						code = attribute.Value.String()
					}
					if attribute.Key == "error" && attribute.Value.Kind() == slog.KindGroup {
						for _, detail := range attribute.Value.Group() {
							if detail.Key == "sqlstate" {
								sqlstate = detail.Value.String()
							}
						}
					}
					return true
				})
				if record.Level == slog.LevelWarn && pgstate.SQLStateOf(sqlstate).Is(pgerrcode.SerializationFailure) {
					warnings++
				}
				if record.Level == slog.LevelError {
					faults++
					if code == "WRITE_CONFLICT" {
						namedConflicts++
					}
				}
			}
			if exhaust {
				requireWriteConflict(t, reply, "log-conflicts")
				if faults != 1 || namedConflicts != 1 {
					t.Errorf("exhausted write logged %d ERROR lines, %d naming WRITE_CONFLICT, want one of each", faults, namedConflicts)
				}
			} else if reply.Code != 204 || faults != 0 {
				t.Errorf("successful write answered %d, logged %d ERROR lines", reply.Code, faults)
			}
			wantWarnings := 1
			if exhaust {
				wantWarnings = 3
			}
			if warnings != wantWarnings {
				t.Errorf("logged %d conflict warnings, want %d", warnings, wantWarnings)
			}
		})
	}
}

func TestAConditionalEditAdmittedByAFailedAttemptIsAdmittedAgain(t *testing.T) {
	t.Parallel()
	handler, database, _, _ := newRegisteredTestServer(t, testServerOptions{testHooks: true, settle: time.Hour})
	issue := createInteractionIssue(t, handler, "COND", "Retried conditional edit", "before")
	document := issue.PrimaryArtifactID
	read := readDocumentPrecondition(t, handler, document)
	path := "/api/v1/artifacts/" + document + "/edits"
	armTestConflict(t, handler, http.MethodPost, path, pgerrcode.SerializationFailure, 1, store.BeforeFirstWrite, 1, "")
	updates, versions, _ := documentMutationCounts(t, database, document)
	reply := keyedRequest(t, handler, http.MethodPost, path, map[string]any{
		"precondition": map[string]string{"document": read.Token}, "ops": []map[string]string{{"op": "replace", "find": "before", "with": "after"}},
	}, "alice", "conditional")
	trace := readTestAttempts(t, handler, http.MethodPost, path)
	if reply.Code != 200 || len(trace) != 2 || !pgstate.SQLStateOf(trace[0].SQLState).Is(pgerrcode.SerializationFailure) || len(trace[0].DurableReasons) != 0 || trace[1].Status != 200 {
		t.Fatalf("conditional edit: %d %s, trace %+v", reply.Code, reply.Body.String(), trace)
	}
	if u, v, _ := documentMutationCounts(t, database, document); u != updates+1 || v != versions+1 {
		t.Fatalf("conditional edit wrote %d updates and %d versions", u-updates, v-versions)
	}
	if after := readDocumentPrecondition(t, handler, document); after.Markdown != "after\n" {
		t.Fatalf("conditional edit stored %q", after.Markdown)
	}
}

func checkCanceledAttempt(t *testing.T) {
	t.Helper()
	var s server
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	runs := 0
	h := testAttempt(&s, func(w http.ResponseWriter, r *http.Request) {
		runs++
		store.AttemptFrom(r.Context()).AddWait(func(ctx context.Context) error {
			cancel()
			return ctx.Err()
		})
		s.writeHandlerError(w, r, serializationFailure(r))
	})
	response := httptest.NewRecorder()
	h(response, httptest.NewRequest(http.MethodPost, "/writes", nil).WithContext(ctx))
	requireWriteConflict(t, response, "")
	if runs != 1 || response.Flushed || !errors.Is(ctx.Err(), context.Canceled) {
		t.Fatalf("canceled attempt ran %d times (want 1), flushed=%t (want false), context error=%v (want canceled)", runs, response.Flushed, ctx.Err())
	}
}

func checkRetryBudget(t *testing.T) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		const budget = 10 * time.Second
		s := server{requestKeyRunLimit: budget}
		start := time.Now()
		runs := 0
		h := testAttempt(&s, func(w http.ResponseWriter, r *http.Request) {
			runs++
			time.Sleep(7 * time.Second)
			store.AttemptFrom(r.Context()).AddWait(func(ctx context.Context) error {
				<-ctx.Done()
				if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
					t.Errorf("room recovery ended with %v, want the deadline", ctx.Err())
				}
				return ctx.Err()
			})
			s.writeHandlerError(w, r, serializationFailure(r))
		})
		w := httptest.NewRecorder()
		h(w, httptest.NewRequest(http.MethodPost, "/writes", nil))
		requireWriteConflict(t, w, "")
		if elapsed := time.Since(start); elapsed != budget || runs != 1 {
			t.Fatalf("waited %v over %d attempts, want %v with no second attempt", elapsed, runs, budget)
		}
	})
}

func requireWriteConflict(t *testing.T, response *httptest.ResponseRecorder, key string) {
	t.Helper()
	code, _ := refusalOf(t, response)
	if response.Code != 503 || code != "WRITE_CONFLICT" || response.Header().Get("Retry-After") != "1" ||
		response.Header().Get("Cache-Control") != "no-store" || response.Header().Get(contracts.IdempotencyKeyHeader) != key {
		t.Fatalf("write conflict for key %q: %d %s, headers %v", key, response.Code, response.Body.String(), response.Header())
	}
}
