//go:build testhooks

package going_test

import (
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestGoingRunGrantKeepsItsPersonalTokensProjectScope(t *testing.T) {
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	visible, _ := testserver.SeedGoingProject(t, handler, "SCOPE")
	const hiddenTitle = "Another project's protected work"
	hidden := apitest.CreateInteractionIssue(t, handler, "HIDDEN", hiddenTitle, "# Hidden spec\n").Key
	for _, project := range []string{"SCOPE", "HIDDEN"} {
		apitest.AccessWrite(t, database, "make "+project+" private for Alice", func(tx pgx.Tx) error {
			by := model.Actor{Kind: "user", ID: "alice"}
			if _, _, err := access.SetOwner(t.Context(), tx, deps.Events, project, "alice", by); err != nil {
				return err
			}
			_, _, err := access.SetVisibility(t.Context(), tx, deps.Events, project, model.ProjectPrivate, by)
			return err
		})
	}
	for _, issue := range []string{visible, hidden} {
		apitest.RequireTaken(t, "the token's owner reads "+issue,
			apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+issue, nil, "alice"), http.StatusOK)
	}
	minted := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/me/agent-tokens", map[string]any{
		"name": "scoped going writer", "scopes": []string{model.ScopePerson}, "projects": []string{"SCOPE"},
	}, "alice")
	apitest.RequireTaken(t, "mint the project-scoped personal token", minted, http.StatusCreated)
	token := apitest.DecodeBody[apitest.AgentTokenResponse](t, minted).Token
	created := apitest.AgentRequest(t, handler, http.MethodPost, apitest.CommandBarRuns, api.GoingRunInputForTest{Words: "Read my project"}, token)
	apitest.RequireTaken(t, "start a project-scoped run", created, http.StatusCreated)
	id := apitest.DecodeBody[struct{ ID string }](t, created).ID
	caller, err := served.GoingGrantCaller(store.WithSystemWork(t.Context()), id, time.Now().Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if caller.Actor.Credential == nil || !slices.Equal(caller.Actor.Credential.Projects, []string{"SCOPE"}) {
		t.Fatalf("resumed credential = %+v; want the token's one project", caller.Actor.Credential)
	}
	ctx := served.RequestContext(core.WithRequestViewer(t.Context(), caller.Actor))
	var role string
	var issues []string
	if err := served.Deps.Store.Pool.QueryRow(ctx, `select current_user::text,
		coalesce(array_agg(key order by key), '{}') from issues`).Scan(&role, &issues); err != nil {
		t.Fatal(err)
	}
	if role != store.RequestRole || !slices.Equal(issues, []string{visible}) {
		t.Fatalf("resumed unfiltered read = role %q, issues %v; want dispatch_app and [%s]", role, issues, visible)
	}
	const updatedTitle = "Work updated by the resumed scoped run"
	for _, write := range []struct {
		issue string
		rows  int64
	}{{visible, 1}, {hidden, 0}} {
		tag, err := served.Deps.Store.Pool.Exec(ctx, `update issues set title = $2 where key = $1`, write.issue, updatedTitle)
		if err != nil || tag.RowsAffected() != write.rows {
			t.Fatalf("resumed update of %s changed %d rows, %v; want %d", write.issue, tag.RowsAffected(), err, write.rows)
		}
	}
	for _, issue := range []struct{ key, title string }{{visible, updatedTitle}, {hidden, hiddenTitle}} {
		var title string
		if err := database.Pool.QueryRow(t.Context(), `select title from issues where key = $1`, issue.key).Scan(&title); err != nil {
			t.Fatal(err)
		}
		if title != issue.title {
			t.Fatalf("stored title of %s = %q; want %q", issue.key, title, issue.title)
		}
	}
}

func TestGoingRunGrantValidationReadsOnlyItsDeclaredServerReference(t *testing.T) {
	for _, start := range []struct {
		name string
		run  func(t *testing.T, handler http.Handler, database *store.Store) string
	}{
		{"a run started at a browser", func(t *testing.T, handler http.Handler, _ *store.Store) string {
			return apitest.StartCommandBarRun(t, handler, "alice")
		}},
		{"a run started with a personal token", func(t *testing.T, handler http.Handler, database *store.Store) string {
			token := testserver.PersonalTokenHolding(t, database, model.ScopePerson)
			created := apitest.AgentRequest(t, handler, http.MethodPost, apitest.CommandBarRuns, api.GoingRunInputForTest{Words: "What changed?"}, token)
			apitest.RequireTaken(t, "start a run with a personal token", created, http.StatusCreated)
			return apitest.DecodeBody[struct{ ID string }](t, created).ID
		}},
	} {
		t.Run(start.name, func(t *testing.T) {
			handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
			run := start.run(t, handler, database)
			apitest.SeedExec(t, database, "deny requests every personal token", `alter table agent_tokens enable row level security`)
			requests := storetest.Request(t, database)
			ctx := store.WithViewer(t.Context(), store.Viewer{Person: "alice", Open: true})
			ctx = store.WithOwnerRules(ctx, "PUT /going-runs/{id}/plan-review", []store.OwnerRule{store.OwnerReadsGoingRunGrant})
			tx, err := requests.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			assertRequestRole := func() {
				t.Helper()
				var role string
				var tokens int
				if err := tx.QueryRow(ctx, `select current_user::text, (select count(*) from agent_tokens)`).Scan(&role, &tokens); err != nil {
					t.Fatal(err)
				}
				if role != store.RequestRole || tokens != 0 {
					t.Fatalf("the grant's reader runs as %q and reads %d tokens, want %s and none", role, tokens, store.RequestRole)
				}
			}
			assertRequestRole()
			caller, err := served.GoingGrantCallerOn(ctx, tx, run, time.Now().Add(time.Minute), true)
			if err != nil || caller.Actor.Kind != "user" || caller.Actor.ID != "alice" ||
				caller.Actor.Act == nil || caller.Actor.Act.Run != run {
				t.Fatalf("declared grant validation = %+v, %v; want Alice acting for her run", caller.Actor, err)
			}
			assertRequestRole()
			undeclared := store.WithOwnerRules(ctx, "GET /going-runs/{id}", nil)
			if _, err := served.GoingGrantCallerOn(undeclared, tx, run, time.Now().Add(time.Minute), true); !errors.Is(err, store.ErrOwnerRuleNotDeclared) {
				t.Fatalf("undeclared grant validation = %v; want the owner-rule refusal", err)
			}
			if _, err := served.GoingGrantCallerOn(ctx, tx, "00000000-0000-4000-8000-000000000000", time.Now().Add(time.Minute), true); !errors.Is(err, pgx.ErrNoRows) {
				t.Fatalf("missing grant validation = %v; want no admitted run", err)
			}
			assertRequestRole()
		})
	}
}
