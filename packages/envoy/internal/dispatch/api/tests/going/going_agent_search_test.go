//go:build testhooks

package going_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/websearch"
)

type standInSearch struct {
	asked   []string
	results []websearch.Result
	err     error
}

func (s *standInSearch) Search(_ context.Context, query string) ([]websearch.Result, error) {
	s.asked = append(s.asked, query)
	return s.results, s.err
}

func goingSearchCall(t *testing.T, rig goingReadsRig, run, token string, call int, query string) (agentwire.CallAnswer, error) {
	t.Helper()
	return rig.client.Call(t.Context(), agentwire.CallRequest{Run: run, LeaseToken: token, Step: 1, Call: call,
		Kind: agentwire.KindWebSearch, Query: query})
}

// TestAWebSearchAnswersThePagesItsProviderFound holds the web search to R12: the run's words
// reach the provider the operator configured, and its pages come back as the titles, addresses
// and text the agent reads.
func TestAWebSearchAnswersThePagesItsProviderFound(t *testing.T) {
	t.Parallel()
	provider := &standInSearch{results: []websearch.Result{
		{Title: "The astrolabe", URL: "https://example.com/astrolabe", Text: "An astrolabe measures altitude."},
	}}
	rig := newGoingReadsRigOn(t, testserver.TestServerOptions{WebSearch: provider})
	run, token := rig.working(t, "alice", "what does an astrolabe measure")
	answer, err := goingSearchCall(t, rig, run, token, 1, " astrolabe altitude ")
	if err != nil || answer.Status != http.StatusOK {
		t.Fatalf("the search = %+v, %v; want 200", answer, err)
	}
	var found struct {
		Results []websearch.Result `json:"results"`
	}
	if err := json.Unmarshal(answer.Body, &found); err != nil {
		t.Fatalf("the search's answer %s: %v", answer.Body, err)
	}
	if len(found.Results) != 1 || found.Results[0] != provider.results[0] {
		t.Fatalf("the search answered %+v, want the provider's page", found.Results)
	}
	if len(provider.asked) != 1 || provider.asked[0] != "astrolabe altitude" {
		t.Fatalf("the provider was asked %q, want the run's words", provider.asked)
	}
	if _, err := goingSearchCall(t, rig, run, token, 2, "  "); err == nil {
		t.Error("a search of nothing was answered, want it refused")
	}
}

// TestAServerWithNoWebSearchSaysSoAndKeepsWorking is the rule for a server the operator
// configured no search for, and for one whose service serves no search, such as a model endpoint
// that refuses the search tool: the run is told there is no web search, and its other reads keep
// answering. The control is the search of a server with a provider, above, which answers pages.
func TestAServerWithNoWebSearchSaysSoAndKeepsWorking(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		provider websearch.Provider
	}{
		{name: "no provider is configured"},
		{name: "the service serves no search", provider: &standInSearch{
			err: fmt.Errorf("%w: the model endpoint answered 400 to the search tool", websearch.ErrUnavailable)}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			options := testserver.TestServerOptions{}
			if row.provider != nil {
				options.WebSearch = row.provider
			}
			rig := newGoingReadsRigOn(t, options)
			run, token := rig.working(t, "alice", "what does an astrolabe measure")
			_, err := goingSearchCall(t, rig, run, token, 1, "astrolabe altitude")
			apitest.RequireAgentCode(t, err, apicode.AgentSearchUnavailable.FrameName())
			var refusal *agentwire.Error
			if errors.As(err, &refusal) && refusal.Message != "this server has no web search" {
				t.Errorf("the refusal said %q, want that this server has no web search", refusal.Message)
			}
			answer, err := rig.client.Call(t.Context(), agentwire.CallRequest{Run: run, LeaseToken: token, Step: 1, Call: 2,
				Kind: agentwire.KindRoute, Tool: agentwire.ReadTool, Arguments: apitest.CommandJSON(t, map[string]string{"path": "/api/v2/me"})})
			if err != nil || answer.Status != http.StatusOK {
				t.Fatalf("a read after the search = %+v, %v; want the run to keep working", answer, err)
			}
		})
	}
}

// TestASearchThatFailsIsNotTheEndOfTheSearch holds a provider's failure apart from a service that
// serves no search: the run is told this search failed, not that the server has none.
func TestASearchThatFailsIsNotTheEndOfTheSearch(t *testing.T) {
	t.Parallel()
	rig := newGoingReadsRigOn(t, testserver.TestServerOptions{WebSearch: &standInSearch{err: errors.New("the search answered 503")}})
	run, token := rig.working(t, "alice", "what does an astrolabe measure")
	_, err := goingSearchCall(t, rig, run, token, 1, "astrolabe altitude")
	apitest.RequireAgentCode(t, err, apicode.AgentSearchFailed.FrameName())
	var refusal *agentwire.Error
	if errors.As(err, &refusal) && refusal.Message == "the search answered 503" {
		t.Error("the refusal carried the service's own words, want the server's")
	}
}
