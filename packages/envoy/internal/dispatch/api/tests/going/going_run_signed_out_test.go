//go:build testhooks

package going_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestARunWhoseApproverSignsOutStopsBecauseTheSignInEnded(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		made int
	}{{"in_its_claim", 0}, {"after_its_first_change", 1}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			lapse := &lapsingStatement{marker: "select p.approver_kind", at: 1}
			lapse.lapse = func() {
				ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 10*time.Second)
				defer cancel()
				if err := peoplestore.NewPgSessionStore(w.Db.Pool).RevokeSessions(ctx, apitest.CommandWitnessAlice); err != nil {
					t.Errorf("sign alice out: %v", err)
				}
			}
			api.ServerDepsForTest(w.Server).Store = storetest.TracedStore(t, w.Db, lapse)
			titles := []string{"Ferry timetable", "Harbour rota", "Tide chart"}
			keys := make([]string, len(titles))
			changes := make([]agentwire.PlanChange, len(titles))
			ticks := make([]apitest.CommandTick, len(titles))
			for i, title := range titles {
				if i == 0 {
					keys[i] = testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, title)
				} else {
					keys[i] = apitest.CreatedIssue(t, title, apitest.CreateIssueUnder(t, w.Alice, apitest.CommandWitnessProject, title, "", nil)).Key
				}
				changes[i] = apitest.E4Rename(t, keys[i], "Renamed "+title)
				ticks[i] = apitest.CommandTick{Row: i, Tick: true}
			}
			path, _ := w.Propose(t, "rename the ferry work", changes...)
			apitest.RequireCommandStatus(t, "approve the plan", w.Review(t, path, w.ReadPlan(t, path), ticks...), http.StatusOK)
			if tc.made == 0 {
				lapse.armed.Store(true)
				_, listener := testserver.AgentOf(w.Server, t.Context())
				claim, refusal := going.AgentListenerClaimForTest(listener, t.Context(), agentwire.ClaimRequest{Instance: apitest.PlannerWitness})
				if refusal == nil || claim.Run != nil {
					t.Fatalf("the claim after the sign-out took the run %+v (%v), want it refused", claim.Run, refusal)
				}
			} else {
				routes, arming := testserver.GoingWritesOf(w.Server).Handler(), http.NewServeMux()
				arming.HandleFunc("/", func(out http.ResponseWriter, r *http.Request) {
					routes.ServeHTTP(out, r)
					if r.URL.Path == "/api/v2/issues/"+keys[0] {
						lapse.armed.Store(true)
					}
				})
				testserver.GoingWritesOf(w.Server).Put(arming)
				w.PlannerCarriesOut(t, time.Hour)
			}
			lapse.armed.Store(false)
			if got := lapse.seen.Load(); got < 1 {
				t.Fatalf("the approver never signed out: the approval was read %d times after the arming", got)
			}
			var state, reason string
			if err := w.Db.Pool.QueryRow(t.Context(), `select state, coalesce(stop_reason, '') from going_runs where id = $1::uuid`,
				apitest.RunIDOf(path)).Scan(&state, &reason); err != nil {
				t.Fatal(err)
			}
			if state != "stopped" || !strings.HasPrefix(reason, "SESSION_ENDED: ") {
				t.Errorf("the run whose approver signed out after %d of 3 changes ended %s %q, want stopped with SESSION_ENDED, the cause that stopped it", tc.made, state, reason)
			}
			reader := testserver.NewCookieCommandWitness(t, w.Db, false)
			for i, key := range keys {
				want := titles[i]
				if i < tc.made {
					want = "Renamed " + titles[i]
				}
				apitest.E4IssueTitle(t, reader.Alice, key, "", want)
			}
		})
	}
}
