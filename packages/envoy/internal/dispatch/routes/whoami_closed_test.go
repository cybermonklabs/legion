package routes

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/testwait"
)

// whoami_closed_test.go holds the access-log line of GET /auth/whoami to what ended the request
// while the router's login read the cookie's session (CookieIdentity.Login's one read,
// CurrentSessionGeneration): a client that left is logged 499 (accesslog.StatusClientClosed), and
// a session store that fails under a live client is still a 5xx, with its error in the log.
// Production logged one whoami whose client had left as a 500 IDENTITY_ERROR on 2026-12-01, and
// nothing in any log said what the read had failed on.

// whoamiClosedLogin is the person each request of this file's tests signs in as.
const whoamiClosedLogin = "alice@d.example"

// sessionReads is a session store whose read of a person's session generation is read, the one
// read the router's login makes of a cookie (identity.CookieIdentity); it ensures and revokes
// nothing.
type sessionReads struct {
	read func(ctx context.Context, login string) (int64, bool, error)
}

func (s sessionReads) CurrentSessionGeneration(ctx context.Context, login string) (int64, bool, error) {
	return s.read(ctx, login)
}

func (sessionReads) EnsureSession(context.Context, string) (int64, error) { return 0, nil }

func (sessionReads) RevokeSessions(context.Context, string) error { return nil }

// whoamiOnSessions is the router production mounts (New) for a person's browser, its access-log
// lines and all, with cookie identity read through sessions, as a dev sign-in server's is: no
// sign-in issuer, so no membership to confirm after the session read.
func whoamiOnSessions(t *testing.T, sessions auth.SessionStore) http.Handler {
	t.Helper()
	handler, _ := newTestRouterWith(t, func(options *AppContextOptions) {
		options.Sessions = sessions
		options.Identity = identity.CookieIdentity{SigningKey: testSigningKey, Sessions: sessions}
	})
	return handler
}

// signedInCookie is the session cookie a sign-in issues login at generation, signed under keys
// (auth.IssueSessionCookie).
func signedInCookie(t *testing.T, login string, generation int64, keys auth.SigningKeys) *http.Cookie {
	t.Helper()
	cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(login, generation, keys, false))
	if err != nil {
		t.Fatalf("read the session cookie issued %s: %v", login, err)
	}
	return cookie
}

// serveWhoamiOn serves GET /auth/whoami on handler with whoamiClosedLogin's cookie, on ctx, on a
// goroutine of its own, and answers the channel its response arrives on. The request is built
// here, on the test's goroutine.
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

// lineStatus is the status an access-log line names.
var lineStatus = regexp.MustCompile(` status=(\d+) `)

// whoamiLineStatus is the status of the one access-log line of GET /auth/whoami logged holds,
// failing the test when it holds not exactly one.
func whoamiLineStatus(t *testing.T, logged *logBuffer) string {
	t.Helper()
	lines := routeLines(logged, "/auth/whoami")
	if len(lines) != 1 {
		t.Fatalf("one whoami wrote %d access-log lines, want one:\n%s", len(lines), logged.String())
	}
	match := lineStatus.FindStringSubmatch(lines[0])
	if match == nil {
		t.Fatalf("the access-log line %q names no status", lines[0])
	}
	return match[1]
}

// serverFaultLines are the access-log lines logged holds whose status is a 5xx.
func serverFaultLines(logged *logBuffer) []string {
	var faults []string
	for _, line := range accesslogtest.Lines(logged.String()) {
		if match := lineStatus.FindStringSubmatch(line); match != nil && strings.HasPrefix(match[1], "5") {
			faults = append(faults, line)
		}
	}
	return faults
}

// A whoami whose client leaves while the router's login reads its cookie's session is logged 499,
// and no line of the run says 5xx. The session store's read waits on the request's own context and
// ends with that context's error, as a database read on the request's context ends once its client
// has gone; the client leaves only once the read has begun, so the request ends inside the read.
func TestAWhoamiWhoseClientLeftDuringTheSessionReadIsLoggedClosed(t *testing.T) {
	// Not parallel: it replaces the process's default logger (logtest.SetDefault, through
	// captureAccessLog).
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
	testwait.Receive(t, "the router's login to read the cookie's session", reading)
	leave()
	testwait.Receive(t, "the answer to a whoami whose client left during its session read", answered)

	if status := whoamiLineStatus(t, logged); status != strconv.Itoa(accesslog.StatusClientClosed) {
		t.Errorf("the access-log line of a whoami whose client left during its session read reads status=%s, want %d: a client's leaving is no server fault",
			status, accesslog.StatusClientClosed)
	}
	if faults := serverFaultLines(logged); len(faults) > 0 {
		t.Errorf("a client's leaving wrote %d access-log lines of a 5xx, want none:\n%s", len(faults), strings.Join(faults, "\n"))
	}
}

// The control of TestAWhoamiWhoseClientLeftDuringTheSessionReadIsLoggedClosed: a session store that
// fails under a live client is answered 500 IDENTITY_ERROR and logged a 5xx, never 499, and the
// store's error is in the log on a WARN or ERROR line, so an operator reading a 500 of whoami can
// tell what the read failed on.
func TestAWhoamiWhoseSessionStoreFailsIsStillAFault(t *testing.T) {
	// Not parallel: it replaces the process's default logger (logtest.SetDefault, through
	// captureAccessLog).
	const storeFault = "the session store stopped answering the whoami fault control"
	handler := whoamiOnSessions(t, sessionReads{read: func(context.Context, string) (int64, bool, error) {
		return 0, false, errors.New(storeFault)
	}})
	logged := captureAccessLog(t)

	response := testwait.Receive(t, "the answer to a whoami whose session store failed", serveWhoamiOn(t, handler, t.Context()))
	if response.Code != http.StatusInternalServerError || !strings.Contains(response.Body.String(), `"code":"IDENTITY_ERROR"`) {
		t.Fatalf("a live whoami whose session store failed was answered %d %s, want 500 IDENTITY_ERROR", response.Code, response.Body.String())
	}
	if status := whoamiLineStatus(t, logged); status != strconv.Itoa(response.Code) {
		t.Errorf("the access-log line of a live whoami whose session store failed reads status=%s, want the %d it was answered: the store's failure is a server fault",
			status, response.Code)
	}

	var logs []string
	for line := range strings.Lines(logged.String()) {
		if (strings.Contains(line, "level=WARN") || strings.Contains(line, "level=ERROR")) && strings.Contains(line, storeFault) {
			logs = append(logs, line)
		}
	}
	if len(logs) == 0 {
		t.Errorf("no WARN or ERROR line of the log names the session store's error %q, so nothing says what the 500 failed on:\n%s", storeFault, logged.String())
	}
}
