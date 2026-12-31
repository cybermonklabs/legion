//go:build testhooks

package access_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type revokedTokenRow struct {
	ID        string     `json:"id"`
	RevokedAt *time.Time `json:"revoked_at"`
	RevokedBy *string    `json:"revoked_by"`
}

func (row revokedTokenRow) String() string {
	at, by := "never", "nobody"
	if row.RevokedAt != nil {
		at = row.RevokedAt.Format(time.RFC3339Nano)
	}
	if row.RevokedBy != nil {
		by = *row.RevokedBy
	}
	return "token " + row.ID + " revoked at " + at + " by " + by
}

// Administrator status belongs to the serving process, while request keys belong to the person
// in the shared database. A saved success must not outlive that process's current authorization.
// Holding the identity cache's clock still makes a token's next request depend on invalidation.
func TestAnAdministratorRevokesAnyPersonsToken(t *testing.T) {
	t.Parallel()
	const missing = "00000000-0000-0000-0000-000000000000"
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{
		Admins: []string{apitest.AccessAdmin}, IdentityCache: identity.NewCache(clocktest.New(time.Now())),
	})
	f := testserver.AccessFixture{Handler: rig.Handler, Database: rig.Database, Deps: rig.Deps}
	for email, kind := range map[string]string{apitest.AccessOwner: "full", apitest.AccessAdmin: "full", apitest.AccessFull: "full", apitest.AccessRestricted: "restricted"} {
		testserver.SeedMember(t, f.Database, f.Deps, email, kind, "")
	}
	f.Project(t, "LISTED")

	mint := func(t *testing.T, person string, projects []string, scopes ...string) apitest.AgentTokenResponse {
		t.Helper()
		body := map[string]any{"name": "a token", "scopes": scopes}
		if projects != nil {
			body["projects"] = projects
		}
		minted := f.Send(t, http.MethodPost, "/api/v2/me/agent-tokens", body, person)
		apitest.WantAccess(t, person+" mints a token", minted, http.StatusCreated, apicode.Code{})
		return apitest.DecodeBody[apitest.AgentTokenResponse](t, minted)
	}
	whoami := func(t *testing.T, token string) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.AgentRequest(t, f.Handler, http.MethodGet, "/api/v1/whoami", nil, token)
	}
	listed := func(t *testing.T, id string) revokedTokenRow {
		t.Helper()
		answer := f.Send(t, http.MethodGet, "/api/v2/me/agent-tokens", nil, apitest.AccessFull)
		apitest.WantAccess(t, "the owner lists their tokens", answer, http.StatusOK, apicode.Code{})
		for _, row := range apitest.DecodeBody[struct {
			Items []revokedTokenRow `json:"items"`
		}](t, answer).Items {
			if row.ID == id {
				return row
			}
		}
		t.Fatalf("the owner's list holds no token %s: %s", id, answer.Body.String())
		return revokedTokenRow{}
	}
	ownerRevokes := func(t *testing.T, id string) {
		t.Helper()
		apitest.WantAccess(t, "the owner's own revoke", f.Send(t, http.MethodDelete, "/api/v2/me/agent-tokens/"+id, nil, apitest.AccessFull),
			http.StatusNoContent, apicode.Code{})
	}

	type revoke func(t *testing.T, id string) *httptest.ResponseRecorder
	browser := func(person string) revoke {
		return func(t *testing.T, id string) *httptest.ResponseRecorder {
			return f.Send(t, http.MethodDelete, "/api/v2/agent-tokens/"+id, nil, person)
		}
	}
	bearing := func(token string) revoke {
		return func(t *testing.T, id string) *httptest.ResponseRecorder {
			return apitest.AgentRequest(t, f.Handler, http.MethodDelete, "/api/v2/agent-tokens/"+id, nil, token)
		}
	}
	boxSignIn := func(person string, projects ...string) revoke {
		caller := testserver.NewBrokerCaller(t)
		token, answer := person+"'s confirmed box sign-in, listing "+strings.Join(projects, " "), apitest.SignInApproveAnswer(caller.Jkt)
		answer.Person, answer.Session, answer.Projects = person, strings.Join(append([]string{"ses_revoke", strings.SplitN(person, "@", 2)[0]}, projects...), "_"), projects
		rig.Broker.Says(token, answer)
		return func(t *testing.T, id string) *httptest.ResponseRecorder {
			return rig.Serve(caller.Presenting(t, http.MethodDelete, "/api/v2/agent-tokens/"+id, token, nil))
		}
	}
	approveOnly := func(person string) revoke {
		caller := testserver.NewBrokerCaller(t)
		token, answer := person+"'s approve-only token", apitest.ApproveOnlyAnswer(caller.Jkt)
		answer.Person, answer.Session = person, "ses_approve_"+strings.SplitN(person, "@", 2)[0]
		rig.Broker.Says(token, answer)
		return func(t *testing.T, id string) *httptest.ResponseRecorder {
			return rig.Serve(caller.Presenting(t, http.MethodDelete, "/api/v2/agent-tokens/"+id, token, nil))
		}
	}
	personToken := func(person string, projects []string, scopes ...string) revoke {
		return bearing(mint(t, person, projects, scopes...).Token)
	}

	kinds := []struct {
		name          string
		scopes        []string
		earlierRevoke string
	}{
		{"a writing token", []string{model.ScopePerson}, `update agent_tokens set revoked_at = now() where id = $1`},
		{"a read-only token", []string{model.ScopeRead, model.ScopePerson}, `update agent_read_tokens set revoked_at = now() where id = $1`},
	}
	atABrowser := browser(apitest.AccessAdmin)

	for name, revokes := range map[string]revoke{
		"at a browser":                          atABrowser,
		"with a token that lists no project":    personToken(apitest.AccessAdmin, nil, model.ScopePerson, model.ScopeApprove),
		"with a confirmed sign-in of their box": boxSignIn(apitest.AccessAdmin),
	} {
		for _, kind := range kinds {
			t.Run("the administrator "+name+" revokes "+kind.name, func(t *testing.T) {
				token := mint(t, apitest.AccessFull, nil, kind.scopes...)
				apitest.WantAccess(t, "the token before its revoke", whoami(t, token.Token), http.StatusOK, apicode.Code{})
				apitest.WantAccess(t, "the revoke", revokes(t, strings.ToUpper(token.ID)), http.StatusNoContent, apicode.Code{})
				apitest.WantAccess(t, "the token's next request", whoami(t, token.Token), http.StatusUnauthorized, apicode.TokenRevoked)
				first := listed(t, token.ID)
				if first.RevokedAt == nil || first.RevokedAt.Before(token.CreatedAt) || first.RevokedBy == nil || *first.RevokedBy != apitest.AccessAdmin {
					t.Fatalf("the owner's list after the revoke: %+v, want it revoked by %s after its mint at %s", first, apitest.AccessAdmin, token.CreatedAt)
				}
				ownerRevokes(t, token.ID)
				again := listed(t, token.ID)
				if again.RevokedAt == nil || !again.RevokedAt.Equal(*first.RevokedAt) || again.RevokedBy == nil || *again.RevokedBy != apitest.AccessAdmin {
					t.Errorf("after the owner's own revoke of it: %+v, want the first revoke kept, %+v", again, first)
				}
			})
		}
	}

	t.Run("a saved revoke is authorized on each server", func(t *testing.T) {
		other, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: f.Database, Admins: []string{apitest.AccessOwner}})
		revokeOn := func(t *testing.T, handler http.Handler, id, key, credential string) *httptest.ResponseRecorder {
			t.Helper()
			request := apitest.NewDispatchRequest(t, http.MethodDelete, "/api/v2/agent-tokens/"+id, nil, "")
			if credential == "" {
				request.Header.Set("X-Dispatch-User", apitest.AccessAdmin)
			} else {
				request.Header.Set("Authorization", "Bearer "+credential)
			}
			request.Header.Set(contracts.IdempotencyKeyHeader, key)
			answer := httptest.NewRecorder()
			handler.ServeHTTP(answer, request)
			return answer
		}
		listing := mint(t, apitest.AccessAdmin, []string{"LISTED"}, model.ScopePerson, model.ScopeApprove).Token
		for name, credential := range map[string]string{
			"at a browser":          "",
			"with a personal token": mint(t, apitest.AccessAdmin, nil, model.ScopePerson, model.ScopeApprove).Token,
		} {
			for _, kind := range kinds {
				t.Run(name+"/"+kind.name, func(t *testing.T) {
					token := mint(t, apitest.AccessFull, nil, kind.scopes...)
					key := "admin-revoke-" + token.ID
					first := revokeOn(t, f.Handler, token.ID, key, credential)
					apitest.WantAccess(t, "the administrator's first keyed revoke", first, http.StatusNoContent, apicode.Code{})
					if apitest.Replayed(first) {
						t.Fatal("the first keyed revoke replayed an answer")
					}

					denied := revokeOn(t, other, token.ID, key, credential)
					absent := revokeOn(t, other, missing, key+"-missing", credential)
					apitest.WantAccess(t, "the same person's saved revoke on a server where they are no administrator", denied,
						http.StatusNotFound, apicode.AgentTokenNotFound)
					apitest.WantAccess(t, "the same person's missing token on that server", absent, http.StatusNotFound, apicode.AgentTokenNotFound)
					if denied.Code != absent.Code || denied.Body.String() != strings.ReplaceAll(absent.Body.String(), missing, token.ID) {
						t.Errorf("the saved revoke: %d %s; a missing token: %d %s; want one answer",
							denied.Code, denied.Body.String(), absent.Code, absent.Body.String())
					}
					if apitest.Replayed(denied) {
						t.Error("the server replayed a saved answer for a person it no longer names as an administrator")
					}
					narrow := revokeOn(t, f.Handler, token.ID, key, listing)
					apitest.WantAccess(t, "the same administrator's saved revoke with a token that lists a project", narrow,
						http.StatusNotFound, apicode.AgentTokenNotFound)
					if apitest.Replayed(narrow) {
						t.Error("the server replayed a saved answer for a credential that lists a project")
					}

					again := revokeOn(t, f.Handler, token.ID, key, credential)
					apitest.WantAccess(t, "the administrator's repeat after the other server refused it", again, http.StatusNoContent, apicode.Code{})
					if !apitest.Replayed(again) {
						t.Fatal("the administrator's same-key repeat did not replay its saved success")
					}
				})
			}
		}
	})

	for _, kind := range kinds {
		t.Run("the owner's own revoke of "+kind.name+" names the owner, and an administrator's after it changes nothing", func(t *testing.T) {
			token := mint(t, apitest.AccessFull, nil, kind.scopes...)
			ownerRevokes(t, token.ID)
			first := listed(t, token.ID)
			if first.RevokedAt == nil || first.RevokedBy == nil || *first.RevokedBy != apitest.AccessFull {
				t.Fatalf("the owner's list after their own revoke: %+v, want it revoked by %s", first, apitest.AccessFull)
			}
			apitest.WantAccess(t, "the administrator's revoke after it", atABrowser(t, token.ID), http.StatusNoContent, apicode.Code{})
			again := listed(t, token.ID)
			if again.RevokedAt == nil || !again.RevokedAt.Equal(*first.RevokedAt) || again.RevokedBy == nil || *again.RevokedBy != apitest.AccessFull {
				t.Errorf("after the administrator's revoke: %+v, want the owner's kept, %+v", again, first)
			}
		})

		t.Run(kind.name+" that a build without the column revoked still names nobody", func(t *testing.T) {
			token := mint(t, apitest.AccessFull, nil, kind.scopes...)
			apitest.SeedExec(t, f.Database, "revoke "+kind.name+" as an earlier build does", kind.earlierRevoke, token.ID)
			first := listed(t, token.ID)
			if first.RevokedAt == nil || first.RevokedBy != nil {
				t.Fatalf("the owner's list after an earlier build's revoke: %+v, want it revoked by nobody named", first)
			}
			apitest.WantAccess(t, "the administrator's revoke after it", atABrowser(t, token.ID), http.StatusNoContent, apicode.Code{})
			again := listed(t, token.ID)
			if again.RevokedAt == nil || !again.RevokedAt.Equal(*first.RevokedAt) || again.RevokedBy != nil {
				t.Errorf("after the administrator's revoke: %+v, want the earlier build's kept, %+v", again, first)
			}
		})
	}

	refuses := func(t *testing.T, revokes revoke, status int, code apicode.Code) {
		t.Helper()
		for _, kind := range kinds {
			token := mint(t, apitest.AccessFull, nil, kind.scopes...)
			apitest.WantAccess(t, kind.name+" before the refused revoke", whoami(t, token.Token), http.StatusOK, apicode.Code{})
			held, absent := revokes(t, token.ID), revokes(t, missing)
			apitest.WantAccess(t, "the revoke of "+kind.name, held, status, code)
			if held.Code != absent.Code || held.Body.String() != strings.ReplaceAll(absent.Body.String(), missing, token.ID) {
				t.Errorf("the revoke of %s: %d %s; of a missing one: %d %s; want one answer",
					kind.name, held.Code, held.Body.String(), absent.Code, absent.Body.String())
			}
			apitest.WantAccess(t, kind.name+" after the refused revoke", whoami(t, token.Token), http.StatusOK, apicode.Code{})
			if row := listed(t, token.ID); row.RevokedAt != nil || row.RevokedBy != nil {
				t.Errorf("the owner's list after the refused revoke of %s: %+v, want it live", kind.name, row)
			}
		}
	}
	for name, refused := range map[string]struct {
		revokes revoke
		status  int
		code    apicode.Code
	}{
		"another person at a browser":                                   {browser(apitest.AccessOwner), http.StatusNotFound, apicode.AgentTokenNotFound},
		"the token's own owner at a browser":                            {browser(apitest.AccessFull), http.StatusNotFound, apicode.AgentTokenNotFound},
		"a restricted member at a browser":                              {browser(apitest.AccessRestricted), http.StatusNotFound, apicode.AgentTokenNotFound},
		"another person's token":                                        {personToken(apitest.AccessOwner, nil, model.ScopePerson, model.ScopeApprove), http.StatusNotFound, apicode.AgentTokenNotFound},
		"another person's confirmed box sign-in":                        {boxSignIn(apitest.AccessOwner), http.StatusNotFound, apicode.AgentTokenNotFound},
		"an administrator's token that lists a project":                 {personToken(apitest.AccessAdmin, []string{"LISTED"}, model.ScopePerson, model.ScopeApprove), http.StatusNotFound, apicode.AgentTokenNotFound},
		"an administrator's confirmed box sign-in that lists a project": {boxSignIn(apitest.AccessAdmin, "LISTED"), http.StatusNotFound, apicode.AgentTokenNotFound},
		"an administrator's token without approve":                      {personToken(apitest.AccessAdmin, nil, model.ScopePerson), http.StatusForbidden, apicode.OAuthScopeRequired},
		"an administrator's approve-only token":                         {approveOnly(apitest.AccessAdmin), http.StatusForbidden, apicode.ApproveOnlyToken},
		"an administrator's read-only token":                            {personToken(apitest.AccessAdmin, nil, model.ScopeRead, model.ScopePerson), http.StatusForbidden, apicode.ReadOnlyToken},
		"the shared token, which acts for nobody":                       {bearing("agent-token"), http.StatusForbidden, apicode.OAuthScopeRequired},
	} {
		t.Run(name+" revokes nobody's token", func(t *testing.T) { refuses(t, refused.revokes, refused.status, refused.code) })
	}

	for _, id := range []string{missing, "no-token-id"} {
		apitest.WantAccess(t, "the administrator revokes "+id, atABrowser(t, id), http.StatusNotFound, apicode.AgentTokenNotFound)
	}
	t.Run("an administrator who is a restricted member revokes nobody's token", func(t *testing.T) {
		f.MakeRestricted(t, apitest.AccessAdmin)
		refuses(t, atABrowser, http.StatusNotFound, apicode.AgentTokenNotFound)
	})
}
