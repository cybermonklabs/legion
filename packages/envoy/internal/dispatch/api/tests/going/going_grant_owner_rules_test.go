//go:build testhooks

package going_test

import (
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func closeRunCredentialsToRequests(t *testing.T, database *store.Store) {
	t.Helper()
	apitest.SeedExec(t, database, "let row security withhold the runs' grants from requests", `alter table going_run_grants enable row level security`)
	apitest.SeedExec(t, database, "let row security withhold every personal token from requests", `alter table agent_tokens enable row level security`)
}

func TestARunsGrantIsReadOnlyUnderItsOwnerRule(t *testing.T) {
	t.Parallel()
	for _, start := range []struct {
		name  string
		token bool
	}{
		{"a run started in a browser", false},
		{"a run started with a personal token", true},
	} {
		t.Run(start.name, func(t *testing.T) {
			t.Parallel()
			handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
			var token apitest.AgentTokenResponse
			var run string
			if start.token {
				token = apitest.MintPersonalToken(t, handler, "alice", "command runner", []string{model.ScopePerson})
				created := apitest.AgentRequest(t, handler, http.MethodPost, apitest.CommandBarRuns, going.GoingRunInputForTest{Words: "What changed?"}, token.Token)
				apitest.RequireTaken(t, "start a run with a personal token", created, http.StatusCreated)
				run = apitest.DecodeBody[struct{ ID string }](t, created).ID
			} else {
				run = apitest.StartCommandBarRun(t, handler, "alice")
			}
			closeRunCredentialsToRequests(t, database)
			budgetEnds := time.Now().Add(time.Minute)
			ctx := store.WithViewer(t.Context(), store.Viewer{Person: "alice", Open: true})
			ctx = store.WithOwnerRules(ctx, "a route of this test", []store.OwnerRule{store.OwnerReadsGoingRunGrant})
			tx, err := storetest.Request(t, database).Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			requireWithheld := func(when string) {
				t.Helper()
				var role string
				var rows int
				if err := tx.QueryRow(ctx, `select current_user::text, (select count(*) from going_run_grants) + (select count(*) from agent_tokens)`).Scan(&role, &rows); err != nil ||
					role != store.RequestRole || rows != 0 {
					t.Fatalf("%s the request runs as %q and reads %d credentials, %v; want %s and none", when, role, rows, err, store.RequestRole)
				}
			}
			requireWithheld("before the check")
			caller, err := api.ServerGoingGrantCallerOnForTest(served, ctx, tx, run, budgetEnds, true)
			if err != nil {
				t.Fatal(err)
			}
			before, err := api.ServerGoingGrantCallerOnForTest(served, store.WithSystemWork(t.Context()), database.Pool, run, budgetEnds, false)
			if err != nil {
				t.Fatal(err)
			}
			got, want := caller.Actor, before.Actor
			if !caller.Human || !got.SameCredential(want) || got.Act == nil || got.Act.Run != run || got.Act.TokenID != token.ID ||
				got.Credential.TokenID != token.ID || start.token && (got.Credential.TokenName != "command runner" || !slices.Equal(got.Credential.Scopes, []string{model.ScopePerson})) {
				t.Fatalf("under the rule the grant names %+v acting as %+v, want what the owner reads: %+v", got, got.Act, want)
			}
			requireWithheld("after the check")
			if _, err := api.ServerGoingGrantCallerOnForTest(served, ctx, tx, "00000000-0000-4000-8000-000000000000", budgetEnds, true); !errors.Is(err, pgx.ErrNoRows) {
				t.Fatalf("a run with no grant answers %v, want no row", err)
			}
			requireWithheld("after a run with no grant")
			undeclared := store.WithOwnerRules(ctx, "another route of this test", []store.OwnerRule{store.OwnerRecordsGoingRunGrant})
			if _, err := api.ServerGoingGrantCallerOnForTest(served, undeclared, tx, run, budgetEnds, true); !errors.Is(err, store.ErrOwnerRuleNotDeclared) {
				t.Fatalf("a route that does not declare the rule reads the grant: %v", err)
			}
		})
	}
}

func proposeChange(t *testing.T, w testserver.CommandWitness, token string, change agentwire.PlanChange) (string, agentwire.Client, error) {
	t.Helper()
	created := apitest.AgentRequest(t, w.Handler, http.MethodPost, apitest.CommandBarRuns, going.GoingRunInputForTest{Words: "Change the chart"}, token)
	apitest.RequireTaken(t, "start the run with a personal token", created, http.StatusCreated)
	id := apitest.DecodeBody[struct{ ID string }](t, created).ID
	client, proposal := testserver.E4Lease(t, w.Server, id)
	proposal.Proposal = &agentwire.PlanProposal{Summary: "Change the chart", Changes: []agentwire.PlanChange{change}}
	answer, err := client.Call(t.Context(), proposal)
	if err == nil && answer.Status != http.StatusOK {
		t.Fatalf("propose the plan: HTTP %d %s", answer.Status, answer.Body)
	}
	return id, client, err
}

func requireRenamed(t *testing.T, w testserver.CommandWitness, token, issue, title string) {
	t.Helper()
	id, client, err := proposeChange(t, w, token, apitest.E4Rename(t, issue, title))
	if err != nil {
		t.Fatalf("propose to rename %s: %v", issue, err)
	}
	path := apitest.CommandBarRuns + "/" + id
	reviewed := w.Review(t, path, w.ReadPlan(t, path), apitest.CommandTick{Row: 0, Tick: true})
	apitest.RequireTaken(t, "approve the plan", reviewed, http.StatusOK)
	if plan := apitest.DecodeBody[goingplan.Plan](t, reviewed); plan.State != "approved" {
		t.Fatalf("the review left the plan %s: %s", plan.State, reviewed.Body)
	}
	apitest.ApplyCommandRows(t, client, id, []int{0})
	apitest.E4IssueTitle(t, w.Alice, issue, "", title)
}

func TestACommandBarPlanRunsWhereNoRequestReadsItsCredential(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Unpublished chart")
	token := apitest.MintPersonalToken(t, w.Alice, "", "chart publisher", []string{model.ScopePerson})
	closeRunCredentialsToRequests(t, w.Db)
	requireRenamed(t, w, token.Token, issue, "Published chart")
}

func TestAPersonCannotApproveAPlanOnceTheRunsTokenMayOnlyRead(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Unpublished chart")
	token := apitest.MintPersonalToken(t, w.Alice, "", "chart publisher", []string{model.ScopePerson})
	run, _, err := proposeChange(t, w, token.Token, apitest.E4Rename(t, issue, "Published chart"))
	if err != nil {
		t.Fatalf("propose to rename %s: %v", issue, err)
	}
	path, tick := apitest.CommandBarRuns+"/"+run, apitest.CommandTick{Row: 0, Tick: true}
	plan := w.ReadPlan(t, path)
	apitest.SeedExec(t, w.Db, "let agent_tokens hold a read-only token", `alter table agent_tokens drop constraint if exists agent_tokens_scopes_check`)
	setScopes := func(scopes ...string) {
		t.Helper()
		apitest.SeedExec(t, w.Db, "change the scopes of the run's token", `update agent_tokens set scopes = $2 where id = $1::uuid`, token.ID, scopes)
	}
	setScopes(model.ScopeRead, model.ScopePerson)
	const reason = "the run credential does not permit changes"
	refused := w.Review(t, path, plan, tick)
	if refusal := apitest.RequireRefused(t, refused, http.StatusBadRequest, apicode.GoingPlanReviewInput.Name()); refusal.Error != reason {
		t.Errorf("the approval is refused with %q, want %q", refusal.Error, reason)
	}
	setScopes(model.ScopePerson)
	apitest.RequireTaken(t, "approve the same plan once the token may write", w.Review(t, path, plan, tick), http.StatusOK)
}

func TestARunKeepsItsTokensListOfProjects(t *testing.T) {
	t.Parallel()
	tokenListing := func(t *testing.T, w testserver.CommandWitness, projects ...string) string {
		t.Helper()
		minted := apitest.DispatchRequest(t, w.Alice, http.MethodPost, "/api/v2/me/agent-tokens",
			map[string]any{"name": "chart publisher", "scopes": []string{model.ScopePerson}, "projects": append([]string{}, projects...)}, "")
		apitest.RequireTaken(t, "mint a personal token", minted, http.StatusCreated)
		return apitest.DecodeBody[apitest.AgentTokenResponse](t, minted).Token
	}
	requireOutOfReach := func(t *testing.T, w testserver.CommandWitness, token, issue, title string) {
		t.Helper()
		_, _, err := proposeChange(t, w, token, apitest.E4Rename(t, issue, "Must not be written"))
		apitest.RequireAgentCode(t, err, apicode.AgentCallRefused.FrameName())
		apitest.E4IssueTitle(t, w.Alice, issue, "", title)
	}
	t.Run("a full member's run reaches a private project only where its token lists it", func(t *testing.T) {
		t.Parallel()
		w := testserver.NewCommandWitness(t)
		issue := testserver.CreateTestIssue(t, w.Alice, "VAULT", "Unpublished chart")
		apitest.SeedExec(t, w.Db, "make VAULT private", `update projects set owner = $1, visibility = 'private' where key = 'VAULT'`, apitest.CommandWitnessAlice)
		requireRenamed(t, w, tokenListing(t, w, "VAULT"), issue, "Published chart")
		requireOutOfReach(t, w, tokenListing(t, w), issue, "Published chart")
	})
	t.Run("a limited member's run reaches no public project that its token does not list", func(t *testing.T) {
		t.Parallel()
		w := testserver.NewCommandWitness(t)
		listed := testserver.CreateTestIssue(t, w.Alice, "DOCK", "Unpublished chart")
		beside := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Another chart")
		for _, project := range []string{"DOCK", apitest.CommandWitnessProject} {
			testserver.SeedMember(t, w.Db, (*api.ServerDepsForTest(w.Server)), apitest.CommandWitnessAlice, "restricted", project)
		}
		token := tokenListing(t, w, "DOCK")
		requireRenamed(t, w, token, listed, "Published chart")
		requireOutOfReach(t, w, token, beside, "Another chart")
	})
}
