//go:build testhooks

package routes

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/identity"
)

var principalReads = []struct{ method, path string }{
	{http.MethodGet, "/auth/whoami"},
	{http.MethodPost, githubLinkStartPath},
	{http.MethodPost, githubLinkCompletePath},
}

func answerWhosePrincipalReadFails(t *testing.T, client context.Context, method, path string, fault error) (response *httptest.ResponseRecorder, line, logged string) {
	t.Helper()
	rig := newLinkCompletionRigOn(t, &linkGitHub{}, nil, fault)
	logs := captureAccessLog(t)
	request := httptest.NewRequestWithContext(client, method, linkOrigin+path, nil)
	request.Header.Set("Origin", linkOrigin)
	for _, cookie := range rig.cookies {
		request.AddCookie(cookie)
	}
	response = httptest.NewRecorder()
	rig.handler.ServeHTTP(response, request)
	lines := routeLines(logs, path)
	if len(lines) != 1 {
		t.Fatalf("one request of %s wrote %d access-log lines, want one:\n%s", path, len(lines), logs.String())
	}
	return response, lines[0], logs.String()
}

//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault, through captureAccessLog).
func TestARequestWhoseClientLeftDuringThePrincipalReadIsLoggedClosed(t *testing.T) {
	for _, read := range principalReads {
		t.Run(read.method+" "+read.path, func(t *testing.T) {
			left, leave := context.WithCancel(t.Context())
			leave()
			_, line, logged := answerWhosePrincipalReadFails(t, left, read.method, read.path, fmt.Errorf("read the principal of a sign-in: %w", left.Err()))
			requireLoggedClosed(t, line, logged)
		})
	}
}

func requireLoggedClosed(t *testing.T, line, logged string) {
	t.Helper()
	if status := accessLineField(line, "status"); status != strconv.Itoa(accesslog.StatusClientClosed) {
		t.Errorf("the access-log line of a request whose client left reads status=%s, want %d: %s", status, accesslog.StatusClientClosed, line)
	}
	for _, level := range []string{" level=WARN ", " level=ERROR "} {
		if failures := linesHolding(logged, level); len(failures) != 0 {
			t.Errorf("a client's leaving wrote %d lines at%s, want none:\n%s", len(failures), level, strings.Join(failures, "\n"))
		}
	}
}

type stepEnd struct{ leave context.CancelFunc }

var errStepFailed = errors.New("the step failed")

func (e stepEnd) fail(ctx context.Context) error {
	if e.leave == nil {
		return errStepFailed
	}
	e.leave()
	return ctx.Err()
}

type leavingAtPendingLinks struct {
	leave context.CancelFunc
	armed atomic.Bool
}

func (at *leavingAtPendingLinks) TraceQueryStart(ctx context.Context, _ *pgx.Conn, query pgx.TraceQueryStartData) context.Context {
	if at.armed.Load() && strings.Contains(query.SQL, "github_pending_links") {
		at.leave()
	}
	return ctx
}

func (*leavingAtPendingLinks) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

type failingAt struct {
	step string
	end  stepEnd
}

func (f failingAt) during(ctx context.Context, step string) error {
	if f.step != step {
		return nil
	}
	return f.end.fail(ctx)
}

type peopleFailingAt struct {
	*memoryPeopleStore
	failingAt
}

func (s peopleFailingAt) Record(ctx context.Context, email string) error {
	return cmp.Or(s.during(ctx, "record"), s.memoryPeopleStore.Record(ctx, email))
}

func (s peopleFailingAt) SignIn(ctx context.Context, email, refreshToken, name string) error {
	return cmp.Or(s.during(ctx, "sign in"), s.memoryPeopleStore.SignIn(ctx, email, refreshToken, name))
}

func (s peopleFailingAt) Membership(ctx context.Context, email string) (auth.PersonMembership, bool, error) {
	if err := s.during(ctx, "confirm"); err != nil {
		return auth.PersonMembership{}, false, err
	}
	return s.memoryPeopleStore.Membership(ctx, email)
}

