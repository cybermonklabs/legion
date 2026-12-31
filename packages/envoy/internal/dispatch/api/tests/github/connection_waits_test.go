//go:build testhooks

package github_test

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store/connwait"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestASnippetReadIsRefusedAConnectionOnceGitHubAnswered(t *testing.T) {
	t.Parallel()
	bounds := connwait.Bounds{First: 200 * time.Millisecond, Later: 400 * time.Millisecond}
	rig := testserver.SnippetRigOn(t, testserver.TestServerOptions{Store: storetest.WithConnectionWaits(t, storetest.Open(t), bounds, 4)})
	rig.PrivateProjectNaming(t, "VAULT", apitest.SnippetRepository)
	hold := make(chan struct{})
	answerGitHub := sync.OnceFunc(func() { close(hold) })
	testcleanup.Add(t, answerGitHub)
	rig.Github.Mu.Lock()
	rig.Github.Hold = hold
	rig.Github.Mu.Unlock()
	sent := rig.Github.Sent()
	read := func() *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		rig.Handler.ServeHTTP(response, apitest.NewDispatchRequest(t, http.MethodGet,
			apitest.SnippetTarget(apitest.SnippetRepository, apitest.SnippetCommit, "main.go", 10, 20), nil, "alice"))
		return response
	}
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- read() }()
	testwait.Until(t, "the read to reach GitHub (the GraphQL requests)", func() (int, bool) {
		queries := rig.Github.Queries(sent)
		return queries, queries == 1
	})
	release := storetest.HoldConnections(t, rig.Database.Pool, 0)
	answerGitHub()
	apitest.RequireTryAgain(t, "the read that found no connection to keep GitHub's answer",
		testwait.Receive(t, "the read's answer", answered).Result(), apicode.DatabaseBusy)
	release()
	apitest.WantStatus(t, "the read sent again", read(), http.StatusOK)
}
