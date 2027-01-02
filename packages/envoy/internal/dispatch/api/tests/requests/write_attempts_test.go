//go:build testhooks

package requests_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/commitfaulttest"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testtmp"
	"github.com/sjawhar/envoy/internal/testwait"
)

func meetConflict(t *testing.T, r *http.Request, pool *store.Pool) error {
	t.Helper()
	const read = "select 7304"
	if err := store.AttemptFrom(r.Context()).ArmConflict(store.ConflictFault{SQLState: "40001", Place: store.BeforeStatement, Statement: read}); err != nil {
		t.Fatal(err)
	}
	_, err := pool.Exec(r.Context(), read)
	var conflict *pgconn.PgError
	if !errors.As(err, &conflict) || conflict.Code != "40001" {
		t.Fatalf("Postgres answered %v, want its serialization failure", err)
	}
	return err
}

func TestAConflictingWriteRunsAgainAndOnlyItsLastAnswerIsKept(t *testing.T) {
	t.Parallel()
	var rig *testserver.KeyedRig
	var deadlines []time.Time
	rig = testserver.NewWritingRig(t, func(run int32, w http.ResponseWriter, r *http.Request, write testserver.RigWrite) {
		if claim := r.Context().Value(core.RequestKeyClaimKeyForTest{}).(core.RequestKeyClaimForTest); core.RequestKeyClaimAttemptForTest(&claim) != 1 {
			t.Errorf("run %d holds take-over %d of the key, want the request's one claim", run, core.RequestKeyClaimAttemptForTest(&claim))
		}
		deadline, _ := r.Context().Deadline()
		deadlines = append(deadlines, deadline)
		core.SuccessorValue(r, "id", fmt.Sprint(run))
		w.Header().Set("Location", fmt.Sprintf("/item/%d", run))
		if run == 1 {
			w.Header().Set("X-First-Attempt", "lost")
			core.DropKeyedAnswer(r.Context())
			if err := store.AttemptFrom(r.Context()).ArmConflict(store.ConflictFault{SQLState: "40P01", Place: store.CommitConflict}); err != nil {
				t.Fatal(err)
			}
		}
		if err := write(r.Context(), nil); err != nil {
			api.ServerWriteHandlerErrorForTest(rig.Server, w, r, err)
			return
		}
		testserver.AnswerRun(run, w, r)
	})
	rig.Handler = requestkit.LinkSuccessorForTest(core.ApiRouteForTest{Successor: core.SuccessorIsForTest(http.MethodGet, "/items/{id}")}, rig.Handler.ServeHTTP)
	for i := range 2 {
		response := rig.Send(t, "a", nil, "alice", "runs-again")
		if response.Code != http.StatusCreated || !strings.Contains(response.Body.String(), `"run":2`) || response.Header().Get("Location") != "/item/2" ||
			response.Header().Get("X-First-Attempt") != "" || !strings.Contains(response.Header().Get("Link"), "/items/2") || apitest.Replayed(response) != (i == 1) {
			t.Fatalf("answer %d: %d %s %v, want the second attempt's alone", i+1, response.Code, response.Body.String(), response.Header())
		}
	}
	if stored := rig.Writes(t); !slices.Equal(stored, []int32{2}) || !apitest.CommittedAt(t, rig.Database, "runs-again") || rig.Runs.Load() != 2 {
		t.Fatalf("%d runs stored %v, want the second attempt's one write and the key marked", rig.Runs.Load(), stored)
	}
	if len(deadlines) != 2 || !deadlines[0].Equal(deadlines[1]) {
		t.Fatalf("the attempts end at %v, want one limit for the request", deadlines)
	}
}

func TestAWriteRunsAgainOnlyWhileItMadeNothingDurable(t *testing.T) {
	t.Parallel()
	for _, work := range []struct {
		name  string
		do    func(t *testing.T, rig *testserver.KeyedRig, r *http.Request, write testserver.RigWrite) error
		again bool
	}{
		{"nothing", func(*testing.T, *testserver.KeyedRig, *http.Request, testserver.RigWrite) error { return nil }, true},
		{"a write beside the request", func(_ *testing.T, _ *testserver.KeyedRig, r *http.Request, write testserver.RigWrite) error {
			return write(store.AsideFromRequest(r.Context()), nil)
		}, true},
		{"the record of a person who is new", func(_ *testing.T, rig *testserver.KeyedRig, r *http.Request, _ testserver.RigWrite) error {
			return peoplestore.NewPgPeopleStore(rig.Database.Pool, apitest.TestSigningKey, nil).Record(r.Context(), "new@example.com")
		}, true},
		{"the record of a person's request", func(t *testing.T, rig *testserver.KeyedRig, r *http.Request, _ testserver.RigWrite) error {
			apitest.SeedExec(t, rig.Database, "a person whose last request is old", `insert into people (email, last_request_at) values ('old@example.com', now() - interval '2 hours')`)
			return peoplestore.NewPgPeopleStore(rig.Database.Pool, apitest.TestSigningKey, nil).RecordRequest(r.Context(), "old@example.com")
		}, true},
		{"a write that committed", func(_ *testing.T, _ *testserver.KeyedRig, r *http.Request, write testserver.RigWrite) error {
			return write(r.Context(), nil)
		}, false},
		{"work that outlives the request", func(_ *testing.T, rig *testserver.KeyedRig, r *http.Request, _ testserver.RigWrite) error {
			api.ServerGoDetachedForTest(rig.Server, r.Context(), func() {})
			return nil
		}, false},
		{"a read that still runs", func(t *testing.T, rig *testserver.KeyedRig, r *http.Request, _ testserver.RigWrite) error {
			api.ServerGoReadWorkerForTest(rig.Server, r.Context(), func() { <-t.Context().Done() })
			return nil
		}, false},
		{"a write whose commit had no answer", func(t *testing.T, rig *testserver.KeyedRig, r *http.Request, _ testserver.RigWrite) error {
			fault := commitfaulttest.New()
			fault.Arm(commitfaulttest.LostAnswer, "")
			tx, err := storetest.Reopened(t, rig.Database, func(config *pgxpool.Config) {
				config.ConnConfig.DialFunc = fault.Wrap(config.ConnConfig.DialFunc)
			}).Pool.Begin(r.Context())
			if err != nil {
				return err
			}
			if _, err := tx.Exec(r.Context(), `insert into keyed_rig_writes (run) values (1)`); err != nil {
				return err
			}
			if err := tx.Commit(r.Context()); !store.CommitHadNoAnswer(err) {
				return fmt.Errorf("the commit answered %v, want no answer", err)
			}
			return nil
		}, false},
	} {
		for _, key := range []string{"", "durable"} {
			t.Run(work.name+" key="+key, func(t *testing.T) {
				t.Parallel()
				var rig *testserver.KeyedRig
				rig = testserver.NewWritingRig(t, func(run int32, w http.ResponseWriter, r *http.Request, write testserver.RigWrite) {
					if run > 1 {
						w.WriteHeader(http.StatusNoContent)
						return
					}
					if err := work.do(t, rig, r, write); err != nil {
						t.Error(err)
					}
					api.ServerWriteHandlerErrorForTest(rig.Server, w, r, meetConflict(t, r, rig.Database.Pool))
				})
				response := rig.Send(t, "a", nil, "alice", key)
				status, runs := http.StatusInternalServerError, int32(1)
				if work.again {
					status, runs = http.StatusNoContent, 2
				}
				if response.Code != status || rig.Runs.Load() != runs {
					t.Fatalf("a write that conflicted after %s ran %d times and answered %d %s, want %d and %d",
						work.name, rig.Runs.Load(), response.Code, response.Body.String(), runs, status)
				}
			})
		}
	}
}

