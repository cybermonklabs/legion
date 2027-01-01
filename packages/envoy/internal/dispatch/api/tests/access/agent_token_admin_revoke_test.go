//go:build testhooks

package access_test

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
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

func wantSaved(t *testing.T, what string, answer *httptest.ResponseRecorder, status int, code apicode.Code, replayed bool) {
	t.Helper()
	apitest.WantAccess(t, what, answer, status, code)
	if got := apitest.Replayed(answer); got != replayed {
		t.Errorf("%s: it replays a saved answer: %t, want %t", what, got, replayed)
	}
	if kind := answer.Header().Get("Content-Type"); status == http.StatusNoContent && (kind != "" || answer.Body.Len() != 0) {
		t.Errorf("%s: %d with the content %q %.400s, want none", what, answer.Code, kind, answer.Body.String())
	}
}

// Administrator status belongs to the serving process, while request keys belong to the person
// in the shared database. A saved success must not outlive that process's current authorization.
// Holding the identity cache's clock still makes a token's next request depend on invalidation.
func TestATokenIsRevokedByItsOwnerAndByAnAdministrator(t *testing.T) {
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
			return f.Send(t, http.MethodDelete, "/api/v2/tokens/"+id, nil, person)
		}
	}
	bearing := func(token string) revoke {
		return func(t *testing.T, id string) *httptest.ResponseRecorder {
			return apitest.AgentRequest(t, f.Handler, http.MethodDelete, "/api/v2/tokens/"+id, nil, token)
		}
	}
	boxSignIn := func(person string, projects ...string) revoke {
		caller := testserver.NewBrokerCaller(t)
		token, answer := person+"'s confirmed box sign-in, listing "+strings.Join(projects, " "), apitest.SignInApproveAnswer(caller.Jkt)
		answer.Person, answer.Session, answer.Projects = person, strings.Join(append([]string{"ses_revoke", strings.SplitN(person, "@", 2)[0]}, projects...), "_"), projects
		rig.Broker.Says(token, answer)
		return func(t *testing.T, id string) *httptest.ResponseRecorder {
			return rig.Serve(caller.Presenting(t, http.MethodDelete, "/api/v2/tokens/"+id, token, nil))
		}
	}
	boxSignInThatLost := func(person, project string) revoke {
		caller := testserver.NewBrokerCaller(t)
		token, answer := person+"'s confirmed box sign-in, which lost "+project, apitest.SignInApproveAnswer(caller.Jkt)
		answer.Person, answer.Session, answer.Projects, answer.IssuedProjects = person, "ses_revoke_lost_"+project, []string{}, []string{project}
		rig.Broker.Says(token, answer)
		return func(t *testing.T, id string) *httptest.ResponseRecorder {
			return rig.Serve(caller.Presenting(t, http.MethodDelete, "/api/v2/tokens/"+id, token, nil))
		}
	}
	approveOnly := func(person string) revoke {
		caller := testserver.NewBrokerCaller(t)
		token, answer := person+"'s approve-only token", apitest.ApproveOnlyAnswer(caller.Jkt)
		answer.Person, answer.Session = person, "ses_approve_"+strings.SplitN(person, "@", 2)[0]
		rig.Broker.Says(token, answer)
		return func(t *testing.T, id string) *httptest.ResponseRecorder {
			return rig.Serve(caller.Presenting(t, http.MethodDelete, "/api/v2/tokens/"+id, token, nil))
		}
	}
	administratorApproves := approveOnly(apitest.AccessAdmin)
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

	for who, row := range map[string]struct {
		by      string
		revokes revoke
	}{
		"the administrator at a browser":                          {apitest.AccessAdmin, atABrowser},
		"the administrator with a token that lists no project":    {apitest.AccessAdmin, personToken(apitest.AccessAdmin, nil, model.ScopePerson, model.ScopeApprove)},
		"the administrator with a confirmed sign-in of their box": {apitest.AccessAdmin, boxSignIn(apitest.AccessAdmin)},
		"the owner at a browser":                                  {apitest.AccessFull, browser(apitest.AccessFull)},
		"the owner with a token that lists no project":            {apitest.AccessFull, personToken(apitest.AccessFull, nil, model.ScopePerson, model.ScopeApprove)},
		"the owner with a confirmed sign-in of their box":         {apitest.AccessFull, boxSignIn(apitest.AccessFull)},
		"the owner with an approve-only token":                    {apitest.AccessFull, approveOnly(apitest.AccessFull)},
	} {
		for _, kind := range kinds {
			t.Run(who+" revokes "+kind.name, func(t *testing.T) {
				token := mint(t, apitest.AccessFull, nil, kind.scopes...)
				apitest.WantAccess(t, "the token before its revoke", whoami(t, token.Token), http.StatusOK, apicode.Code{})
				apitest.WantAccess(t, "the revoke", row.revokes(t, strings.ToUpper(token.ID)), http.StatusNoContent, apicode.Code{})
				apitest.WantAccess(t, "the token's next request", whoami(t, token.Token), http.StatusUnauthorized, apicode.TokenRevoked)
				first := listed(t, token.ID)
				if first.RevokedAt == nil || first.RevokedAt.Before(token.CreatedAt) || first.RevokedBy == nil || *first.RevokedBy != row.by {
					t.Fatalf("the owner's list after the revoke: %+v, want it revoked by %s after its mint at %s", first, row.by, token.CreatedAt)
				}
				apitest.WantAccess(t, "the revoke once more", row.revokes(t, token.ID), http.StatusNoContent, apicode.Code{})
				ownerRevokes(t, token.ID)
				again := listed(t, token.ID)
				if again.RevokedAt == nil || !again.RevokedAt.Equal(*first.RevokedAt) || again.RevokedBy == nil || *again.RevokedBy != row.by {
					t.Errorf("after two more revokes of it: %+v, want the first kept, %+v", again, first)
				}
			})
		}
	}
	for what, own := range map[string]struct {
		person  string
		revokes revoke
	}{
		"a person with a token that lists a project":         {apitest.AccessFull, personToken(apitest.AccessFull, []string{"LISTED"}, model.ScopePerson, model.ScopeApprove)},
		"an administrator with a token that lists a project": {apitest.AccessAdmin, personToken(apitest.AccessAdmin, []string{"LISTED"}, model.ScopePerson, model.ScopeApprove)},
		"an administrator with an approve-only token":        {apitest.AccessAdmin, administratorApproves},
	} {
		t.Run(what+" revokes their own token for that project", func(t *testing.T) {
			person, revokes := own.person, own.revokes
			own := mint(t, person, []string{"LISTED"}, model.ScopePerson)
			apitest.WantAccess(t, "the revoke", revokes(t, own.ID), http.StatusNoContent, apicode.Code{})
			apitest.WantAccess(t, "the token's next request", whoami(t, own.Token), http.StatusUnauthorized, apicode.TokenRevoked)
		})
	}

	t.Run("a saved revoke is authorized on each server", func(t *testing.T) {
		other, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: f.Database, Admins: []string{apitest.AccessOwner}})
		revokeOn := func(t *testing.T, handler http.Handler, id, key, credential string) *httptest.ResponseRecorder {
			t.Helper()
			if credential == "" {
				return apitest.KeyedRequest(t, handler, http.MethodDelete, "/api/v2/tokens/"+id, nil, apitest.AccessAdmin, key)
			}
			return apitest.TokenRequest(t, handler, http.MethodDelete, "/api/v2/tokens/"+id, nil, credential, key)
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

					apitest.LoseAnswer(t, f.Database, key)
					wantSaved(t, "the administrator's repeat after that answer was lost",
						revokeOn(t, f.Handler, token.ID, key, credential), http.StatusConflict, apicode.KeyCommitted, false)
					wantSaved(t, "the same person's repeat after that answer was lost, where they are no administrator",
						revokeOn(t, other, token.ID, key, credential), http.StatusNotFound, apicode.AgentTokenNotFound, false)
				})

				t.Run(name+"/their own "+strings.TrimPrefix(kind.name, "a ")+", repeated where they are no administrator", func(t *testing.T) {
					token := mint(t, apitest.AccessAdmin, nil, kind.scopes...)
					key := "own-revoke-" + token.ID
					apitest.WantAccess(t, "the first keyed revoke", revokeOn(t, f.Handler, token.ID, key, credential), http.StatusNoContent, apicode.Code{})
					again := revokeOn(t, other, token.ID, key, credential)
					apitest.WantAccess(t, "the repeat on a server where they are no administrator", again, http.StatusNoContent, apicode.Code{})
					if !apitest.Replayed(again) {
						t.Error("the repeat did not replay the saved success of the person's own revoke")
					}
				})
			}
		}
	})

	t.Run("a saved revoke is judged for the session that repeats it", func(t *testing.T) {
		token := mint(t, apitest.AccessFull, nil, model.ScopePerson)
		from := func(session string) func() *httptest.ResponseRecorder {
			caller := testserver.NewBrokerCaller(t)
			credential, answer := "the administrator's box sign-in of "+session, apitest.SignInApproveAnswer(caller.Jkt)
			answer.Person, answer.Session = apitest.AccessAdmin, session
			rig.Broker.Says(credential, answer)
			return func() *httptest.ResponseRecorder {
				request := caller.Presenting(t, http.MethodDelete, "/api/v2/tokens/"+token.ID+"?session=ses_revoke_first", credential, nil)
				request.Header.Set(contracts.IdempotencyKeyHeader, "one-revoke-from-two-sessions")
				return rig.Serve(request)
			}
		}
		first, second := from("ses_revoke_first"), from("ses_revoke_second")
		wantSaved(t, "the revoke as the session that it names", first(), http.StatusNoContent, apicode.Code{}, false)
		wantSaved(t, "the same request from another session of that administrator", second(), http.StatusForbidden, apicode.ActorSessionMismatch, false)
		wantSaved(t, "the first session's repeat", first(), http.StatusNoContent, apicode.Code{}, true)
	})

	for _, kind := range kinds {
		t.Run("the owner's repeat names "+kind.name+" by its id in groups of four", func(t *testing.T) {
			token := mint(t, apitest.AccessFull, nil, kind.scopes...)
			var groups []string
			for group := range slices.Chunk([]byte(strings.ReplaceAll(token.ID, "-", "")), 4) {
				groups = append(groups, string(group))
			}
			revokes := func() *httptest.ResponseRecorder {
				return apitest.KeyedRequest(t, f.Handler, http.MethodDelete, "/api/v2/tokens/"+strings.Join(groups, "-"), nil, apitest.AccessFull, "fours-"+token.ID)
			}
			wantSaved(t, "the revoke", revokes(), http.StatusNoContent, apicode.Code{}, false)
			wantSaved(t, "its repeat", revokes(), http.StatusNoContent, apicode.Code{}, true)
		})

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
		"another person at a browser":                                              {browser(apitest.AccessOwner), http.StatusNotFound, apicode.AgentTokenNotFound},
		"a restricted member at a browser":                                         {browser(apitest.AccessRestricted), http.StatusNotFound, apicode.AgentTokenNotFound},
		"another person's token":                                                   {personToken(apitest.AccessOwner, nil, model.ScopePerson, model.ScopeApprove), http.StatusNotFound, apicode.AgentTokenNotFound},
		"another person's confirmed box sign-in":                                   {boxSignIn(apitest.AccessOwner), http.StatusNotFound, apicode.AgentTokenNotFound},
		"an administrator's token that lists a project":                            {personToken(apitest.AccessAdmin, []string{"LISTED"}, model.ScopePerson, model.ScopeApprove), http.StatusNotFound, apicode.AgentTokenNotFound},
		"an administrator's confirmed box sign-in that lists a project":            {boxSignIn(apitest.AccessAdmin, "LISTED"), http.StatusNotFound, apicode.AgentTokenNotFound},
		"an administrator's confirmed box sign-in that lost the project it listed": {boxSignInThatLost(apitest.AccessAdmin, "LISTED"), http.StatusNotFound, apicode.AgentTokenNotFound},
		"an administrator's token without approve":                                 {personToken(apitest.AccessAdmin, nil, model.ScopePerson), http.StatusForbidden, apicode.OAuthScopeRequired},
		"an administrator's approve-only token":                                    {administratorApproves, http.StatusNotFound, apicode.AgentTokenNotFound},
		"an administrator's read-only token":                                       {personToken(apitest.AccessAdmin, nil, model.ScopeRead, model.ScopePerson), http.StatusForbidden, apicode.ReadOnlyToken},
		"the shared token, which acts for nobody":                                  {bearing("agent-token"), http.StatusForbidden, apicode.OAuthScopeRequired},
	} {
		t.Run(name+" revokes nobody's token", func(t *testing.T) { refuses(t, refused.revokes, refused.status, refused.code) })
	}

	for _, id := range []string{missing, "no-token-id"} {
		apitest.WantAccess(t, "the administrator revokes "+id, atABrowser(t, id), http.StatusNotFound, apicode.AgentTokenNotFound)
	}
	t.Run("an administrator who is a restricted member revokes their own token and nobody else's", func(t *testing.T) {
		own := mint(t, apitest.AccessAdmin, []string{"LISTED"}, model.ScopePerson)
		f.MakeRestricted(t, apitest.AccessAdmin)
		refuses(t, atABrowser, http.StatusNotFound, apicode.AgentTokenNotFound)
		apitest.WantAccess(t, "the revoke of their own", atABrowser(t, own.ID), http.StatusNoContent, apicode.Code{})
		apitest.WantAccess(t, "their own token after it", whoami(t, own.Token), http.StatusUnauthorized, apicode.TokenRevoked)
	})
}

