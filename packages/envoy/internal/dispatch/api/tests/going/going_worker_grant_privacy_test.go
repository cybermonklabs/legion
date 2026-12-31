//go:build testhooks

package going_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func seedProjectHiddenFromAlice(t *testing.T, database *store.Store) {
	t.Helper()
	apitest.SeedExec(t, database, "a private project of somebody else", `insert into projects (key, name, default_assignee, visibility, owner)
		values ('SECRET', 'Secret', 'bob', 'private', 'bob')`)
}

func workerFrames(run, token string) agentwire.FramesRequest {
	return agentwire.FramesRequest{Run: run, LeaseToken: token,
		Frames: []agentwire.Frame{{Name: "call", Data: json.RawMessage(`{"step":2}`)}}}
}

// TestGoingWorkerWritesCheckARevokedGrantWhereARowCanBeHidden revokes the grant of a run whose lease lives. While every
// project is public and the run's owner is a full member, the worker's writes are taken. A private project, or a
// restricted owner, makes each of them need the grant.
func TestGoingWorkerWritesCheckARevokedGrantWhereARowCanBeHidden(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		hide    func(*testing.T, *store.Store)
		refused bool
	}{
		{name: "everything public", hide: func(*testing.T, *store.Store) {}},
		{name: "a private project", hide: seedProjectHiddenFromAlice, refused: true},
		{name: "a restricted owner", refused: true, hide: func(t *testing.T, database *store.Store) {
			apitest.SeedExec(t, database, "a restricted owner", `insert into people (email, member_kind) values ('alice', 'restricted')
				on conflict (email) do update set member_kind = excluded.member_kind`)
		}},
		{name: "an owner of a kind that nobody knows", refused: true, hide: func(t *testing.T, database *store.Store) {
			apitest.SeedExec(t, database, "allow another kind", `alter table people drop constraint people_member_kind_check`)
			apitest.SeedExec(t, database, "an owner of another kind", `insert into people (email, member_kind) values ('alice', 'guest')
				on conflict (email) do update set member_kind = excluded.member_kind`)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
			id := apitest.StartCommandBarRun(t, handler, "alice")
			listener, err := api.ServerListenAgentAtItsDirectoryForTest(served, "")
			if err != nil {
				t.Fatal(err)
			}
			testcleanup.Add(t, func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })
			client := agentwire.Client{Path: listener.Path(), Secret: listener.Secret()}
			claim, err := client.Claim(t.Context(), agentwire.ClaimRequest{Instance: "going-revoked-writer"})
			if err != nil || claim.Run == nil || claim.Run.ID != id {
				t.Fatalf("claim = %+v, %v; want %s", claim.Run, err, id)
			}
			token := claim.Run.LeaseToken
			tc.hide(t, database)
			step := agentwire.StepRequest{Run: id, LeaseToken: token, Step: 1,
				Kind: agentwire.StepModel, Body: json.RawMessage(`{}`)}
			if _, err := client.Step(t.Context(), step); err != nil {
				t.Fatal(err)
			}
			apitest.SeedExec(t, database, "revoke the grant without changing the lease", `delete from going_run_grants where run_id=$1`, id)
			apitest.SeedExec(t, database, "keep the original lease valid", `update going_runs set lease_ends_at=clock_timestamp()+interval '5 minutes' where id=$1`, id)
			step.Step++
			_, stepErr := client.Step(t.Context(), step)
			_, framesErr := client.Frames(t.Context(), workerFrames(id, token))
			end := agentwire.EndRequest{Run: id, LeaseToken: token, State: agentwire.StateDone}
			endErr := client.End(t.Context(), end)
			wantSteps, wantFrames, wantState := 2, 2, "done"
			if tc.refused {
				wantSteps, wantFrames, wantState = 1, 0, "working"
			}
			for _, err := range []error{stepErr, framesErr, endErr} {
				if tc.refused {
					apitest.RequireAgentCode(t, err, agentwire.CodeGrantEnded)
				} else if err != nil {
					t.Fatalf("a worker's write while everything is public: %v", err)
				}
			}
			var steps, frames int
			var state string
			if err := database.Pool.QueryRow(t.Context(), `select
				(select count(*) from going_run_steps where run_id=r.id),
				(select count(*) from going_run_events where run_id=r.id), state
				from going_runs r where id=$1::uuid`, id).Scan(&steps, &frames, &state); err != nil {
				t.Fatal(err)
			}
			if steps != wantSteps || frames != wantFrames || state != wantState {
				t.Fatalf("steps/frames/state = %d/%d/%s; want %d/%d/%s", steps, frames, state, wantSteps, wantFrames, wantState)
			}
			if !tc.refused {
				return
			}
			apitest.SeedExec(t, database, "restore the fixture's original grant", `insert into going_run_grants (run_id, kind, login) values ($1, 'header', 'alice')`, id)
			if err := client.End(t.Context(), end); err != nil {
				t.Fatalf("the restored grant must admit the terminal write: %v", err)
			}
		})
	}
}