func TestOnlyAConflictOfItsOwnRunsAWriteAgain(t *testing.T) {
	t.Parallel()
	for _, answer := range []struct {
		name  string
		err   func(conflict error) error
		again bool
	}{
		{"its conflict, wrapped", func(conflict error) error { return fmt.Errorf("store the row: %w", conflict) }, true},
		{"the same code from elsewhere", func(error) error { return &pgconn.PgError{Code: "40001"} }, false},
		{"another failure", func(error) error { return errors.New("the disk is full") }, false},
		{"a refusal that names its conflict", func(conflict error) error {
			return fmt.Errorf("%w: %w", core.ErrorfForTest(apicode.NotFound, "the row is gone"), conflict)
		}, false},
	} {
		t.Run(answer.name, func(t *testing.T) {
			t.Parallel()
			var rig *testserver.KeyedRig
			rig = testserver.NewKeyedRig(t, func(run int32, w http.ResponseWriter, r *http.Request) {
				if run > 1 {
					w.WriteHeader(http.StatusNoContent)
					return
				}
				api.ServerWriteHandlerErrorForTest(rig.Server, w, r, answer.err(meetConflict(t, r, rig.Database.Pool)))
			})
			rig.Send(t, "a", nil, "alice", "")
			if again := rig.Runs.Load() == 2; again != answer.again {
				t.Errorf("a write that answered %s ran again = %v, want %v", answer.name, again, answer.again)
			}
		})
	}
	t.Run("an optional read's conflict that the claim goes on without", func(t *testing.T) {
		t.Parallel()
		handler, _, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{TestHooks: true})
		path := "/api/v1/issues/" + testserver.ClaimIssueKey(t, handler, "todo") + "/claim"
		apitest.ArmConflict(t, handler, http.MethodPost, path, 1, store.BeforeStatement, core.LegionManagedStatusSQLForTest)
		response := apitest.DispatchRequest(t, handler, http.MethodPost, path, map[string]any{}, "alice")
		attempts := testserver.AttemptsOf(t, handler, http.MethodPost, path)
		if response.Code != http.StatusOK || len(attempts) != 1 || len(attempts[0].Refusals) != 1 {
			t.Fatalf("the claim answered %d %s after %+v, want 200 from the attempt that met the conflict", response.Code, response.Body.String(), attempts)
		}
	})
}

func TestTheRecordOfASessionsUseIsNoAttemptOfItsWrite(t *testing.T) {
	t.Parallel()
	for i, record := range []struct {
		name          string
		ends, limited bool
		status        int
		attempts      int
		comments      int64
	}{
		{"that a deadlock ended", true, false, http.StatusCreated, 1, 1},
		{"that a deadlock ended twice where a person is a limited member", true, true, http.StatusInternalServerError, 1, 0},
		{"that committed before the write met another", false, false, http.StatusCreated, 2, 1},
	} {
		t.Run(record.name, func(t *testing.T) {
			t.Parallel()
			handler, database, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{TestHooks: true})
			path := "/api/v1/issues/" + testserver.CreateTestIssue(t, handler, "TEST", "An issue that a session writes on") + "/comments"
			token := apitest.MintPersonalToken(t, handler, "alice", "agent", nil).Token
			if record.limited {
				apitest.SeedExec(t, database, "make a person a limited member", `insert into people (email, member_kind) values ('limited@example.com', 'restricted')`)
			}
			if record.ends {
				apitest.SeedExec(t, database, "end each record of a session's use in a deadlock", `
					create function end_session_use() returns trigger language plpgsql as $$
					begin raise exception 'planted deadlock' using errcode = '40P01'; end $$;
					create trigger end_session_use before insert or update on agent_sessions for each row execute function end_session_use()`)
			} else {
				apitest.ArmConflict(t, handler, http.MethodPost, path, 1, store.BeforeFirstWrite, "")
			}
			session := fmt.Sprintf("ses_records_its_use_%d", i)
			response := apitest.AgentRequest(t, handler, http.MethodPost, path, map[string]any{"body": "A note.", "actor": apitest.NamedSession(session)}, token)
			attempts := testserver.AttemptsOf(t, handler, http.MethodPost, path)
			comments := apitest.CountRows(t, database, `select count(*) from comments where author ->> 'id' = $1`, session)
			if response.Code != record.status || len(attempts) != record.attempts || comments != record.comments {
				t.Fatalf("after a record %s the write answered %d %s in %d attempts and stored %d comments, want %d, %d and %d",
					record.name, response.Code, response.Body.String(), len(attempts), comments, record.status, record.attempts, record.comments)
			}
			recorded := apitest.CountRows(t, database, `select count(*) from agent_sessions where id = $1`, session)
			if recorded == 1 == record.ends {
				t.Errorf("the session has %d records of its use", recorded)
			}
			if refusals := attempts[0].Refusals; record.ends && len(refusals) != 0 {
				t.Errorf("the attempt holds %+v, want nothing of the record beside it", refusals)
			}
		})
	}
}

