//go:build testhooks

package docs

import (
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// A document socket the api package hands a caller (WithSocketCaller) is that caller, on a request
// whose header names bob, a person the service's header identity would resolve, and the identity
// is asked nothing. A broker-issued token's session, with its owner, Proven and Act, is registered
// as that whole actor and opens read-only on an open issue's document, which a person may write:
// no caller but a person writes through a socket. A person handed as carol is registered as carol,
// not bob, and opens read-write on the same kind of document. With no caller handed, the header
// identity decides: carol's header registers carol, Proven, and a request naming nobody is
// refused with the docs package's own 401, as text/plain with nosniff, naming the process
// ProcessName reports.
//
// Controls: a requestCaller that asks the identity before it reads the handed caller registers bob
// rather than the handed caller and counts a lookup; one that asks and then takes the handed caller
// still counts a lookup. An authorize that admits every caller writable opens the session
// read-write and fails the first case; one that admits no handed caller writable fails the second.
// A fallback that stops asking the identity, or that writes its refusal as JSON, fails the last.
func TestADocumentSocketTakesTheCallerItIsHanded(t *testing.T) {
	t.Parallel()
	newCountingService := func(t *testing.T) (*Service, string, *countedLogins) {
		t.Helper()
		service, artifactID := newTestService(t)
		service.settle = time.Hour
		seedServiceText(t, service, artifactID, "before")
		logins := &countedLogins{Identity: service.identity}
		service.identity = logins
		return service, artifactID, logins
	}

	for _, c := range []struct {
		name   string
		caller SocketCaller
		scope  string
	}{
		{name: "a session handed on an open issue's document", caller: SocketCaller{Actor: tokenSession()}, scope: "readonly"},
		{name: "a person handed on an open issue's document", caller: PersonCaller("carol"), scope: "read-write"},
	} {
		t.Run(c.name, func(t *testing.T) {
			service, artifactID, logins := newCountingService(t)
			server := handedCallerServer(t, service, c.caller)
			connectWithScope(t, server.URL, artifactID, "bob", c.scope, "before\n")
			if registered := service.ConnectedActors(artifactID); !reflect.DeepEqual(registered, []model.Actor{c.caller.Actor}) {
				t.Fatalf("the room registered %+v, want the handed caller %+v alone, not bob, whom the header names", registered, c.caller.Actor)
			}
			if lookups := logins.lookups.Load(); lookups != 0 {
				t.Fatalf("the document service asked its identity %d times for a socket handed its caller, want none", lookups)
			}
		})
	}

	t.Run("no caller handed", func(t *testing.T) {
		service, artifactID, logins := newCountingService(t)
		server := newTestServer(t, service)
		connectWithScope(t, server.URL, artifactID, "carol", "read-write", "before\n")
		carol := model.Actor{Kind: "user", ID: "carol", Proven: true}
		if registered := service.ConnectedActors(artifactID); !reflect.DeepEqual(registered, []model.Actor{carol}) {
			t.Fatalf("the room registered %+v, want carol %+v, whom the header names", registered, carol)
		}
		if lookups := logins.lookups.Load(); lookups != 1 {
			t.Fatalf("the document service asked its identity %d times for one socket handed no caller, want once", lookups)
		}

		connection, response, err := gws.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http")+"/ws/doc/"+artifactID, nil)
		if err == nil {
			_ = connection.Close()
			t.Fatal("a socket whose request names nobody was opened, want it refused")
		}
		if response == nil {
			t.Fatalf("a socket whose request names nobody got no answer: %v", err)
		}
		defer response.Body.Close()
		if response.StatusCode != http.StatusUnauthorized {
			t.Fatalf("a socket whose request names nobody was answered %d, want 401", response.StatusCode)
		}
		if kind, sniff := response.Header.Get("Content-Type"), response.Header.Get("X-Content-Type-Options"); kind != "text/plain; charset=utf-8" || sniff != "nosniff" {
			t.Fatalf("the 401 is Content-Type %q with X-Content-Type-Options %q, want the docs package's text/plain refusal with nosniff", kind, sniff)
		}
		if named := response.Header.Get(ProcessHeader); named != service.ProcessName() {
			t.Fatalf("the 401 names process %q, want %q, the name ProcessName reports", named, service.ProcessName())
		}
	})
}
