//go:build testhooks

package going_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func TestAgentRosterCopiesSessionReadersOnlyWithCompletedHistory(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		complete   bool
		bypass     bool
		wantPerson bool
	}{
		{name: "production-empty"},
		{name: "completed", complete: true, wantPerson: true},
		{name: "production-empty-with-helper-bypassed", bypass: true, wantPerson: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const session = "ses-roster-history-reader"
			const marker = "Roster history reader marker"
			const project = "HIST"
			envoy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/sessions" {
					http.NotFound(w, r)
					return
				}
				_, _ = w.Write([]byte(`[{"session_id":"ses-roster-history-reader","title":"Roster history reader marker","last_seen":100}]`))
			}))
			testcleanup.Add(t, envoy.Close)
			mux, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: envoy.URL})
			testserver.SeedMember(t, database, deps, "carol", "full", "")
			testserver.SeedMember(t, database, deps, "bob", "full", "")
			testserver.SeedMember(t, database, deps, "erin", "restricted", "")
			apitest.CreateReferenceAPIProject(t, mux, project)
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			if tc.complete {
				storetest.CompleteSessionHistory(t, database)
			}
			if tc.bypass {
				if _, err := database.Pool.Exec(ctx, `
					create or replace function public.dispatch_session_reader_person(person text, first_at timestamptz, seen_before boolean) returns text
					language sql stable security definer set search_path = pg_catalog, public, pg_temp as $$ select person $$`); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := database.Pool.Exec(ctx, `
				insert into public.agent_sessions (id, person, target_project_keys)
				values ($1, 'carol', array['HIST'])`, session); err != nil {
				t.Fatal(err)
			}
			var sourceParties []string
			var seenBefore bool
			if err := database.Pool.QueryRow(ctx, `select parties, seen_before from public.agent_sessions where id = $1`, session).Scan(&sourceParties, &seenBefore); err != nil {
				t.Fatal(err)
			}
			wantParties := []string{}
			if tc.wantPerson {
				wantParties = []string{"person:carol"}
			}
			if seenBefore || !slices.Equal(sourceParties, wantParties) {
				t.Fatalf("session before the roster read: seen_before=%t parties=%v, want false and %v", seenBefore, sourceParties, wantParties)
			}
			listener, err := api.ServerListenAgentAtItsDirectoryForTest(served, "")
			if err != nil {
				t.Fatal(err)
			}
			testcleanup.Add(t, func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })
			client := agentwire.Client{Path: listener.Path(), Secret: listener.Secret()}
			run := apitest.StartCommandBarRun(t, mux, "carol")
			claim, err := client.Claim(ctx, agentwire.ClaimRequest{Instance: "roster-history-reader"})
			if err != nil || claim.Run == nil || claim.Run.ID != run {
				t.Fatalf("claim = %+v, %v; want run %s", claim.Run, err, run)
			}
			answer, err := client.Call(ctx, agentwire.CallRequest{
				Run: run, LeaseToken: claim.Run.LeaseToken, Kind: agentwire.KindRoute, Tool: agentwire.ReadRoster,
			})
			if err != nil || answer.Status != http.StatusOK || answer.Cut {
				t.Fatalf("read roster = %+v, %v", answer, err)
			}
			var roster core.GoingRosterForTest
			if err := json.Unmarshal(answer.Body, &roster); err != nil {
				t.Fatal(err)
			}
			if roster.Total != 1 || len(roster.Sessions) != 1 || roster.Sessions[0].SessionID != session || roster.Sessions[0].Title != marker {
				t.Fatalf("roster = %s; want the session and its title marker", answer.Body)
			}
			wantProtection := func(t *testing.T) {
				t.Helper()
				var author, owner string
				var projectless, copiedRequired, targetRequired bool
				var parties, copiedProjects, copiedParties, targetProjects, targetParties []string
				if err := database.Pool.QueryRow(ctx, `
					select author_login, project_key is null, owner, parties,
						copied_project_keys, copied_owner_required, copied_parties,
						target_project_keys, target_owner_required, target_parties
					from public.going_runs where id = $1::uuid`, run).Scan(
					&author, &projectless, &owner, &parties, &copiedProjects, &copiedRequired, &copiedParties,
					&targetProjects, &targetRequired, &targetParties); err != nil {
					t.Fatal(err)
				}
				if author != "carol" || !projectless || owner != "person:carol" || !slices.Equal(parties, []string{"person:carol"}) {
					t.Fatalf("run author protection: author=%q projectless=%t owner=%q parties=%v", author, projectless, owner, parties)
				}
				if !copiedRequired || !targetRequired || !slices.Equal(copiedProjects, []string{project}) || !slices.Equal(targetProjects, []string{project}) ||
					!slices.Equal(copiedParties, wantParties) || !slices.Equal(targetParties, wantParties) {
					t.Fatalf("run copied protection: projects=%v required=%t parties=%v; target projects=%v required=%t parties=%v; want %s, true, %v on both",
						copiedProjects, copiedRequired, copiedParties, targetProjects, targetRequired, targetParties, project, wantParties)
				}
			}
			wantProtection(t)
			result := "step 1, call 1: status 200\n" + string(answer.Body)
			body, err := json.Marshal(map[string]any{
				"call":   map[string]string{"tool": agentwire.ReadRoster},
				"result": result,
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := client.Step(ctx, agentwire.StepRequest{
				Run: run, LeaseToken: claim.Run.LeaseToken, Step: 1, Kind: agentwire.StepTool, Body: body,
			}); err != nil {
				t.Fatal(err)
			}
			if err := client.End(ctx, agentwire.EndRequest{Run: run, LeaseToken: claim.Run.LeaseToken, State: agentwire.StateDone}); err != nil {
				t.Fatal(err)
			}
			if _, err := database.Pool.Exec(ctx, `update public.agent_sessions set person = null where id = $1`, session); err != nil {
				t.Fatal(err)
			}
			var personCleared bool
			if err := database.Pool.QueryRow(ctx, `select person is null, parties from public.agent_sessions where id = $1`, session).Scan(&personCleared, &sourceParties); err != nil {
				t.Fatal(err)
			}
			if !personCleared || len(sourceParties) != 0 {
				t.Fatalf("session after clearing its person: cleared=%t parties=%v, want true and no parties", personCleared, sourceParties)
			}
			wantProtection(t)
			response := apitest.DispatchRequest(t, mux, http.MethodGet, apitest.CommandBarRuns+"/"+run, nil, "carol")
			if response.Code != http.StatusOK || apitest.DecodeBody[struct{ Words string }](t, response).Words != "What changed?" {
				t.Fatalf("full-member author reads the run: status=%d body=%s", response.Code, response.Body)
			}
			apitest.SeedExec(t, database, "make the session's project private", `update projects set visibility = 'private' where key = $1`, project)
			request := served.Deps.Store
			for _, reader := range []struct {
				name   string
				viewer store.Viewer
				reads  bool
			}{
				{"full-member-author", store.Viewer{Person: "carol", Open: true, Sees: []string{project}}, true},
				{"other-full-member", store.Viewer{Person: "bob", Open: true, Sees: []string{project}}, true},
				{"limited-member-author", store.Viewer{Person: "carol", Sees: []string{project}}, tc.wantPerson},
				{"unrelated-limited-member", store.Viewer{Person: "erin", Sees: []string{project}}, false},
				{"full-member-without-source-project", store.Viewer{Person: "bob", Open: true}, false},
				{"author-without-source-project", store.Viewer{Person: "carol"}, false},
			} {
				var role, words, saved string
				if err := request.Pool.QueryRow(store.WithViewer(ctx, reader.viewer), `
					select current_user::text,
						coalesce((select words from public.going_runs where id = $1::uuid), ''),
						coalesce((select body->>'result' from public.going_run_steps where run_id = $1::uuid and step = 1), '')`, run).Scan(&role, &words, &saved); err != nil {
					t.Fatalf("%s reads run content: %v", reader.name, err)
				}
				if role != store.RequestRole {
					t.Fatalf("%s reads as %q, want %q", reader.name, role, store.RequestRole)
				}
				if reader.reads {
					if words != "What changed?" || saved != result || !strings.Contains(saved, marker) {
						t.Errorf("%s reads words=%q roster=%q; want the run and the captured roster marker", reader.name, words, saved)
					}
				} else if words != "" || saved != "" {
					t.Errorf("%s reads hidden words=%q roster=%q", reader.name, words, saved)
				}
			}
		})
	}
}