func (s peopleFailingAt) End(ctx context.Context, email string) error {
	return cmp.Or(s.during(ctx, "end"), s.memoryPeopleStore.End(ctx, email))
}

type sessionsFailingAt struct {
	*memorySessionStore
	failingAt
}

func (s sessionsFailingAt) EnsureSession(ctx context.Context, login string) (int64, error) {
	if err := s.during(ctx, "session"); err != nil {
		return 0, err
	}
	return s.memorySessionStore.EnsureSession(ctx, login)
}

func (s sessionsFailingAt) CurrentSessionGeneration(ctx context.Context, login string) (int64, bool, error) {
	if err := s.during(ctx, "read"); err != nil {
		return 0, false, err
	}
	return s.memorySessionStore.CurrentSessionGeneration(ctx, login)
}

func (s sessionsFailingAt) RevokeSessions(ctx context.Context, login string) error {
	return cmp.Or(s.during(ctx, "revoke"), s.memorySessionStore.RevokeSessions(ctx, login))
}

// Each step fails for two clients. The one that left at the step gets a line that says so, and no warning. The one that
// waits gets one warning or error, the step's code, and a line with the status that it was answered.
//
//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault, through captureAccessLog).
func TestAFailedStepOfASignInIsLoggedAsAFaultUnlessItsClientLeft(t *testing.T) {
	callback := func(t *testing.T, rig *signInRig, claims map[string]any) *http.Request {
		t.Helper()
		rig.issuer.SignInAs(claims)
		authURL, cookie := rig.start(t, refusalOrigin+"/auth/start")
		code, state := rig.issuer.Authorize(t, authURL.String())
		return callbackWith(code, state, cookie)
	}
	signedIn := func(t *testing.T, method, path string, at failingAt) (http.Handler, *http.Request) {
		t.Helper()
		sessions := sessionsFailingAt{&memorySessionStore{generations: map[string]int64{linkEmail: 0}}, at}
		handler, _ := newTestRouterWith(t, func(options *AppContextOptions) {
			options.People, options.Sessions = peopleFailingAt{newMemoryPeople(), at}, sessions
			options.Identity = identity.CookieIdentity{SigningKey: testSigningKey, Sessions: sessions}
		})
		session, err := http.ParseSetCookie(auth.IssueSessionCookie(linkEmail, 0, testSigningKey, false))
		if err != nil {
			t.Fatal(err)
		}
		request := httptest.NewRequest(method, refusalOrigin+path, nil)
		request.Header.Set("Origin", refusalOrigin)
		request.AddCookie(session)
		return handler, request
	}
	pendingLinksFailing := func(t *testing.T, end stepEnd) (rig linkCompletionRig, failNow func()) {
		t.Helper()
		at := &leavingAtPendingLinks{leave: end.leave}
		rig = newLinkCompletionRigOn(t, &linkGitHub{}, func(config *pgxpool.Config) { config.ConnConfig.Tracer = at }, nil)
		return rig, func() {
			t.Helper()
			if end.leave != nil {
				at.armed.Store(true)
				return
			}
			if _, err := rig.database.Pool.Exec(t.Context(), `alter table github_pending_links rename to unreadable_pending_links`); err != nil {
				t.Fatalf("make the pending links unreadable: %v", err)
			}
		}
	}
	failAtIssuer := func(t *testing.T, rig *signInRig, path string, end stepEnd) {
		t.Helper()
		issuer, err := url.Parse(rig.issuer.URL())
		if err != nil {
			t.Fatal(err)
		}
		rig.issuer.Handle(issuer.Hostname()+path, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if end.leave == nil {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			end.leave()
			<-t.Context().Done()
		}))
	}
	for _, step := range []struct {
		name, code string
		visit      func(*testing.T, stepEnd) (http.Handler, *http.Request)
	}{
		{"whoami reads the session", "IDENTITY_ERROR", func(t *testing.T, end stepEnd) (http.Handler, *http.Request) {
			return signedIn(t, http.MethodGet, "/auth/whoami", failingAt{"read", end})
		}},
		{"whoami reads the event log's head", "EVENT_HEAD_READ_FAILED", func(t *testing.T, end stepEnd) (http.Handler, *http.Request) {
			rig := newLinkCompletionRigOn(t, &linkGitHub{}, nil, nil, func(ctx *AppContext) {
				ctx.eventHead = func(read context.Context) (int64, error) {
					return 0, fmt.Errorf("read the event log's head: %w", end.fail(read))
				}
			})
			request := httptest.NewRequest(http.MethodGet, linkOrigin+"/auth/whoami", nil)
			for _, cookie := range rig.cookies {
				request.AddCookie(cookie)
			}
			return rig.handler, request
		}},
		{"a GitHub link's start is recorded", "GITHUB_LINK_START_FAILED", func(t *testing.T, end stepEnd) (http.Handler, *http.Request) {
			rig, failNow := pendingLinksFailing(t, end)
			failNow()
			return rig.handler, linkStartRequest(linkOrigin, rig.cookies)
		}},
		{"a GitHub link's pending flow is taken", "GITHUB_LINK_FAILED", func(t *testing.T, end stepEnd) (http.Handler, *http.Request) {
			rig, failNow := pendingLinksFailing(t, end)
			flow := rig.startAt(t, linkOrigin, rig.cookies)
			failNow()
			return rig.handler, linkCompleteRequest(linkOrigin, append(rig.cookies, flow.cookie), strings.NewReader(url.Values{"code": {"the-code"}, "state": {flow.state}}.Encode()))
		}},
		{"a sign-in's start waits for the issuer", "SIGNIN_UNAVAILABLE", func(t *testing.T, end stepEnd) (http.Handler, *http.Request) {
			rig := newSignInRig(t, "")
			failAtIssuer(t, rig, "/.well-known/openid-configuration", end)
			return rig.handler, httptest.NewRequest(http.MethodGet, refusalOrigin+"/auth/start", nil)
		}},
		{"the callback exchanges its code", "SIGNIN_UNAVAILABLE", func(t *testing.T, end stepEnd) (http.Handler, *http.Request) {
			rig := newSignInRig(t, "")
			request := callback(t, rig, personClaims(rigGroup))
			failAtIssuer(t, rig, "/token", end)
			return rig.handler, request
		}},
		{"the callback records the sign-in", "SIGNIN_RECORD_FAILED", func(t *testing.T, end stepEnd) (http.Handler, *http.Request) {
			rig := newSignInRig(t, "")
			request := callback(t, rig, personClaims(rigGroup))
			return rig.rebuilt(t, func(options *AppContextOptions) {
				options.People = peopleFailingAt{rig.people, failingAt{"sign in", end}}
			}), request
		}},
		{"the callback makes the session", "SESSION_FAILED", func(t *testing.T, end stepEnd) (http.Handler, *http.Request) {
			rig := newSignInRig(t, "")
			request := callback(t, rig, personClaims(rigGroup))
			return rig.rebuilt(t, func(options *AppContextOptions) {
				options.Sessions = sessionsFailingAt{rig.sessions, failingAt{"session", end}}
			}), request
		}},
		{"the callback confirms the account", "SIGNIN_RECORD_FAILED", func(t *testing.T, end stepEnd) (http.Handler, *http.Request) {
			rig := newDomainSignInRig(t)
			request := callback(t, rig, googleClaims("subject-1"))
			return rig.rebuilt(t, func(options *AppContextOptions) {
				options.People = peopleFailingAt{rig.people, failingAt{"confirm", end}}
			}), request
		}},
		{"the sign-out reads the session", "IDENTITY_ERROR", func(t *testing.T, end stepEnd) (http.Handler, *http.Request) {
			return signedIn(t, http.MethodPost, "/auth/logout", failingAt{"read", end})
		}},
		{"the sign-out ends the sessions", "SESSION_FAILED", func(t *testing.T, end stepEnd) (http.Handler, *http.Request) {
			return signedIn(t, http.MethodPost, "/auth/logout", failingAt{"revoke", end})
		}},
		{"the sign-out forgets the refresh token", "", func(t *testing.T, end stepEnd) (http.Handler, *http.Request) {
			return signedIn(t, http.MethodPost, "/auth/logout", failingAt{"end", end})
		}},
		{"the development sign-in records the person", "SIGNIN_RECORD_FAILED", func(t *testing.T, end stepEnd) (http.Handler, *http.Request) {
			people := peopleFailingAt{newMemoryPeople(), failingAt{"record", end}}
			return devSignInRouterOn(t, people, &memorySessionStore{generations: map[string]int64{}}),
				devSignInRequest(t, devSignInOrigin+"/auth/_dev/signin?login=alice")
		}},
	} {
		answered := func(t *testing.T, client context.Context, end stepEnd) (response *httptest.ResponseRecorder, line, logged string) {
			t.Helper()
			handler, request := step.visit(t, end)
			logs := captureAccessLog(t)
			response = httptest.NewRecorder()
			handler.ServeHTTP(response, request.WithContext(client))
			lines := routeLines(logs, request.URL.Path)
			if len(lines) != 1 {
				t.Fatalf("one request of %s wrote %d access-log lines, want one:\n%s", request.URL.Path, len(lines), logs.String())
			}
			return response, lines[0], logs.String()
		}
		t.Run(step.name+", its client left", func(t *testing.T) {
			client, leave := context.WithCancel(t.Context())
			defer leave()
			_, line, logged := answered(t, client, stepEnd{leave})
			if client.Err() == nil {
				t.Fatal("the request never reached the step its client leaves at")
			}
			requireLoggedClosed(t, line, logged)
		})
		t.Run(step.name+", its client waits", func(t *testing.T) {
			response, line, logged := answered(t, t.Context(), stepEnd{})
			if code := errorCodeOf(t, response); code != step.code {
				t.Errorf("the step's failure is answered %d %q, want %q", response.Code, code, step.code)
			}
			if status := accessLineField(line, "status"); status != strconv.Itoa(response.Code) {
				t.Errorf("the access-log line reads status=%s, want the %d it was answered: %s", status, response.Code, line)
			}
			if faults := slices.Concat(linesHolding(logged, " level=WARN "), linesHolding(logged, " level=ERROR ")); len(faults) != 1 {
				t.Errorf("the step's failure wrote %d warnings and errors, want one:\n%s", len(faults), strings.Join(faults, "\n"))
			}
		})
	}
}