func TestAWriteThatConflictsAtEachAttemptAnswersWriteConflict(t *testing.T) {
	logged := apitest.CaptureLog(t)
	var rig *testserver.KeyedRig
	rig = testserver.NewKeyedRig(t, func(_ int32, w http.ResponseWriter, r *http.Request) {
		api.ServerWriteHandlerErrorForTest(rig.Server, w, r, meetConflict(t, r, rig.Database.Pool))
	})
	for _, key := range []string{"exhausted", ""} {
		before, faults := rig.Runs.Load(), len(apitest.ErrorLines(logged))
		testserver.RequireWriteConflict(t, rig.Send(t, "a", nil, "alice", key), key)
		if runs := rig.Runs.Load() - before; runs != 3 || rig.Rows(t) != 0 {
			t.Errorf("under key %q the write ran %d times and left %d keys, want 3 and none", key, runs, rig.Rows(t))
		}
		if lines := apitest.ErrorLines(logged)[faults:]; len(lines) != 1 || !strings.Contains(lines[0], "code=WRITE_CONFLICT") {
			t.Errorf("under key %q the write logged the errors %q, want the one that its caller got", key, lines)
		}
	}
}

func TestAWriteConflictAnswersInTheFormOfItsVersion(t *testing.T) {
	t.Parallel()
	handler, _, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{TestHooks: true})
	for _, version := range []struct {
		name, media string
		problem     bool
	}{{"v1", "application/json", false}, {"v2", apirefusal.ProblemContentType, true}} {
		for i, key := range []string{"", "in-its-form"} {
			t.Run(version.name+" key="+key, func(t *testing.T) {
				project := fmt.Sprintf("FORM%s%d", strings.ToUpper(version.name), i)
				path := "/api/" + version.name + "/issues/" + testserver.CreateTestIssue(t, handler, project, "An issue that no attempt changes")
				apitest.ArmConflict(t, handler, http.MethodPatch, path, "every", store.BeforeFirstWrite, "")
				response := apitest.KeyedRequest(t, handler, http.MethodPatch, path, map[string]any{"title": "Changed"}, "alice", key)
				testserver.RequireWriteConflict(t, response, key)
				if media := response.Header().Get("Content-Type"); media != version.media {
					t.Errorf("the refusal is %s, want %s", media, version.media)
				}
				answered := apitest.DecodeBody[dispatchwire.Problem](t, response)
				want := dispatchwire.Problem{Code: apicode.WriteConflict.Name(), Error: answered.Error}
				if version.problem {
					want.Type, want.Title = dispatchwire.ProblemType(want.Code), http.StatusText(http.StatusServiceUnavailable)
					want.Status, want.Detail = http.StatusServiceUnavailable, answered.Error
				}
				if !reflect.DeepEqual(answered, want) || answered.Error == "" {
					t.Errorf("the refusal holds %+v, want %+v", answered, want)
				}
			})
		}
	}
}

func TestASettingsWriteThatMeetsAnotherWriteAnswersAProblem(t *testing.T) {
	t.Parallel()
	handler, _, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{TestHooks: true})
	apitest.CreateTestProject(t, handler, "SETS")
	const daemon = "/api/v2/projects/SETS/legion/daemon"
	for _, write := range []struct {
		method, path string
		body         any
		stored       int
	}{
		{http.MethodPut, daemon, map[string]any{"state_url": "http://legion-settings.invalid:13370"}, http.StatusOK},
		{http.MethodDelete, daemon, nil, http.StatusNoContent},
	} {
		if stored := apitest.DispatchRequest(t, handler, write.method, write.path, write.body, "alice"); stored.Code != write.stored {
			t.Fatalf("%s %s, with no other write: %d %s, want %d", write.method, write.path, stored.Code, stored.Body.String(), write.stored)
		}
		apitest.ArmConflict(t, handler, write.method, write.path, "every", store.BeforeFirstWrite, "")
		response := apitest.DispatchRequest(t, handler, write.method, write.path, write.body, "alice")
		testserver.RequireWriteConflict(t, response, "")
		problem := apitest.DecodeBody[dispatchwire.Problem](t, response)
		if media := response.Header().Get("Content-Type"); media != apirefusal.ProblemContentType || problem.Type != dispatchwire.ProblemType(problem.Code) || problem.Status != response.Code {
			t.Errorf("%s %s answered %+v as %s, want a problem", write.method, write.path, problem, media)
		}
	}
}

