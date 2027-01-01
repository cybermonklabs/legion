//go:build testhooks

package access_test

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func TestTheAccessCallAnswersEachPartToItsOwnReaders(t *testing.T) {
	t.Parallel()
	const (
		account = "system:serviceaccount:agent-secrets:broker"
		both    = "system:serviceaccount:ops:both-roles"
		other   = "system:serviceaccount:engineering:task-runner"
	)
	issuer := apitest.NewServiceTokenIssuer(t)
	f := testserver.NewAccessFixture(t, testserver.TestServerOptions{
		Oidc:                     issuer.Verifier(t),
		AccessAccounts:           []core.ServiceSubject{{Subject: account}, {Subject: both}},
		ProjectRepositoryReaders: []core.ServiceSubject{{Subject: apitest.ProjectRepositoryReader}, {Subject: both}},
	})
	f.Project(t, "PRIV")
	f.MakePrivate(t, "PRIV")
	reads := []struct{ what, old, internal string }{
		{"a restricted member", "/access/person?person=" + apitest.AccessRestricted, "/access?person=" + apitest.AccessRestricted},
		{"a person whom Dispatch does not know", "/access/person?person=nobody@example.com", "/access?person=nobody@example.com"},
		{"nobody", "/access/person", "/access"},
		{"the owner's sight of the project", "/projects/PRIV/membership?person=" + apitest.AccessOwner, "/access?project=PRIV&person=" + apitest.AccessOwner},
		{"a full member's sight of the project", "/projects/PRIV/membership?person=" + apitest.AccessFull, "/access?project=PRIV&person=" + apitest.AccessFull},
		{"the project alone", "/projects/PRIV/membership", "/access?project=PRIV"},
		{"a project that is not there", "/projects/NOPE/membership", "/access?project=NOPE"},
		{"the project's repositories", "/access/projects/PRIV/repositories", "/access?project=PRIV&include=repositories"},
		{"the repositories of a project that is not there", "/access/projects/NOPE/repositories", "/access?project=NOPE&include=repositories"},
	}
	personal := func(login string) string {
		minted := f.Send(t, http.MethodPost, "/api/v2/me/agent-tokens", map[string]any{"name": "a reader", "scopes": []string{"person"}}, login)
		apitest.RequireTaken(t, "a person token of "+login, minted, http.StatusCreated)
		return apitest.DecodeBody[struct {
			Token string `json:"token"`
		}](t, minted).Token
	}
	answered := map[string]int{}
	for name, token := range map[string]string{
		"the access account": issuer.MintAs(t, account), "the reader of repositories": issuer.MintAs(t, apitest.ProjectRepositoryReader),
		"an account on both lists": issuer.MintAs(t, both), "an account on no list": issuer.MintAs(t, other),
		"the owner": personal(apitest.AccessOwner), "a full member": personal(apitest.AccessFull),
	} {
		for _, read := range reads {
			old := apitest.AgentRequest(t, f.Handler, http.MethodGet, "/api/v2"+read.old, nil, token)
			now := apitest.AgentRequest(t, f.Handler, http.MethodGet, "/api/internal"+read.internal, nil, token)
			if old.Code != now.Code || internalAnswerWithoutTimes(t, old) != internalAnswerWithoutTimes(t, now) {
				t.Errorf("%s reads %s: the old address answers %d %s, and the internal one %d %s", name, read.what, old.Code, old.Body.String(), now.Code, now.Body.String())
			}
			if now.Code == http.StatusOK {
				answered[name]++
			}
		}
	}
	for name, want := range map[string]int{"the access account": 5, "the reader of repositories": 1, "an account on both lists": 6} {
		if answered[name] != want {
			t.Errorf("%s got %d answers, want %d", name, answered[name], want)
		}
	}
	for _, query := range []string{"?include=repositories", "?project=PRIV&include=repositories&person=" + apitest.AccessFull} {
		apitest.RequireRefused(t, apitest.AgentRequest(t, f.Handler, http.MethodGet, "/api/internal/access"+query, nil, issuer.MintAs(t, both)), http.StatusBadRequest, "INVALID_QUERY")
	}
}
