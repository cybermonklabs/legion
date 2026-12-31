//go:build testhooks

package issues_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// TestSpecWriteProvenSessionsSettingStartsOffAndEveryWriteNeedsSettings: a new project answers
// proven_sessions false on its create and on GET /api/v1/projects. Turning the setting on and
// turning it off are both writes of a setting, so each needs the settings scope: the shared token,
// a personal token holding person alone, and broker tokens scoped to the project or to another,
// none of which holds it, are 403 OAUTH_SCOPE_REQUIRED naming settings and change nothing. A
// personal token holding settings alone turns the setting on and its event names the session it
// acts as; a second PUT changes nothing and appends nothing. A personal token holding person and
// settings turns it off, and its event names the person.
func TestSpecWriteProvenSessionsSettingStartsOffAndEveryWriteNeedsSettings(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	const project, writer = "PROVEN", "ses-turns-proven-sessions-on"
	path := "/api/v1/projects/" + project + "/proven-sessions"
	created := rig.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": project, "name": "Proven sessions"})
	if apitest.AnsweredProvenSessions(t, "a person's create of "+project, http.StatusCreated, created) ||
		apitest.DecodeBody[access.CreatedProjectForTest](t, created).ProvenSessions {
		t.Errorf("the create of %s answers proven_sessions true, want false", project)
	}
	requireSetting := func(t *testing.T, what string, want bool, updates int) {
		t.Helper()
		response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v1/projects", nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("%s: list projects: status=%d body=%s", what, response.Code, response.Body.String())
		}
		projects := apitest.DecodeBody[[]model.Project](t, response)
		at := slices.IndexFunc(projects, func(row model.Project) bool { return row.Key == project })
		if at < 0 {
			t.Fatalf("%s: project %s is not in the list: %s", what, project, response.Body.String())
		}
		if apitest.DecodeBody[[]apitest.ProvenSessionsRow](t, response)[at].ProvenSessions == nil {
			t.Fatalf("%s: GET /api/v1/projects lists %s with no proven_sessions: %s", what, project, response.Body.String())
		}
		if listed := projects[at].ProvenSessions; listed != want {
			t.Errorf("%s: GET /api/v1/projects lists %s with proven_sessions %t, want %t", what, project, listed, want)
		}
		if count := apitest.ProjectUpdates(t, rig.Database, project); count != updates {
			t.Errorf("%s: %s holds %d project.updated events, want %d", what, project, count, updates)
		}
	}
	requireWriter := func(t *testing.T, what string, recorded model.Actor, want bool) {
		t.Helper()
		update := apitest.LatestProjectUpdate(t, rig.Database, project)
		if update.Actor.Kind != recorded.Kind || update.Actor.ID != recorded.ID || update.Actor.Proven != recorded.Proven {
			t.Errorf("%s: the project.updated event records %s:%s proven=%t, want %s:%s proven=%t", what,
				update.Actor.Kind, update.Actor.ID, update.Actor.Proven, recorded.Kind, recorded.ID, recorded.Proven)
		}
		if update.ProvenSessions == nil || *update.ProvenSessions != want {
			t.Errorf("%s: the project.updated event carries proven_sessions %v, want %t", what, update.ProvenSessions, want)
		}
	}
	requireRefused := func(t *testing.T, what string, response *httptest.ResponseRecorder) {
		t.Helper()
		if refusal := apitest.DecodeBody[core.ErrorBodyForTest](t, response); response.Code != http.StatusForbidden || refusal.Code != apicode.OAuthScopeRequired.V1Name() ||
			response.Header().Get("WWW-Authenticate") != core.InsufficientScopeChallengeForTest(model.ScopeSettings) {
			t.Errorf("%s: status=%d body=%s, want 403 %s naming settings", what, response.Code, response.Body.String(), apicode.OAuthScopeRequired.V1Name())
		}
	}
	requireSetting(t, "a new project", false, 0)

	caller := testserver.NewBrokerCaller(t)
	const own, other = "a-token-scoped-to-the-project", "a-token-scoped-to-another-project"
	for token, scoped := range map[string]string{own: project, other: "OTHER"} {
		says := apitest.LiveNamedToken(caller.Jkt)
		says.Projects = []string{scoped}
		rig.Broker.Says(token, says)
	}
	personOnly := apitest.MintPersonalToken(t, rig.Handler, apitest.BrokerTestPerson, "a person-scoped token", []string{model.ScopePerson}).Token
	actor := map[string]any{"actor": map[string]any{"kind": "session", "id": writer}}
	for what, send := range map[string]func(t *testing.T) *httptest.ResponseRecorder{
		"the shared token's PUT": func(t *testing.T) *httptest.ResponseRecorder {
			return rig.Serve(apitest.BrokerRequest(t, http.MethodPut, path, actor, "Bearer agent-token", ""))
		},
		"the person-scoped token's PUT": func(t *testing.T) *httptest.ResponseRecorder {
			return rig.Serve(apitest.BrokerRequest(t, http.MethodPut, path, nil, "Bearer "+personOnly, ""))
		},
		"the PUT of a broker token scoped to OTHER": func(t *testing.T) *httptest.ResponseRecorder {
			return rig.Serve(caller.Presenting(t, http.MethodPut, path, other, nil))
		},
		"the PUT of a broker token scoped to " + project: func(t *testing.T) *httptest.ResponseRecorder {
			return rig.Serve(caller.Presenting(t, http.MethodPut, path, own, nil))
		},
	} {
		requireRefused(t, what, send(t))
		requireSetting(t, "after "+what, false, 0)
	}

	settingsOnly := apitest.MintPersonalToken(t, rig.Handler, apitest.BrokerTestPerson, "a settings-scoped token", []string{model.ScopeSettings}).Token
	turnOn := func(t *testing.T) *httptest.ResponseRecorder {
		return rig.Serve(apitest.BrokerRequest(t, http.MethodPut, path, actor, "Bearer "+settingsOnly, ""))
	}
	on := turnOn(t)
	if !apitest.AnsweredProvenSessions(t, "the settings-scoped token's PUT", http.StatusOK, on) || !apitest.DecodeBody[model.Project](t, on).ProvenSessions {
		t.Errorf("the settings-scoped token's PUT answers proven_sessions false, want true")
	}
	requireSetting(t, "after the settings-scoped token's PUT", true, 1)
	apitest.RequireProjectUpdateRecorded(t, rig.Database, project)
	requireWriter(t, "the settings-scoped token's PUT", model.Actor{Kind: "session", ID: writer}, true)
	again := turnOn(t)
	if !apitest.AnsweredProvenSessions(t, "the settings-scoped token's second PUT", http.StatusOK, again) || !apitest.DecodeBody[model.Project](t, again).ProvenSessions {
		t.Errorf("the settings-scoped token's second PUT answers proven_sessions false, want true")
	}
	requireSetting(t, "after the settings-scoped token's second PUT", true, 1)

	for what, send := range map[string]func(t *testing.T) *httptest.ResponseRecorder{
		"the shared token's DELETE": func(t *testing.T) *httptest.ResponseRecorder {
			return rig.Serve(apitest.BrokerRequest(t, http.MethodDelete, path, nil, "Bearer agent-token", ""))
		},
		"the person-scoped token's DELETE": func(t *testing.T) *httptest.ResponseRecorder {
			return rig.Serve(apitest.BrokerRequest(t, http.MethodDelete, path, nil, "Bearer "+personOnly, ""))
		},
		"the DELETE of a broker token scoped to " + project: func(t *testing.T) *httptest.ResponseRecorder {
			return rig.Serve(caller.Presenting(t, http.MethodDelete, path, own, nil))
		},
	} {
		requireRefused(t, what, send(t))
		requireSetting(t, "after "+what, true, 1)
	}

	personal := apitest.MintPersonalToken(t, rig.Handler, apitest.BrokerTestPerson, "a person's settings token", []string{model.ScopePerson, model.ScopeSettings}).Token
	turnOff := rig.Serve(apitest.BrokerRequest(t, http.MethodDelete, path, nil, "Bearer "+personal, ""))
	if apitest.AnsweredProvenSessions(t, "the person's settings token's DELETE", http.StatusOK, turnOff) || apitest.DecodeBody[model.Project](t, turnOff).ProvenSessions {
		t.Errorf("the person's settings token's DELETE answers proven_sessions true, want false")
	}
	requireSetting(t, "after the person's settings token's DELETE", false, 2)
	requireWriter(t, "the person's settings token's DELETE", model.Actor{Kind: "user", ID: apitest.BrokerTestPerson, Proven: true}, false)
}

