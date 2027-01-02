//go:build testhooks

package apirefusal_test

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/platform/refusalform"
)

// A body the writer will not send is answered 500 INTERNAL in its place, in the form it was asked
// for: in any form, one that does not name the rendered code, is no JSON object or does not
// encode, and in a form that is a problem one that holds a member of the problem's header, which the
// header would write a second time, or whose error member is missing or no string, which the
// header's detail repeats. The writer logs it once, with why and the site, reports it to the
// route's policy, and puts no byte of the body in the answer or the log line. A body refused only
// as a problem is sent as built in the form V1.
//
//nolint:paralleltest // it swaps the default logger (recordLogs, logtest.SetDefault).
func TestABodyTheWriterWillNotSendIsInternal(t *testing.T) {
	const (
		canary   = "canary-member-of-the-built-body"
		thisFile = "apirefusal_hooks_test.go"
	)
	type spelled struct {
		Code  string
		Error string
	}
	code := apicode.AcceptFailed
	for _, row := range []struct {
		kind    string
		form    refusalform.Form
		build   func(name string) any
		problem string
		v1      string
	}{
		{"a struct naming another code", refusalform.V2, func(string) any { return edit{Code: "OTHER_CODE", Error: canary} }, "another", ""},
		{"a struct naming the code of another version", refusalform.V2, func(string) any { return edit{Code: apicode.ParentCycle.V1Name(), Error: canary} }, "another", ""},
		{"a map with no code", refusalform.V2, func(string) any { return map[string]any{"error": canary} }, "no code member", ""},
		{"a map naming another code", refusalform.V2, func(string) any { return map[string]any{"code": "OTHER_CODE", "error": canary} }, "another", ""},
		{"a struct whose field is encoded as Code", refusalform.V2, func(name string) any { return spelled{Code: name, Error: canary} }, "no code member", ""},
		{"a map with the member spelled CODE", refusalform.V2, func(name string) any { return map[string]any{"CODE": name, "error": canary} }, "no code member", ""},
		{"a code that is no string", refusalform.V2, func(string) any { return map[string]any{"code": 409, "error": canary} }, "another", ""},
		{"a code that is null", refusalform.V2, func(string) any { return map[string]any{"code": nil, "error": canary} }, "another", ""},
		{"a code with the name's letters in another case", refusalform.V2, func(name string) any { return map[string]any{"code": strings.ToLower(name), "error": canary} }, "another", ""},
		{"a body that is no object", refusalform.V2, func(string) any { return []string{canary} }, "no JSON object", ""},
		{"a nil body", refusalform.V2, func(string) any { return nil }, "no JSON object", ""},
		{"a body whose last of two codes is the name", refusalform.V2, func(name string) any {
			return json.RawMessage(`{"code":"OTHER_CODE","code":"` + name + `","error":"` + canary + `"}`)
		}, "more than one code member", ""},
		{"a body with two errors", refusalform.V2, func(name string) any {
			return json.RawMessage(`{"code":"` + name + `","error":"m","error":"` + canary + `"}`)
		}, "more than one error member", ""},
		{"a body that does not encode", refusalform.V2, func(string) any { return map[string]any{"code": "ACCEPT_FAILED", "error": make(chan int)} }, "does not encode", ""},
		{"a problem naming another code", refusalform.V2Problem, func(string) any { return edit{Code: "OTHER_CODE", Error: canary} }, "another", ""},
		{"a problem's type member", refusalform.V2Problem, func(name string) any { return map[string]any{"code": name, "error": "m", "type": canary} }, "header",
			`{"code":"ACCEPT_FAILED","error":"m","type":"` + canary + `"}`},
		{"a problem's title member", refusalform.V2Problem, func(name string) any { return map[string]any{"code": name, "error": "m", "title": canary} }, "header",
			`{"code":"ACCEPT_FAILED","error":"m","title":"` + canary + `"}`},
		{"a problem's status member", refusalform.V2Problem, func(name string) any { return map[string]any{"code": name, "error": "m", "status": 409} }, "header",
			`{"code":"ACCEPT_FAILED","error":"m","status":409}`},
		{"a problem's detail member", refusalform.V2Problem, func(name string) any { return map[string]any{"code": name, "error": "m", "detail": canary} }, "header",
			`{"code":"ACCEPT_FAILED","detail":"` + canary + `","error":"m"}`},
		{"a type member where the cases are followed", refusalform.V2Cases, func(name string) any { return map[string]any{"code": name, "error": "m", "type": canary} }, "header",
			`{"code":"ACCEPT_FAILED","error":"m","type":"` + canary + `"}`},
		{"a problem body with no error", refusalform.V2Problem, func(name string) any { return map[string]any{"code": name, "message": canary} }, "error member",
			`{"code":"ACCEPT_FAILED","message":"` + canary + `"}`},
		{"a problem body whose error is no string", refusalform.V2Problem, func(name string) any { return map[string]any{"code": name, "error": []string{canary}} }, "error member",
			`{"code":"ACCEPT_FAILED","error":["` + canary + `"]}`},
	} {
		t.Run(row.kind, func(t *testing.T) {
			records := recordLogs(t)
			var violations []apirefusal.Violation
			policy := &apirefusal.RoutePolicy{
				Route:        "POST /api/v2/scratch",
				HandlerCodes: apicode.NewSet(code, apicode.InternalError),
				Hooks:        apirefusal.PolicyHooks{Report: func(v apirefusal.Violation) { violations = append(violations, v) }},
			}
			request := httptest.NewRequest(http.MethodPost, "/api/v2/scratch", nil)
			request = request.WithContext(apirefusal.WithHandlerScope(apirefusal.WithRoutePolicy(request.Context(), policy)))
			recorder := &recordingWriter{ResponseRecorder: httptest.NewRecorder()}
			apirefusal.WriteBody(recorder, request, row.form, code, 0, row.build)

			if row.form.Problem() {
				requireProblem(t, recorder.ResponseRecorder, http.StatusInternalServerError,
					problemBody(t, "INTERNAL", "Internal Server Error", http.StatusInternalServerError, "internal server error"))
			} else {
				requireAnswer(t, recorder.ResponseRecorder, http.StatusInternalServerError, internalBody)
			}
			if strings.Contains(recorder.Body.String(), canary) {
				t.Errorf("the answer %q holds a byte of the built body", recorder.Body.String())
			}
			if recorder.code != apicode.InternalError || recorder.callStatus != 0 {
				t.Errorf("recorded %s at %d, want the INTERNAL the writer answered", recorder.code, recorder.callStatus)
			}
			logged := records.Records()
			if len(logged) != 1 || logged[0].Level != slog.LevelError || logged[0].Message != notSentMessage {
				t.Fatalf("the writer logged %d records, want the one ERROR %q", len(logged), notSentMessage)
			}
			attrs := attrsOf(logged[0])
			if !strings.Contains(attrs["problem"].String(), row.problem) || attrs["form"].String() != row.form.String() {
				t.Errorf("problem = %q and form = %q, want it to say %q in the form %s", attrs["problem"], attrs["form"], row.problem, row.form)
			}
			if site := attrs["site"].String(); !strings.Contains(site, thisFile+":") {
				t.Errorf("site = %q, want a line of this test", site)
			}
			if strings.Contains(fmt.Sprint(logged[0]), canary) {
				t.Errorf("the log line %v holds a member of the built body", logged[0])
			}
			if len(violations) != 1 {
				t.Fatalf("the policy recorded %d violations, want one", len(violations))
			}
			if v := violations[0]; v.Route != "POST /api/v2/scratch" || v.Scope != apirefusal.ScopeHandler || v.Code != code || v.Detail == "" {
				t.Errorf("violation = %+v, want the route, the handler scope, the code %s and a reason", v, code)
			}
			if row.v1 == "" {
				return
			}
			got := serve(func(w http.ResponseWriter, r *http.Request) {
				apirefusal.WriteBody(w, r, refusalform.V1, code, 0, row.build)
			})
			requireAnswer(t, got, http.StatusConflict, row.v1+"\n")
		})
	}

	t.Run("a body whose code is the name is written unchanged", func(t *testing.T) {
		records := recordLogs(t)
		var violations []apirefusal.Violation
		policy := &apirefusal.RoutePolicy{
			Route:        "POST /api/v2/scratch",
			HandlerCodes: apicode.NewSet(code),
			Hooks:        apirefusal.PolicyHooks{Report: func(v apirefusal.Violation) { violations = append(violations, v) }},
		}
		request := httptest.NewRequest(http.MethodPost, "/api/v2/scratch", nil)
		request = request.WithContext(apirefusal.WithHandlerScope(apirefusal.WithRoutePolicy(request.Context(), policy)))
		got := serve(func(w http.ResponseWriter, _ *http.Request) {
			apirefusal.WriteBody(w, request, refusalform.V2, code, 0, func(name string) any {
				return edit{Code: name, Error: canary, Changed: []string{"x"}}
			})
		})
		requireAnswer(t, got, 409, fmt.Sprintf(`{"code":"ACCEPT_FAILED","error":%q,"changed":["x"]}`, canary)+"\n")
		if logged := records.Records(); len(logged) != 0 || len(violations) != 0 {
			t.Errorf("the control logged %d records and recorded %d violations, want none", len(logged), len(violations))
		}
	})

	t.Run("the request's own receiver hears a body that is not sent", func(t *testing.T) {
		recordLogs(t)
		var reported, received []apirefusal.Violation
		policy := &apirefusal.RoutePolicy{
			Route:        "POST /api/v2/scratch",
			HandlerCodes: apicode.NewSet(code, apicode.InternalError),
			Hooks:        apirefusal.PolicyHooks{Report: func(v apirefusal.Violation) { reported = append(reported, v) }},
		}
		request := httptest.NewRequest(http.MethodPost, "/api/v2/scratch", nil)
		ctx := apirefusal.WithHandlerScope(apirefusal.WithRoutePolicy(request.Context(), policy))
		ctx = apirefusal.WithViolationReport(ctx, func(v apirefusal.Violation) { received = append(received, v) })
		got := serve(func(w http.ResponseWriter, _ *http.Request) {
			apirefusal.WriteBody(w, request.WithContext(ctx), refusalform.V2, code, 0, func(string) any {
				return edit{Code: "OTHER_CODE", Error: canary}
			})
		})
		requireAnswer(t, got, http.StatusInternalServerError, internalBody)
		if len(received) != 1 || received[0].Route != "POST /api/v2/scratch" || received[0].Scope != apirefusal.ScopeHandler ||
			received[0].Code != code || received[0].Detail == "" {
			t.Errorf("the request's receiver heard %+v, want the one violation of %s by the handler, with its reason", received, code)
		}
		if !slices.Equal(reported, received) {
			t.Errorf("the route's report heard %+v, and the request's receiver %+v: want the same violation", reported, received)
		}
	})

	t.Run("without a policy the body is still not sent", func(t *testing.T) {
		records := recordLogs(t)
		got := serve(func(w http.ResponseWriter, r *http.Request) {
			apirefusal.WriteBody(w, r, refusalform.V2, code, 0, func(string) any { return edit{Code: "OTHER_CODE", Error: canary} })
		})
		requireAnswer(t, got, http.StatusInternalServerError, internalBody)
		if logged := records.Records(); len(logged) != 1 || logged[0].Message != notSentMessage {
			t.Errorf("the writer logged %d records, want the one %q", len(logged), notSentMessage)
		}
	})
}

