package docs

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest/schemapage"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

func socketURL(serverURL, id string) string {
	return "ws" + strings.TrimPrefix(serverURL, "http") + "/ws/doc/" + id + "?" + schemapage.Query()
}

func admitSocket(t *testing.T, serverURL, id, what string) *gws.Conn {
	t.Helper()
	return admitSocketAt(t, socketURL(serverURL, id), what)
}

func admitSocketAt(t *testing.T, url, what string) *gws.Conn {
	t.Helper()
	connection, response, err := documentDialer(t).Dial(url, http.Header{"X-Dispatch-User": []string{"alice"}})
	if err != nil {
		status := "no response"
		if response != nil {
			status = response.Status
		}
		t.Fatalf("%s: the socket was refused (%s: %v), want it admitted", what, status, err)
	}
	testcleanup.Add(t, func() { _ = connection.Close() })
	_ = connection.SetReadDeadline(socketDeadline(t))
	if _, message, err := connection.ReadMessage(); err != nil {
		t.Fatalf("%s: the socket's first frame = %q (%v), want the room's sync", what, message, err)
	}
	_ = connection.SetReadDeadline(time.Time{})
	return connection
}

func (s *Service) addConnection(room string, id uint64, actor model.Actor) {
	s.addAdmittedConnection(room, id, actor, true)
}

func (s *Service) addReadOnlyConnection(room string, id uint64, actor model.Actor) {
	s.addAdmittedConnection(room, id, actor, false)
}

func (s *Service) addAdmittedConnection(room string, id uint64, actor model.Actor, writable bool) {
	state := s.lockState(room)
	defer s.unlockState(room, state)
	if _, registered := state.connected[id]; !registered && !s.reserveConnection() {
		panic(fmt.Sprintf("register connection %d on room %s: the connection cap (%d) is reached", id, room, s.connectionCap))
	}
	s.registerConnectionLocked(state, id, actor, writable, !state.closed, nil)
}