// TestSpecWriteAGatedStepsEventCarriesTheStoredSetting: the project.updated event a gated-steps
// publication appends carries the project's proven_sessions as the row stores it: false before the
// setting is turned on, and true after it.
func TestSpecWriteAGatedStepsEventCarriesTheStoredSetting(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	const project = "PROVEN"
	apitest.CreateAdviceProject(t, handler, project)
	apitest.PublishGatedSteps(t, handler, project, []string{model.GatedStepSpec})
	if update := apitest.LatestProjectUpdate(t, database, project); update.ProvenSessions == nil || *update.ProvenSessions {
		t.Errorf("with the setting off, the gated-steps event carries proven_sessions %v, want false", update.ProvenSessions)
	}
	if on := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/projects/"+project+"/proven-sessions", nil, "alice"); on.Code != http.StatusOK {
		t.Fatalf("turn %s's setting on: status=%d body=%s", project, on.Code, on.Body.String())
	}
	steps := []string{model.GatedStepCriteria, model.GatedStepSpec}
	apitest.PublishGatedSteps(t, handler, project, steps)
	update := apitest.LatestProjectUpdate(t, database, project)
	if !slices.Equal(update.GatedSteps, steps) {
		t.Fatalf("the last project.updated event carries the gated steps %v, want the %v just published", update.GatedSteps, steps)
	}
	if update.ProvenSessions == nil || !*update.ProvenSessions {
		t.Errorf("with the setting on, the gated-steps event carries proven_sessions %v, want true", update.ProvenSessions)
	}
}

