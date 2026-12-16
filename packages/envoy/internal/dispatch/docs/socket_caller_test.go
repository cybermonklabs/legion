package docs

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// A document socket's caller is the one its request's context names (WithSocketCaller), where
// the API resolved the request's credential, and the sign-in cookie the request also carries
// decides nothing. A read-only caller joins its room read-only, and the answer to its token
// keeps it so. A request whose context names no caller is the cookie's, as before: its person
// writes, and a request with no cookie is refused before the upgrade.
func TestASocketCallerFromTheContextDecides(t *testing.T) {
	t.Parallel()
	bob := model.Actor{Kind: "user", ID: "bob", Proven: true}
	for _, row := range []struct {
		name   string
		caller *SocketCaller
		scope  string
		actor  string
	}{
		{name: "a read-only caller in the context", caller: &SocketCaller{Actor: bob, ReadOnly: true}, scope: "readonly", actor: "bob"},
		{name: "a writing caller in the context", caller: &SocketCaller{Actor: bob}, scope: "read-write", actor: "bob"},
		{name: "no caller in the context", scope: "read-write", actor: "alice"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := newTestService(t)
			server := httptest.NewServer(socketCallerHandler(service, row.caller))
			testcleanup.Add(t, server.Close)
			peer := connectPeer(t, server.URL, artifactID, "alice")
			granted, err := peer.AwaitAuthentication(t, strconv.Itoa(pmdoc.SchemaVersion()))
			if err != nil {
				t.Fatalf("authenticate the socket: %v", err)
			}
			if granted != row.scope {
				t.Fatalf("the socket was granted %q, want %q", granted, row.scope)
			}
			state := service.room(artifactID)
			state.mu.Lock()
			var registered []string
			for _, actor := range state.connected {
				registered = append(registered, actor.ID)
			}
			state.mu.Unlock()
			if len(registered) != 1 || registered[0] != row.actor {
				t.Fatalf("the room registered the socket as %q, want [%s]", registered, row.actor)
			}
		})
	}

	t.Run("no caller in the context and no cookie", func(t *testing.T) {
		t.Parallel()
		service, artifactID := newTestService(t)
		server := httptest.NewServer(socketCallerHandler(service, nil))
		testcleanup.Add(t, server.Close)
		url := "ws" + strings.TrimPrefix(server.URL, "http") + "/ws/doc/" + artifactID
		connection, response, err := documentDialer(t).Dial(url, nil)
		if err == nil {
			_ = connection.Close()
			t.Fatal("a socket with no caller in its context and no cookie was upgraded")
		}
		if response == nil || response.StatusCode != http.StatusUnauthorized {
			t.Fatalf("a socket with no caller in its context and no cookie was refused %v (%v), want 401", response, err)
		}
	})
}

// socketCallerHandler serves service's document socket with caller in each request's context, as
// the API's resolution of a credential puts it there, or with none where caller is nil.
func socketCallerHandler(service *Service, caller *SocketCaller) http.Handler {
	if caller == nil {
		return http.HandlerFunc(service.ServeHTTP)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		service.ServeHTTP(w, r.WithContext(WithSocketCaller(r.Context(), *caller)))
	})
}
