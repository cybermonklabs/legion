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
			if status := accessLineField(line, "status"); status != strconv.Itoa(accesslog.StatusClientClosed) {
				t.Errorf("the access-log line of %s, whose client left during the principal read, reads status=%s, want %d", read.path, status, accesslog.StatusClientClosed)
			}
			if warnings := linesHolding(logged, " level=WARN "); len(warnings) != 0 {
				t.Errorf("a client's leaving wrote %d WARN lines, want none:\n%s", len(warnings), strings.Join(warnings, "\n"))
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