// TestAProjectUpdateCarriesTheDefaultRepositoryItsWriteLeft: the project.updated event of a
// proven-sessions PUT and of a gated-steps publication carries the project's default_repo as the
// row holds it when the write commits: the write reads the row under the project's owner lock,
// which every writer of the row takes first. Each write here waits on that lock, which the test
// holds while it sets the default repository; once the lock is released, the write's event names
// the repository set while it waited.
func TestAProjectUpdateCarriesTheDefaultRepositoryItsWriteLeft(t *testing.T) {
	t.Parallel()
	for _, write := range []struct {
		name string
		body map[string]any
		path string
	}{
		{"a proven-sessions PUT", map[string]any{"actor": apitest.SessionActor()}, "/proven-sessions"},
		{"a gated-steps publication", map[string]any{"steps": []string{model.GatedStepSpec}, "actor": apitest.SessionActor()}, "/gated-steps"},
	} {
		t.Run(write.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			handler, database := testserver.NewTestHandlerWithStore(t)
			writer := testserver.PersonalTokenHolding(t, database, model.ScopeSettings)
			const project = "REPO"
			apitest.CreateAdviceProject(t, handler, project)

			holder, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the holder: %v", err)
			}
			defer func() { _ = holder.Rollback(ctx) }()
			if err := store.LockOwner(ctx, holder, store.ProjectOwner(project)); err != nil {
				t.Fatalf("hold %s's owner lock: %v", project, err)
			}
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				answered <- apitest.AgentRequest(t, handler, http.MethodPut, "/api/v1/projects/"+project+write.path, write.body, writer)
			}()
			if early, answeredEarly, _ := storetest.AwaitOwnerLockWaiter(t, database, write.name, answered); answeredEarly {
				t.Fatalf("%s answered %d %s while this test held %s's owner lock", write.name, early.Code, early.Body.String(), project)
			}
			if _, err := holder.Exec(ctx, `update projects set default_repo = 'acme/widgets' where key = $1`, project); err != nil {
				t.Fatalf("set %s's default repository: %v", project, err)
			}
			if err := holder.Commit(ctx); err != nil {
				t.Fatalf("release %s's owner lock: %v", project, err)
			}
			response := testwait.Receive(t, write.name+"'s answer once the owner lock was released", answered)
			if response.Code != http.StatusOK {
				t.Fatalf("%s: status=%d body=%s", write.name, response.Code, response.Body.String())
			}
			if update := apitest.LatestProjectUpdate(t, database, project); update.DefaultRepo == nil || *update.DefaultRepo != "acme/widgets" {
				t.Errorf("%s's project.updated event carries default_repo %q, want acme/widgets, which the row held when it committed",
					write.name, core.DerefForTest(update.DefaultRepo))
			}
		})
	}
}
