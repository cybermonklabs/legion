//go:build testhooks

package access_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/routedrives"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
)

func TestAnIssuesRoleHoldersLeaveOutAnAgentThatTheReaderDoesNotSee(t *testing.T) {
	t.Parallel()
	const first, tester = "session-in-seen-0008", "session-in-seen-0009"
	f := routedrives.NewSightFixture(t)
	for _, session := range []string{first, tester} {
		apitest.SeedSession(t, f.Rig.Database, session, f.Seen.Key)
	}
	type holder struct{ Role, Session string }
	type holders struct{ Holders []holder }
	type legion struct {
		Role       string
		RoleToken  string `json:"role_token"`
		ReplacedBy string `json:"replaced_by"`
	}
	type agent struct {
		SessionID string `json:"session_id"`
		Legion    *legion
	}
	read := func(t *testing.T, login, path string, answer any) {
		t.Helper()
		response := apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, strings.Replace(path, "%", f.Seen.Issue, 1), nil, login)
		apitest.WantStatus(t, login+" reads "+path, response, http.StatusOK)
		if err := json.Unmarshal(response.Body.Bytes(), answer); err != nil {
			t.Fatalf("%s reads %s: %v", login, path, err)
		}
	}
	hidden := f.HiddenSession
	byName, place := testserver.ClaimTokenOf(f.Seen.Issue, "architect"), testserver.ClaimTokenOf(f.Seen.Issue, "place-3")
	for _, published := range []struct {
		name            string
		set             []legionkit.IssueRoleHolderSetEntryForTest
		each, one       map[string][]holder
		heldAndReplaced map[string][]string
		address, typed  map[string]string
	}{
		{
			name: "both hold one role",
			set: []legionkit.IssueRoleHolderSetEntryForTest{
				{Role: "architect", Session: first, Claim: byName}, {Role: "architect", Session: hidden, Claim: place}, {Role: "tester", Session: tester},
			},
			each: map[string][]holder{
				apitest.SightOutsider: {{"architect", first}, {"tester", tester}},
				apitest.SightControl:  {{"architect", first}, {"architect", hidden}, {"tester", tester}},
			},
			one: map[string][]holder{
				apitest.SightOutsider: {{"architect", first}, {"tester", tester}},
				apitest.SightControl:  {{"architect", hidden}, {"tester", tester}},
			},
			heldAndReplaced: map[string][]string{
				apitest.SightOutsider: {first + " architect", tester + " tester"},
				apitest.SightControl:  {first + " architect", hidden + " architect", tester + " tester"},
			},
			address: map[string]string{apitest.SightOutsider: byName, apitest.SightControl: place},
			typed:   map[string]string{apitest.SightOutsider: byName, apitest.SightControl: byName},
		},
		{
			name: "the hidden agent holds it alone",
			set:  []legionkit.IssueRoleHolderSetEntryForTest{{Role: "architect", Session: hidden, Claim: place}, {Role: "tester", Session: tester}},
			each: map[string][]holder{
				apitest.SightOutsider: {{"tester", tester}},
				apitest.SightControl:  {{"architect", hidden}, {"tester", tester}},
			},
			one: map[string][]holder{
				apitest.SightOutsider: {{"tester", tester}},
				apitest.SightControl:  {{"architect", hidden}, {"tester", tester}},
			},
			heldAndReplaced: map[string][]string{
				apitest.SightOutsider: {first + " architect", tester + " tester"},
				apitest.SightControl:  {first + " architect, then " + hidden, hidden + " architect", tester + " tester"},
			},
			address: map[string]string{apitest.SightOutsider: byName, apitest.SightControl: place},
			typed:   map[string]string{apitest.SightOutsider: byName, apitest.SightControl: place},
		},
	} {
		testserver.PublishRoleHolderSessionSet(t, f.Rig.Handler, f.Seen.Issue, []legionkit.IssueRoleHolderSetEntryForTest{{Role: "architect", Session: first}})
		testserver.PublishRoleHolderSessionSet(t, f.Rig.Handler, f.Seen.Issue, published.set)
		for _, login := range []string{apitest.SightOutsider, apitest.SightControl} {
			t.Run(published.name+", to "+login, func(t *testing.T) {
				for path, want := range map[string]map[string][]holder{
					"/api/v1/issues/%/role-holders":            published.one,
					"/api/v2/issues/%/role-holder-set":         published.one,
					"/api/v2/issues/%/role-holder-session-set": published.each,
					"/api/v2/issues/%/runs":                    published.each,
				} {
					var got holders
					read(t, login, path, &got)
					if !slices.Equal(got.Holders, want[login]) {
						t.Errorf("%s answers the holders %v, want %v", path, got.Holders, want[login])
					}
				}
				for path, list := range map[string]string{"/api/v1/issues/%/collaborators": "agents", "/api/v2/issues/%/collaborators?limit=200": "items"} {
					var answer map[string]json.RawMessage
					read(t, login, path, &answer)
					var agents []agent
					if err := json.Unmarshal(answer[list], &agents); err != nil {
						t.Fatalf("read %s of %s: %v", list, path, err)
					}
					got := []string{}
					for _, agent := range agents {
						if agent.Legion == nil {
							continue
						}
						held := agent.SessionID + " " + agent.Legion.Role
						if agent.Legion.Role == "architect" && agent.Legion.RoleToken != published.address[login] {
							t.Errorf("%s gives %s the address %s of architect, want %s", path, agent.SessionID, agent.Legion.RoleToken, published.address[login])
						}
						if agent.Legion.ReplacedBy != "" {
							held += ", then " + agent.Legion.ReplacedBy
						}
						got = append(got, held)
					}
					slices.Sort(got)
					want := slices.Sorted(slices.Values(published.heldAndReplaced[login]))
					if !slices.Equal(got, want) {
						t.Errorf("%s lists the role holders %q, want %q", path, got, want)
					}
				}
				written := apitest.DecodeMentionedComment(t, apitest.DispatchRequest(t, f.Rig.Handler, http.MethodPost, "/api/v1/issues/"+f.Seen.Issue+"/comments",
					map[string]any{"body": "To the architect.", "mentions": []map[string]any{{"target": "role:" + byName}}}, login))
				if len(written.Mentions) != 1 || written.Mentions[0].Target != "role:"+published.typed[login] {
					t.Errorf("a comment to role:%s has the mentions %+v, want role:%s", byName, written.Mentions, published.typed[login])
				}
			})
		}
	}
}
