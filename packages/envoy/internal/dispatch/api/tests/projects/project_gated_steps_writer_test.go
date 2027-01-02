//go:build testhooks

package projects_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type gatedStepsWrite struct {
	name   string
	sendAs func(t *testing.T, writer apitest.LegionCredential, project string, steps []string) *httptest.ResponseRecorder
}

var gatedStepsWrites = []gatedStepsWrite{
	{"PUT /api/v1/projects/{key}/gated-steps", func(t *testing.T, writer apitest.LegionCredential, project string, steps []string) *httptest.ResponseRecorder {
		return writer.Send(t, http.MethodPut, "/api/v1/projects/"+project+"/gated-steps", map[string]any{"steps": steps})
	}},
	{"PATCH /api/v2/projects/{key}", func(t *testing.T, writer apitest.LegionCredential, project string, steps []string) *httptest.ResponseRecorder {
		return writer.Send(t, http.MethodPatch, "/api/v2/projects/"+project, map[string]any{"gated_steps": steps})
	}},
}

func storedSettings(t *testing.T, rig *testserver.LegionStatusRig) string {
	t.Helper()
	return apitest.StoredText(t, rig.Database, "the project and its events", `select jsonb_build_object(
		'project', (select to_jsonb(p) from projects p where p.key = $1),
		'events', (select count(*) from events e where e.project_key = $1))::text`, apitest.BrokerTestProject)
}

func signedIn(rig *testserver.LegionStatusRig, login string) apitest.LegionCredential {
	return apitest.LegionCredential{Name: login, Send: func(t *testing.T, method, path string, body map[string]any) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, rig.Handler, method, path, body, login)
	}}
}

func TestOnlyTheProjectsDaemonWritesGatedSteps(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLegionStatusRig(t)
	daemon := rig.Credential(t, apitest.LegionDaemonToken)
	held := []string{model.GatedStepSpec}
	for _, write := range gatedStepsWrites {
		for _, steps := range [][]string{{model.GatedStepCriteria, model.GatedStepSpec}, {}, held} {
			apitest.RequireTaken(t, write.name+" as the daemon", write.sendAs(t, daemon, apitest.BrokerTestProject, steps), http.StatusOK)
			if listed := apitest.ListedGatedSteps(t, rig.Handler, apitest.BrokerTestProject); strings.Join(listed, " ") != strings.Join(steps, " ") {
				t.Fatalf("%s: after the daemon published %v the project gates %v", write.name, steps, listed)
			}
		}
	}
	before, writers := storedSettings(t, rig), rig.RivalsOfTheDaemon(t)
	for _, write := range gatedStepsWrites {
		requireRefused := func(writer apitest.LegionCredential, steps []string) {
			t.Run(write.name+" "+writer.Name+" ["+strings.Join(steps, " ")+"]", func(t *testing.T) {
				code := "STEP_WRITER"
				if writer.Verdict == apitest.LegionRefusedFirst {
					code = writer.Code
				}
				apitest.RequireRefused(t, write.sendAs(t, writer, apitest.BrokerTestProject, steps), http.StatusForbidden, code)
				if after := storedSettings(t, rig); after != before {
					t.Errorf("the refused write left %s, want %s", after, before)
				}
			})
		}
		for _, writer := range writers {
			requireRefused(writer, []string{model.GatedStepCriteria})
		}
		requireRefused(signedIn(rig, apitest.BrokerTestPerson), []string{})
		requireRefused(signedIn(rig, apitest.BrokerTestPerson), held)
	}
}

