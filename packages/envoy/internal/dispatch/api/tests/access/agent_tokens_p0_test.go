//go:build testhooks

package access_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestSettingsScopeMustBeExplicitAndCannotBeReadOnly(t *testing.T) {
	t.Parallel()
	mounted := context.WithValue(t.Context(), core.MountKey{}, &core.Mount{Version: core.ApiV2})
	request := httptest.NewRequestWithContext(mounted, http.MethodPost, apitest.AgentTokensPath, nil)
	browser := model.Actor{}
	answer := httptest.NewRecorder()
	explicit := []string{"settings"}
	if scopes, ok := access.TokenScopesForTest(answer, request, browser, &explicit); !ok || !slices.Equal(scopes, explicit) {
		t.Fatalf("explicit settings: %q, accepted=%t, response=%s", scopes, ok, answer.Body.String())
	}
	for _, actor := range []model.Actor{
		browser,
		{Act: &model.ActorAct{Scopes: []string{"person", "p0", "settings"}}},
	} {
		answer := httptest.NewRecorder()
		scopes, ok := access.TokenScopesForTest(answer, request, actor, nil)
		if !ok || slices.Contains(scopes, "settings") || slices.Contains(scopes, "p0") {
			t.Fatalf("implicit scopes=%q accepted=%t, want neither settings nor p0", scopes, ok)
		}
	}
	readOnly := []string{"read", "settings"}
	answer = httptest.NewRecorder()
	if scopes, ok := access.TokenScopesForTest(answer, request, browser, &readOnly); ok || answer.Code != http.StatusBadRequest {
		t.Fatalf("read with settings: %q accepted=%t status=%d", scopes, ok, answer.Code)
	}
}

// TestAMintGivesP0OnlyWhereItsMakerNamesIt: a browser's mint that names no scopes holds person and
// approve, and no p0; one naming person, approve and p0 holds the three; one naming p0 alone holds
// p0 alone. A token holding person, approve and p0 that mints naming no scopes gives person and
// approve, and naming person and p0 gives those two. GET /api/v2/me/agent-tokens lists each token
// with the scopes it holds, p0 among them where it is held.
func TestAMintGivesP0OnlyWhereItsMakerNamesIt(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	holder := testserver.PersonalTokenHolding(t, database, model.ScopePerson, model.ScopeApprove, model.ScopeP0)
	browser, holding := apitest.BrowserSender(handler), apitest.BearerSender(handler, holder)
	for _, mint := range []struct {
		name   string
		by     apitest.TokenSender
		scopes []string
		want   []string
	}{
		{"a browser's mint naming no scopes", browser, nil, []string{model.ScopePerson, model.ScopeApprove}},
		{"a browser's mint naming person, approve and p0", browser,
			[]string{model.ScopePerson, model.ScopeApprove, model.ScopeP0}, []string{model.ScopePerson, model.ScopeApprove, model.ScopeP0}},
		{"a browser's mint naming p0 alone", browser, []string{model.ScopeP0}, []string{model.ScopeP0}},
		{"a mint naming no scopes by a token holding person, approve and p0", holding, nil, []string{model.ScopePerson, model.ScopeApprove}},
		{"a mint naming person and p0 by a token holding person, approve and p0", holding,
			[]string{model.ScopePerson, model.ScopeP0}, []string{model.ScopePerson, model.ScopeP0}},
	} {
		t.Run(mint.name, func(t *testing.T) {
			body := map[string]any{"name": mint.name}
			if mint.scopes != nil {
				body["scopes"] = mint.scopes
			}
			response := mint.by(t, http.MethodPost, apitest.AgentTokensPath, body)
			if response.Code != http.StatusCreated {
				t.Fatalf("status=%d, want 201", response.Code)
			}
			minted := apitest.DecodeTokenAnswer[apitest.AgentTokenResponse](t, response)
			if !slices.Equal(minted.Scopes, mint.want) {
				t.Errorf("the minted token holds %q, want %q", minted.Scopes, mint.want)
			}
			if listed := apitest.ListedTokenScopes(t, handler)[minted.ID]; !slices.Equal(listed, mint.want) {
				t.Errorf("the token list shows the minted token %s holding %q, want %q", minted.ID, listed, mint.want)
			}
		})
	}
	want := []string{model.ScopePerson, model.ScopeApprove, model.ScopeP0}
	if listed := apitest.ListedTokenScopes(t, handler)[apitest.PersonalTokenID(t, database, holder)]; !slices.Equal(listed, want) {
		t.Errorf("the token list shows the token that minted holding %q, want %q", listed, want)
	}
}

