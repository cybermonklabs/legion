//go:build testhooks

package projects_test

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestANewIssueGetsItsDefaultAssignee(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.SeedPeople(t, database, "carol")
	apitest.CreateAssigneeProject(t, handler)
	apitest.PutDefaultAssignee(t, handler, "CORE", "carol")
	minted := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/me/agent-tokens",
		map[string]string{"name": "planner"}, "bob")
	if minted.Code != http.StatusCreated {
		t.Fatalf("mint bob's token: status=%d body=%s", minted.Code, minted.Body.String())
	}
	bobsToken := apitest.DecodeBody[apitest.AgentTokenResponse](t, minted).Token
	parent := createSharedTokenIssue(t, handler, map[string]any{
		"project": "CORE", "title": "A parent alice holds", "assignee": "alice",
	})

	for _, step := range []struct {
		step   string
		person string
		create func() apitest.AssigneeIssue
	}{
		{"the assignee the create names", "bob", func() apitest.AssigneeIssue {
			return createSharedTokenIssue(t, handler, map[string]any{
				"project": "CORE", "title": "Named on the create", "assignee": "bob",
			})
		}},
		{"the person who filed it", "alice", func() apitest.AssigneeIssue {
			response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
				"project": "CORE", "title": "Filed by a person",
			}, "alice")
			if response.Code != http.StatusCreated {
				t.Fatalf("create as a person: status=%d body=%s", response.Code, response.Body.String())
			}
			return apitest.DecodeBody[apitest.AssigneeIssue](t, response)
		}},
		{"the person the session acts for", "bob", func() apitest.AssigneeIssue {
			response := apitest.AgentRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
				"project": "CORE", "title": "Filed by bob's session", "actor": apitest.SessionActor(),
			}, bobsToken)
			if response.Code != http.StatusCreated {
				t.Fatalf("create with bob's token: status=%d body=%s", response.Code, response.Body.String())
			}
			return apitest.DecodeBody[apitest.AssigneeIssue](t, response)
		}},
		{"the parent's assignee", "alice", func() apitest.AssigneeIssue {
			return createSharedTokenIssue(t, handler, map[string]any{
				"project": "CORE", "title": "Under a parent", "parent": parent.Key,
			})
		}},
		{"the project's default", "carol", func() apitest.AssigneeIssue {
			return createSharedTokenIssue(t, handler, map[string]any{
				"project": "CORE", "title": "Filed for nobody, under nobody",
			})
		}},
	} {
		t.Run(step.step, func(t *testing.T) {
			created := step.create()
			apitest.ExpectAssignee(t, created.Assignee, step.person)
			read := apitest.DecodeBody[model.Issue](t, apitest.DispatchRequest(t, handler, http.MethodGet,
				"/api/v1/issues/"+created.Key, nil, "alice"))
			apitest.ExpectAssignee(t, read.Assignee, step.person)
		})
	}
}

