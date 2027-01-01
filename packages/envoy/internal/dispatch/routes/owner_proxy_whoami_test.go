//go:build testhooks

package routes

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAuthWhoamiNamesTheAuthenticatedPersonalToken(t *testing.T) {
	t.Parallel()
	rig := newAgentBearerRig(t, nil)
	first := rig.mint(t, "first credential", "person", "approve")
	second := rig.mint(t, "second credential", "person", "approve")

	for _, token := range []mintedToken{first, second} {
		request := rig.bearerRequest(http.MethodGet, "/auth/whoami", token.Token, nil)
		request.AddCookie(rig.other)
		response := rig.serve(request)
		var answer struct {
			Login   string `json:"login"`
			TokenID string `json:"token_id"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil || response.Code != http.StatusOK ||
			answer.Login != agentBearerOwner || token.ID == "" || answer.TokenID != token.ID {
			t.Errorf("whoami with a personal token and another person's cookie = %d %+v, want owner %s and token id %s",
				response.Code, answer, agentBearerOwner, token.ID)
		}
	}

	browser := httptest.NewRequest(http.MethodGet, agentBearerOrigin+"/auth/whoami", nil)
	browser.AddCookie(rig.owner)
	if response := rig.serve(browser); response.Code != http.StatusOK || strings.Contains(response.Body.String(), `"token_id"`) {
		t.Errorf("browser whoami = %d %s, want 200 without token_id", response.Code, response.Body)
	}
}
