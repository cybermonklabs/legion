//go:build testhooks

package docs

import (
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

type countedLogins struct {
	identity.Identity
	lookups atomic.Int64
}

func (c *countedLogins) Login(r *http.Request) (string, error) {
	c.lookups.Add(1)
	return c.Identity.Login(r)
}

// A document socket served with a caller in the request (WithDecidedSocketCaller) takes that caller,
// even when the header names bob, a person the service's header identity would resolve. The identity
// Controls: a resolveSocketCaller that asks the identity before it reads the handed caller registers bob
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
		{name: "a read-only person handed on an open issue's document", caller: SocketCaller{Actor: PersonCaller("carol").Actor, ReadOnly: true}, scope: "readonly"},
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