func TestAWriteConflictLeavesWhatAnEarlierHolderOfTheKeyCommitted(t *testing.T) {
	t.Parallel()
	handler, database, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{TestHooks: true})
	issue := testserver.CreateTestIssue(t, handler, "RCV", "A status change that another request began")
	path := "/api/v1/issues/" + issue + "/status-change"
	body := map[string]any{"status": "in_progress"}
	apitest.ArmConflict(t, handler, http.MethodPost, path, "every", store.BeforeFirstWrite, "")
	testserver.HoldRequestKey(t, database, apitest.HeldKey{
		Login: "alice", Key: "began-before", Request: apitest.JsonRequest(t, http.MethodPost, path, body, map[string]string{"key": issue}),
		Pattern: "/api/v1/issues/{key}/status-change", LeasedAgo: 3 * time.Minute,
		Recovery: core.StatusChangeRecoveryForTest{Changed: []core.StatusChangeEntryForTest{{Key: "OTHER-1", Status: "done"}}},
	})
	response := apitest.KeyedRequest(t, handler, http.MethodPost, path, body, "alice", "began-before")
	testserver.RequireWriteConflict(t, response, "began-before")
	if changed := apitest.DecodeBody[core.StatusChangeRefusalForTest](t, response).Changed; len(changed) != 1 || changed[0].Key != "OTHER-1" {
		t.Errorf("the refusal names the changes %+v, want OTHER-1, which the key's recovery point holds", changed)
	}
	if kept := apitest.CountRows(t, database, `select count(*) from request_keys
		where idempotency_key = 'began-before' and recovery is not null and status is null and leased_at is null`); kept != 1 {
		t.Errorf("the key no longer holds its recovery point, free for a repeat")
	}
}

func TestAWriteConflictNamesNothingOfALaterHolderOfTheKey(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{TestHooks: true})
	issue := testserver.CreateTestIssue(t, handler, "LTR", "A status change whose key a repeat took over")
	path := "/api/v1/issues/" + issue + "/status-change"
	apitest.ArmConflict(t, handler, http.MethodPost, path, "every", store.BeforeFirstWrite, "")
	waits := 0
	api.SetServerWriteAttemptWaitForTest(served, func() time.Duration {
		if waits++; waits == core.MaxWriteAttempts-1 {
			if _, err := database.Pool.Exec(t.Context(), `update request_keys set attempt = attempt + 1, recovery = $2 where idempotency_key = $1`,
				"taken-over", core.StatusChangeRecoveryForTest{Changed: []core.StatusChangeEntryForTest{{Key: "LATER-1", Status: "done"}}}); err != nil {
				t.Error(err)
			}
		}
		return 0
	})
	response := apitest.KeyedRequest(t, handler, http.MethodPost, path, map[string]any{"status": "in_progress"}, "alice", "taken-over")
	testserver.RequireWriteConflict(t, response, "taken-over")
	if changed := apitest.DecodeBody[core.StatusChangeRefusalForTest](t, response).Changed; waits != core.MaxWriteAttempts-1 || len(changed) != 0 {
		t.Errorf("after %d waits the refusal names the changes %+v, want none of the later holder's", waits, changed)
	}
}

func TestEachAttemptReadsTheRequestAsItArrived(t *testing.T) {
	spools := testtmp.Dir(t, "attempt-spools")
	t.Setenv("TMPDIR", spools)
	var rig *testserver.KeyedRig
	var read func(run int32, r *http.Request)
	rig = testserver.NewKeyedRigAt(t, "/api/v1/issues/{key}/artifacts", func(run int32, w http.ResponseWriter, r *http.Request) {
		read(run, r)
		if run%2 == 1 {
			api.ServerWriteHandlerErrorForTest(rig.Server, w, r, meetConflict(t, r, rig.Database.Pool))
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	small, large := []byte(`{"body":"as it arrived"}`), bytes.Repeat([]byte("0123456789abcdef"), requestkit.KeyedBodyInMemoryForTest/16+1)
	for _, body := range []struct {
		name      string
		sent      []byte
		firstRead int64
	}{
		{"read whole", small, int64(len(small))},
		{"read in part", small, 5},
		{"past the memory's bound", large, int64(len(large))},
		{"past the memory's bound, read in part", large, requestkit.KeyedBodyInMemoryForTest + 7},
	} {
		for _, key := range []string{"", "as-it-arrived"} {
			t.Run(body.name+" key="+key, func(t *testing.T) {
				read = func(run int32, r *http.Request) {
					limit := int64(len(body.sent)) + 1
					if run%2 == 1 {
						limit = body.firstRead
					}
					got, err := io.ReadAll(io.LimitReader(r.Body, limit))
					if want := body.sent[:min(limit, int64(len(body.sent)))]; err != nil || !bytes.Equal(got, want) {
						t.Errorf("run %d read %d bytes (%v), want the first %d that arrived", run, len(got), err, len(want))
					}
				}
				request := httptest.NewRequest(http.MethodPost, "/api/v1/issues/TEST-1/artifacts", bytes.NewReader(body.sent))
				request.Header.Set("X-Dispatch-User", "alice")
				if key != "" {
					request.Header.Set(contracts.IdempotencyKeyHeader, fmt.Sprintf("%s-%d", key, len(body.sent)+int(body.firstRead)))
				}
				response := httptest.NewRecorder()
				before := rig.Runs.Load()
				rig.Handler.ServeHTTP(response, request)
				if response.Code != http.StatusNoContent || rig.Runs.Load()-before != 2 {
					t.Fatalf("%d runs answered %d %s, want 2 and 204", rig.Runs.Load()-before, response.Code, response.Body.String())
				}
				if left, err := os.ReadDir(spools); err != nil || len(left) != 0 {
					t.Errorf("the request left the files %v (%v)", left, err)
				}
			})
		}
	}
	t.Run("decoded input that the first attempt changed", func(t *testing.T) {
		decoder := usecases.MustV2DecoderForTest(*core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodPost, Pattern: "/decoded",
			Body: core.RequestBodyForTest{Kind: core.BodyJSONForTest, Type: core.CommentInputForTest{}}, BodyLimit: core.JsonBodyLimitForTest}}))
		runs := 0
		handler := api.ServerReadV2QueryForTest(rig.Server, decoder, api.ServerReadV2BodyForTest(rig.Server, decoder, api.ServerWriteAttemptsForTest(rig.Server, http.MethodPost, "/decoded", api.SendAgain, decoder,
			func(w http.ResponseWriter, r *http.Request) {
				runs++
				input := core.V2BodyForTest[core.CommentInputForTest](r)
				if input.Suggestion == nil || input.Suggestion.ReplaceWith != "sent" {
					t.Errorf("run %d decoded the suggestion %+v, want the one that was sent", runs, input.Suggestion)
					return
				}
				input.Suggestion.ReplaceWith = "changed by run 1"
				if runs == 1 {
					api.ServerWriteHandlerErrorForTest(rig.Server, w, r, meetConflict(t, r, rig.Database.Pool))
				}
			})))
		request := httptest.NewRequest(http.MethodPost, "/decoded", strings.NewReader(`{"body":"b","suggestion":{"replace_with":"sent"}}`))
		request.Header.Set("Content-Type", "application/json")
		handler(httptest.NewRecorder(), request)
		if runs != 2 {
			t.Errorf("the write ran %d times, want 2", runs)
		}
	})
}

