package callers

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/listener/callerstest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAHalfClosedRequestGetsNoAnswerFromAnOldKeySet(t *testing.T) {
	t.Parallel()
	issuer := oidctest.New(t)
	signing := issuer.PublishKey(t, "key-a")
	keys, err := oidc.NewKeys(testwait.Context(t), issuer.URL(), oidc.WithWaitArm(testwait.BoundArm(t)))
	if err != nil {
		t.Fatal(err)
	}
	fake := clocktest.New(time.Unix(0, 0))
	keys.Now = fake.Now
	verifier := oidc.DiscoveredVerifier(oidc.NewWithKeys(issuer.URL(), callerstest.Audience, keys))
	token := issuer.Mint(t, signing, issuer.Claims(callerstest.Subject, callerstest.Audience))
	sessions := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "the session list") })
	server := httptest.NewServer(Admit(Auth{Verifier: verifier, Logger: logging.NewWithWriter("half-close", &logtest.Buffer{}), Clock: fake}, sessions))
	t.Cleanup(server.Close)
	addr := server.Listener.Addr().String()
	if status := rawSessionsStatus(t, addr, token, false); status != http.StatusOK {
		t.Fatalf("a token signed by the published key-a: status %d, want 200", status)
	}
	issuer.Withdraw("key-a")
	issuer.PublishKey(t, "key-b")
	issuer.HoldKeys(t)
	fake.Advance(keys.Lifetime + keys.MinRefresh)
	if status := rawSessionsStatus(t, addr, token, true); status != http.StatusUnauthorized {
		t.Fatalf("a half-closed request with a token signed by the withdrawn key-a, the key set Lifetime + MinRefresh old: status %d, want 401", status)
	}
}

func rawSessionsStatus(t *testing.T, addr, bearer string, halfClose bool) int {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := fmt.Fprintf(conn, "GET /v1/sessions HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer %s\r\nConnection: close\r\n\r\n", addr, bearer); err != nil {
		t.Fatal(err)
	}
	if halfClose {
		if err := conn.(*net.TCPConn).CloseWrite(); err != nil {
			t.Fatal(err)
		}
	}
	if giveUp, bounded := testwait.GiveUpAt(t); bounded {
		if err := conn.SetReadDeadline(giveUp); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := io.ReadAll(conn)
	if err != nil {
		t.Fatalf("reading the answer: %v", err)
	}
	var status int
	if _, err := fmt.Sscanf(strings.SplitN(string(raw), "\r\n", 2)[0], "HTTP/1.1 %d", &status); err != nil {
		t.Fatalf("the answer's status line %q: %v", strings.SplitN(string(raw), "\r\n", 2)[0], err)
	}
	return status
}