//nolint:paralleltest // it swaps the default logger (recordLogs, logtest.SetDefault).
func TestRenderHasNoTrailingNewline(t *testing.T) {
	t.Run("an answered code", func(t *testing.T) {
		records := recordLogs(t)
		status, body := apirefusal.Render(refusalform.V2, apicode.ParentCycle, "a <b>")
		want, err := json.Marshal(refusalform.ErrorBody{Code: "ISSUE_CYCLE", Error: "a <b>"})
		if err != nil {
			t.Fatal(err)
		}
		if status != http.StatusConflict || string(body) != string(want) {
			t.Errorf("Render = %d %q, want 409 %q", status, body, want)
		}
		if string(body) != `{"code":"ISSUE_CYCLE","error":"a \u003cb\u003e"}` || strings.HasSuffix(string(body), "\n") {
			t.Errorf("Render's bytes = %q, want json.Marshal's with no trailing newline", body)
		}
		if logged := records.Records(); len(logged) != 0 {
			t.Errorf("Render logged %d records for a code the version answers", len(logged))
		}
	})
	t.Run("the v1 name of the code", func(t *testing.T) {
		recordLogs(t)
		status, body := apirefusal.Render(refusalform.V1, apicode.ParentCycle, "m")
		if status != http.StatusConflict || string(body) != `{"code":"PARENT_INPUT","error":"m"}` {
			t.Errorf("Render = %d %q, want 409 PARENT_INPUT", status, body)
		}
	})
	t.Run("a server code", func(t *testing.T) {
		recordLogs(t)
		status, body := apirefusal.Render(refusalform.V2, apicode.SigninFailed, "m")
		if status != http.StatusBadGateway || string(body) != `{"code":"SIGNIN_FAILED","error":"m"}` {
			t.Errorf("Render = %d %q, want 502 SIGNIN_FAILED", status, body)
		}
	})
	t.Run("a code the version does not answer", func(t *testing.T) {
		records := recordLogs(t)
		status, body := apirefusal.Render(refusalform.V1, apicode.NoRoute, "m")
		if status != http.StatusInternalServerError || string(body) != `{"code":"INTERNAL","error":"m"}` {
			t.Errorf("Render = %d %q, want 500 INTERNAL", status, body)
		}
		requireMisuseLog(t, records.Records(), apicode.NoRoute.String(), refusalform.V1, 0)
	})
	t.Run("a relayed code at the edges of the statuses", func(t *testing.T) {
		records := recordLogs(t)
		for _, test := range []struct {
			status int
			want   string
		}{
			{100, `{"code":"EDGE","error":"m"}`},
			{599, `{"code":"EDGE","error":"m"}`},
			{99, `{"code":"INTERNAL","error":"m"}`},
			{600, `{"code":"INTERNAL","error":"m"}`},
		} {
			status, body := apirefusal.Render(refusalform.V2, apicode.Relayed("EDGE", test.status), "m")
			wantStatus := test.status
			if test.want == `{"code":"INTERNAL","error":"m"}` {
				wantStatus = http.StatusInternalServerError
			}
			if status != wantStatus || string(body) != test.want {
				t.Errorf("Render of a relayed code at %d = %d %q, want %d %q", test.status, status, body, wantStatus, test.want)
			}
		}
		if logged := records.Records(); len(logged) != 2 {
			t.Errorf("Render logged %d records, want the two lines of the two statuses outside 100 to 599", len(logged))
		}
	})
}

