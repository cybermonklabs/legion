package routes

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
)

// signInStub is an Identity whose Login answers what the function answers.
type signInStub func(*http.Request) (string, error)

func (s signInStub) Login(r *http.Request) (string, error) { return s(r) }

// failedSignInLogin is the person a failed sign-in's error names. No request of these tests
// carries it, so a log line that holds it copied the error's text.
const failedSignInLogin = "leak@d.example"

// signedInLogin is the person a sign-in that succeeds names. The request's own access-log line
// names its caller, as every signed-in request's line does; no other line may.
const signedInLogin = "inside@example.com"

// gitHubProxyRead is the proxy read these tests send.
const gitHubProxyRead = "http://dispatch.test/api/github/rest/repos/acme/web/pulls/1"

// captureDebugLog sends the default logger's lines, debug ones included, to a buffer until the
// test ends, through a text handler, the one cmd/dispatch installs, so the one debug line of a
// request its client closed (accesslog.ClosedByClient) can be counted.
func captureDebugLog(t *testing.T) *logBuffer {
	t.Helper()
	logged := &logBuffer{}
	logtest.SetDefault(t, slog.NewTextHandler(logged, &slog.HandlerOptions{Level: slog.LevelDebug}))
	return logged
}

// proxyReadLines serves request on handler and answers its response, every line it wrote and its
// one access-log line, failing the test unless it wrote exactly one.
func proxyReadLines(t *testing.T, logged *logBuffer, handler http.Handler, request *http.Request) (*httptest.ResponseRecorder, string, string) {
	t.Helper()
	mark := logged.Len()
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	written := logged.String()[mark:]
	lines := routeLinesIn(written, githubRESTPath.Pattern())
	if len(lines) != 1 {
		t.Fatalf("the proxy read wrote %d access-log lines, want one:\n%s", len(lines), written)
	}
	return response, written, lines[0]
}

// linesHolding are the lines of written that hold text.
func linesHolding(written, text string) []string {
	var lines []string
	for line := range strings.SplitSeq(written, "\n") {
		if strings.Contains(line, text) {
			lines = append(lines, line)
		}
	}
	return lines
}

// heldOnlyBy fails t where a line of written other than line holds login.
func heldOnlyBy(t *testing.T, written, line, login string) {
	t.Helper()
	for _, held := range linesHolding(written, login) {
		if held != line {
			t.Errorf("a line carries %s: %s", login, held)
		}
	}
}

// A client that leaves while the proxy works is no fault of the server's: whether it closes the
// request during the sign-in read or during the restricted-member read after it, the request's
// line reads 499 with accesslog.ClosedByClient's one debug line, no WARN or ERROR line is written,
// and the client is answered as before.
//
//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault, through captureDebugLog).
func TestTheGitHubProxyReadsItsClientsCloseAs499(t *testing.T) {
	closedRead := func() *http.Request {
		request := httptest.NewRequest(http.MethodGet, gitHubProxyRead, nil)
		closed, closeClient := context.WithCancel(request.Context())
		closeClient()
		return request.WithContext(closed)
	}
	for _, row := range []struct {
		name    string
		handler func(t *testing.T) http.Handler
		answers int
		body    string
	}{
		{
			name: "the sign-in read",
			handler: func(t *testing.T) http.Handler {
				handler, _ := newTestRouterWith(t, func(options *AppContextOptions) {
					options.Identity = signInStub(func(r *http.Request) (string, error) {
						<-r.Context().Done()
						return "", fmt.Errorf("read the session of %s: %w", failedSignInLogin, r.Context().Err())
					})
				})
				return handler
			},
			answers: http.StatusInternalServerError,
			body:    `{"code":"IDENTITY_ERROR","error":"identity resolution failed"}`,
		},
		{
			name: "the restricted-member read",
			handler: func(t *testing.T) http.Handler {
				return storeRouterWith(t, storetest.Open(t), func(*peoplestore.PgPeopleStore) identity.Identity {
					return signInStub(func(*http.Request) (string, error) { return signedInLogin, nil })
				})
			},
			answers: http.StatusInternalServerError,
			body:    `{"code":"` + apicode.InternalError.Name() + `","error":"the GitHub proxy could not read what kind of member its caller is"}`,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			handler := row.handler(t)
			logged := captureDebugLog(t)
			response, written, line := proxyReadLines(t, logged, handler, closedRead())
			if !strings.Contains(line, " status=499 ") {
				t.Errorf("its access-log line does not read status=499: %s", line)
			}
			if faults := append(linesHolding(written, " level=WARN "), linesHolding(written, " level=ERROR ")...); len(faults) > 0 {
				t.Errorf("it wrote %d WARN or ERROR lines for a client that left, want none:\n%s", len(faults), strings.Join(faults, "\n"))
			}
			if closes := linesHolding(written, `level=DEBUG msg="dispatch: request closed by its client"`); len(closes) != 1 {
				t.Errorf("it wrote %d lines saying its client closed it, want one:\n%s", len(closes), written)
			}
			if leaks := linesHolding(written, failedSignInLogin); len(leaks) > 0 {
				t.Errorf("%d lines carry the failed sign-in's login:\n%s", len(leaks), strings.Join(leaks, "\n"))
			}
			heldOnlyBy(t, written, line, signedInLogin)
			if body := strings.TrimSpace(response.Body.String()); response.Code != row.answers || body != row.body {
				t.Errorf("answered %d %s, want %d %s, as before", response.Code, body, row.answers, row.body)
			}
		})
	}
}