//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault, through captureAccessLog).
func TestAFailedPrincipalReadIsDiagnosedOnceWithoutItsBackendsDetail(t *testing.T) {
	const backendDetail = "principal-backend-detail-must-not-be-logged"
	for _, read := range principalReads {
		t.Run(read.method+" "+read.path, func(t *testing.T) {
			response, line, logged := answerWhosePrincipalReadFails(t, t.Context(), read.method, read.path, fmt.Errorf("read a principal using %s: %w", backendDetail, context.DeadlineExceeded))
			if response.Code != http.StatusInternalServerError || errorCodeOf(t, response) != "IDENTITY_ERROR" {
				t.Fatalf("a live request whose principal read failed was answered %d %s, want 500 IDENTITY_ERROR", response.Code, response.Body.String())
			}
			if status := accessLineField(line, "status"); status != strconv.Itoa(response.Code) {
				t.Errorf("the access-log line reads status=%s, want the %d it was answered", status, response.Code)
			}
			warnings := linesHolding(logged, `msg="dispatch: caller lookup failed"`)
			if len(warnings) != 1 {
				t.Fatalf("the failed principal read wrote %d diagnoses, want one:\n%s", len(warnings), logged)
			}
			for _, field := range []string{" route=" + read.path + " ", " code=IDENTITY_ERROR ", " sentinels=[context.DeadlineExceeded] "} {
				if !strings.Contains(warnings[0], field) {
					t.Errorf("the diagnosis omits %s: %s", field, warnings[0])
				}
			}
			if strings.Contains(logged, backendDetail) {
				t.Error("the diagnosis holds the backend's own detail")
			}
		})
	}
}
