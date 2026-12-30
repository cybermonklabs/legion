//go:build testhooks

package going_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

type tokenRuns struct {
	testserver.CommandWitness
	token   string
	carrier agentwire.Client
}

func newTokenRuns(t *testing.T, anotherProcess bool, seed func(t *testing.T, w testserver.CommandWitness) (listed string)) tokenRuns {
	t.Helper()
	w := testserver.NewCommandWitness(t)
	project := seed(t, w)
	minted := apitest.DispatchRequest(t, w.Alice, http.MethodPost, "/api/v2/me/agent-tokens",
		map[string]any{"name": "chart publisher", "scopes": []string{model.ScopePerson}, "projects": []string{project}}, "")
	apitest.RequireTaken(t, "mint a token that lists "+project, minted, http.StatusCreated)
	carrying := w.Server
	if anotherProcess {
		carrying = testserver.NewCookieCommandWitness(t, w.Db, false).Server
	}
	listener, err := api.ServerListenAgentAtItsDirectoryForTest(carrying, "")
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })
	return tokenRuns{CommandWitness: w, token: apitest.DecodeBody[apitest.AgentTokenResponse](t, minted).Token,
		carrier: agentwire.Client{Path: listener.Path(), Secret: listener.Secret()}}
}

func (r tokenRuns) start(t *testing.T, words string) string {
	t.Helper()
	created := apitest.AgentRequest(t, r.Handler, http.MethodPost, apitest.CommandBarRuns, api.GoingRunInputForTest{Words: words}, r.token)
	apitest.RequireTaken(t, "start a run with the token", created, http.StatusCreated)
	return apitest.DecodeBody[struct{ ID string }](t, created).ID
}

func (r tokenRuns) ask(t *testing.T, project string) string {
	t.Helper()
	created := apitest.AgentRequest(t, r.Handler, http.MethodPost, "/api/v2/going-requests",
		map[string]any{"words": "When is the chart published?", "project": project}, r.token)
	apitest.RequireTaken(t, "ask a question with the token", created, http.StatusCreated)
	return apitest.DecodeBody[struct{ ID string }](t, created).ID
}

func (r tokenRuns) requireReads(t *testing.T, wants map[string]int) {
	t.Helper()
	id := r.start(t, "What changed?")
	claim, err := r.carrier.Claim(t.Context(), agentwire.ClaimRequest{Instance: "run-token-projects"})
	if err != nil || claim.Run == nil || claim.Run.ID != id {
		t.Fatalf("claim the waiting run: %+v, %v", claim.Run, err)
	}
	for issue, want := range wants {
		if own := apitest.DispatchRequest(t, r.Alice, http.MethodGet, "/api/v2/issues/"+issue, nil, ""); own.Code != http.StatusOK {
			t.Fatalf("the person reads %s at their own sign-in: %d %s", issue, own.Code, own.Body)
		}
		answer, err := r.carrier.Call(t.Context(), agentwire.CallRequest{Run: id, LeaseToken: claim.Run.LeaseToken,
			Kind: agentwire.KindRoute, Tool: agentwire.ReadProgress, Arguments: json.RawMessage(`{"issue":"` + issue + `"}`)})
		if err != nil {
			t.Fatalf("the run reads %s: %v", issue, err)
		}
		if answer.Status != want {
			t.Errorf("the run reads %s: HTTP %d %s, want %d", issue, answer.Status, answer.Body, want)
		}
	}
	if err := r.carrier.End(t.Context(), agentwire.EndRequest{Run: id, LeaseToken: claim.Run.LeaseToken, State: agentwire.StateDone}); err != nil {
		t.Fatal(err)
	}
}

func (r tokenRuns) requireIssueEvent(t *testing.T, who, issue, run, project string) {
	t.Helper()
	var by, key, writer string
	if err := r.Db.Pool.QueryRow(t.Context(), `
		select coalesce(actor->'act'->>'run', ''), coalesce(subject_project, ''), coalesce(writer_project, '')
		from events where issue_key = $1 and type = 'issue.updated' order by id desc limit 1
	`, issue).Scan(&by, &key, &writer); err != nil {
		t.Fatal(err)
	}
	if by != run {
		t.Fatalf("the newest change of %s is of run %q, want %q", issue, by, run)
	}
	if key != project || writer != project {
		t.Errorf("%s changes %s: the event holds project %q and writer_project %q, want %q in both", who, issue, key, writer, project)
	}
}

