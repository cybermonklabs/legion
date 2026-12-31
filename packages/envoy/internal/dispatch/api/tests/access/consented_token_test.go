//go:build testhooks

package access_test

import (
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/peoplestore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

type consentedTokenRig struct {
	*testserver.BrokerTokenRig
	cookie *http.Cookie
}

func newConsentedTokenRig(t *testing.T) consentedTokenRig {
	t.Helper()
	database := storetest.Open(t)
	sessions := peoplestore.NewPgSessionStore(database.Pool)
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{
		Store: database, Identity: identity.CookieIdentity{SigningKey: apitest.TestSigningKey, Sessions: sessions},
	})
	generation, err := sessions.EnsureSession(context.Background(), apitest.BrokerTestPerson)
	if err != nil {
		t.Fatalf("establish the session of %s: %v", apitest.BrokerTestPerson, err)
	}
	cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(apitest.BrokerTestPerson, generation, apitest.TestSigningKey, true))
	if err != nil {
		t.Fatalf("parse the session cookie: %v", err)
	}
	return consentedTokenRig{BrokerTokenRig: rig, cookie: cookie}
}

func (r consentedTokenRig) asBrowser(t *testing.T, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	request := apitest.BrokerRequest(t, method, path, body, "", "")
	request.AddCookie(r.cookie)
	return r.Serve(request)
}