func TestAWriteWhoseBodyWasNotKeptLogsWhyItDoesNotRunAgain(t *testing.T) {
	logged := apitest.CaptureLog(t)
	var rig *testserver.KeyedRig
	rig = testserver.NewKeyedRigAt(t, "/api/v1/issues/{key}/artifacts", func(_ int32, w http.ResponseWriter, r *http.Request) {
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			t.Errorf("read the body that could not be kept: %v", err)
		}
		api.ServerWriteHandlerErrorForTest(rig.Server, w, r, meetConflict(t, r, rig.Database.Pool))
	})
	t.Setenv("TMPDIR", filepath.Join(testtmp.Dir(t, "attempt-spools"), "missing"))
	request := httptest.NewRequest(http.MethodPost, "/api/v1/issues/TEST-1/artifacts", bytes.NewReader(make([]byte, requestkit.KeyedBodyInMemoryForTest+1)))
	request.Header.Set("X-Dispatch-User", "alice")
	response := httptest.NewRecorder()
	rig.Handler.ServeHTTP(response, request)
	testserver.RequireWriteConflict(t, response, "")
	lines := apitest.ErrorLines(logged)
	if runs := rig.Runs.Load(); runs != 1 || !slices.ContainsFunc(lines, func(line string) bool {
		return strings.Contains(line, "its body was not kept") && strings.Contains(line, "no such file or directory")
	}) {
		t.Errorf("the write ran %d times and logged %q, want one run and why its body was not kept", runs, lines)
	}
}

func TestAnUploadThatConflictsIsStoredOnceWithTheBytesThatWereSent(t *testing.T) {
	t.Parallel()
	handler, database, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{TestHooks: true})
	content := bytes.Repeat([]byte{0, 1, 3, 7}, requestkit.KeyedBodyInMemoryForTest/4+1)
	project := 'A'
	for _, version := range []string{"/api/v1", "/api/v2"} {
		for _, key := range []string{"", "upload"} {
			t.Run(version+" key="+key, func(t *testing.T) {
				issue := testserver.CreateTestIssue(t, handler, "UP"+string(project), "Holds an upload")
				project++
				path := version + "/issues/" + issue + "/artifacts"
				apitest.ArmConflict(t, handler, http.MethodPost, path, 1, store.BeforeFirstWrite, "")
				form, contentType, err := apitest.MultipartUpload(map[string]string{"name": "sent.bin"}, "sent.bin", "application/octet-stream", content)
				if err != nil {
					t.Fatal(err)
				}
				request := httptest.NewRequest(http.MethodPost, path, form)
				request.Header.Set("X-Dispatch-User", "alice")
				request.Header.Set("Content-Type", contentType)
				if key != "" {
					request.Header.Set(contracts.IdempotencyKeyHeader, key+strings.ReplaceAll(version, "/", "-"))
				}
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, request)
				if attempts := testserver.AttemptsOf(t, handler, http.MethodPost, path); response.Code != http.StatusCreated || len(attempts) != 2 {
					t.Fatalf("the upload answered %d %s after %+v, want 201 from its second attempt", response.Code, response.Body.String(), attempts)
				}
				if stored := apitest.CountRows(t, database, `select count(*) from artifact_versions v join artifacts a on a.id = v.artifact_id
					where a.issue_key = $1 and a.name = 'sent.bin' and v.content = $2`, issue, content); stored != 1 {
					t.Fatalf("%d versions hold the bytes that were sent, want one", stored)
				}
			})
		}
	}
}

func TestAnAnswerThatReachedItsCallerStands(t *testing.T) {
	t.Parallel()
	var rig *testserver.KeyedRig
	sent := strings.Repeat("x", core.KeyedAnswerKeptForTest+1)
	rig = testserver.NewKeyedRig(t, func(_ int32, w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, sent)
		api.ServerWriteHandlerErrorForTest(rig.Server, w, r, meetConflict(t, r, rig.Database.Pool))
	})
	for _, key := range []string{"", "sent"} {
		before := rig.Runs.Load()
		response := rig.Send(t, "a", nil, "alice", key)
		if runs := rig.Runs.Load() - before; runs != 1 || response.Code != http.StatusInternalServerError || !strings.HasPrefix(response.Body.String(), sent) {
			t.Errorf("under key %q the write ran %d times and answered %d with %d bytes, want its first answer", key, runs, response.Code, response.Body.Len())
		}
	}
}