func TestAParentInAnotherProjectPassesOnNoAssignee(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.SeedPeople(t, database, "carol", "dave")
	for project, person := range map[string]string{"ALPHA": "dave", "BETA": "carol"} {
		if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/projects", map[string]string{
			"key": project, "name": project,
		}, "alice"); response.Code != http.StatusCreated {
			t.Fatalf("create project %s: status=%d body=%s", project, response.Code, response.Body.String())
		}
		apitest.PutDefaultAssignee(t, handler, project, person)
	}
	alphaParent := createSharedTokenIssue(t, handler, map[string]any{
		"project": "ALPHA", "title": "An ALPHA parent bob holds", "assignee": "bob",
	})
	betaParent := createSharedTokenIssue(t, handler, map[string]any{
		"project": "BETA", "title": "A BETA parent bob holds", "assignee": "bob",
	})

	for _, step := range []struct {
		step   string
		person string
		create func() apitest.AssigneeIssue
	}{
		{"a child of another project's parent, filed for nobody", "carol", func() apitest.AssigneeIssue {
			return createSharedTokenIssue(t, handler, map[string]any{
				"project": "BETA", "title": "Under ALPHA's parent", "parent": alphaParent.Key,
			})
		}},
		{"a child of another project's parent, naming a null assignee", "carol", func() apitest.AssigneeIssue {
			return createSharedTokenIssue(t, handler, map[string]any{
				"project": "BETA", "title": "Under ALPHA's parent for null", "parent": alphaParent.Key, "assignee": nil,
			})
		}},
		{"a child of another project's parent, naming its assignee", "alice", func() apitest.AssigneeIssue {
			return createSharedTokenIssue(t, handler, map[string]any{
				"project": "BETA", "title": "Under ALPHA's parent for alice", "parent": alphaParent.Key, "assignee": "alice",
			})
		}},
		{"a child of another project's parent, filed by a person", "alice", func() apitest.AssigneeIssue {
			response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
				"project": "BETA", "title": "Under ALPHA's parent, filed by alice", "parent": alphaParent.Key,
			}, "alice")
			if response.Code != http.StatusCreated {
				t.Fatalf("create as a person: status=%d body=%s", response.Code, response.Body.String())
			}
			return apitest.DecodeBody[apitest.AssigneeIssue](t, response)
		}},
		{"a child of its own project's parent in ALPHA", "bob", func() apitest.AssigneeIssue {
			return createSharedTokenIssue(t, handler, map[string]any{
				"project": "ALPHA", "title": "Under ALPHA's own parent", "parent": alphaParent.Key,
			})
		}},
		{"a child of its own project's parent in BETA", "bob", func() apitest.AssigneeIssue {
			return createSharedTokenIssue(t, handler, map[string]any{
				"project": "BETA", "title": "Under BETA's own parent", "parent": betaParent.Key,
			})
		}},
	} {
		t.Run(step.step, func(t *testing.T) {
			created := step.create()
			apitest.ExpectAssignee(t, created.Assignee, step.person)
			read := apitest.DecodeBody[model.Issue](t, apitest.DispatchRequest(t, handler, http.MethodGet,
				"/api/v1/issues/"+created.Key, nil, "alice"))
			apitest.ExpectAssignee(t, read.Assignee, step.person)
		})
	}
}

func TestACreateNamingNobodyTakesTheDefault(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.SeedPeople(t, database, "carol")
	apitest.CreateAssigneeProject(t, handler)
	apitest.PutDefaultAssignee(t, handler, "CORE", "carol")
	unheldParent := apitest.UnassignIssue(t, handler, createSharedTokenIssue(t, handler, map[string]any{
		"project": "CORE", "title": "Quarterly roadmap",
	}).Key)
	apitest.ExpectAssignee(t, unheldParent.Assignee, "")

	created := map[string]string{}
	for _, step := range []struct {
		step   string
		person string
		create func() apitest.AssigneeIssue
	}{
		{"a session acting for nobody, on a root issue", "carol", func() apitest.AssigneeIssue {
			return createSharedTokenIssue(t, handler, map[string]any{
				"project": "CORE", "title": "Rotate the signing keys", "assignee": nil,
			})
		}},
		{"a person", "alice", func() apitest.AssigneeIssue {
			response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
				"project": "CORE", "title": "Billing export format", "assignee": nil,
			}, "alice")
			if response.Code != http.StatusCreated {
				t.Fatalf("create as a person: status=%d body=%s", response.Code, response.Body.String())
			}
			return apitest.DecodeBody[apitest.AssigneeIssue](t, response)
		}},
		{"a session acting for nobody, under a parent nobody holds", "carol", func() apitest.AssigneeIssue {
			return createSharedTokenIssue(t, handler, map[string]any{
				"project": "CORE", "title": "Hire a second designer", "assignee": nil, "parent": unheldParent.Key,
			})
		}},
	} {
		t.Run(step.step, func(t *testing.T) {
			issue := step.create()
			apitest.ExpectAssignee(t, issue.Assignee, step.person)
			read := apitest.DecodeBody[model.Issue](t, apitest.DispatchRequest(t, handler, http.MethodGet,
				"/api/v1/issues/"+issue.Key, nil, "alice"))
			apitest.ExpectAssignee(t, read.Assignee, step.person)
			created[issue.Key] = step.person
		})
	}

	listed := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?project=CORE", nil, "alice")
	if listed.Code != http.StatusOK {
		t.Fatalf("list issues: status=%d body=%s", listed.Code, listed.Body.String())
	}
	listedAssignees := map[string]*string{}
	for _, summary := range apitest.DecodeBody[[]apitest.AssigneeIssue](t, listed) {
		listedAssignees[summary.Key] = summary.Assignee
	}
	if len(created) != 3 {
		t.Fatalf("created %d issues, want 3: %v", len(created), created)
	}
	for key, person := range created {
		assignee, present := listedAssignees[key]
		if !present {
			t.Fatalf("the listing leaves out %s: %v", key, listedAssignees)
		}
		apitest.ExpectAssignee(t, assignee, person)
	}
}
