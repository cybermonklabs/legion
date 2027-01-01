//go:build testhooks

package access_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/packages/envoy/cipheroauth"
	"github.com/cybermonklabs/legion/packages/envoy/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAnOpenSocketClosesOnceItsWorkflowsTokenLostItsProject(t *testing.T) {
	t.Parallel()
	holdOpenSocketsToALoss(t, lossNamed(t, "a workflow's named token").of(apitest.PrivateTestProject))
}

func TestAnOpenSocketClosesOnceItsPersonsTokenLostOneOfTwoProjects(t *testing.T) {
	t.Parallel()
	holdOpenSocketsToALoss(t, projectLoss{
		answer: personsToken(apitest.ListedPerson, cipheroauth.ProjectScopePerson),
		listed: []string{apitest.BrokerTestProject, apitest.PrivateTestProject}, lost: []string{apitest.PrivateTestProject},
	})
}

type lossSockets struct {
	live *testserver.SocketClient
	room *docstest.Peer
}

func (sockets lossSockets) hear(t *testing.T, whose, words string) {
	t.Helper()
	for heard := false; !heard; {
		_, event := testserver.NextEvent(t, sockets.live, "events")
		heard = strings.Contains(string(event.Payload), words)
	}
	testwait.Until(t, "the document socket of "+whose+" to bring "+words, func() (string, bool) {
		text := roomText(sockets.room)
		return text, strings.Contains(text, words)
	})
}

func roomText(peer *docstest.Peer) string {
	fragment := peer.Doc.GetXmlFragment("prosemirror")
	var text string
	peer.Doc.Transact(func(txn *crdt.Transaction) {
		if tree, err := pmdoc.ReadInTransaction(txn, fragment); err == nil {
			text, _ = pmdoc.Render(tree)
		}
	}, nil)
	return text
}

func holdOpenSocketsToALoss(t *testing.T, loss projectLoss) {
	t.Helper()
	const check = requestkit.RoomReadIntervalForTest / 3
	const losing, keeping = "a-token-that-loses-its-project", "a-token-that-keeps-its-project"
	fake := clocktest.New(time.Now())
	opened := fake.Now()
	rig := testserver.NewPrivateDocumentRig(t, testserver.TestServerOptions{
		Lifetime: t.Context(), Relay: true, DocumentSocket: true, Clock: fake, CredentialCheck: check,
	}, func(options *ciphertoken.Options) { options.Now = fake.Now })
	(*api.ServerSocketCheckBoundForTest(rig.Served)) = time.Hour
	server := httptest.NewServer(rig.Handler)
	testcleanup.Add(t, server.Close)

	answer := loss.answer(rig.Caller.Jkt)
	answer.ValidFor = new(int64(check / time.Second))
	document := rig.Private.Document
	sockets := map[string]lossSockets{}
	for _, token := range []string{losing, keeping} {
		rig.Broker.Says(token, loss.before(answer))
		header := apitest.PresentedHeaders(rig.Caller.Presenting(t, http.MethodGet, core.LiveSocketPatternForTest, token, nil))
		live := testserver.OpenLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(server.URL, "http")+core.LiveSocketPatternForTest, header).
			ServedBy(rig.Database).Read()
		testserver.SubscribeEvents(t, live, "events", nil)
		sockets[token] = lossSockets{live: live, room: apitest.OpenRigRoom(t, server, document, testserver.PresentingAt(t, rig.Caller, document, token), token)}
	}
	write := func(words string) {
		apitest.RequireTaken(t, "rename the private issue",
			rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+rig.Private.Issue, map[string]any{"title": words}), http.StatusOK)
		apitest.RequireTaken(t, "edit the private document",
			rig.AsPerson(t, http.MethodPost, "/api/v1/artifacts/"+document+"/edits", apitest.InsertAtEnd(words)), http.StatusOK)
	}
	write("Written while both tokens list the project")
	for token, open := range sockets {
		open.hear(t, token, "Written while both tokens list the project")
	}

	asked := rig.Broker.Count()
	next := testserver.CheckedThrough(t, rig.Served, fake, opened.Add(check), 1, check, 4)
	if renewed := rig.Broker.Count() - asked; renewed < 2 {
		t.Fatalf("the sockets' check asked the broker %d times, want one time at least for each of the two tokens", renewed)
	}
	for token, open := range sockets {
		if !open.live.Open() || apitest.Ended(open.room.Ended) {
			t.Fatalf("%s: an answer that did not change left the live socket open: %t, and the document socket: %t, want both open",
				token, open.live.Open(), !apitest.Ended(open.room.Ended))
		}
	}

	rig.Broker.Says(losing, loss.after(answer))
	testserver.CheckedThrough(t, rig.Served, fake, next, 1, check, 4)
	t.Run("the live socket closes", func(t *testing.T) {
		testwait.Eventually(t, "the live socket to close", func() bool { return !sockets[losing].live.Open() })
		if closed := sockets[losing].live.CloseError(t); closed.Code != gws.ClosePolicyViolation {
			t.Errorf("the live socket closed with %d %q, want %d", closed.Code, closed.Text, gws.ClosePolicyViolation)
		}
	})
	t.Run("the document socket closes", func(t *testing.T) {
		testwait.Eventually(t, "the document socket to close", func() bool { return apitest.Ended(sockets[losing].room.Ended) })
	})

	write("Written after the loss")
	sockets[keeping].hear(t, keeping, "Written after the loss")
	for len(sockets[losing].live.Frames) > 0 {
		if frame := string(<-sockets[losing].live.Frames); strings.Contains(frame, "Written after the loss") {
			t.Errorf("the live socket brought a private event after the loss: %s", frame)
		}
	}
	if text := apitest.RenderDocument(t, sockets[losing].room.Doc); strings.Contains(text, "Written after the loss") {
		t.Errorf("the document socket brought an update of the private document after the loss: %s", text)
	}
}
