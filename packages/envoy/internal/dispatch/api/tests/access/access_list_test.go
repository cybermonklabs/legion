//go:build testhooks

package access_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/accesswire"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/dispatch/accesslist"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
)

const accessListPath = "/api/v2/access/list"

type accessListFixture struct {
	testserver.AccessFixture
	account string
	other   string
	key     *ecdsa.PrivateKey
}

func newAccessListFixture(t *testing.T) accessListFixture {
	t.Helper()
	database := storetest.Open(t)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	outside, err := envoybus.ConnectAccessList("dispatch", []string{"nats://127.0.0.1:1"}, func(string) (string, bool) { return "", false },
		natscred.Credential{}, natsgrant.DispatchReplyPrefix("example-dispatch"))
	require.NoError(t, err)
	t.Cleanup(outside.Close)
	keeper, err := accesslist.New(accesslist.Config{DB: storetest.SecondProcess(t, database).Pool, Outside: outside, Key: key,
		Logger: slog.New(slog.NewTextHandler(&logtest.Buffer{}, nil))})
	require.NoError(t, err)
	issuer := apitest.NewServiceTokenIssuer(t)
	f := testserver.NewAccessFixture(t, testserver.TestServerOptions{Store: database, Oidc: issuer.Verifier(t), AccessList: keeper,
		AccessAccounts: []core.ServiceSubject{{Subject: apitest.ServiceTokenSubject}}})
	ctx, stop := context.WithCancel(context.Background())
	var running sync.WaitGroup
	running.Go(func() { keeper.Run(ctx, nil) })
	t.Cleanup(func() { stop(); running.Wait() })
	return accessListFixture{AccessFixture: f, key: key, account: issuer.MintMethod(t, apitest.ServiceTokenAudience),
		other: issuer.Mint(t, issuer.Signing, issuer.Claims("system:serviceaccount:legion:another-workload", apitest.ServiceTokenAudience))}
}

func (f accessListFixture) ask(t *testing.T, held accesswire.Record) accesswire.Verdict {
	t.Helper()
	question := accesswire.NewQuestion(held)
	response := apitest.AgentRequest(t, f.Handler, http.MethodPost, accessListPath, question, f.account)
	apitest.WantAccess(t, "the follower's question", response, http.StatusOK, apicode.Code{})
	keys, err := accesswire.NewKeys(&f.key.PublicKey)
	require.NoError(t, err)
	verdict, err := keys.Judge(question, apitest.DecodeBody[accesswire.Answer](t, response), held)
	require.NoError(t, err)
	return verdict
}

func requireNamesNobody(t *testing.T, response *httptest.ResponseRecorder) {
	t.Helper()
	for _, name := range []string{"KITE", "@"} {
		require.NotContains(t, response.Body.String(), name)
	}
}

func TestTheAccessListFollowsTheProjectRoutes(t *testing.T) {
	t.Parallel()
	f := newAccessListFixture(t)
	f.Project(t, "KITE")
	first := f.ask(t, accesswire.Record{})
	require.Equal(t, accesswire.NewList, first.Outcome)
	require.False(t, first.List.Sees(apitest.AccessRestricted, "KITE"))
	require.True(t, first.List.Sees(apitest.AccessFull, "KITE"))

	person := "/api/v2/projects/KITE/access/persons/" + apitest.AccessRestricted
	apitest.WantAccess(t, "the owner adds the limited member", f.Send(t, http.MethodPut, person, nil, apitest.AccessOwner), http.StatusOK, apicode.Code{})
	added := f.ask(t, first.Record)
	require.Equal(t, accesswire.NewList, added.Outcome)
	require.True(t, added.List.Sees(apitest.AccessRestricted, "KITE"))

	apitest.WantAccess(t, "the owner adds the limited member again", f.Send(t, http.MethodPut, person, nil, apitest.AccessOwner), http.StatusOK, apicode.Code{})
	again := f.ask(t, added.Record)
	require.Equal(t, accesswire.Renumbered, again.Outcome)
	require.Equal(t, accesswire.Current, f.ask(t, again.Record).Outcome)

	apitest.WantAccess(t, "the owner removes the limited member", f.Send(t, http.MethodDelete, person, nil, apitest.AccessOwner), http.StatusOK, apicode.Code{})
	removed := f.ask(t, again.Record)
	require.Equal(t, accesswire.NewList, removed.Outcome)
	require.False(t, removed.List.Sees(apitest.AccessRestricted, "KITE"))
}

