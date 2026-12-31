//go:build testhooks

package routes

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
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

type leaving struct {
	step  string
	leave context.CancelFunc
}

func (l leaving) during(ctx context.Context, step string) error {
	if l.step != step {
		return nil
	}
	l.leave()
	return ctx.Err()
}

type leavingPeople struct {
	*memoryPeopleStore
	leaving
}

func (s leavingPeople) Record(ctx context.Context, email string) error {
	return cmp.Or(s.during(ctx, "record"), s.memoryPeopleStore.Record(ctx, email))
}

func (s leavingPeople) SignIn(ctx context.Context, email, refreshToken, name string) error {
	return cmp.Or(s.during(ctx, "sign in"), s.memoryPeopleStore.SignIn(ctx, email, refreshToken, name))
}

func (s leavingPeople) Membership(ctx context.Context, email string) (auth.PersonMembership, bool, error) {
	if err := s.during(ctx, "confirm"); err != nil {
		return auth.PersonMembership{}, false, err
	}
	return s.memoryPeopleStore.Membership(ctx, email)
}

func (s leavingPeople) End(ctx context.Context, email string) error {
	return cmp.Or(s.during(ctx, "end"), s.memoryPeopleStore.End(ctx, email))
}

type leavingSessions struct {
	*memorySessionStore
	leaving
}

func (s leavingSessions) EnsureSession(ctx context.Context, login string) (int64, error) {
	if err := s.during(ctx, "session"); err != nil {
		return 0, err
	}
	return s.memorySessionStore.EnsureSession(ctx, login)
}

func (s leavingSessions) RevokeSessions(ctx context.Context, login string) error {
	return cmp.Or(s.during(ctx, "revoke"), s.memorySessionStore.RevokeSessions(ctx, login))
}