func TestARepeatOfAGatedStepsWriteIsJudgedAsTheWriteIs(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLegionStatusRig(t)
	caller := testserver.NewBrokerCaller(t)
	const path = "/api/v2/projects/" + apitest.BrokerTestProject
	daemon, other := testserver.LiveDaemonTokenOf(caller.Jkt, apitest.BrokerTestProject), apitest.LiveNamedToken(caller.Jkt)
	unscoped := daemon
	unscoped.Scope = other.Scope
	signed := func(token string, answer ciphertoken.Introspection) func(map[string]any) *http.Request {
		rig.Broker.Says(token, answer)
		return func(body map[string]any) *http.Request {
			return caller.Presenting(t, http.MethodPatch, path, token, body)
		}
	}
	asDaemon := signed("the-daemon", daemon)
	for name, rival := range map[string]func(map[string]any) *http.Request{
		"the-session-without-its-scope": signed("without-its-scope", unscoped),
		"another-session-of-the-person": signed("another-session", other),
		"the-person-at-the-browser": func(body map[string]any) *http.Request {
			return apitest.NewDispatchRequest(t, http.MethodPatch, path, body, apitest.BrokerTestPerson)
		},
	} {
		t.Run(name, func(t *testing.T) {
			send := func(writer func(map[string]any) *http.Request, key string, steps ...string) *httptest.ResponseRecorder {
				request := writer(map[string]any{"gated_steps": steps})
				request.Header.Set(contracts.IdempotencyKeyHeader, key+"-"+name)
				return rig.Serve(request)
			}
			first := send(asDaemon, "the-daemons-first", model.GatedStepSpec)
			apitest.RequireTaken(t, "the daemon's write", first, http.StatusOK)
			next := send(asDaemon, "the-daemons-next", model.GatedStepCriteria, model.GatedStepSpec)
			apitest.RequireTaken(t, "the daemon's next write", next, http.StatusOK)
			before := storedSettings(t, rig)
			apitest.RequireRefused(t, send(rival, "the-daemons-first", model.GatedStepSpec), http.StatusForbidden, "STEP_WRITER")
			if after := storedSettings(t, rig); after != before {
				t.Errorf("the refused repeat left %s, want %s", after, before)
			}
			if again := send(asDaemon, "the-daemons-first", model.GatedStepSpec); !apitest.Replayed(again) || again.Body.String() != first.Body.String() {
				t.Errorf("after the refused repeat the daemon's repeat answers %d %s, want its first answer %s", again.Code, again.Body.String(), first.Body.String())
			}
			apitest.RequireRefused(t, send(rival, "the-rivals-first", model.GatedStepSpec), http.StatusForbidden, "STEP_WRITER")
			apitest.RequireTaken(t, "the daemon's write under the key of a refused one", send(asDaemon, "the-rivals-first", model.GatedStepSpec), http.StatusOK)
		})
	}
}

func TestAProjectPatchRefusedForItsGatedStepsWritesNothingElse(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLegionStatusRig(t)
	path, person := "/api/v2/projects/"+apitest.BrokerTestProject, signedIn(rig, apitest.BrokerTestPerson)
	for _, beside := range []struct {
		member string
		value  any
	}{{"default_assignee", apitest.BrokerTestPerson}, {"proven_sessions", true}, {"default_repository", "acme/widgets"}} {
		before := storedSettings(t, rig)
		apitest.RequireRefused(t, person.Send(t, http.MethodPatch, path, map[string]any{beside.member: beside.value, "gated_steps": []string{}}), http.StatusForbidden, "STEP_WRITER")
		if after := storedSettings(t, rig); after != before {
			t.Errorf("the refused patch of %s left %s, want %s", beside.member, after, before)
		}
		apitest.RequireTaken(t, "a patch of "+beside.member+" whose gated_steps is null",
			person.Send(t, http.MethodPatch, path, map[string]any{beside.member: beside.value, "gated_steps": nil}), http.StatusOK)
		if after := storedSettings(t, rig); after == before {
			t.Errorf("the patch of %s beside a null gated_steps changed nothing", beside.member)
		}
	}
	apitest.RequireRefused(t, person.Send(t, http.MethodPatch, path, map[string]any{"gated_steps": nil}), http.StatusBadRequest, "INVALID_PROJECT")
}

func TestALimitedMemberWritesNoGatedSteps(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLegionStatusRig(t)
	const limited = "limited@example.com"
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.BrokerTestPerson, "full", "")
	testserver.SeedMember(t, rig.Database, rig.Deps, limited, "restricted", "")
	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, apitest.BrokerTestProject)
	testserver.SeedMember(t, rig.Database, rig.Deps, limited, "restricted", apitest.BrokerTestProject)
	before := storedSettings(t, rig)
	for _, write := range gatedStepsWrites {
		apitest.RequireRefused(t, write.sendAs(t, signedIn(rig, limited), apitest.BrokerTestProject, []string{}), http.StatusForbidden, "RESTRICTED_MEMBER")
		if after := storedSettings(t, rig); after != before {
			t.Errorf("%s: the refused write left %s, want %s", write.name, after, before)
		}
	}
}

func TestAGatedStepsWriteTellsNothingOfAProjectItsWriterDoesNotSee(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLegionStatusRig(t)
	const outsider, missing = "outsider@example.com", "MISSING"
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.BrokerTestPerson, "full", "")
	testserver.SeedMember(t, rig.Database, rig.Deps, outsider, "full", "")
	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, apitest.BrokerTestProject)
	for _, write := range gatedStepsWrites {
		hidden := write.sendAs(t, signedIn(rig, outsider), apitest.BrokerTestProject, []string{})
		apitest.RequireRefused(t, hidden, http.StatusNotFound, "PROJECT_NOT_FOUND")
		none := write.sendAs(t, signedIn(rig, outsider), missing, []string{})
		if got, want := strings.ReplaceAll(hidden.Body.String(), apitest.BrokerTestProject, "KEY"), strings.ReplaceAll(none.Body.String(), missing, "KEY"); got != want {
			t.Errorf("%s: a hidden project answers %s, want the answer of a key that no project has, %s", write.name, got, want)
		}
	}
}
