//go:build testhooks

package documents_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestASupersededApprovalNamesNoGateOfAHiddenIssue(t *testing.T) {
	t.Parallel()
	const person = apitest.BrokerTestPerson
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{})
	spec := "# Design\n\nThe design, as approved.\n"
	apitest.CreateAdviceProject(t, rig.Handler, "OPEN")
	apitest.CreateAdviceProject(t, rig.Handler, "HIDDEN")
	for _, project := range []string{"OPEN", "HIDDEN"} {
		apitest.PublishGatedSteps(t, rig.Handler, project, []string{model.GatedStepSpec})
	}
	open := testserver.CreateAdviceIssue(t, rig.Handler, "OPEN", "Open design", &spec)
	hidden := testserver.CreateAdviceIssue(t, rig.Handler, "HIDDEN", "Hidden design", &spec)
	for _, issue := range []string{open.Key, hidden.Key} {
		recorded := apitest.PublishDesignGatesResponse(t, rig.Handler, issue, map[string]any{
			"gates": []map[string]any{{"step": model.GatedStepSpec, "artifact_id": open.PrimaryArtifactID}}, "actor": apitest.SessionActor(),
		})
		apitest.RequireTaken(t, issue+" records the open document", recorded, http.StatusOK)
	}
	testserver.SeedMember(t, rig.Database, rig.Deps, person, "full", "")
	testserver.SeedMember(t, rig.Database, rig.Deps, "bob", "full", "")
	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, "HIDDEN")
	other, token := testserver.NewBrokerCaller(t), "token-"+uuid.NewString()
	says := apitest.PersonScopedTokenAnswer(other.Jkt)
	says.Session, says.Projects = "ses-"+uuid.NewString(), []string{"OPEN"}
	rig.Broker.Says(token, says)

	target := "/api/v1/artifacts/" + open.PrimaryArtifactID + "/edits"
	edit := func(line string) map[string]any {
		return map[string]any{"ops": []map[string]any{{"op": "insert", "markdown": line, "after": "end"}}}
	}
	require := func(who string, body string, names bool) {
		t.Helper()
		if !strings.Contains(body, `"superseded_approval"`) || !strings.Contains(body, `"`+open.Key+`"`) || strings.Contains(body, `"`+hidden.Key+`"`) != names {
			t.Errorf("%s: %s\nwant the superseded approval with the gate of %s, and that of %s: %t", who, body, open.Key, hidden.Key, names)
		}
	}
	apitest.ApproveAdviceDocument(t, rig.Handler, open.PrimaryArtifactID)
	outsider := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, target, edit("An outsider's line."), "bob")
	apitest.RequireTaken(t, "an outsider's edit", outsider, http.StatusOK)
	require("an outsider's edit", outsider.Body.String(), false)

	apitest.ApproveAdviceDocument(t, rig.Handler, open.PrimaryArtifactID)
	key := uuid.NewString()
	first := apitest.KeyedRequest(t, rig.Handler, http.MethodPost, target, edit("A member's line."), person, key)
	apitest.RequireTaken(t, "a member's edit", first, http.StatusOK)
	require("a member's edit", first.Body.String(), true)
	again := apitest.KeyedRequest(t, rig.Handler, http.MethodPost, target, edit("A member's line."), person, key)
	if !apitest.Replayed(again) || again.Body.String() != first.Body.String() {
		t.Errorf("the member's repeat answers %d %s, want the first answer %s", again.Code, again.Body.String(), first.Body.String())
	}
	request := other.Presenting(t, http.MethodPost, target, token, edit("A member's line."))
	request.Header.Set(contracts.IdempotencyKeyHeader, key)
	repeated := rig.Serve(request)
	if !apitest.Replayed(repeated) || repeated.Code != http.StatusOK {
		t.Fatalf("the repeat by another agent of the member answers %d %s, want the kept answer", repeated.Code, repeated.Body.String())
	}
	require("the repeat by another agent of the member", repeated.Body.String(), false)
}

func TestARepeatReadsNoDesignGateWhileNoProjectIsPrivate(t *testing.T) {
	t.Parallel()
	trace := &apitest.ListReadStatements{}
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Tracer: trace})
	spec := "# Design\n\nThe design, as approved.\n"
	apitest.CreateAdviceProject(t, rig.Handler, "OPEN")
	apitest.PublishGatedSteps(t, rig.Handler, "OPEN", []string{model.GatedStepSpec})
	issue := testserver.CreateAdviceIssue(t, rig.Handler, "OPEN", "Open design", &spec)
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.BrokerTestPerson, "full", "")
	counted := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rig.Handler.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), apitest.CountedRead{}, true)))
	})
	repeat := func(line string, gate bool) int {
		t.Helper()
		apitest.ApproveAdviceDocument(t, rig.Handler, issue.PrimaryArtifactID)
		target, key := "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", uuid.NewString()
		edit := map[string]any{"ops": []map[string]any{{"op": "insert", "markdown": line, "after": "end"}}}
		first := apitest.KeyedRequest(t, counted, http.MethodPost, target, edit, apitest.BrokerTestPerson, key)
		apitest.RequireTaken(t, line, first, http.StatusOK)
		if body := first.Body.String(); !strings.Contains(body, `"superseded_approval"`) || strings.Contains(body, `"step":"`+model.GatedStepSpec+`"`) != gate {
			t.Fatalf("%s: %s\nwant the superseded approval, with a design gate: %t", line, body, gate)
		}
		if err := api.ServerDepsForTest(rig.Served).Docs.Quiesce(t.Context()); err != nil {
			t.Fatal(err)
		}
		testserver.AwaitBackgroundWrites(t, rig.Served)
		trace.Take()
		again := apitest.KeyedRequest(t, counted, http.MethodPost, target, edit, apitest.BrokerTestPerson, key)
		if !apitest.Replayed(again) || again.Body.String() != first.Body.String() {
			t.Fatalf("the repeat answers %d %s, want the first answer %s", again.Code, again.Body.String(), first.Body.String())
		}
		return len(trace.Take())
	}
	without := repeat("A line before the gate.", false)
	recorded := apitest.PublishDesignGatesResponse(t, rig.Handler, issue.Key, map[string]any{
		"gates": []map[string]any{{"step": model.GatedStepSpec, "artifact_id": issue.PrimaryArtifactID}}, "actor": apitest.SessionActor(),
	})
	apitest.RequireTaken(t, "record the design gate", recorded, http.StatusOK)
	if with := repeat("A line behind the gate.", true); without == 0 || with != without {
		t.Errorf("the repeat sends %d statements for an answer with a design gate, want the %d of one without", with, without)
	}
}
