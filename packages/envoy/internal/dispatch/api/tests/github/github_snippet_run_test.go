//go:build testhooks

package github_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	apigithub "github.com/sjawhar/envoy/internal/dispatch/api/github"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func TestARunOnAPersonalTokenReadsNoSnippetThroughItsPersonsGitHubAccount(t *testing.T) {
	t.Parallel()
	rig := newSnippetAuthorityRig(t, "PRIVATE")
	rig.Connect(t, "alice", 10)
	minted := apitest.DispatchRequest(t, rig.handlers[0], http.MethodPost, "/api/v1/me/agent-tokens",
		map[string]any{"name": "alice's agent", "scopes": []string{model.ScopePerson}}, "alice")
	apitest.RequireTaken(t, "mint alice's token", minted, http.StatusCreated)
	token := apitest.DecodeBody[apitest.AgentTokenResponse](t, minted).Token
	target := apitest.SnippetTarget(apitest.SnippetRepository, apitest.SnippetCommit, "main.go", 10, 12)

	request := apitest.NewDispatchRequest(t, http.MethodGet, target, nil, "")
	request.Header.Set("Authorization", "Bearer "+token)
	direct := httptest.NewRecorder()
	rig.handlers[0].ServeHTTP(direct, request)
	if direct.Code != http.StatusOK {
		t.Fatalf("alice's token reads the snippet: %d %s, want 200", direct.Code, direct.Body)
	}
	var answer apigithub.GitHubSnippetAnswerForTest
	if err := json.Unmarshal(direct.Body.Bytes(), &answer); err != nil {
		t.Fatal(err)
	}
	requireNoSnippet(t, "alice's token by itself", answer, direct.Body.String())

	started := apitest.AgentRequest(t, rig.handlers[0], http.MethodPost, apitest.CommandBarRuns, map[string]string{"words": "What does main.go say?"}, token)
	apitest.RequireTaken(t, "start a run with alice's token", started, http.StatusCreated)
	run := apitest.DecodeBody[struct{ ID string }](t, started).ID
	listener, err := api.ServerListenAgentAtItsDirectoryForTest(rig.servers[0], "")
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })
	client := agentwire.Client{Path: listener.Path(), Secret: listener.Secret()}
	claim, err := client.Claim(t.Context(), agentwire.ClaimRequest{Instance: "token-snippet"})
	if err != nil || claim.Run == nil || claim.Run.ID != run {
		t.Fatalf("claim the run of alice's token: %+v, %v", claim.Run, err)
	}
	read, err := client.Call(t.Context(), agentwire.CallRequest{
		Run: run, LeaseToken: claim.Run.LeaseToken, Kind: agentwire.KindRoute, Tool: agentwire.ToolDispatch,
		Arguments: apitest.ReadCall(t, target),
	})
	if err != nil {
		t.Fatalf("alice's token reads the snippet in its run: %v", err)
	}
	if read.Status != http.StatusOK {
		t.Fatalf("alice's token reads the snippet in its run: %d %s, want 200", read.Status, read.Body)
	}
	answer = apigithub.GitHubSnippetAnswerForTest{}
	if err := json.Unmarshal(read.Body, &answer); err != nil {
		t.Fatal(err)
	}
	requireNoSnippet(t, "alice's token in its run", answer, string(read.Body))
}