// A sign-in on the proxy that fails for any other reason than the client's close, and is answered
// with a 5xx, writes one WARN line beside its answer that names the route, the code and the cause
// as docs.LoggedFault renders it, never the error's text, which can name the person: here a login
// no request carries. A sign-in refused 401 writes no such line.
//
//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault, through captureDebugLog).
func TestTheGitHubProxysSignInFailureLogsOneWarnNamingItsCause(t *testing.T) {
	for _, row := range []struct {
		name    string
		err     error
		answers int
		code    string
		warns   bool
	}{
		{
			name:    "IDENTITY_ERROR",
			err:     fmt.Errorf("read the session of %s: %w", failedSignInLogin, context.DeadlineExceeded),
			answers: http.StatusInternalServerError,
			code:    "IDENTITY_ERROR",
			warns:   true,
		},
		{
			name:    "SIGNIN_UNAVAILABLE",
			err:     fmt.Errorf("%w: renew %s: %w", identity.ErrSignInUnavailable, failedSignInLogin, context.DeadlineExceeded),
			answers: http.StatusServiceUnavailable,
			code:    "SIGNIN_UNAVAILABLE",
			warns:   true,
		},
		{
			name:    "NO_IDENTITY",
			err:     fmt.Errorf("no session for %s: %w", failedSignInLogin, identity.ErrNoIdentity),
			answers: http.StatusUnauthorized,
			code:    "NO_IDENTITY",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			handler, _ := newTestRouterWith(t, func(options *AppContextOptions) {
				options.Identity = signInStub(func(*http.Request) (string, error) { return "", row.err })
			})
			logged := captureDebugLog(t)
			response, written, line := proxyReadLines(t, logged, handler, httptest.NewRequest(http.MethodGet, gitHubProxyRead, nil))
			if !strings.Contains(line, fmt.Sprintf(" status=%d ", row.answers)) {
				t.Errorf("its access-log line does not read status=%d: %s", row.answers, line)
			}
			if !strings.Contains(response.Body.String(), `"code":"`+row.code+`"`) || response.Code != row.answers {
				t.Errorf("answered %d %s, want %d %s", response.Code, response.Body.String(), row.answers, row.code)
			}
			if leaks := linesHolding(written, failedSignInLogin); len(leaks) > 0 {
				t.Errorf("%d lines carry the failed sign-in's login:\n%s", len(leaks), strings.Join(leaks, "\n"))
			}
			warnings := linesHolding(written, " level=WARN ")
			if !row.warns {
				if len(warnings) > 0 {
					t.Errorf("a sign-in refused %d wrote %d WARN lines, want none:\n%s", row.answers, len(warnings), strings.Join(warnings, "\n"))
				}
				return
			}
			if len(warnings) != 1 {
				t.Fatalf("it wrote %d WARN lines, want one naming the cause:\n%s", len(warnings), written)
			}
			// Each field is followed by a space, so one at the end of the line is read as one too.
			warning := warnings[0] + " "
			for _, want := range []string{
				`msg="dispatch: caller lookup failed"`,
				" route=" + githubRESTPath.Pattern() + " ",
				" code=" + row.code + " ",
				`sentinel="context deadline exceeded"`,
			} {
				if !strings.Contains(warning, want) {
					t.Errorf("its WARN line does not hold %s: %s", want, warnings[0])
				}
			}
		})
	}
}

// A restricted-member read that fails while its client stays connected is the server's fault: the
// proxy answers 500 and writes one ERROR line that names the cause as docs.LoggedFault renders it,
// here a passed deadline, and no part of the error's text.
//
//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault, through captureDebugLog).
func TestTheGitHubProxysRestrictedMemberReadFailureLogsItsCause(t *testing.T) {
	handler := storeRouterWith(t, storetest.Open(t), func(*peoplestore.PgPeopleStore) identity.Identity {
		return signInStub(func(*http.Request) (string, error) { return signedInLogin, nil })
	})
	logged := captureDebugLog(t)
	request := httptest.NewRequest(http.MethodGet, gitHubProxyRead, nil)
	passed, cancel := context.WithDeadline(request.Context(), time.Now().Add(-time.Minute))
	t.Cleanup(cancel)
	response, written, line := proxyReadLines(t, logged, handler, request.WithContext(passed))

	if !strings.Contains(line, " status=500 ") {
		t.Errorf("its access-log line does not read status=500: %s", line)
	}
	if body := response.Body.String(); response.Code != http.StatusInternalServerError || !strings.Contains(body, `"code":"`+apicode.InternalError.Name()+`"`) {
		t.Errorf("answered %d %s, want 500 %s", response.Code, body, apicode.InternalError.Name())
	}
	faults := linesHolding(written, " level=ERROR ")
	if len(faults) != 1 {
		t.Fatalf("it wrote %d ERROR lines, want one naming the cause:\n%s", len(faults), written)
	}
	for _, want := range []string{
		`msg="dispatch: the GitHub proxy could not read whether its caller is a restricted member"`,
		`sentinel="context deadline exceeded"`,
	} {
		if !strings.Contains(faults[0], want) {
			t.Errorf("its ERROR line does not hold %s: %s", want, faults[0])
		}
	}
	heldOnlyBy(t, written, line, signedInLogin)
}