func TestATokenRevokesItsPersonsTokensWithinItsReach(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Admins: []string{apitest.AccessAdmin}})
	f := testserver.PersonalTokenRig{AccessFixture: testserver.AccessFixture{Handler: rig.Handler, Database: rig.Database, Deps: rig.Deps}}
	people := []string{apitest.AccessFull, apitest.AccessAdmin}
	for _, person := range append([]string{apitest.AccessOwner}, people...) {
		testserver.SeedMember(t, f.Database, f.Deps, person, "full", "")
	}
	f.Project(t, "LISTED")
	f.Project(t, "HIDDEN")
	f.MakePrivate(t, "HIDDEN")
	for _, person := range people {
		f.Admit(t, "HIDDEN", person)
	}
	for _, person := range people {
		t.Run(person, func(t *testing.T) {
			mint := func(name string, projects ...string) apitest.AgentTokenResponse {
				t.Helper()
				body := map[string]any{"name": name, "scopes": []string{model.ScopePerson, model.ScopeApprove}, "projects": projects}
				minted := f.Send(t, http.MethodPost, "/api/v2/me/agent-tokens", body, person)
				apitest.RequireTaken(t, person+" mints "+name, minted, http.StatusCreated)
				return apitest.DecodeBody[apitest.AgentTokenResponse](t, minted)
			}
			ends := func(id string) string { return "/api/v2/tokens/" + id }
			endsUnderAKey := func(id, credential string) *httptest.ResponseRecorder {
				if credential == "" {
					return apitest.KeyedRequest(t, f.Handler, http.MethodDelete, ends(id), nil, person, "ends-"+id)
				}
				return apitest.TokenRequest(t, f.Handler, http.MethodDelete, ends(id), nil, credential, "ends-"+id)
			}
			uses := func(token string) *httptest.ResponseRecorder {
				return apitest.AgentRequest(t, f.Handler, http.MethodGet, "/api/v1/whoami", nil, token)
			}
			listing := mint("lists LISTED", "LISTED")
			for _, within := range []apitest.AgentTokenResponse{mint("lists LISTED too", "LISTED"), mint("lists no project")} {
				apitest.WantAccess(t, "the revoke of the token that "+within.Name,
					apitest.AgentRequest(t, f.Handler, http.MethodDelete, ends(within.ID), nil, listing.Token), http.StatusNoContent, apicode.Code{})
				apitest.WantAccess(t, "the token that "+within.Name+" after it", uses(within.Token), http.StatusUnauthorized, apicode.TokenRevoked)
			}
			beyond := mint("lists HIDDEN", "HIDDEN")
			apitest.WantAccess(t, "the revoke of the token that lists a private project",
				apitest.AgentRequest(t, f.Handler, http.MethodDelete, ends(beyond.ID), nil, listing.Token), http.StatusNotFound, apicode.AgentTokenNotFound)
			apitest.WantAccess(t, "that token after it", uses(beyond.Token), http.StatusOK, apicode.Code{})
			for _, step := range []struct {
				what, credential string
				status           int
				code             apicode.Code
				replayed         bool
			}{
				{"its person's revoke of it at a browser", "", http.StatusNoContent, apicode.Code{}, false},
				{"the listing token's repeat of that revoke", listing.Token, http.StatusNotFound, apicode.AgentTokenNotFound, false},
				{"its person's repeat", "", http.StatusNoContent, apicode.Code{}, true},
			} {
				wantSaved(t, step.what, endsUnderAKey(beyond.ID, step.credential), step.status, step.code, step.replayed)
			}

			within := mint("lists LISTED as well", "LISTED")
			wantSaved(t, "its person's revoke of a token that the listing token reaches", endsUnderAKey(within.ID, ""), http.StatusNoContent, apicode.Code{}, false)
			wantSaved(t, "the listing token's repeat of that revoke", endsUnderAKey(within.ID, listing.Token), http.StatusNoContent, apicode.Code{}, true)

			missing := uuid.NewString()
			wantSaved(t, "its person's revoke of an id that is no token", endsUnderAKey(missing, ""), http.StatusNotFound, apicode.AgentTokenNotFound, false)
			hidden, absent := endsUnderAKey(beyond.ID, listing.Token), endsUnderAKey(missing, listing.Token)
			if hidden.Code != absent.Code || strings.ReplaceAll(hidden.Body.String(), beyond.ID, missing) != absent.Body.String() || !maps.EqualFunc(hidden.Header(), absent.Header(), slices.Equal) {
				t.Errorf("the listing token repeats its person's two revokes, of a token it does not reach: %d %v %s; of an id that is no token: %d %v %s; want one answer",
					hidden.Code, hidden.Header(), hidden.Body, absent.Code, absent.Header(), absent.Body)
			}

			later := mint("lists HIDDEN as well", "HIDDEN")
			wantSaved(t, "the listing token's refused revoke under a key", endsUnderAKey(later.ID, listing.Token), http.StatusNotFound, apicode.AgentTokenNotFound, false)
			wantSaved(t, "its person's revoke under that key", endsUnderAKey(later.ID, ""), http.StatusNoContent, apicode.Code{}, false)
			apitest.WantAccess(t, "the token after both", uses(later.Token), http.StatusUnauthorized, apicode.TokenRevoked)
		})
	}
}

