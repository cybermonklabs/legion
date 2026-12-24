package api

import (
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
)

// TestEveryV2CreateStoresItsNode holds each /api/v2 route v2CreateCalls holds to leaving no row of
// a project-owned kind without its node in the project, or between the parties, the row belongs
// to. On a server seeded (seedEveryKind), it calls each route v2CreateCalls holds with its
// request, held to a 2xx where it creates; it settles every document the calls left owing a
// settlement, requires each new ask block's ask, and asks graphcensus.ProjectComplete, which names
// any row left without a node, with no project, or with another than its row's.
func TestEveryV2CreateStoresItsNode(t *testing.T) {
	t.Parallel()
	rig := newStoreWriterRig(t)
	ctx := context.Background()
	fixture := seedEveryKind(t, rig)

	calls := v2CreateCalls
	names := slices.Sorted(maps.Keys(calls))

	var blocks []string
	for _, name := range names {
		call := calls[name]
		method, pattern, _ := strings.Cut(name, " ")
		if call.id != nil {
			pattern = strings.Replace(pattern, "{id}", call.id(fixture), 1)
		}
		response := call.sendAs(t, rig, fixture, method, pattern)
		if call.succeeds && (response.Code < 200 || response.Code > 299) {
			t.Errorf("%s answered %d %s, want a 2xx", name, response.Code, response.Body.String())
			continue
		}
		if call.askBlock != "" {
			blocks = append(blocks, call.askBlock)
		}
	}
	asks := settledAskBlocks(t, rig, blocks)

	incomplete, err := graphcensus.ProjectComplete(ctx, rig.database.Pool)
	if err != nil {
		t.Fatalf("read the rows whose node names no project: %v", err)
	}
	if len(incomplete) != 0 {
		t.Errorf("after every /api/v2 create, these rows have no node in their project: %v", incomplete)
	}
	t.Logf("called %d /api/v2 routes; the settlements opened the asks %v", len(names), asks)
}

type v2CreateCall struct {
	postCall
	id           func(everyKindFixture) string
	daemon       bool
	sendPrepared func(t *testing.T, rig *storeWriterRig, fixture everyKindFixture, method, pattern string) *httptest.ResponseRecorder
}

func (c v2CreateCall) sendAs(t *testing.T, rig *storeWriterRig, fixture everyKindFixture, method, pattern string) *httptest.ResponseRecorder {
	t.Helper()
	if c.sendPrepared != nil {
		return c.sendPrepared(t, rig, fixture, method, pattern)
	}
	path := fixture.path(pattern)
	if c.daemon {
		return rig.asProjectDaemon(t, method, path, fixture.project, c.body)
	}
	if method == http.MethodPost {
		return c.send(t, rig.handler, path)
	}
	body := c.body
	if body == nil {
		body = map[string]any{}
	}
	return dispatchRequest(t, rig.handler, method, path, body, "alice")
}

func (r *storeWriterRig) asProjectDaemon(t *testing.T, method, path, project string, body any) *httptest.ResponseRecorder {
	t.Helper()
	caller := newBrokerCaller(t)
	token := r.fresh("a-store-writer-daemon-token")
	r.broker.Says(token, liveDaemonTokenOf(caller.jkt, project))
	response := httptest.NewRecorder()
	r.handler.ServeHTTP(response, caller.presenting(t, method, path, token, body))
	return response
}

var v2CreateCalls = map[string]v2CreateCall{}

// AddV2CreateCalls adds entries to v2CreateCalls, each from the module file of its route (addToMap).
func AddV2CreateCalls(entries map[string]v2CreateCall) struct{} {
	return addToMap("v2CreateCalls", v2CreateCalls, entries, servedAsKeyed)
}
