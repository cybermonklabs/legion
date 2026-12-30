//go:build testhooks

package access_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

// claimantsIn reads who claimed the issue of each ask of an answer that tells it, by the ask's id.
func claimantsIn(t *testing.T, response *httptest.ResponseRecorder) map[string]string {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("an answer with asks: %d %s", response.Code, response.Body)
	}
	claimants := map[string]string{}
	var walk func(encoded json.RawMessage, ask string)
	walk = func(encoded json.RawMessage, ask string) {
		var members map[string]json.RawMessage
		var items []json.RawMessage
		if json.Unmarshal(encoded, &members) == nil {
			var row struct {
				ID       string `json:"id"`
				Question string `json:"question"`
				Ask      struct {
					ID string `json:"id"`
				} `json:"ask"`
				Claimant *string `json:"claimant"`
			}
			_ = json.Unmarshal(encoded, &row)
			switch {
			case row.Question != "":
				ask = row.ID
			case row.Ask.ID != "":
				ask = row.Ask.ID
			}
			if _, tells := members["claimant"]; tells {
				claimants[ask] = "nobody"
				if row.Claimant != nil {
					claimants[ask] = *row.Claimant
				}
			}
			for _, member := range members {
				walk(member, ask)
			}
		} else if json.Unmarshal(encoded, &items) == nil {
			for _, item := range items {
				walk(item, ask)
			}
		}
	}
	walk(response.Body.Bytes(), "")
	return claimants
}

func TestAnAsksClaimantIsNamedOnlyToWhoMaySeeIt(t *testing.T) {
	t.Parallel()
	claimedBy := map[string]string{}
	var asks []string
	openly := map[string]string{}
	assigned := func(w *agentWorld, login string) {
		apitest.SeedExec(t, w.Rig.Database, "assign the issues to "+login, `update issues set assignee = $1 where key = any($2)`, login, []string{w.Seen.Issue, w.SeenWaiting})
	}
	paths := func(w *agentWorld) map[string]string {
		hidden, seen := asks[0], asks[1]
		return map[string]string{
			"an ask of version 1, held by an agent of HIDDEN": "/api/v1/asks/" + hidden,
			"an ask of version 2, held by an agent of HIDDEN": "/api/v2/asks/" + hidden + "?include=thread",
			"an ask of version 1, held by an agent of SEEN":   "/api/v1/asks/" + seen,
			"an ask of version 2, held by an agent of SEEN":   "/api/v2/asks/" + seen + "?include=thread",
			"the asks of an issue in version 1":               "/api/v1/issues/" + w.Seen.Issue + "/asks?thread=1",
			"the asks of an issue in version 2":               "/api/v2/issues/" + w.Seen.Issue + "/asks?include=thread",
			"the Inbox of version 1":                          "/api/v1/inbox",
			"the Inbox of version 2":                          "/api/v2/me/inbox",
		}
	}
	w := newAgentWorld(t, func(w *agentWorld) {
		for issue, agent := range map[string]string{w.Seen.Issue: secretAgent, w.SeenWaiting: seenAgent} {
			w.claimedBy(t, issue, agent)
			ask := apitest.DecodeBody[struct {
				ID string `json:"id"`
			}](t, w.as(t, apitest.SightControl, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{"question": "Which way for " + issue + "?"})).ID
			claimedBy[ask] = agent
		}
		claimedBy[w.Seen.Ask] = secretAgent
		asks = []string{w.Seen.Ask, ""}
		for ask, agent := range claimedBy {
			if agent == seenAgent {
				asks[1] = ask
			}
		}
		assigned(w, apitest.SightControl)
		for name, path := range paths(w) {
			var response *httptest.ResponseRecorder
			if sights, _ := w.questionsOf(func() { response = w.as(t, apitest.SightControl, http.MethodGet, path, nil) }); sights != 0 {
				t.Errorf("%s of a public deployment asks %d times what its reader may be told of agents, want no question", name, sights)
			}
			openly[name] = response.Body.String()
			for ask, claimant := range claimantsIn(t, response) {
				if agent, held := claimedBy[ask]; held && claimant != agent {
					t.Errorf("%s of a public deployment tells that %s claimed the issue of %s, want %s", name, claimant, ask, agent)
				}
			}
		}
	})
	for _, login := range []string{apitest.SightControl, apitest.SightOutsider, apitest.SightRestricted} {
		assigned(w, login)
		for name, path := range paths(w) {
			if login == apitest.SightRestricted && strings.HasPrefix(name, "the Inbox") {
				if response := w.as(t, login, http.MethodGet, path, nil); response.Code != http.StatusForbidden {
					t.Errorf("%s as %s: %d, want 403 for a limited member", name, login, response.Code)
				}
				continue
			}
			var response *httptest.ResponseRecorder
			sights, _ := w.questionsOf(func() { response = w.as(t, login, http.MethodGet, path, nil) })
			claimants := claimantsIn(t, response)
			told := 0
			for ask, claimant := range claimants {
				want := claimedBy[ask]
				if want == "" {
					continue
				}
				told++
				if login != apitest.SightControl && want == secretAgent {
					want = "nobody"
				}
				if claimant != want {
					t.Errorf("%s as %s tells that %s claimed the issue of %s, want %s", name, login, claimant, ask, want)
				}
			}
			if told == 0 {
				t.Errorf("%s as %s tells of no claimant: %s", name, login, response.Body)
			}
			if login == apitest.SightControl && response.Body.String() != openly[name] {
				t.Errorf("%s as who sees the agents: %s, want what a public deployment reads: %s", name, response.Body, openly[name])
			}
			if sights != 1 {
				t.Errorf("%s as %s asks %d times what its reader may be told of agents, want once for the answer", name, login, sights)
			}
		}
	}
}

func TestAnAsksClaimantIsNamedToThePersonItWorksFor(t *testing.T) {
	t.Parallel()
	w := newAgentWorld(t, func(*agentWorld) {})
	w.claimedBy(t, w.Seen.Issue, unplaced)
	for owner, want := range map[string]string{apitest.SightOutsider: unplaced, apitest.SightControl: "nobody"} {
		apitest.SeedExec(t, w.Rig.Database, "the agent works for "+owner, `update issues set claimed_by = claimed_by || jsonb_build_object('owner', $2::text) where key = $1`, w.Seen.Issue, owner)
		for _, path := range []string{"/api/v1/asks/" + w.Seen.Ask, "/api/v2/asks/" + w.Seen.Ask + "?include=thread"} {
			if got := claimantsIn(t, w.as(t, apitest.SightOutsider, http.MethodGet, path, nil))[w.Seen.Ask]; got != want {
				t.Errorf("GET %s as an outsider, claimed by an agent that is in no project and works for %s: %q, want %q", path, owner, got, want)
			}
		}
	}
}
