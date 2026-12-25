package routes

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/testwait"
)

const whoamiClosedLogin = "alice@d.example"

type sessionReads struct {
	read func(ctx context.Context, login string) (int64, bool, error)
}

func (s sessionReads) CurrentSessionGeneration(ctx context.Context, login string) (int64, bool, error) {
	return s.read(ctx, login)
}

func (sessionReads) EnsureSession(context.Context, string) (int64, error) { return 0, nil }

func (sessionReads) RevokeSessions(context.Context, string) error { return nil }

func whoamiOnSessions(t *testing.T, sessions auth.SessionStore) http.Handler {
	t.Helper()
	handler, _ := newTestRouterWith(t, func(options *AppContextOptions) {
		options.Sessions = sessions
		options.Identity = identity.CookieIdentity{SigningKey: testSigningKey, Sessions: sessions}
	})
	return handler
}

func signedInCookie(t *testing.T, login string, generation int64, keys auth.SigningKeys) *http.Cookie {
	t.Helper()
	cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(login, generation, keys, false))
	if err != nil {
		t.Fatalf("read the session cookie issued %s: %v", login, err)
	}
	return cookie
}

func serveWhoamiOn(t *testing.T, handler http.Handler, ctx context.Context) <-chan *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequestWithContext(ctx, http.MethodGet, "http://dispatch.test/auth/whoami", nil)
	request.AddCookie(signedInCookie(t, whoamiClosedLogin, 0, testSigningKey))
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		answered <- response
	}()
	return answered
}

func whoamiLineStatus(t *testing.T, logged *logBuffer) int {
	t.Helper()
	lines := routeLines(logged, "/auth/whoami")
	if len(lines) != 1 {
		t.Fatalf("one whoami wrote %d access-log lines, want one:\n%s", len(lines), logged.String())
	}
	status, named := accesslogtest.Status(lines[0])
	if !named {
		t.Fatalf("the access-log line %q names no status", lines[0])
	}
	return status
}

// A whoami whose client leaves while its sign-in read (pageLogin) reads its cookie's session is logged 499,
// and no line of the run says 5xx. The session store's read waits on the request's own context and
// ends with that context's error, as a database read on the request's context ends once its client
// has gone; the client leaves only once the read has begun, so the request ends inside the read.
//
//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault, through captureAccessLog).
func TestAWhoamiWhoseClientLeftDuringTheSessionReadIsLoggedClosed(t *testing.T) {
	reading := make(chan struct{}, 1)
	handler := whoamiOnSessions(t, sessionReads{read: func(ctx context.Context, _ string) (int64, bool, error) {
		select {
		case reading <- struct{}{}:
		default:
		}
		<-ctx.Done()
		return 0, false, fmt.Errorf("read the session generation: %w", ctx.Err())
	}})
	logged := captureAccessLog(t)

	leaving, leave := context.WithCancel(t.Context())
	defer leave()
	answered := serveWhoamiOn(t, handler, leaving)
	testwait.Receive(t, "the sign-in read to read the cookie's session", reading)
	leave()
	testwait.Receive(t, "the answer to a whoami whose client left during its session read", answered)

	if status := whoamiLineStatus(t, logged); status != accesslog.StatusClientClosed {
		t.Errorf("the access-log line of a whoami whose client left during its session read reads status=%d, want %d: a client's leaving is no server fault",
			status, accesslog.StatusClientClosed)
	}
	if faults := accesslogtest.FaultLines(logged.String()); len(faults) > 0 {
		t.Errorf("a client's leaving wrote %d access-log lines of a 5xx, want none:\n%s", len(faults), strings.Join(faults, "\n"))
	}
}

// The control of TestAWhoamiWhoseClientLeftDuringTheSessionReadIsLoggedClosed: a session store that
// fails under a live client is answered 500 IDENTITY_ERROR and logged a 5xx, never 499, and a WARN
// or ERROR line of the log names the store's error by its type and the line that logged it, never
// by its text (apirefusal.LogFields), so an operator reading a 500 of whoami can tell what the read
// failed on.
//
//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault, through captureAccessLog).
func TestAWhoamiWhoseSessionStoreFailsIsStillAFault(t *testing.T) {
	const storeFault = "the session store stopped answering the whoami fault control"
	handler := whoamiOnSessions(t, sessionReads{read: func(context.Context, string) (int64, bool, error) {
		return 0, false, errors.New(storeFault)
	}})
	logged := captureAccessLog(t)

	response := testwait.Receive(t, "the answer to a whoami whose session store failed", serveWhoamiOn(t, handler, t.Context()))
	if response.Code != http.StatusInternalServerError || !strings.Contains(response.Body.String(), `"code":"IDENTITY_ERROR"`) {
		t.Fatalf("a live whoami whose session store failed was answered %d %s, want 500 IDENTITY_ERROR", response.Code, response.Body.String())
	}
	if status := whoamiLineStatus(t, logged); status != response.Code {
		t.Errorf("the access-log line of a live whoami whose session store failed reads status=%d, want the %d it was answered: the store's failure is a server fault",
			status, response.Code)
	}

	if strings.Contains(response.Body.String(), storeFault) {
		t.Errorf("the 500 answer %q holds the session store's error text", response.Body.String())
	}
	if strings.Contains(logged.String(), storeFault) {
		t.Errorf("the log holds the session store's error text:\n%s", logged.String())
	}
	var logs []string
	for line := range strings.Lines(logged.String()) {
		if (strings.Contains(line, "level=WARN") || strings.Contains(line, "level=ERROR")) &&
			strings.Contains(line, "error_types=[*errors.errorString]") && strings.Contains(line, " site=") {
			logs = append(logs, line)
		}
	}
	if len(logs) == 0 {
		t.Errorf("no WARN or ERROR line of the log names the session store's error type and its site, so nothing says what the 500 failed on:\n%s", logged.String())
	}
}