func (r tokenRuns) requireMessage(t *testing.T, who, run, project string) {
	t.Helper()
	request := apitest.BrokerRequest(t, http.MethodPost, "/api/v2/agents/session-of-the-chart/messages",
		map[string]any{"body": "The chart is published.", "delivery": "btw"}, "Bearer "+r.token, "")
	if run != "" {
		request.Header.Set(contracts.GoingRunHeader, run)
	}
	response := httptest.NewRecorder()
	r.Handler.ServeHTTP(response, request)
	apitest.RequireTaken(t, who+" sends a message to an agent", response, http.StatusCreated)
	id := apitest.DecodeBody[struct{ ID string }](t, response).ID
	rows, err := r.Db.Pool.Query(t.Context(), `
		select 'message', coalesce(project_key, ''), coalesce(writer_project, '') from messages where id = $1::text::uuid
		union all
		select 'delivery', coalesce(project_key, ''), coalesce(project_key, '') from message_deliveries where message_id = $1::text::uuid
		union all
		select 'event', coalesce(subject_project, ''), coalesce(writer_project, '') from events where type = 'message.created' and payload->>'id' = $1::text
	`, id)
	if err != nil {
		t.Fatal(err)
	}
	type held struct{ Row, Key, Writer string }
	stored, err := pgx.CollectRows(rows, pgx.RowToStructByPos[held])
	if err != nil {
		t.Fatal(err)
	}
	if len(stored) != 3 {
		t.Fatalf("%s sends a message to an agent: it stored %+v, want a message, a delivery and an event", who, stored)
	}
	for _, row := range stored {
		if row.Key != project || row.Writer != project {
			t.Errorf("%s sends a message to an agent: the %s holds project %q and its writer's %q, want %q", who, row.Row, row.Key, row.Writer, project)
		}
	}
}

func TestARunOfTheCommandBarActsWithTheProjectsOfItsToken(t *testing.T) {
	t.Parallel()
	for _, anotherProcess := range []bool{false, true} {
		carried := "in the process that took the request"
		if anotherProcess {
			carried = "in another process"
		}
		t.Run("a limited member's run, carried out "+carried, func(t *testing.T) {
			t.Parallel()
			var listed, beside string
			r := newTokenRuns(t, anotherProcess, func(t *testing.T, w testserver.CommandWitness) string {
				listed = testserver.CreateTestIssue(t, w.Alice, "DOCK", "Unpublished chart")
				beside = testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Another chart")
				for _, project := range []string{"DOCK", apitest.CommandWitnessProject} {
					testserver.SeedMember(t, w.Db, *api.ServerDepsForTest(w.Server), apitest.CommandWitnessAlice, "restricted", project)
				}
				return "DOCK"
			})
			apitest.RequireTaken(t, "the token changes the issue itself",
				apitest.AgentRequest(t, r.Handler, http.MethodPatch, "/api/v2/issues/"+listed, map[string]any{"title": "A chart to publish", "actor": map[string]any{"kind": "session", "id": "session-with-the-token"}}, r.token), http.StatusOK)
			r.requireIssueEvent(t, "the token itself", listed, "", "DOCK")
			r.requireMessage(t, "the token itself", "", "DOCK")
			r.requireMessage(t, "a request of the token's answer run", r.ask(t, "DOCK"), "DOCK")
			r.requireReads(t, map[string]int{listed: http.StatusOK, beside: http.StatusNotFound})

			id := r.start(t, "Rename the chart")
			client, proposal := testserver.E4Lease(t, r.Server, id)
			proposal.Proposal = &agentwire.PlanProposal{Summary: "Rename the chart", Changes: []agentwire.PlanChange{apitest.E4Rename(t, listed, "Published chart")}}
			if answer, err := client.Call(t.Context(), proposal); err != nil || answer.Status != http.StatusOK {
				t.Fatalf("propose the plan: HTTP %d %s, %v", answer.Status, answer.Body, err)
			}
			path := apitest.CommandBarRuns + "/" + id
			apitest.RequireTaken(t, "approve the plan", r.Review(t, path, r.ReadPlan(t, path), apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
			apitest.ApplyCommandRows(t, r.carrier, id, []int{0})
			r.requireIssueEvent(t, fmt.Sprintf("the run, carried out %s,", carried), listed, id, "DOCK")
		})
		t.Run("a full member's run, carried out "+carried, func(t *testing.T) {
			t.Parallel()
			var private string
			r := newTokenRuns(t, anotherProcess, func(t *testing.T, w testserver.CommandWitness) string {
				private = testserver.CreateTestIssue(t, w.Alice, "VAULT", "A private chart")
				if err := pgx.BeginFunc(t.Context(), w.Db.Pool, func(tx pgx.Tx) error {
					by := model.Actor{Kind: "user", ID: apitest.CommandWitnessAlice}
					if _, _, err := access.SetOwner(t.Context(), tx, api.ServerDepsForTest(w.Server).Events, "VAULT", apitest.CommandWitnessAlice, by); err != nil {
						return err
					}
					_, _, err := access.SetVisibility(t.Context(), tx, api.ServerDepsForTest(w.Server).Events, "VAULT", model.ProjectPrivate, by)
					return err
				}); err != nil {
					t.Fatal(err)
				}
				return "VAULT"
			})
			r.requireReads(t, map[string]int{private: http.StatusOK})
		})
	}
}
