//go:build testhooks

package access_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
)

//nolint:paralleltest // it swaps the default logger (CaptureLog).
func TestAWriteThatRunsAgainIsChargedAsARequestThatRanOnce(t *testing.T) {
	const named = "session-the-request-names"
	type charge struct {
		status            int
		kind, key, stored string
	}
	for _, write := range []struct {
		name    string
		tracers []pgx.QueryTracer
		between string
		want    func(token string) charge
	}{
		{
			name: "both runs accept the session", tracers: []pgx.QueryTracer{settleNeverLands{}},
			want: func(string) charge { return charge{http.StatusCreated, "session", named, named} },
		},
		{
			name:    "the second run refuses the session",
			between: `insert into session_owners (session_id, login, first_at) values ('` + named + `', 'bob', now())`,
			want:    func(token string) charge { return charge{http.StatusForbidden, "token", token, ""} },
		},
	} {
		t.Run(write.name, func(t *testing.T) {
			logged := apitest.CaptureLog(t)
			fake, registry := clocktest.New(callerShareStartMinute), metrics.New()
			shares, charged := apitest.NewObservedShares(registry, fake)
			handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
				Store: tracedStore(t, write.tracers...), Clock: fake, Metrics: registry, Shares: shares,
			})
			(*api.ServerConflictHookForTest(served)) = &core.WriteConflictHookForTest{}
			token := apitest.MintPersonalToken(t, handler, "alice", apitest.ActingTokenName, nil)
			review := func(project string) string {
				issue := apitest.CreateInteractionIssue(t, handler, project, "A keyed review names its session", "A spec")
				return "/api/v1/artifacts/" + issue.PrimaryArtifactID + "/reviews"
			}
			send := func(path, key string) (charge, int64) {
				request := httptest.NewRequest(http.MethodPost, path+"?session="+named, strings.NewReader(`{"state":"changes_requested","reason":"Keep the reason"}`))
				request.Header.Set("Content-Type", "application/json")
				request.Header.Set("Authorization", "Bearer "+token.Token)
				request.Header.Set("Idempotency-Key", key)
				before := len(charged.All())
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, request)
				lines, made := apitest.AccessLines(t, logged), charged.All()[before:]
				timings := accesslogtest.Timings(t, lines[len(lines)-1])
				if len(made) != 1 || made[0].Spent.Milliseconds() != timings[0] {
					t.Fatalf("%s made the charges %+v, want one of the %d ms that its access line writes: %s", key, made, timings[0], response.Body.String())
				}
				var stored string
				if err := database.Pool.QueryRow(t.Context(), `select coalesce(charged_session, '') from request_keys where idempotency_key = $1`, key).Scan(&stored); err != nil {
					t.Fatalf("read the session stored with %s: %v", key, err)
				}
				return charge{response.Code, made[0].Kind, made[0].Key, stored}, timings[1]
			}

			send(review("FIRST"), "a-write-that-fills-the-caches")
			conflicting := review("AGAIN")
			attempts := testserver.MeetConflict(served, http.MethodPost+" "+conflicting, 1,
				store.ConflictFault{SQLState: pgerrcode.SerializationFailure, Place: store.CommitConflict, Transaction: 1})
			(*api.ServerWriteAttemptWaitForTest(served)) = func() time.Duration {
				if write.between != "" {
					apitest.SeedExec(t, database, "another person's session", write.between)
				}
				return 0
			}
			again, twice := send(conflicting, "a-write-that-runs-again")
			if ran := attempts(); len(ran) != 2 || ran[0].CaseID == "" {
				t.Fatalf("the review ran %d times, want twice with the conflict in the first: %+v", len(ran), ran)
			}
			once, single := send(review("ONCE"), "a-write-that-runs-once")

			if want := write.want(token.ID); again != want || once != want {
				t.Errorf("the write that ran again is charged as %+v and the one that ran once as %+v, want %+v for both", again, once, want)
			}
			if twice <= single {
				t.Errorf("the charge of the write that ran again holds %d statements and that of the one that ran once %d, want the first run charged too", twice, single)
			}
		})
	}
}