func TestATokenThatListsProjectsNeitherMakesNorWidensATokenWithoutAList(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Admins: []string{apitest.AccessAdmin}})
	f := testserver.AccessFixture{Handler: rig.Handler, Database: rig.Database, Deps: rig.Deps}
	for _, person := range []string{apitest.AccessAdmin, apitest.AccessFull} {
		testserver.SeedMember(t, f.Database, f.Deps, person, "full", "")
	}
	f.Project(t, "LISTED")
	both := []string{model.ScopePerson, model.ScopeApprove}
	for _, version := range tokenRouteVersions {
		t.Run(version, func(t *testing.T) {
			path := version + "/me/agent-tokens"
			made := func(t *testing.T, what string, answer *httptest.ResponseRecorder, projects ...string) apitest.AgentTokenResponse {
				t.Helper()
				apitest.RequireTaken(t, what, answer, http.StatusCreated)
				if listed := apitest.DecodeBody[access.CreateAgentTokenResponse](t, answer).Projects; !slices.Equal(listed, projects) {
					t.Errorf("%s: it lists %v, want %v", what, listed, projects)
				}
				return apitest.DecodeBody[apitest.AgentTokenResponse](t, answer)
			}
			atABrowser := func(t *testing.T, person string, body map[string]any, projects ...string) apitest.AgentTokenResponse {
				t.Helper()
				return made(t, person+" mints at a browser", apitest.DispatchRequest(t, f.Handler, http.MethodPost, path, body, person), projects...)
			}
			listing := atABrowser(t, apitest.AccessAdmin, map[string]any{"name": "lists a project", "scopes": both, "projects": []string{"LISTED"}}, "LISTED")
			unlisted := atABrowser(t, apitest.AccessAdmin, map[string]any{"name": "lists none", "scopes": both})
			before := len(listedTokens(t, f.Handler, version, apitest.AccessAdmin))
			for what, body := range map[string]map[string]any{
				"that names both scopes":   {"name": "wider", "scopes": both},
				"that names no scopes":     {"name": "wider"},
				"that sends an empty list": {"name": "wider", "scopes": both, "projects": []string{}},
				"that names an empty set":  {"name": "wider", "scopes": []string{}},
			} {
				apitest.WantAccess(t, "a mint "+what+" and lists no project, by a token that lists one",
					apitest.AgentRequest(t, f.Handler, http.MethodPost, path, body, listing.Token), http.StatusBadRequest, apicode.ProjectsRequired)
			}
			if after := len(listedTokens(t, f.Handler, version, apitest.AccessAdmin)); after != before {
				t.Errorf("after the refused mints the person holds %d tokens, want the %d of before", after, before)
			}

			narrow := made(t, "a mint with a list, by a token that lists a project", apitest.AgentRequest(t, f.Handler, http.MethodPost, path,
				map[string]any{"name": "as narrow", "scopes": both, "projects": []string{"LISTED"}}, listing.Token), "LISTED")
			target := atABrowser(t, apitest.AccessFull, map[string]any{"name": "another person's", "scopes": both})
			apitest.WantAccess(t, "the revoke of another person's token by the token it made",
				apitest.AgentRequest(t, f.Handler, http.MethodDelete, "/api/v2/tokens/"+target.ID, nil, narrow.Token), http.StatusNotFound, apicode.AgentTokenNotFound)
			apitest.WantAccess(t, "that person's token after it",
				apitest.AgentRequest(t, f.Handler, http.MethodGet, "/api/v1/whoami", nil, target.Token), http.StatusOK, apicode.Code{})

			made(t, "a read-only mint by a token that lists a project", apitest.AgentRequest(t, f.Handler, http.MethodPost, path,
				map[string]any{"name": "reads", "scopes": []string{model.ScopeRead, model.ScopePerson}}, listing.Token))
			made(t, "a mint without a list, by a token that lists none", apitest.AgentRequest(t, f.Handler, http.MethodPost, path,
				map[string]any{"name": "as wide", "scopes": both}, unlisted.Token))

			person := atABrowser(t, apitest.AccessAdmin, map[string]any{"name": "acts as the person", "scopes": []string{model.ScopePerson}})
			change := func(id, credential string, scopes ...string) *httptest.ResponseRecorder {
				return apitest.AgentRequest(t, f.Handler, http.MethodPatch, path+"/"+id, map[string]any{"scopes": scopes}, credential)
			}
			apitest.WantAccess(t, "approve, given to a token without a list by one that lists a project",
				change(person.ID, listing.Token, both...), http.StatusBadRequest, apicode.ProjectsRequired)
			if kept := listedToken(t, f.Handler, version, apitest.AccessAdmin, person.ID).Scopes; !slices.Equal(kept, []string{model.ScopePerson}) {
				t.Errorf("after the refused change the token holds %v, want person alone", kept)
			}
			apitest.WantAccess(t, "the revoke of another person's token by the token it did not widen",
				apitest.AgentRequest(t, f.Handler, http.MethodDelete, "/api/v2/tokens/"+target.ID, nil, person.Token), http.StatusForbidden, apicode.OAuthScopeRequired)
			for _, step := range []struct {
				what, id, credential string
				scopes               []string
			}{
				{"the token that lists a project names the scopes that the other holds", person.ID, listing.Token, []string{model.ScopePerson}},
				{"a token that lists none gives approve", person.ID, unlisted.Token, both},
				{"the token that lists a project takes approve away", person.ID, listing.Token, []string{model.ScopePerson}},
				{"it takes approve from one that lists a project", narrow.ID, listing.Token, []string{model.ScopePerson}},
				{"it gives approve back to that one", narrow.ID, listing.Token, both},
			} {
				apitest.RequireTaken(t, step.what, change(step.id, step.credential, step.scopes...), http.StatusOK)
			}
			apitest.WantAccess(t, "approve, given back by the token that took it",
				change(person.ID, listing.Token, both...), http.StatusBadRequest, apicode.ProjectsRequired)
		})
	}
}