func TestAWriteKeepsTheHeadersSetBeforeItsHandler(t *testing.T) {
	t.Parallel()
	rig := testserver.NewKeyedRig(t, func(_ int32, w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	for _, key := range []string{"", "headers"} {
		request := httptest.NewRequest(http.MethodPost, "/test/a/writes", nil)
		request.Header.Set("X-Dispatch-User", "alice")
		if key != "" {
			request.Header.Set(contracts.IdempotencyKeyHeader, key)
		}
		response := httptest.NewRecorder()
		response.Header().Set(core.TokenExpiresHeaderForTest, "never")
		rig.Handler.ServeHTTP(response, request)
		if got := response.Result().Header.Get(core.TokenExpiresHeaderForTest); response.Code != http.StatusNoContent || got != "never" {
			t.Errorf("under key %q the write answered %d with %s %q, want 204 and the value set before its handler ran", key, response.Code, core.TokenExpiresHeaderForTest, got)
		}
	}
}

func TestAWriteWhoseCallerLeftDoesNotRunAgain(t *testing.T) {
	logged := apitest.CaptureLog(t)
	for _, key := range []string{"", "left"} {
		t.Run("key="+key, func(t *testing.T) {
			ctx, leave := context.WithCancel(t.Context())
			defer leave()
			var rig *testserver.KeyedRig
			rig = testserver.NewKeyedRig(t, func(_ int32, w http.ResponseWriter, r *http.Request) {
				store.AttemptFrom(r.Context()).AwaitRoom(store.RoomRecovery{ArtifactID: "held"}, func(wait context.Context) (time.Time, error) {
					leave()
					<-wait.Done()
					return time.Time{}, wait.Err()
				})
				api.ServerWriteHandlerErrorForTest(rig.Server, w, r, meetConflict(t, r, rig.Database.Pool))
			})
			faults, lines := len(apitest.ErrorLines(logged)), len(apitest.RouteLines(t, logged, http.MethodPost, apitest.KeyedRigPattern))
			request := httptest.NewRequest(http.MethodPost, "/test/a/writes", nil).WithContext(ctx)
			request.Header.Set("X-Dispatch-User", "alice")
			if key != "" {
				request.Header.Set(contracts.IdempotencyKeyHeader, key)
			}
			response := httptest.NewRecorder()
			accesslog.HandlerOn(apitest.KeyedRigPattern, rig.Handler, nil, nil, nil).ServeHTTP(response, request)
			testserver.RequireWriteConflict(t, response, key)
			if rig.Runs.Load() != 1 || rig.Rows(t) != 0 {
				t.Errorf("the write ran %d times and left %d keys, want 1 and none", rig.Runs.Load(), rig.Rows(t))
			}
			if left := apitest.RouteLines(t, logged, http.MethodPost, apitest.KeyedRigPattern)[lines:]; len(left) != 1 || !strings.Contains(left[0], `"status":499,`) {
				t.Errorf("the access log says %q, want one line with status 499", left)
			}
			if errs := apitest.ErrorLines(logged)[faults:]; len(errs) != 0 {
				t.Errorf("a write whose caller left logged the errors %q", errs)
			}
		})
	}
}

func TestTheLineOfAWriteThatRanAgainNamesNoRefusalOfItsFirstRun(t *testing.T) {
	logged := apitest.CaptureLog(t)
	for _, key := range []string{"", "ran-again"} {
		t.Run("key="+key, func(t *testing.T) {
			var rig *testserver.KeyedRig
			rig = testserver.NewKeyedRig(t, func(run int32, w http.ResponseWriter, r *http.Request) {
				if run == 1 {
					api.ServerWriteHandlerErrorForTest(rig.Server, w, r, meetConflict(t, r, rig.Database.Pool))
					return
				}
				testserver.AnswerRun(run, w, r)
			})
			earlier := len(apitest.RouteLines(t, logged, http.MethodPost, apitest.KeyedRigPattern))
			served := accesslog.HandlerOn(apitest.KeyedRigPattern, rig.Handler, nil, nil, nil)
			response := apitest.KeyedRequest(t, served, http.MethodPost, "/test/a/writes", nil, "alice", key)
			lines := apitest.RouteLines(t, logged, http.MethodPost, apitest.KeyedRigPattern)[earlier:]
			if response.Code != http.StatusCreated || rig.Runs.Load() != 2 || !apitest.OneLineReads(lines, http.StatusCreated) {
				t.Fatalf("the write ran %d times, answered %d and logged %q, want 2 runs and one line with 201", rig.Runs.Load(), response.Code, lines)
			}
			if code := accesslogtest.Field(lines[0], "code"); code != "" {
				t.Errorf("the line of a write that succeeded names the refusal %s", code)
			}
		})
	}
}

type refusalWitness struct {
	*httptest.ResponseRecorder
	name       string
	code       apicode.Code
	callStatus int
}

func (w *refusalWitness) HoldRefusal(name string) { w.name = name }

func (w *refusalWitness) RecordRefusalCode(code apicode.Code, callStatus int) {
	w.code, w.callStatus = code, callStatus
}

type toldAnswer struct {
	Status     int
	Header     http.Header
	Body       string
	Name       string
	Code       apicode.Code
	CallStatus int
}

func answerTold(answer func(http.ResponseWriter)) toldAnswer {
	w := &refusalWitness{ResponseRecorder: httptest.NewRecorder()}
	answer(w)
	return toldAnswer{Status: w.Code, Header: w.Header(), Body: w.Body.String(), Name: w.name, Code: w.code, CallStatus: w.callStatus}
}

func TestAHeldAnswerHandsOnAllThatItsRefusalTells(t *testing.T) {
	t.Parallel()
	request := httptest.NewRequest(http.MethodPut, "/api/v2/things/a", nil)
	refuse := func(message string) func(http.ResponseWriter) {
		return func(w http.ResponseWriter) {
			w.Header().Set("Retry-After", "1")
			apirefusal.WriteBody(w, request, apirefusal.V2Problem, apicode.AnswerNotKept, http.StatusConflict, func(name string) any {
				return apirefusal.ErrorBody{Code: name, Error: message}
			})
		}
	}
	short, long := refuse("refused"), refuse(strings.Repeat("a", core.KeyedAnswerKeptForTest))
	stored := func(w http.ResponseWriter) {
		routing.WriteJSON(w, http.StatusCreated, map[string]string{"stored": "a"})
	}
	told := reflect.TypeFor[toldAnswer]()
	for i := range told.NumField() {
		if reflect.ValueOf(answerTold(short)).Field(i).IsZero() {
			t.Errorf("a refusal tells a plain writer no %s, so no case here compares it", told.Field(i).Name)
		}
	}
	for _, unkeyed := range []bool{false, true} {
		for _, held := range []struct {
			name            string
			earlier, answer func(http.ResponseWriter)
		}{
			{"a refusal", nil, short},
			{"a refusal longer than a key keeps", nil, long},
			{"a stored write after a refused run", short, stored},
		} {
			t.Run(fmt.Sprintf("%s, unkeyed=%t", held.name, unkeyed), func(t *testing.T) {
				t.Parallel()
				got := reflect.ValueOf(answerTold(func(w http.ResponseWriter) {
					answer := core.NewKeyedAnswerForTest(core.KeyedAnswerFieldsForTest{W: w, Request: request, Unkeyed: unkeyed})
					if held.earlier != nil {
						held.earlier(answer)
						answer.Reset()
					}
					held.answer(answer)
					answer.Deliver()
				}))
				want := reflect.ValueOf(answerTold(held.answer))
				for i := range told.NumField() {
					if got, want := got.Field(i).Interface(), want.Field(i).Interface(); !reflect.DeepEqual(got, want) {
						t.Errorf("behind a held answer the writer is told the %s %.200s, want %.200s", told.Field(i).Name, fmt.Sprint(got), fmt.Sprint(want))
					}
				}
			})
		}
	}
}

func TestAWriteWhoseRoomDoesNotComeBackInTimeDoesNotRunAgain(t *testing.T) {
	t.Parallel()
	for _, key := range []string{"", "no-room"} {
		t.Run("key="+key, func(t *testing.T) {
			t.Parallel()
			fake := clocktest.New(apitest.FakeClockEpoch)
			waiting := make(chan struct{})
			var rig *testserver.KeyedRig
			rig = testserver.NewKeyedRigWith(t, testserver.TestServerOptions{Clock: fake}, apitest.KeyedRigPattern, func(_ int32, w http.ResponseWriter, r *http.Request) {
				store.AttemptFrom(r.Context()).AwaitRoom(store.RoomRecovery{ArtifactID: "gone"}, func(wait context.Context) (time.Time, error) {
					close(waiting)
					<-wait.Done()
					return time.Time{}, wait.Err()
				})
				api.ServerWriteHandlerErrorForTest(rig.Server, w, r, meetConflict(t, r, rig.Database.Pool))
			})
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() { answered <- rig.Send(t, "a", nil, "alice", key) }()
			testwait.Receive(t, "the write to wait for its room", waiting)
			fake.Set(apitest.FakeClockEpoch.Add(contracts.IdempotencyRunLimit))
			testserver.RequireWriteConflict(t, testwait.Receive(t, "the write's answer at its limit", answered), key)
			if rig.Runs.Load() != 1 {
				t.Errorf("the write ran %d times, want once", rig.Runs.Load())
			}
		})
	}
}

func TestTheKeysLeaseIsRenewedWhileAnAttemptWaits(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(apitest.FakeClockEpoch)
	waiting := make(chan struct{})
	release, letGo := apitest.HeldUntilReleased(t)
	var rig *testserver.KeyedRig
	rig = testserver.NewKeyedRigWith(t, testserver.TestServerOptions{Clock: fake}, apitest.KeyedRigPattern, func(run int32, w http.ResponseWriter, r *http.Request) {
		if run > 1 {
			testserver.AnswerRun(run, w, r)
			return
		}
		store.AttemptFrom(r.Context()).AwaitRoom(store.RoomRecovery{ArtifactID: "slow"}, func(context.Context) (time.Time, error) {
			close(waiting)
			<-release
			return time.Now(), nil
		})
		api.ServerWriteHandlerErrorForTest(rig.Server, w, r, meetConflict(t, r, rig.Database.Pool))
	})
	api.SetServerWriteAttemptWaitForTest(rig.Server, func() time.Duration { return 0 })
	(*api.ServerRequestKeyRenewalForTest(rig.Server)) = time.Second
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- rig.Send(t, "a", nil, "alice", "renewed") }()
	testwait.Receive(t, "the second attempt to wait for its room", waiting)
	testserver.LapseRequestKeyLease(t, rig, "renewed")
	fake.AwaitArmedAt(t, "the key's renewal", apitest.FakeClockEpoch.Add(time.Second))
	fake.Set(apitest.FakeClockEpoch.Add(2 * time.Second))
	testwait.Eventually(t, "the waiting write to renew its key", func() bool {
		lease := requestKeyLeasedAt(t, t.Context(), rig, "renewed")
		return lease != nil && time.Since(*lease) < time.Minute
	})
	if repeat := rig.Send(t, "a", nil, "alice", "renewed"); repeat.Code != http.StatusConflict {
		t.Errorf("a repeat while the write waits answered %d %s, want 409", repeat.Code, repeat.Body.String())
	}
	letGo()
	if response := testwait.Receive(t, "the second attempt's answer", answered); response.Code != http.StatusCreated || rig.Runs.Load() != 2 {
		t.Errorf("%d runs answered %d %s, want 2 and 201", rig.Runs.Load(), response.Code, response.Body.String())
	}
}

func TestARefusedCreatesRecordDecidesWhetherItsConflictRunsAgain(t *testing.T) {
	t.Parallel()
	const path = "/api/v2/issues"
	const holdCommit = `
		create function hold_near_copy_commit() returns trigger language plpgsql as $$
		begin perform pg_advisory_xact_lock(7304, 1); return null; end $$;
		create constraint trigger hold_near_copy_commit after insert on near_copy_checks
			deferrable initially deferred for each row execute function hold_near_copy_commit()`
	for _, record := range []struct {
		name, prepare, hold string
		await               func(t *testing.T, database *store.Store) func()
		attempts, status    int
	}{
		{"it failed before its commit", `select 1`, `lock table near_copy_checks in access exclusive mode`,
			func(t *testing.T, database *store.Store) func() {
				waiting := apitest.AwaitNearCopyInsert(t, database)
				return func() { apitest.AwaitNearCopyInsertCancelled(t, database, waiting) }
			}, 2, http.StatusConflict},
		{"its commit had no answer", holdCommit, `select pg_advisory_xact_lock(7304, 1)`,
			func(t *testing.T, database *store.Store) func() {
				commits := func() int64 {
					return apitest.CountRows(t, database, `select count(*) from pg_locks where locktype = 'advisory' and not granted
						and database = (select oid from pg_database where datname = current_database())`)
				}
				testwait.Eventually(t, "the refusal record's commit to wait", func() bool { return commits() == 1 })
				return func() {
					testwait.Eventually(t, "the refusal record's commit to end", func() bool { return commits() == 0 })
				}
			}, 1, http.StatusServiceUnavailable},
	} {
		t.Run(record.name, func(t *testing.T) {
			t.Parallel()
			fake := clocktest.New(apitest.FakeClockEpoch)
			handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{TestHooks: true, Clock: fake, DuplicateBound: apitest.NearCopyVerdictBound(t)})
			api.SetServerWriteAttemptWaitForTest(served, func() time.Duration { return 0 })
			apitest.CreateDuplicateTestProject(t, handler, "TEST")
			body := map[string]any{"project": "TEST", "title": "Astrolabe calibration drifts after a reseat", "spec": apitest.DuplicateSpecAstrolabe}
			apitest.RequireCreatedIssue(t, apitest.CreateIssueRequest(t, handler, body))
			before := len(testserver.AttemptsOf(t, handler, http.MethodPost, path))
			if _, err := database.Pool.Exec(t.Context(), record.prepare); err != nil {
				t.Fatal(err)
			}
			holder, err := database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Rollback(context.Background())
			if _, err := holder.Exec(t.Context(), record.hold); err != nil {
				t.Fatal(err)
			}
			apitest.ArmConflict(t, handler, http.MethodPost, path, 1, store.BeforeFirstWrite, "")
			answered := apitest.CreateIssueOnTheSide(t, handler, body)
			ended := record.await(t, database)
			end := fake.Now().Add(graphkit.NearCopyRecordTimeoutForTest)
			fake.AwaitArmedAt(t, "the refusal record's bound", end)
			fake.Set(end)
			ended()
			if err := holder.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
			response := testwait.Receive(t, "the create's answer", answered)
			if attempts := testserver.AttemptsOf(t, handler, http.MethodPost, path)[before:]; response.Code != record.status || len(attempts) != record.attempts {
				t.Fatalf("the create answered %d %s after %+v, want %d after %d attempts",
					response.Code, response.Body.String(), attempts, record.status, record.attempts)
			}
			if record.status != http.StatusServiceUnavailable {
				return
			}
			code, text := testserver.RefusalOf(t, response)
			if code != "WRITE_CONFLICT" || response.Header().Get("Retry-After") != "1" || !strings.HasPrefix(text, "another write was in the way of this one, and no issue was created.") {
				t.Errorf("the create answered %s %q with Retry-After %q, want WRITE_CONFLICT, that no issue was created, and 1", code, text, response.Header().Get("Retry-After"))
			}
			if created := apitest.CountRows(t, database, `select count(*) from issues where project_key = 'TEST'`); created != 1 {
				t.Errorf("the database holds %d issues, want the first create's alone", created)
			}
		})
	}
}

