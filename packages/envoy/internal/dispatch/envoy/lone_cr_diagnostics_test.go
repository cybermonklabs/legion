package envoy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"unsafe"

	"github.com/sjawhar/envoy/internal/lonecr"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestListenerDiagnosticProjectionKeepsSemanticReasons(t *testing.T) {
	t.Parallel()
	identity, _ := identityTokenFile(t)
	for _, form := range []struct {
		name, reason, shown string
	}{
		{"ordinary", "ordinary listener refusal", "ordinary listener refusal"},
		{"lf", "listener alpha\nbeta", "listener alpha\nbeta"},
		{"crlf", "listener alpha\r\nbeta", "listener alpha\r\nbeta"},
		{"literal backslash r", `listener alpha\rbeta`, `listener alpha\rbeta`},
		{"leading", "\rlistener alpha beta", lonecr.LoneCRWords},
		{"interior", "listener alpha\rbeta", lonecr.LoneCRWords},
		{"trailing", "listener alpha beta\r", lonecr.LoneCRWords},
		{"mixed", "listener alpha\r\nbeta\rgamma", lonecr.LoneCRWords},
	} {
		t.Run(form.name, func(t *testing.T) {
			for _, branch := range []struct {
				name, code, prefix       string
				status                   int
				call                     func(*Client) error
				kind                     error
				unavailable, unreachable bool
			}{
				{"interest", "", "envoy listener unavailable: GET /v1/interests/target returned 500: ", 500, func(c *Client) error { _, err := c.Interest(t.Context(), "target"); return err }, nil, true, false},
				{"registry", "", "envoy listener unavailable: GET /v1/registry/target returned 503: ", 503, func(c *Client) error { _, err := c.Session(t.Context(), "target"); return err }, nil, true, true},
				{"successors", "", "envoy listener unavailable: GET /v1/sessions/target/successors returned 502: ", 502, func(c *Client) error { _, err := c.Successors(t.Context(), "target"); return err }, nil, true, true},
				{"role", "", "", 404, func(c *Client) error { _, err := c.Role(t.Context(), "planner"); return err }, ErrNoRoleHolder, false, false},
				{"send", "", "", 400, func(c *Client) error { _, err := c.Send(t.Context(), SendInput{TargetSession: "target"}); return err }, nil, false, false},
				{"send-not-found", "", "", 404, func(c *Client) error { _, err := c.Send(t.Context(), SendInput{TargetSession: "target"}); return err }, ErrNotFound, false, false},
				{"send-not-kept", listenerwire.CodeRoleNotKept, "", 404, func(c *Client) error { _, err := c.Send(t.Context(), SendInput{TargetSession: "target"}); return err }, ErrRoleNotKept, false, false},
				{"send-maybe-stored", listenerwire.CodeMaybeStored, "envoy listener unavailable: envoy listener could not confirm the send was stored: listener returned 503: ", 503, func(c *Client) error { _, err := c.Send(t.Context(), SendInput{TargetSession: "target"}); return err }, ErrStoreUnconfirmed, true, true},
				{"publish", "", "", 400, func(c *Client) error {
					_, err := c.PublishToRole(t.Context(), RolePublishInput{Role: "planner", Post: testPublishedPost})
					return err
				}, nil, false, false},
				{"publish-no-holder", "", "", 404, func(c *Client) error {
					_, err := c.PublishToRole(t.Context(), RolePublishInput{Role: "planner", Post: testPublishedPost})
					return err
				}, ErrNoRoleHolder, false, false},
			} {
				t.Run(branch.name, func(t *testing.T) {
					listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						w.WriteHeader(branch.status)
						_ = json.NewEncoder(w).Encode(map[string]any{"error": form.reason, "code": branch.code, "reason": "holder_lapsed", "holder": "original-holder", "holder_state": "gone", "answering": true})
					}))
					defer listener.Close()
					for _, injected := range []bool{false, true} {
						options := []Option{WithAccountTokenFile(identity)}
						shown, views := form.shown, 0
						if injected {
							options = append(options, WithReasonView(func(raw string) string {
								views++
								if raw != form.reason {
									t.Error("projection did not receive the original decoded component")
								}
								return "projected: " + lonecr.LoneCRWords
							}))
							if form.shown == lonecr.LoneCRWords {
								shown = "projected: " + lonecr.LoneCRWords
							}
						}
						err := branch.call(New(listener.URL, options...))
						if err == nil || err.Error() != branch.prefix+shown {
							t.Fatal("client did not prepare only the decoded reason component")
						}
						if errors.Is(err, ErrUnavailable) != branch.unavailable || errors.Is(err, ErrUnreachable) != branch.unreachable || branch.kind != nil && !errors.Is(err, branch.kind) {
							t.Fatal("reason preparation changed the refusal classification")
						}
						if RoleAnswers(err) != (branch.name == "role") {
							t.Fatal("reason preparation changed the role's answering member")
						}
						wantViews := 0
						if injected && form.shown == lonecr.LoneCRWords {
							wantViews = 1
						}
						if views != wantViews {
							t.Fatal("client projected a safe reason or projected an unsafe component more than once")
						}
					}
				})
			}
		})
	}
	t.Run("safe component is not copied", func(t *testing.T) {
		client := New("http://example.com", WithReasonView(func(string) string {
			t.Fatal("safe component reached the opaque projection")
			return ""
		}))
		for _, value := range []string{"", strings.Clone("ordinary reason"), "line\r\npair", `literal\rreason`} {
			shown := client.shownReason(value)
			if shown != value || unsafe.StringData(shown) != unsafe.StringData(value) {
				t.Fatal("a safe reason was changed or copied")
			}
		}
	})
}