func TestRelayWritesTheBytesItIsGiven(t *testing.T) {
	t.Parallel()
	body := `{"code":"TEST_HOOK_FAILED","error":"m"}`
	got := serve(func(w http.ResponseWriter, _ *http.Request) {
		apirefusal.Relay(w, http.StatusBadGateway, []byte(body))
	})
	requireAnswer(t, got, http.StatusBadGateway, body)
}

// A route that follows the cases answers the partner of a code, and every other form the code itself. What
// went out is also what the writer records and what the route's policy is asked for, so a route that
// declares the partner alone is not reported.
func TestARouteThatFollowsTheCasesAnswersThePartnerOfACode(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		code, partner apicode.Code
	}{
		{apicode.InvalidLimit, apicode.InvalidInput},
		{apicode.SessionScope, apicode.ActorSessionMismatch},
		{apicode.ThreadForbidden, apicode.CommentNotFound},
	} {
		for form, want := range map[refusalform.Form]apicode.Code{
			refusalform.V1: row.code, refusalform.V2: row.code, refusalform.V2Problem: row.code, refusalform.V2Cases: row.partner,
		} {
			t.Run(fmt.Sprintf("%s under %s", row.code.Name(), form), func(t *testing.T) {
				t.Parallel()
				policy := &apirefusal.RoutePolicy{
					Route: "GET /api/scratch", HandlerCodes: apicode.NewSet(want),
					Hooks: apirefusal.PolicyHooks{Report: func(v apirefusal.Violation) { t.Errorf("the policy reports %+v", v) }},
				}
				request := httptest.NewRequest(http.MethodGet, "/api/scratch", nil)
				request = request.WithContext(apirefusal.WithHandlerScope(apirefusal.WithRoutePolicy(request.Context(), policy)))
				recorder := &recordingWriter{ResponseRecorder: httptest.NewRecorder()}
				apirefusal.Write(recorder, request, form, row.code, "m")
				if form.Problem() {
					requireProblem(t, recorder.ResponseRecorder, want.Status(), problemBody(t, want.Name(), http.StatusText(want.Status()), want.Status(), "m"))
				} else {
					requireAnswer(t, recorder.ResponseRecorder, want.Status(), plainBody(want.Name(), "m"))
				}
				if recorder.code != want {
					t.Errorf("recorded %s, want %s", recorder.code, want)
				}
			})
		}
	}
}
