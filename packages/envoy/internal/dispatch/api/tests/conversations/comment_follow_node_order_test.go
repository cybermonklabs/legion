//go:build testhooks

package conversations_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestACommentInAnAskThreadTakesItsAuthorsNodesInAscendingOrder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	listener := apitest.NewQueueingListener(t, map[string]apitest.FakeSession{
		apitest.BrokerTestSession: {Title: "alice's agent", Capabilities: apitest.QueuedModes},
	})
	rig := testserver.NewIdentityRigOn(t, listener.Url)
	caller := testserver.NewBrokerCaller(t)
	const token = "a-token-proving-the-ask-threads-session"
	rig.Broker.Says(token, apitest.LiveNamedToken(caller.Jkt))
	issue := rig.SeedRoutedIssue(t)
	ask := testserver.OpenAskAs(t, rig.Handler, issue, "the-session-that-asked", "Which option?")

	call := storetest.SingleConnection(t, rig.Database)
	callDeps := rig.Deps
	callDeps.Store = call
	routes := http.NewServeMux()
	testcleanup.Add(t, api.Register(routes, t.Context(), callDeps).Wait)
	backend := singleConnectionBackend(t, ctx, call)

	for _, absent := range []struct{ kind, id string }{
		{graphstore.KindPerson, apitest.BrokerTestPerson},
		{graphstore.KindSession, apitest.BrokerTestSession},
	} {
		if _, held, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, rig.Database.Pool, absent.kind, absent.id); err != nil || held {
			t.Fatalf("the store already holds %s %s: %t (err %v), so two new nodes are not what this races",
				absent.kind, absent.id, held, err)
		}
	}

	other, err := rig.Database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the write that holds the author's person node: %v", err)
	}
	defer other.Rollback(context.Background())
	who := model.Actor{Kind: "user", ID: apitest.BrokerTestPerson}
	at := time.Now().UTC()
	if err := graphstore.Write(ctx, other, []graphstore.Node{
		graphstore.PersonNode(apitest.BrokerTestPerson, who, at, graphstore.NoEvent),
	}, nil); err != nil {
		t.Fatalf("write the author's person node: %v", err)
	}

	commented := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		routes.ServeHTTP(response, caller.Presenting(t, http.MethodPost, "/api/v2/issues/"+issue+"/comments", token,
			map[string]any{"body": "The session answers in the ask's thread.", "ask_id": ask}))
		commented <- response
	}()
	if answer, early := storetest.WaitForQueuedBehind(t, other, backend, commented); early {
		t.Fatalf("the comment finished without waiting at the author's person node: status=%d body=%s",
			answer.Code, answer.Body.String())
	}

	if err := graphstore.Write(ctx, other, []graphstore.Node{
		graphstore.SessionNode(apitest.BrokerTestSession, who, at, graphstore.NoEvent),
	}, nil); err != nil {
		t.Fatalf("write the author's session node beside the comment: %v%s", err, orderDeadlockNote(err))
	}
	if err := other.Commit(ctx); err != nil {
		t.Fatalf("commit the write of the author's two nodes: %v", err)
	}
	if response := testwait.Receive(t, "the comment to finish once the other write committed", commented); response.Code != http.StatusCreated {
		t.Fatalf("the comment in the ask's thread: status=%d body=%s", response.Code, response.Body.String())
	}

	var follows bool
	if err := rig.Database.Pool.QueryRow(ctx,
		`select exists (select 1 from ask_followers where ask_id = $1::uuid and session_id = $2)`,
		ask, apitest.BrokerTestSession).Scan(&follows); err != nil {
		t.Fatalf("read whether the session follows the ask: %v", err)
	}
	if !follows {
		t.Errorf("the session that commented in the ask's thread does not follow the ask")
	}
}

func singleConnectionBackend(t *testing.T, ctx context.Context, single *store.Store) uint32 {
	t.Helper()
	conn, err := single.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire the call's connection: %v", err)
	}
	defer conn.Release()
	return conn.Conn().PgConn().PID()
}

func orderDeadlockNote(err error) string {
	if store.ReadSQLState(err).Is(pgerrcode.DeadlockDetected) {
		return " (" + pgerrcode.DeadlockDetected + ": the two writes took the author's two nodes in opposite orders)"
	}
	return ""
}