func TestAConsentedTokenActsWithTheScopesItsPersonApproved(t *testing.T) {
	t.Parallel()
	rig := newConsentedTokenRig(t)
	caller := testserver.NewBrokerCaller(t)
	if created := rig.asBrowser(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": "CON", "name": "Consented"}); created.Code != http.StatusCreated {
		t.Fatalf("create the project with the cookie: status=%d body=%s", created.Code, created.Body.String())
	}
	created := rig.asBrowser(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "CON", "title": "Written under a Dispatch sign-in", "spec": "# Spec\n\nA passage.",
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("create the issue with the cookie: status=%d body=%s", created.Code, created.Body.String())
	}
	issue := apitest.DecodeBody[struct {
		Key               string `json:"key"`
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}](t, created)
	review := apitest.VersionReviewPath(issue.PrimaryArtifactID, "1")
	reviewBody := map[string]any{"state": "approved"}

	wantComments := 0
	for _, row := range []struct {
		name   string
		scope  string
		scopes []string
		inbox  int
	}{
		{name: "person", scope: model.ScopePerson, scopes: []string{model.ScopePerson}, inbox: http.StatusOK},
		{name: "person and p0", scope: model.ScopeP0 + " " + model.ScopePerson, scopes: []string{model.ScopeP0, model.ScopePerson}, inbox: http.StatusOK},
		{name: "issue-create", scope: model.ScopeIssueCreate, scopes: []string{model.ScopeIssueCreate}, inbox: http.StatusForbidden},
		{name: "issue-create and person", scope: model.ScopeIssueCreate + " " + model.ScopePerson,
			scopes: []string{model.ScopeIssueCreate, model.ScopePerson}, inbox: http.StatusOK},
		{name: "issue-create and p0", scope: model.ScopeIssueCreate + " " + model.ScopeP0,
			scopes: []string{model.ScopeIssueCreate, model.ScopeP0}, inbox: http.StatusForbidden},
		{name: "none", scope: "", scopes: []string{}, inbox: http.StatusForbidden},
	} {
		token := "a-consented-token-of-" + row.name
		rig.Broker.Says(token, apitest.ConsentedToken(caller.Jkt, row.scope))

		who := rig.Serve(caller.Presenting(t, http.MethodGet, "/api/v1/whoami", token, nil))
		if who.Code != http.StatusOK {
			t.Fatalf("%s: whoami = %d %s, want 200", row.name, who.Code, who.Body.String())
		}
		answer := apitest.DecodeBody[apitest.WhoamiAnswer](t, who)
		if answer.Owner == nil || *answer.Owner != apitest.BrokerTestPerson || answer.Session == nil || *answer.Session != apitest.BrokerTestSession ||
			answer.Scopes == nil || !slices.Equal(answer.Scopes, row.scopes) {
			t.Fatalf("%s: whoami = %s, want owner %s, session %s and scopes %v", row.name, who.Body.String(), apitest.BrokerTestPerson, apitest.BrokerTestSession, row.scopes)
		}

		commented := rig.Serve(caller.Presenting(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", token, map[string]any{
			"body": "Written under a consent of " + row.name + ".",
		}))
		if commented.Code != http.StatusCreated {
			t.Fatalf("%s: comment = %d %s, want 201", row.name, commented.Code, commented.Body.String())
		}
		author := apitest.StoredAuthor(t, rig.Database, apitest.DecodeBody[struct {
			ID string `json:"id"`
		}](t, commented).ID)
		apitest.RequireSessionProven(t, row.name+": the comment's author", author, true)
		if author.Owner == nil || *author.Owner != apitest.BrokerTestPerson {
			t.Fatalf("%s: the comment's author owner = %v, want %s", row.name, author.Owner, apitest.BrokerTestPerson)
		}
		wantComments++

		inbox := rig.Serve(caller.Presenting(t, http.MethodGet, "/api/v1/inbox", token, nil))
		if inbox.Code != row.inbox {
			t.Fatalf("%s: inbox = %d %s, want %d", row.name, inbox.Code, inbox.Body.String(), row.inbox)
		}
		if row.inbox == http.StatusForbidden {
			if code, _ := testserver.RefusalOf(t, inbox); code != apicode.OAuthScopeRequired.V1Name() {
				t.Fatalf("%s: inbox refusal = %s, want %s", row.name, code, apicode.OAuthScopeRequired.V1Name())
			}
		}

		reviewed := rig.Serve(caller.Presenting(t, http.MethodPost, review, token, reviewBody))
		if code, _ := testserver.RefusalOf(t, reviewed); reviewed.Code != http.StatusForbidden || code != apicode.OAuthScopeRequired.V1Name() {
			t.Fatalf("%s: review = %d %s, want 403 %s", row.name, reviewed.Code, reviewed.Body.String(), apicode.OAuthScopeRequired.V1Name())
		}
	}

	const notConsentable = "a-consented-token-claiming-legion-status"
	rig.Broker.Says(notConsentable, apitest.ConsentedToken(caller.Jkt, model.ScopePerson+" "+ciphertoken.ScopeLegionStatus))
	for _, call := range []struct {
		name, method, path string
		body               any
	}{
		{"whoami", http.MethodGet, "/api/v1/whoami", nil},
		{"comment", http.MethodPost, "/api/v1/issues/" + issue.Key + "/comments", map[string]any{"body": "Written under a consent of approve."}},
		{"inbox", http.MethodGet, "/api/v1/inbox", nil},
		{"review", http.MethodPost, review, reviewBody},
	} {
		refused := rig.Serve(caller.Presenting(t, call.method, call.path, notConsentable, call.body))
		if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusUnauthorized || code != "BROKER_TOKEN_NOT_A_SESSION" {
			t.Fatalf("legion-status: %s = %d %s, want 401 BROKER_TOKEN_NOT_A_SESSION", call.name, refused.Code, refused.Body.String())
		}
	}
	var comments int
	if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from comments`).Scan(&comments); err != nil {
		t.Fatalf("count the comments: %v", err)
	}
	if comments != wantComments {
		t.Fatalf("the store holds %d comments, want the %d the consented tokens wrote and none from the refused one", comments, wantComments)
	}

	const personToken = "a-person-scoped-token"
	rig.Broker.Says(personToken, apitest.PersonScopedTokenAnswer(caller.Jkt))
	if inbox := rig.Serve(caller.Presenting(t, http.MethodGet, "/api/v1/inbox", personToken, nil)); inbox.Code != http.StatusOK {
		t.Fatalf("control: a person-scoped token's inbox = %d %s, want 200", inbox.Code, inbox.Body.String())
	}
	if reviewed := rig.asBrowser(t, http.MethodPost, review, reviewBody); reviewed.Code != http.StatusCreated {
		t.Fatalf("control: the cookie's review = %d %s, want 201", reviewed.Code, reviewed.Body.String())
	}
}

// the p0 rule reads (refuseP0WithoutScope). So a consented token holding p0 and person makes an
func TestAConsentedTokenSetsP0OnlyWhereItsPersonTickedIt(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLegionStatusRig(t)
	for _, token := range []struct {
		name, scope string
		p0          apitest.P0Verdict
	}{
		{"a consented token holding person and p0", model.ScopeP0 + " " + model.ScopePerson, apitest.P0Written},
		{"a consented token holding person alone", model.ScopePerson, apitest.P0Refused},
	} {
		caller := testserver.NewBrokerCaller(t)
		bearer := "consented." + caller.Jkt
		rig.Broker.Says(bearer, apitest.ConsentedToken(caller.Jkt, token.scope))
		credential := apitest.P0Credential{
			LegionCredential: apitest.LegionCredential{Name: token.name, Send: func(t *testing.T, method, path string, body map[string]any) *httptest.ResponseRecorder {
				return rig.Serve(caller.Presenting(t, method, path, bearer, body))
			}},
			P0: token.p0,
		}
		t.Run(token.name, func(t *testing.T) {
			for _, operation := range slices.Sorted(maps.Keys(testserver.P0IssueWrites)) {
				write := testserver.P0IssueWrites[operation]
				for _, from := range write.From {
					t.Run(operation+" on an issue whose own priority is "+apitest.PriorityName(from), func(t *testing.T) {
						write.Send(t, rig, credential, from)
					})
				}
			}
		})
	}
}
