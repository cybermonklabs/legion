//go:build testhooks

package routes

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
)

func askLinkRouteWhosePrincipalReadFails(t *testing.T, client context.Context, path string, fault error) (*httptest.ResponseRecorder, string, string) {
	t.Helper()
	rig := newLinkCompletionRigOn(t, &linkGitHub{}, nil, fault)
	logged := captureAccessLog(t)
	request := httptest.NewRequestWithContext(client, http.MethodPost, linkOrigin+path, nil)
	request.Header.Set("Origin", linkOrigin)
	for _, cookie := range rig.cookies {
		request.AddCookie(cookie)
	}
	response := httptest.NewRecorder()
	rig.handler.ServeHTTP(response, request)
	lines := routeLines(logged, path)
	if len(lines) != 1 {
		t.Fatalf("one request of %s wrote %d access-log lines, want one:\n%s", path, len(lines), logged.String())
	}
	return response, lines[0], logged.String()
}

// Control: requireLinkPerson answering through identity.WriteError logs status=500 for the completion.
//
//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault, through captureAccessLog).
func TestAGitHubLinkRouteWhoseClientLeftDuringThePrincipalReadIsLoggedClosed(t *testing.T) {
	for _, path := range []string{githubLinkStartPath, githubLinkCompletePath} {
		t.Run(path, func(t *testing.T) {
			left, leave := context.WithCancel(t.Context())
			leave()
			_, line, logged := askLinkRouteWhosePrincipalReadFails(t, left, path, fmt.Errorf("read the principal of a sign-in: %w", left.Err()))
			if status := accessLineField(line, "status"); status != strconv.Itoa(accesslog.StatusClientClosed) {
				t.Errorf("the access-log line of %s, whose client left during the principal read, reads status=%s, want %d", path, status, accesslog.StatusClientClosed)
			}
			if warnings := linesHolding(logged, " level=WARN "); len(warnings) != 0 {
				t.Errorf("a client's leaving wrote %d WARN lines, want none:\n%s", len(warnings), strings.Join(warnings, "\n"))
			}
		})
	}
}

// Control: requireLinkPerson answering through identity.WriteError writes no diagnosis for the completion.
//
//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault, through captureAccessLog).
func TestAGitHubLinkRouteWhosePrincipalReadFailsIsDiagnosedOnce(t *testing.T) {
	const backendDetail = "link-backend-detail-must-not-be-logged"
	for _, path := range []string{githubLinkStartPath, githubLinkCompletePath} {
		t.Run(path, func(t *testing.T) {
			response, line, logged := askLinkRouteWhosePrincipalReadFails(t, t.Context(), path, fmt.Errorf("read a principal using %s: %w", backendDetail, context.DeadlineExceeded))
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
			for _, field := range []string{" route=" + path + " ", " code=IDENTITY_ERROR ", `sentinel="context deadline exceeded"`} {
				if !strings.Contains(warnings[0], field) {
					t.Errorf("the diagnosis omits %s: %s", field, warnings[0])
				}
			}
			if strings.Contains(logged, backendDetail) {
				t.Error("the log includes raw backend detail")
			}
		})
	}
}