func TestAConditionalEditThatConflictsIsMadeOnce(t *testing.T) {
	t.Parallel()
	handler, database, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{TestHooks: true, Settle: time.Hour})
	document := apitest.CreateInteractionIssue(t, handler, "COND", "Holds a conditional edit", "before").PrimaryArtifactID
	path := "/api/v2/artifacts/" + document + "/edits"
	read := apitest.ReadDocumentPrecondition(t, handler, document)
	apitest.ArmConflict(t, handler, http.MethodPost, path, 1, store.BeforeFirstWrite, "")
	updates, versions, _ := apitest.DocumentMutationCounts(t, database, document)
	response := apitest.KeyedRequest(t, handler, http.MethodPost, path, map[string]any{
		"precondition": map[string]string{"document": read.Token}, "ops": []map[string]string{{"op": "replace", "find": "before", "with": "after"}},
	}, "alice", "conditional")
	if attempts := testserver.AttemptsOf(t, handler, http.MethodPost, path); response.Code != http.StatusOK || len(attempts) != 2 || len(attempts[0].Durable) != 0 {
		t.Fatalf("the edit answered %d %s after %+v, want 200 from its second attempt", response.Code, response.Body.String(), attempts)
	}
	if u, v, _ := apitest.DocumentMutationCounts(t, database, document); u != updates+1 || v != versions+1 {
		t.Fatalf("the edit stored %d updates and %d versions, want one of each", u-updates, v-versions)
	}
}

func TestEachV2WriteDeclaresWriteConflict(t *testing.T) {
	t.Parallel()
	_, document := testserver.ReadOpenAPI(t, core.ApiV2ForTest)
	writes := 0
	for path, operations := range document.Paths {
		for method, operation := range operations {
			if method == "get" {
				continue
			}
			writes++
			if status := operation.RefusalCodes["WRITE_CONFLICT"]; status != float64(http.StatusServiceUnavailable) {
				t.Errorf("%s %s lists WRITE_CONFLICT at %v, want 503", strings.ToUpper(method), path, status)
			}
		}
	}
	if _, listed := document.Paths["/api/v2/projects/{key}/legion/daemon"]["put"]; !listed || writes == 0 {
		t.Fatalf("the document lists %d writes, the Legion daemon's PUT among them = %v", writes, listed)
	}
}