//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault, through captureAccessLog).
func TestARequestWhoseClientLeftAtAnyStepOfASignInIsLoggedClosed(t *testing.T) {
	callback := func(t *testing.T, rig *signInRig, claims map[string]any) *http.Request {
		t.Helper()
		rig.issuer.SignInAs(claims)
		authURL, cookie := rig.start(t, refusalOrigin+"/auth/start")
		code, state := rig.issuer.Authorize(t, authURL.String())
		return callbackRequest(code, state, cookie)
	}
	logout := func(t *testing.T, at leaving) (http.Handler, *http.Request) {
		t.Helper()
		sessions := leavingSessions{&memorySessionStore{generations: map[string]int64{linkEmail: 0}}, at}
		handler, _ := newTestRouterWith(t, func(options *AppContextOptions) {
			options.People, options.Sessions = leavingPeople{newMemoryPeople(), at}, sessions
			options.Identity = identity.CookieIdentity{SigningKey: testSigningKey, Sessions: sessions}
		})
		session, err := http.ParseSetCookie(auth.IssueSessionCookie(linkEmail, 0, testSigningKey, false))
		if err != nil {
			t.Fatal(err)
		}
		request := httptest.NewRequest(http.MethodPost, refusalOrigin+"/auth/logout", nil)
		request.Header.Set("Origin", refusalOrigin)
		request.AddCookie(session)
		return handler, request
	}
	for _, step := range []struct {
		name  string
		visit func(*testing.T, context.CancelFunc) (http.Handler, *http.Request)
	}{
		{"whoami reads the event log's head", func(t *testing.T, leave context.CancelFunc) (http.Handler, *http.Request) {
			rig := newLinkCompletionRigOn(t, &linkGitHub{}, nil, nil, func(ctx *AppContext) {
				ctx.eventHead = func(read context.Context) (int64, error) {
					leave()
					return 0, fmt.Errorf("read the event log's head: %w", read.Err())
				}
			})
			request := httptest.NewRequest(http.MethodGet, linkOrigin+"/auth/whoami", nil)
			for _, cookie := range rig.cookies {
				request.AddCookie(cookie)
			}
			return rig.handler, request
		}},
		{"a GitHub link's start is recorded", func(t *testing.T, leave context.CancelFunc) (http.Handler, *http.Request) {
			rig := newLinkCompletionRig(t, &linkGitHub{})
			leave()
			return rig.handler, linkStartRequest(linkOrigin, rig.cookies)
		}},
		{"a GitHub link's pending flow is taken", func(t *testing.T, leave context.CancelFunc) (http.Handler, *http.Request) {
			rig := newLinkCompletionRig(t, &linkGitHub{})
			flow := rig.startAt(t, linkOrigin, rig.cookies)
			leave()
			return rig.handler, linkCompleteRequest(linkOrigin, append(rig.cookies, flow.cookie), strings.NewReader(url.Values{"code": {"the-code"}, "state": {flow.state}}.Encode()))
		}},
		{"a sign-in's start waits for the issuer", func(t *testing.T, leave context.CancelFunc) (http.Handler, *http.Request) {
			rig := newSignInRig(t, "")
			leave()
			return rig.handler, httptest.NewRequest(http.MethodGet, refusalOrigin+"/auth/start", nil)
		}},
		{"the callback exchanges its code", func(t *testing.T, leave context.CancelFunc) (http.Handler, *http.Request) {
			rig := newSignInRig(t, "")
			request := callback(t, rig, personClaims(rigGroup))
			leave()
			return rig.handler, request
		}},
		{"the callback records the sign-in", func(t *testing.T, leave context.CancelFunc) (http.Handler, *http.Request) {
			rig := newSignInRig(t, "")
			request := callback(t, rig, personClaims(rigGroup))
			return rig.rebuilt(t, func(options *AppContextOptions) {
				options.People = leavingPeople{rig.people, leaving{"sign in", leave}}
			}), request
		}},
		{"the callback makes the session", func(t *testing.T, leave context.CancelFunc) (http.Handler, *http.Request) {
			rig := newSignInRig(t, "")
			request := callback(t, rig, personClaims(rigGroup))
			return rig.rebuilt(t, func(options *AppContextOptions) {
				options.Sessions = leavingSessions{rig.sessions, leaving{"session", leave}}
			}), request
		}},
		{"the callback confirms the account", func(t *testing.T, leave context.CancelFunc) (http.Handler, *http.Request) {
			rig := newDomainSignInRig(t)
			request := callback(t, rig, googleClaims("subject-1"))
			return rig.rebuilt(t, func(options *AppContextOptions) {
				options.People = leavingPeople{rig.people, leaving{"confirm", leave}}
			}), request
		}},
		{"the sign-out ends the sessions", func(t *testing.T, leave context.CancelFunc) (http.Handler, *http.Request) {
			return logout(t, leaving{"revoke", leave})
		}},
		{"the sign-out forgets the refresh token", func(t *testing.T, leave context.CancelFunc) (http.Handler, *http.Request) {
			return logout(t, leaving{"end", leave})
		}},
		{"the development sign-in records the person", func(t *testing.T, leave context.CancelFunc) (http.Handler, *http.Request) {
			people := leavingPeople{newMemoryPeople(), leaving{"record", leave}}
			return devSignInRouterOn(t, people, &memorySessionStore{generations: map[string]int64{}}),
				devSignInRequest(t, devSignInOrigin+"/auth/_dev/signin?login=alice")
		}},
	} {
		t.Run(step.name, func(t *testing.T) {
			client, leave := context.WithCancel(t.Context())
			defer leave()
			handler, request := step.visit(t, leave)
			logs := captureAccessLog(t)
			handler.ServeHTTP(httptest.NewRecorder(), request.WithContext(client))
			if client.Err() == nil {
				t.Fatal("the request never reached the step its client leaves at")
			}
			lines := routeLines(logs, request.URL.Path)
			if len(lines) != 1 {
				t.Fatalf("one request of %s wrote %d access-log lines, want one:\n%s", request.URL.Path, len(lines), logs.String())
			}
			requireLoggedClosed(t, lines[0], logs.String())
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