func TestListenerDiagnosticTargetKeepsItsWireRequest(t *testing.T) {
	t.Parallel()
	for _, form := range []struct {
		name, id string
		protect  bool
	}{
		{"ordinary", "target-alpha-beta", false},
		{"lf", "target-alpha\nbeta", false},
		{"crlf", "target-alpha\r\nbeta", false},
		{"literal backslash r", `target-alpha\rbeta`, false},
		{"leading", "\rtarget-alpha-beta", true},
		{"interior", "target-alpha\rbeta", true},
		{"trailing", "target-alpha-beta\r", true},
		{"mixed", "target-alpha\r\nbeta\rgamma", true},
	} {
		t.Run(form.name, func(t *testing.T) {
			for _, method := range []struct {
				name, prefix, suffix string
				call                 func(context.Context, *Client, string) error
			}{
				{"registry", "/v1/registry/", "", func(ctx context.Context, c *Client, id string) error { _, err := c.Session(ctx, id); return err }},
				{"interest", "/v1/interests/", "", func(ctx context.Context, c *Client, id string) error { _, err := c.Interest(ctx, id); return err }},
				{"role", "/v1/roles/", "", func(ctx context.Context, c *Client, id string) error { _, err := c.Role(ctx, id); return err }},
				{"successors", "/v1/sessions/", "/successors", func(ctx context.Context, c *Client, id string) error { _, err := c.Successors(ctx, id); return err }},
			} {
				t.Run(method.name, func(t *testing.T) {
					wire := method.prefix + url.PathEscape(form.id) + method.suffix
					shown := wire
					if form.protect {
						shown = method.prefix + lonecr.LoneCRWords + method.suffix
					}
					for _, status := range []int{http.StatusOK, http.StatusServiceUnavailable} {
						t.Run(fmt.Sprint(status), func(t *testing.T) {
							listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
								if r.Method != http.MethodGet || r.URL.EscapedPath() != wire {
									t.Error("diagnostic preparation changed the outgoing target")
								}
								w.WriteHeader(status)
								_, _ = w.Write([]byte("{"))
							}))
							defer listener.Close()
							err := method.call(t.Context(), New(listener.URL), form.id)
							if err == nil || !errors.Is(err, ErrUnavailable) || errors.Is(err, ErrUnreachable) != (status == http.StatusServiceUnavailable) {
								t.Fatal("target preparation changed the failure classification")
							}
							if status == http.StatusOK || method.name != "role" {
								if !strings.Contains(err.Error(), "GET "+shown) {
									t.Fatal("target diagnostic did not protect only its raw identifier")
								}
							}
						})
					}
					for _, base := range []string{"http://" + testport.Refused(t), "http://["} {
						err := method.call(t.Context(), New(base), form.id)
						if err == nil || !errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), "GET "+shown) {
							t.Fatal("request construction or transport failure exposed its target identifier")
						}
						if form.protect && strings.Contains(err.Error(), url.PathEscape(form.id)) {
							t.Fatal("request construction or transport cause exposed the identifier")
						}
					}
				})
			}
		})
	}
}