func TestTheAccessListIsRefusedToEverybodyElse(t *testing.T) {
	t.Parallel()
	f := newAccessListFixture(t)
	f.Project(t, "KITE")
	question := accesswire.NewQuestion(accesswire.Record{})
	owners := f.Send(t, http.MethodPost, accessListPath, question, apitest.AccessOwner)
	apitest.WantAccess(t, "the owner's question", owners, http.StatusForbidden, apicode.AccessAccountRequired)
	requireNamesNobody(t, owners)
	unlisted := apitest.AgentRequest(t, f.Handler, http.MethodPost, accessListPath, question, f.other)
	apitest.WantAccess(t, "another workload's question", unlisted, http.StatusUnauthorized, apicode.Unauthorized)
	requireNamesNobody(t, unlisted)
	for _, body := range []map[string]any{{}, {"challenge": ""}} {
		apitest.WantAccess(t, "a question without a challenge", apitest.AgentRequest(t, f.Handler, http.MethodPost, accessListPath, body, f.account),
			http.StatusBadRequest, apicode.InvalidBody)
	}
	forged := apitest.AgentRequest(t, f.Handler, http.MethodPost, accessListPath, map[string]any{"challenge": "one", "record": "no record"}, f.account)
	require.Equal(t, http.StatusBadRequest, forged.Code, forged.Body.String())
}

func TestTheAccessListSaysThatATransactionIsOpen(t *testing.T) {
	t.Parallel()
	f := newAccessListFixture(t)
	f.Project(t, "KITE")
	f.ask(t, accesswire.Record{})
	open, err := f.Database.Pool.Begin(t.Context())
	require.NoError(t, err)
	t.Cleanup(func() { _ = open.Rollback(context.Background()) })
	_, err = open.Exec(t.Context(), `insert into project_access (project_key, principal_kind, principal, added_by) values ('KITE', 'person', $1, '{}')`, apitest.AccessRestricted)
	require.NoError(t, err)
	apitest.WantAccess(t, "a write beside the open one", f.Send(t, http.MethodPut, "/api/v2/projects/KITE/access/persons/"+apitest.AccessFull, nil, apitest.AccessOwner),
		http.StatusOK, apicode.Code{})
	locked := apitest.AgentRequest(t, f.Handler, http.MethodPost, accessListPath, accesswire.NewQuestion(accesswire.Record{}), f.account)
	apitest.WantAccess(t, "a question beside the open transaction", locked, http.StatusServiceUnavailable, apicode.AccessListLocked)
	requireNamesNobody(t, locked)
	require.NoError(t, open.Commit(t.Context()))
	require.True(t, f.ask(t, accesswire.Record{}).List.Sees(apitest.AccessRestricted, "KITE"))
}

func TestADispatchThatKeepsNoAccessListSaysWhy(t *testing.T) {
	t.Parallel()
	issuer := apitest.NewServiceTokenIssuer(t)
	f := testserver.NewAccessFixture(t, testserver.TestServerOptions{Oidc: issuer.Verifier(t), AccessList: accesslist.Without(errors.New("ENVOY_MACHINE_ID is not set")),
		AccessAccounts: []core.ServiceSubject{{Subject: apitest.ServiceTokenSubject}}})
	response := apitest.AgentRequest(t, f.Handler, http.MethodPost, accessListPath, accesswire.NewQuestion(accesswire.Record{}), issuer.MintMethod(t, apitest.ServiceTokenAudience))
	apitest.WantAccess(t, "a question to a Dispatch without a machine id", response, http.StatusServiceUnavailable, apicode.AccessListUnavailable)
	require.True(t, strings.Contains(response.Body.String(), "ENVOY_MACHINE_ID is not set"), response.Body.String())
}