// TestACredentialWithoutP0CannotGiveIt: a token holding person and approve, which may mint and
// change its person's tokens, is refused 403 OAUTH_SCOPE_REQUIRED, with the challenge naming p0,
// each time it names p0: a mint, a change of its own scopes, a change of another token, and a
// change of a token that holds p0 already to a set that names p0. After them alice's tokens are
// listed as before, and no token holds p0 that did not.
func TestACredentialWithoutP0CannotGiveIt(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	without := testserver.PersonalTokenHolding(t, database, model.ScopePerson, model.ScopeApprove)
	other := testserver.PersonalTokenHolding(t, database, model.ScopePerson, model.ScopeApprove)
	holding := testserver.PersonalTokenHolding(t, database, model.ScopePerson, model.ScopeApprove, model.ScopeP0)
	withP0 := []string{model.ScopePerson, model.ScopeApprove, model.ScopeP0}
	before := apitest.ListedTokenScopes(t, handler)
	send := apitest.BearerSender(handler, without)
	for _, attempt := range []struct {
		name, method, path string
		body               map[string]any
	}{
		{"its mint naming p0", http.MethodPost, apitest.AgentTokensPath, map[string]any{"name": "a token with p0", "scopes": withP0}},
		{"its change of its own scopes adding p0", http.MethodPatch, apitest.AgentTokensPath + "/" + apitest.PersonalTokenID(t, database, without), map[string]any{"scopes": withP0}},
		{"its change of another token adding p0", http.MethodPatch, apitest.AgentTokensPath + "/" + apitest.PersonalTokenID(t, database, other), map[string]any{"scopes": withP0}},
		{"its change of a token that holds p0 already to a set that names p0", http.MethodPatch, apitest.AgentTokensPath + "/" + apitest.PersonalTokenID(t, database, holding), map[string]any{"scopes": withP0}},
	} {
		t.Run(attempt.name, func(t *testing.T) {
			apitest.RequireP0Refusal(t, send(t, attempt.method, attempt.path, attempt.body))
		})
	}
	apitest.RequireTokensUnchanged(t, handler, before)
}

// TestAChangeOfScopesGivesP0FromACredentialThatHoldsIt: a browser's change of a token holding
// person and approve to a set that adds p0 is taken, and so is the same change of another such
// token by a token holding person, approve and p0. Each answers 200 with the token holding p0, and
// the token list shows p0 on the changed token.
func TestAChangeOfScopesGivesP0FromACredentialThatHoldsIt(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	holder := testserver.PersonalTokenHolding(t, database, model.ScopePerson, model.ScopeApprove, model.ScopeP0)
	want := []string{model.ScopePerson, model.ScopeApprove, model.ScopeP0}
	for _, change := range []struct {
		name string
		by   apitest.TokenSender
	}{
		{"a browser's change", apitest.BrowserSender(handler)},
		{"a change by a token holding person, approve and p0", apitest.BearerSender(handler, holder)},
	} {
		t.Run(change.name, func(t *testing.T) {
			id := apitest.PersonalTokenID(t, database, testserver.PersonalTokenHolding(t, database, model.ScopePerson, model.ScopeApprove))
			response := change.by(t, http.MethodPatch, apitest.AgentTokensPath+"/"+id, map[string]any{"scopes": want})
			if response.Code != http.StatusOK {
				t.Fatalf("status=%d, want 200", response.Code)
			}
			if changed := apitest.DecodeTokenAnswer[apitest.AgentTokenRow](t, response); !slices.Equal(changed.Scopes, want) {
				t.Errorf("the changed token holds %q, want %q", changed.Scopes, want)
			}
			if listed := apitest.ListedTokenScopes(t, handler)[id]; !slices.Equal(listed, want) {
				t.Errorf("the token list shows the changed token %s holding %q, want %q", id, listed, want)
			}
		})
	}
}

// TestReadAndP0NeverShareAToken: a browser's mint naming read and p0, and one naming read, person
// and p0, are 400 TOKEN_SCOPES_INPUT, and so are a change of a read-only token to person and p0 and
// a change of a token that writes to read and p0. No answer is a 500, and alice's tokens are listed
// as before.
func TestReadAndP0NeverShareAToken(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	browser := apitest.BrowserSender(handler)
	writer := apitest.PersonalTokenID(t, database, testserver.PersonalTokenHolding(t, database, model.ScopePerson, model.ScopeApprove))
	minted := browser(t, http.MethodPost, apitest.AgentTokensPath, map[string]any{"name": "a reader", "scopes": []string{model.ScopeRead, model.ScopePerson}})
	if minted.Code != http.StatusCreated {
		t.Fatalf("mint a read-only token as a person: status=%d, want 201", minted.Code)
	}
	reader := apitest.DecodeTokenAnswer[apitest.AgentTokenResponse](t, minted).ID
	before := apitest.ListedTokenScopes(t, handler)
	for _, attempt := range []struct {
		name, method, path string
		body               map[string]any
	}{
		{"a mint naming read and p0", http.MethodPost, apitest.AgentTokensPath,
			map[string]any{"name": "read and p0", "scopes": []string{model.ScopeRead, model.ScopeP0}}},
		{"a mint naming read, person and p0", http.MethodPost, apitest.AgentTokensPath,
			map[string]any{"name": "read, person and p0", "scopes": []string{model.ScopeRead, model.ScopePerson, model.ScopeP0}}},
		{"a change of a read-only token to person and p0", http.MethodPatch, apitest.AgentTokensPath + "/" + reader,
			map[string]any{"scopes": []string{model.ScopePerson, model.ScopeP0}}},
		{"a change of a token that writes to read and p0", http.MethodPatch, apitest.AgentTokensPath + "/" + writer,
			map[string]any{"scopes": []string{model.ScopeRead, model.ScopeP0}}},
	} {
		t.Run(attempt.name, func(t *testing.T) {
			response := browser(t, attempt.method, attempt.path, attempt.body)
			if response.Code >= http.StatusInternalServerError {
				t.Fatalf("status=%d, want 400 and never a 5xx", response.Code)
			}
			apitest.RequireRefused(t, response, http.StatusBadRequest, apicode.TokenScopesInput.Name())
		})
	}
	apitest.RequireTokensUnchanged(t, handler, before)
}
