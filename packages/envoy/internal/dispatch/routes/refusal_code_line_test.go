package routes

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapi"
)

// Each refusal the router writes names its code on the one access-log line its request writes,
// after the four timings, and still sends the bytes its golden row holds
// (testdata/refusal-bytes.json): a path no route answers, a sign-in the server does not have, a
// method the GitHub proxy does not serve, an identity's refusal, and a trusted proxy's
// X-Forwarded-For that proxy could not have written, whose line is the router's own. A success
// writes a line with no code, and the cookie-origin guard's refusal still writes no line.
func TestARouterRefusalsLineNamesItsCode(t *testing.T) {
	// Not parallel: it replaces the process's default logger (logtest.SetDefault, through
	// captureAccessLog).
	data, err := os.ReadFile("testdata/refusal-bytes.json")
	if err != nil {
		t.Fatal(err)
	}
	var golden routerRefusalRows
	if err := json.Unmarshal(data, &golden); err != nil {
		t.Fatal(err)
	}
	handler, _ := newTestRouter(t)
	guarded, _ := newTestRouterWith(t, func(options *AppContextOptions) {
		options.ServerURL = refusalOrigin
		options.TrustedProxyRanges = []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")}
	})
	logged := captureAccessLog(t)

	// serve answers request and returns the access-log lines it wrote.
	serve := func(handler http.Handler, request *http.Request) (*httptest.ResponseRecorder, []string) {
		t.Helper()
		before := len(accesslogtest.Lines(logged.String()))
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response, accesslogtest.Lines(logged.String())[before:]
	}
	// sendsRow requires the response to carry the bytes of its golden row.
	sendsRow := func(t *testing.T, row string, response *httptest.ResponseRecorder) {
		t.Helper()
		want, ok := golden[row]
		if !ok {
			t.Fatalf("no golden refusal row %q", row)
		}
		if response.Code != want.Status || response.Header().Get("Content-Type") != want.ContentType || response.Body.String() != want.Body {
			t.Errorf("%s answered %d %q (%q), want its golden %d %q (%q)", row,
				response.Code, response.Body.String(), response.Header().Get("Content-Type"), want.Status, want.Body, want.ContentType)
		}
	}

	for _, row := range []struct {
		golden, method, path, login, route, code string
	}{
		{"no-route/api/x", http.MethodGet, "/api/x", "", unmatchedRoute, "NOT_FOUND"},
		{"auth-start-unconfigured", http.MethodGet, "/auth/start", "", "/auth/start", "SIGNIN_UNCONFIGURED"},
		{"github-method-not-allowed", http.MethodPost, "/api/github/rest/repos/a/b/pulls/1", "alice@d.example", githubapi.Prefix, "METHOD_NOT_ALLOWED"},
		{"whoami-no-identity", http.MethodGet, "/auth/whoami", "", "/auth/whoami", "NO_IDENTITY"},
	} {
		t.Run(row.golden, func(t *testing.T) {
			request := httptest.NewRequest(row.method, refusalOrigin+row.path, nil)
			if row.login != "" {
				request.Header.Set("X-Dispatch-User", row.login)
			}
			response, lines := serve(handler, request)
			sendsRow(t, row.golden, response)
			if len(lines) != 1 {
				t.Fatalf("%s %s wrote %d access-log lines, want one:\n%s", row.method, row.path, len(lines), strings.Join(lines, "\n"))
			}
			accesslogtest.Timings(t, lines[0])
			if status := " status=" + strconv.Itoa(golden[row.golden].Status) + " "; !strings.Contains(lines[0], status) {
				t.Errorf("access-log line %q does not name %q", lines[0], status)
			}
			if !strings.Contains(lines[0]+" ", " route="+row.route+" ") || !strings.Contains(lines[0]+" ", " code="+row.code+" ") {
				t.Errorf("access-log line %q does not name route %q and code %q", lines[0], row.route, row.code)
			}
			if strings.Count(lines[0], " code=") != 1 {
				t.Errorf("access-log line %q does not hold exactly one code field", lines[0])
			}
		})
	}

	t.Run("forwarded-for-invalid", func(t *testing.T) {
		request := httptest.NewRequest(http.MethodGet, refusalOrigin+"/auth/whoami", nil)
		request.RemoteAddr = "127.0.0.1:40000"
		request.Header.Set("X-Forwarded-For", "not-an-address")
		response, lines := serve(guarded, request)
		sendsRow(t, "forwarded-for-invalid", response)
		if len(lines) != 1 {
			t.Fatalf("a refused request wrote %d access-log lines, want one:\n%s", len(lines), strings.Join(lines, "\n"))
		}
		accesslogtest.Timings(t, lines[0])
		if !strings.Contains(lines[0]+" ", " route="+accesslog.RefusedRoute+" ") || !strings.Contains(lines[0]+" ", " code=FORWARDED_FOR_INVALID ") {
			t.Errorf("access-log line %q does not name route %q and code FORWARDED_FOR_INVALID", lines[0], accesslog.RefusedRoute)
		}
	})

	t.Run("a success carries no code", func(t *testing.T) {
		request := httptest.NewRequest(http.MethodGet, refusalOrigin+"/auth/whoami", nil)
		request.Header.Set("X-Dispatch-User", "alice@d.example")
		response, lines := serve(handler, request)
		if response.Code != http.StatusOK {
			t.Fatalf("GET /auth/whoami = %d %s", response.Code, response.Body.String())
		}
		if len(lines) != 1 || strings.Contains(lines[0], " code=") {
			t.Fatalf("a success wrote access-log lines %q, want one with no code field", lines)
		}
	})

	t.Run("the cookie-origin guard still writes no line", func(t *testing.T) {
		cookie, err := http.ParseSetCookie(auth.IssueSessionCookie("alice@d.example", 0, testSigningKey, false))
		if err != nil {
			t.Fatal(err)
		}
		request := httptest.NewRequest(http.MethodPost, refusalOrigin+"/api/v1/issues", nil)
		request.Header.Set("Origin", "http://other.example.test")
		request.AddCookie(cookie)
		response, lines := serve(guarded, request)
		sendsRow(t, "origin-refused/api/v1/issues", response)
		if len(lines) != 0 {
			t.Fatalf("the cookie-origin guard's refusal wrote access-log lines:\n%s", strings.Join(lines, "\n"))
		}
	})
}