// TestGoingWorkerWritesPastTheHourOfASignIn lapses the sign-in's confirmation before each write of the worker. While
// every project is public no write asks the issuer. Beside a private project the check holds the run's row, so the
// sign-in is confirmed once the refused write has ended, and one that the issuer cannot confirm stores nothing.
func TestGoingWorkerWritesPastTheHourOfASignIn(t *testing.T) {
	t.Parallel()
	for _, private := range []bool{false, true} {
		t.Run(map[bool]string{false: "everything public", true: "a private project"}[private], func(t *testing.T) {
			t.Parallel()
			w, issuer := newRenewableCommandWitness(t)
			started := apitest.DispatchRequest(t, w.Alice, http.MethodPost, apitest.CommandBarRuns, api.GoingRunInputForTest{Words: "What changed?"}, "")
			apitest.RequireCommandStatus(t, "start a run in the browser", started, http.StatusCreated)
			id := apitest.DecodeBody[struct{ ID string }](t, started).ID
			client, lease := testserver.E4Lease(t, w.Server, id)
			if private {
				seedProjectHiddenFromAlice(t, w.Db)
			}
			lapse := func() {
				t.Helper()
				apitest.SeedExec(t, w.Db, "a sign-in confirmed two hours ago", `update people set confirmed_at = now() - interval '2 hours' where email = $1`, apitest.CommandWitnessAlice)
			}
			step := agentwire.StepRequest{Run: id, LeaseToken: lease.LeaseToken, Step: 1, Kind: agentwire.StepModel, Body: json.RawMessage(`{}`)}
			refreshes := issuer.Refreshes()
			if private {
				lapse()
				issuer.FailToken(http.StatusServiceUnavailable, "")
				_, err := client.Step(t.Context(), step)
				apitest.RequireAgentCode(t, err, agentwire.CodeSignInUnavailable)
				var steps int
				if err := w.Db.Pool.QueryRow(t.Context(), `select count(*) from going_run_steps where run_id = $1`, id).Scan(&steps); err != nil || steps != 0 {
					t.Fatalf("the refused step left %d steps, %v; want none", steps, err)
				}
				issuer.FailToken(0, "")
				refreshes = issuer.Refreshes()
			}
			for _, write := range []struct {
				name string
				send func() error
			}{
				{"step", func() error { _, err := client.Step(t.Context(), step); return err }},
				{"frames", func() error { _, err := client.Frames(t.Context(), workerFrames(id, lease.LeaseToken)); return err }},
				{"end", func() error {
					return client.End(t.Context(), agentwire.EndRequest{Run: id, LeaseToken: lease.LeaseToken, State: agentwire.StateDone})
				}},
			} {
				lapse()
				if private {
					refreshes++
				}
				if err := write.send(); err != nil {
					t.Fatalf("the %s after the hour: %v", write.name, err)
				}
				if got := issuer.Refreshes(); got != refreshes {
					t.Fatalf("after the %s the issuer got %d refreshes, want %d", write.name, got, refreshes)
				}
			}
		})
	}
}
