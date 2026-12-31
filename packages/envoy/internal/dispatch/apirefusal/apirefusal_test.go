package apirefusal_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/platform/refusalform"
	"github.com/sjawhar/envoy/internal/logtest"
)

const (
	misuseMessage  = "dispatch: a refusal was written with a code its API version does not answer"
	notSentMessage = "dispatch: a refusal body was not sent because it does not name its code"
	internalBody   = `{"code":"INTERNAL","error":"internal server error"}` + "\n"
	thisFile       = "apirefusal_test.go"
)

func recordLogs(t *testing.T) *logtest.Recorder {
	t.Helper()
	recorder := new(logtest.Recorder)
	logtest.SetDefault(t, recorder)
	return recorder
}

func attrsOf(record slog.Record) map[string]slog.Value {
	attrs := make(map[string]slog.Value)
	record.Attrs(func(attr slog.Attr) bool {
		attrs[attr.Key] = attr.Value
		return true
	})
	return attrs
}

func serve(write func(w http.ResponseWriter, r *http.Request)) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	write(recorder, httptest.NewRequest(http.MethodGet, "/api/scratch", nil))
	return recorder
}

func plainBody(name, message string) string {
	return fmt.Sprintf(`{"code":%q,"error":%q}`, name, message) + "\n"
}

func requireAnswer(t *testing.T, got *httptest.ResponseRecorder, status int, body string) {
	t.Helper()
	if got.Code != status || got.Body.String() != body {
		t.Errorf("answered %d %q, want %d %q", got.Code, got.Body.String(), status, body)
	}
	if contentType := got.Header().Get("Content-Type"); contentType != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", contentType)
	}
}

func problemBody(t *testing.T, name, title string, status int, message string) string {
	t.Helper()
	encoded, err := json.Marshal(dispatchwire.Problem{
		Type: dispatchwire.ProblemType(name), Title: title, Status: status, Detail: message, Code: name, Error: message,
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded) + "\n"
}

func requireProblem(t *testing.T, got *httptest.ResponseRecorder, status int, body string) {
	t.Helper()
	if got.Code != status || got.Body.String() != body {
		t.Errorf("answered %d %q, want %d %q", got.Code, got.Body.String(), status, body)
	}
	if contentType := got.Header().Get("Content-Type"); contentType != "application/problem+json" {
		t.Errorf("Content-Type = %q, want application/problem+json", contentType)
	}
}

func requireMisuseLog(t *testing.T, records []slog.Record, code string, form refusalform.Form, callStatus int) {
	t.Helper()
	if len(records) != 1 {
		t.Fatalf("the writer logged %d records, want the one misuse line", len(records))
	}
	record := records[0]
	attrs := attrsOf(record)
	if record.Level != slog.LevelError || record.Message != misuseMessage {
		t.Errorf("the log line is %s %q, want ERROR %q", record.Level, record.Message, misuseMessage)
	}
	if got := attrs["code"].String(); got != code {
		t.Errorf("code = %q, want %q", got, code)
	}
	if got := attrs["form"].String(); got != form.String() {
		t.Errorf("form = %s, want %s", got, form)
	}
	if got := attrs["call_status"].String(); got != fmt.Sprint(callStatus) {
		t.Errorf("call_status = %s, want %d", got, callStatus)
	}
	if site := attrs["site"].String(); !strings.Contains(site, thisFile+":") {
		t.Errorf("site = %q, want the line of this test that wrote the refusal, a caller outside the writers", site)
	}
}

//nolint:paralleltest // it swaps the default logger (recordLogs, logtest.SetDefault).
func TestWriteRendersEachVersionsPair(t *testing.T) {
	var zero apicode.Code
	internal := apicode.InternalError
	type answer struct {
		status int
		name   string
	}
	rows := []struct {
		kind   string
		code   apicode.Code
		v1, v2 answer
		logged string
	}{
		{"both", apicode.AcceptFailed, answer{409, "ACCEPT_FAILED"}, answer{409, "ACCEPT_FAILED"}, ""},
		{"renamed", apicode.ParentCycle, answer{409, "PARENT_INPUT"}, answer{409, "ISSUE_CYCLE"}, ""},
		{"v2 only", apicode.NoRoute, answer{500, "INTERNAL"}, answer{404, "NO_ROUTE"}, apicode.NoRoute.String()},
		{"v1 only", apicode.APIV1Ended, answer{410, "API_V1_ENDED"}, answer{500, "INTERNAL"}, apicode.APIV1Ended.String()},
		{"server", apicode.SigninFailed, answer{502, "SIGNIN_FAILED"}, answer{502, "SIGNIN_FAILED"}, ""},
		{"server at another status", apicode.MethodNotAllowed, answer{405, "METHOD_NOT_ALLOWED"}, answer{405, "METHOD_NOT_ALLOWED"}, ""},
		{"frame", apicode.InvalidFrame, answer{500, "INTERNAL"}, answer{500, "INTERNAL"}, apicode.InvalidFrame.String()},
		{"zero", zero, answer{500, "INTERNAL"}, answer{500, "INTERNAL"}, "no code"},
		{"call status without a call status", apicode.AnswerNotKept, answer{500, "INTERNAL"}, answer{500, "INTERNAL"}, apicode.AnswerNotKept.String()},
		{"relayed", apicode.Relayed("PROOF_INVALID", http.StatusForbidden), answer{403, "PROOF_INVALID"}, answer{403, "PROOF_INVALID"}, ""},
		{"relayed with a name of no code's shape", apicode.Relayed("proof invalid", http.StatusForbidden), answer{500, "INTERNAL"}, answer{500, "INTERNAL"}, "relayed (not a code's shape) 403"},
		{"relayed with a name too long", apicode.Relayed(strings.Repeat("A", 65), http.StatusForbidden), answer{500, "INTERNAL"}, answer{500, "INTERNAL"}, "relayed (not a code's shape) 403"},
		{"relayed below the statuses", apicode.Relayed("PROOF_INVALID", 99), answer{500, "INTERNAL"}, answer{500, "INTERNAL"}, "relayed PROOF_INVALID 99"},
		{"relayed above the statuses", apicode.Relayed("PROOF_INVALID", 600), answer{500, "INTERNAL"}, answer{500, "INTERNAL"}, "relayed PROOF_INVALID 600"},
		{"relayed at a 2xx status", apicode.Relayed("EDGE", http.StatusOK), answer{200, "EDGE"}, answer{200, "EDGE"}, ""},
		{"relayed at the highest status", apicode.Relayed("EDGE", 599), answer{599, "EDGE"}, answer{599, "EDGE"}, ""},
		{"internal", internal, answer{500, "INTERNAL"}, answer{500, "INTERNAL"}, ""},
	}
	for _, row := range rows {
		for _, form := range []refusalform.Form{refusalform.V1, refusalform.V2, refusalform.V2Problem} {
			t.Run(fmt.Sprintf("%s under %s", row.kind, form), func(t *testing.T) {
				records := recordLogs(t)
				want := row.v1
				if form.Names() == refusalform.V2 {
					want = row.v2
				}
				got := serve(func(w http.ResponseWriter, r *http.Request) {
					apirefusal.Write(w, r, form, row.code, "m")
				})
				if form == refusalform.V2Problem {
					requireProblem(t, got, want.status, problemBody(t, want.name, http.StatusText(want.status), want.status, "m"))
				} else {
					requireAnswer(t, got, want.status, plainBody(want.name, "m"))
				}
				if answered := want.name != "INTERNAL" || row.code == internal; answered {
					if logged := records.Records(); len(logged) != 0 {
						t.Errorf("the writer logged %d records for a code the version answers, the first %q %v", len(logged), logged[0].Message, attrsOf(logged[0]))
					}
					return
				}
				requireMisuseLog(t, records.Records(), row.logged, form, 0)
			})
		}
	}

	t.Run("a version the package does not know answers a code of an API version as INTERNAL", func(t *testing.T) {
		records := recordLogs(t)
		got := serve(func(w http.ResponseWriter, r *http.Request) {
			apirefusal.Write(w, r, refusalform.Form(0), apicode.AcceptFailed, "m")
		})
		requireAnswer(t, got, 500, plainBody("INTERNAL", "m"))
		requireMisuseLog(t, records.Records(), apicode.AcceptFailed.String(), refusalform.Form(0), 0)
	})

	t.Run("a server code answers under a version the package does not know", func(t *testing.T) {
		records := recordLogs(t)
		got := serve(func(w http.ResponseWriter, r *http.Request) {
			apirefusal.Write(w, r, refusalform.Form(7), apicode.SigninFailed, "m")
		})
		requireAnswer(t, got, 502, plainBody("SIGNIN_FAILED", "m"))
		if logged := records.Records(); len(logged) != 0 {
			t.Errorf("the writer logged %d records for a server code", len(logged))
		}
	})

	t.Run("a refusal with no request is answered as any other", func(t *testing.T) {
		recordLogs(t)
		recorder := httptest.NewRecorder()
		apirefusal.Write(recorder, nil, refusalform.V2, apicode.ParentCycle, "m")
		requireAnswer(t, recorder, 409, plainBody("ISSUE_CYCLE", "m"))
	})

	t.Run("the body escapes and ends as routing.WriteJSON's encoder writes it", func(t *testing.T) {
		message := "a <b> & \"c\" é\u2028\n"
		var want strings.Builder
		if err := json.NewEncoder(&want).Encode(refusalform.ErrorBody{Code: "ACCEPT_FAILED", Error: message}); err != nil {
			t.Fatal(err)
		}
		got := serve(func(w http.ResponseWriter, r *http.Request) {
			apirefusal.Write(w, r, refusalform.V2, apicode.AcceptFailed, message)
		})
		const literal = `{"code":"ACCEPT_FAILED","error":"a \u003cb\u003e \u0026 \"c\" é\u2028\n"}` + "\n"
		requireAnswer(t, got, 409, literal)
		if got.Body.String() != want.String() {
			t.Errorf("body = %q, want the encoder's %q", got.Body.String(), want.String())
		}
	})
}

//nolint:paralleltest // it swaps the default logger (recordLogs, logtest.SetDefault).
func TestWriteAtTakesTheCallsStatus(t *testing.T) {
	name := apicode.AnswerNotKept.Name()
	for _, version := range []refusalform.Form{refusalform.V1, refusalform.V2} {
		for _, status := range []int{http.StatusOK, http.StatusCreated, http.StatusConflict} {
			t.Run(fmt.Sprintf("v%d at %d", version, status), func(t *testing.T) {
				records := recordLogs(t)
				got := serve(func(w http.ResponseWriter, r *http.Request) {
					apirefusal.WriteAt(w, r, version, apicode.AnswerNotKept, status, "m")
				})
				requireAnswer(t, got, status, plainBody(name, "m"))
				if logged := records.Records(); len(logged) != 0 {
					t.Errorf("the writer logged %d records for a call-status code given its status", len(logged))
				}
			})
		}
	}

	for _, row := range []struct {
		kind       string
		code       apicode.Code
		callStatus int
		logged     string
	}{
		{"a call-status code given no status", apicode.AnswerNotKept, 0, apicode.AnswerNotKept.String()},
		{"an ordinary code given a status", apicode.AcceptFailed, http.StatusConflict, apicode.AcceptFailed.String()},
		{"a server code given a status", apicode.SigninFailed, http.StatusConflict, apicode.SigninFailed.String()},
		{"a relayed code given a status", apicode.Relayed("PROOF_INVALID", http.StatusForbidden), http.StatusConflict, "relayed PROOF_INVALID 403"},
	} {
		t.Run(row.kind+" answers INTERNAL", func(t *testing.T) {
			records := recordLogs(t)
			got := serve(func(w http.ResponseWriter, r *http.Request) {
				apirefusal.WriteAt(w, r, refusalform.V2, row.code, row.callStatus, "m")
			})
			requireAnswer(t, got, http.StatusInternalServerError, plainBody("INTERNAL", "m"))
			requireMisuseLog(t, records.Records(), row.logged, refusalform.V2, row.callStatus)
		})
	}
}

type edit struct {
	Code    string   `json:"code"`
	Error   string   `json:"error"`
	Changed []string `json:"changed"`
}

func TestWriteBodyKeepsTheBuiltBody(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name    string
		version refusalform.Form
		code    apicode.Code
		status  int
		wire    string
	}{
		{"v1 name", refusalform.V1, apicode.ParentCycle, 409, "PARENT_INPUT"},
		{"v2 name", refusalform.V2, apicode.ParentCycle, 409, "ISSUE_CYCLE"},
		{"a server code", refusalform.V2, apicode.GitHubUpstream, 502, "GITHUB_UPSTREAM"},
		{"a relayed code", refusalform.V1, apicode.Relayed("DECIDE_ON_BROKER_PAGE", http.StatusForbidden), 403, "DECIDE_ON_BROKER_PAGE"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			var named []string
			got := serve(func(w http.ResponseWriter, r *http.Request) {
				apirefusal.WriteBody(w, r, test.version, test.code, 0, func(name string) any {
					named = append(named, name)
					return edit{Code: name, Error: "m", Changed: []string{"a", "b"}}
				})
			})
			requireAnswer(t, got, test.status, fmt.Sprintf(`{"code":%q,"error":"m","changed":["a","b"]}`, test.wire)+"\n")
			if !slices.Equal(named, []string{test.wire}) {
				t.Errorf("build was called with %q, want once with %q", named, test.wire)
			}
		})
	}

	t.Run("a map with a code keeps its members, sorted by the encoder", func(t *testing.T) {
		t.Parallel()
		got := serve(func(w http.ResponseWriter, r *http.Request) {
			apirefusal.WriteBody(w, r, refusalform.V2, apicode.AcceptFailed, 0, func(name string) any {
				return map[string]any{"error": "m <&>", "code": name, "hint": []int{1}}
			})
		})
		requireAnswer(t, got, 409, `{"code":"ACCEPT_FAILED","error":"m \u003c\u0026\u003e","hint":[1]}`+"\n")
	})

	t.Run("a code member beside members that spell it another way is the code", func(t *testing.T) {
		t.Parallel()
		got := serve(func(w http.ResponseWriter, r *http.Request) {
			apirefusal.WriteBody(w, r, refusalform.V2, apicode.AcceptFailed, 0, func(name string) any {
				return map[string]any{"error": "m", "code": name, "Code": "OTHER", "CODE": "OTHER"}
			})
		})
		requireAnswer(t, got, 409, `{"CODE":"OTHER","Code":"OTHER","code":"ACCEPT_FAILED","error":"m"}`+"\n")
	})

	t.Run("a refusal with no request keeps its body", func(t *testing.T) {
		t.Parallel()
		recorder := httptest.NewRecorder()
		apirefusal.WriteBody(recorder, nil, refusalform.V2, apicode.AcceptFailed, 0, func(name string) any {
			return edit{Code: name, Error: "m"}
		})
		requireAnswer(t, recorder, 409, `{"code":"ACCEPT_FAILED","error":"m","changed":null}`+"\n")
	})
}

//nolint:paralleltest // it swaps the default logger (recordLogs, logtest.SetDefault).
func TestWriteBodyTakesTheCallsStatus(t *testing.T) {
	body := func(name string) any { return edit{Code: name, Error: "m", Changed: []string{"x"}} }
	name := apicode.AnswerNotKept.Name()
	for _, status := range []int{http.StatusOK, http.StatusAccepted, http.StatusConflict} {
		t.Run(fmt.Sprintf("a call-status code at %d", status), func(t *testing.T) {
			records := recordLogs(t)
			got := serve(func(w http.ResponseWriter, r *http.Request) {
				apirefusal.WriteBody(w, r, refusalform.V2, apicode.AnswerNotKept, status, body)
			})
			requireAnswer(t, got, status, fmt.Sprintf(`{"code":%q,"error":"m","changed":["x"]}`, name)+"\n")
			if logged := records.Records(); len(logged) != 0 {
				t.Errorf("the writer logged %d records for a call-status code given its status", len(logged))
			}
		})
	}
	for _, row := range []struct {
		kind       string
		code       apicode.Code
		callStatus int
	}{
		{"a call-status code given 0", apicode.AnswerNotKept, 0},
		{"an ordinary code given a status", apicode.AcceptFailed, http.StatusConflict},
	} {
		t.Run(row.kind+" renders INTERNAL 500", func(t *testing.T) {
			records := recordLogs(t)
			got := serve(func(w http.ResponseWriter, r *http.Request) {
				apirefusal.WriteBody(w, r, refusalform.V2, row.code, row.callStatus, body)
			})
			requireAnswer(t, got, http.StatusInternalServerError, `{"code":"INTERNAL","error":"m","changed":["x"]}`+"\n")
			requireMisuseLog(t, records.Records(), row.code.String(), refusalform.V2, row.callStatus)
		})
	}
}

type recordingWriter struct {
	*httptest.ResponseRecorder
	events     []string
	code       apicode.Code
	callStatus int
}

func (w *recordingWriter) RecordRefusalCode(code apicode.Code, callStatus int) {
	w.events = append(w.events, "record")
	w.code, w.callStatus = code, callStatus
}

func (w *recordingWriter) WriteHeader(status int) {
	w.events = append(w.events, "header")
	w.ResponseRecorder.WriteHeader(status)
}

func (w *recordingWriter) Write(body []byte) (int, error) {
	w.events = append(w.events, "write")
	return w.ResponseRecorder.Write(body)
}

type transparentRefusalWriter struct{ http.ResponseWriter }

func (w transparentRefusalWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

//nolint:paralleltest // it swaps the default logger (recordLogs, logtest.SetDefault).
func TestARecordedRefusalKeepsItsCodeAndCallStatus(t *testing.T) {
	for _, row := range []struct {
		kind       string
		version    refusalform.Form
		code       apicode.Code
		callStatus int
		wantCode   apicode.Code
		wantStatus int
		wantName   string
	}{
		{"an ordinary code", refusalform.V1, apicode.ParentCycle, 0, apicode.ParentCycle, 409, "PARENT_INPUT"},
		{"a call-status code", refusalform.V2, apicode.AnswerNotKept, http.StatusAccepted, apicode.AnswerNotKept, 202, apicode.AnswerNotKept.Name()},
		{"a server code", refusalform.V2, apicode.SigninFailed, 0, apicode.SigninFailed, 502, "SIGNIN_FAILED"},
		{"a relayed code", refusalform.V1, apicode.Relayed("PROOF_INVALID", http.StatusForbidden), 0, apicode.Relayed("PROOF_INVALID", http.StatusForbidden), 403, "PROOF_INVALID"},
		{"a code the version does not answer", refusalform.V1, apicode.NoRoute, 0, apicode.InternalError, 500, "INTERNAL"},
		{"a call status the code does not take", refusalform.V2, apicode.AcceptFailed, http.StatusConflict, apicode.InternalError, 500, "INTERNAL"},
	} {
		t.Run(row.kind, func(t *testing.T) {
			recordLogs(t)
			first := &recordingWriter{ResponseRecorder: httptest.NewRecorder()}
			request := httptest.NewRequest(http.MethodGet, "/api/scratch", nil)
			apirefusal.WriteAt(transparentRefusalWriter{first}, request, row.version, row.code, row.callStatus, "m")
			if first.code != row.wantCode {
				t.Errorf("recorded the code %s, want %s", first.code, row.wantCode)
			}
			wantCallStatus := 0
			if row.wantCode.StatusFromCall() {
				wantCallStatus = row.wantStatus
			}
			if first.callStatus != wantCallStatus {
				t.Errorf("recorded the call status %d, want %d", first.callStatus, wantCallStatus)
			}
			if want := []string{"record", "header", "write"}; !slices.Equal(first.events, want) {
				t.Errorf("the writer did %q, want %q: the recording comes before the first byte", first.events, want)
			}
			requireAnswer(t, first.ResponseRecorder, row.wantStatus, plainBody(row.wantName, "m"))

			second := &recordingWriter{ResponseRecorder: httptest.NewRecorder()}
			apirefusal.WriteBody(second, request, row.version, first.code, first.callStatus, func(name string) any {
				return edit{Code: name, Error: "m", Changed: []string{"again"}}
			})
			requireAnswer(t, second.ResponseRecorder, row.wantStatus, fmt.Sprintf(`{"code":%q,"error":"m","changed":["again"]}`, row.wantName)+"\n")
			if second.code != first.code || second.callStatus != first.callStatus {
				t.Errorf("the second answer recorded %s at %d, want %s at %d", second.code, second.callStatus, first.code, first.callStatus)
			}
		})
	}

	t.Run("a refusal not written for a recorder is answered as any other", func(t *testing.T) {
		got := serve(func(w http.ResponseWriter, r *http.Request) {
			apirefusal.Write(w, r, refusalform.V1, apicode.ParentCycle, "m")
		})
		requireAnswer(t, got, 409, plainBody("PARENT_INPUT", "m"))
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

// A body the writer will not send is answered 500 INTERNAL in its place, in the form it was asked
// for: in any form, one that does not name the rendered code, is no JSON object or does not
// encode, and in the form V2Problem one that holds a member of the problem's header, which the
// header would write a second time, or whose error member is missing or no string, which the
// header's detail repeats. The writer logs it once, with why and the site, reports it to the
// route's policy, and puts no byte of the body in the answer or the log line. A body refused only
// as a problem is sent as built in the form V1.
//
//nolint:paralleltest // it swaps the default logger (recordLogs, logtest.SetDefault).
func TestABodyTheWriterWillNotSendIsInternal(t *testing.T) {
	const canary = "canary-member-of-the-built-body"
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
				Report:       func(v apirefusal.Violation) { violations = append(violations, v) },
			}
			request := httptest.NewRequest(http.MethodPost, "/api/v2/scratch", nil)
			request = request.WithContext(apirefusal.WithHandlerScope(apirefusal.WithRoutePolicy(request.Context(), policy)))
			recorder := &recordingWriter{ResponseRecorder: httptest.NewRecorder()}
			apirefusal.WriteBody(recorder, request, row.form, code, 0, row.build)

			if row.form == refusalform.V2Problem {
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
			Report:       func(v apirefusal.Violation) { violations = append(violations, v) },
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
			Report:       func(v apirefusal.Violation) { reported = append(reported, v) },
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

// Every code /api/v2 answers renders, in the form V2Problem, an RFC 9457 problem that a client
// decodes into dispatchwire.Problem with no member left over and that encodes back to the same
// bytes: its type the entry of the code's name (dispatchwire.ProblemType), its title the code's,
// its status the status written, its detail the message, and code and error as /api/v2 writes
// them. The code whose status is the call's is written at two statuses, under one title.
func TestEachV2CodeRendersAProblem(t *testing.T) {
	t.Parallel()
	const message = "a <b> & \"c\""
	written := 0
	for _, code := range apicode.All() {
		if !code.InV2() {
			continue
		}
		statuses := []int{code.Status()}
		if code.StatusFromCall() {
			statuses = []int{http.StatusOK, http.StatusConflict}
		}
		for _, status := range statuses {
			written++
			got := serve(func(w http.ResponseWriter, r *http.Request) {
				if code.StatusFromCall() {
					apirefusal.WriteAt(w, r, refusalform.V2Problem, code, status, message)
					return
				}
				apirefusal.Write(w, r, refusalform.V2Problem, code, message)
			})
			if contentType := got.Header().Get("Content-Type"); got.Code != status || contentType != "application/problem+json" {
				t.Errorf("%s answered %d under %q, want %d under application/problem+json", code, got.Code, contentType, status)
				continue
			}
			decoder := json.NewDecoder(bytes.NewReader(got.Body.Bytes()))
			decoder.DisallowUnknownFields()
			var problem dispatchwire.Problem
			if err := decoder.Decode(&problem); err != nil {
				t.Errorf("%s answered %s, which decodes into no dispatchwire.Problem: %v", code, got.Body.String(), err)
				continue
			}
			encoded, err := json.Marshal(problem)
			if err != nil {
				t.Fatal(err)
			}
			if string(encoded)+"\n" != got.Body.String() {
				t.Errorf("%s answered %q, which encodes back as %q", code, got.Body.String(), encoded)
			}
			want := dispatchwire.Problem{
				Type: dispatchwire.ProblemType(code.Name()), Title: code.Title(), Status: status, Detail: message,
				Code: code.Name(), Error: message,
			}
			if !reflect.DeepEqual(problem, want) {
				t.Errorf("%s answered %+v, want %+v", code, problem, want)
			}
		}
	}
	if written == 0 {
		t.Fatal("apicode.All() holds no code /api/v2 answers, so no problem was written")
	}
}

// A problem is the four members of its header and then every member of the body its writer built,
// in that body's order and with its bytes.
func TestAProblemKeepsEachMemberOfItsBody(t *testing.T) {
	t.Parallel()
	type changedFirst struct {
		Changed []string `json:"changed"`
		Code    string   `json:"code"`
		Error   string   `json:"error"`
	}
	for _, row := range []struct {
		name  string
		build func(name string) any
		want  string
	}{
		{
			"a struct with members of its own", func(name string) any { return edit{Code: name, Error: "m <&>", Changed: []string{"a", "b"}} },
			`{"type":"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#issue_cycle","title":"Conflict","status":409,` +
				`"detail":"m \u003c\u0026\u003e","code":"ISSUE_CYCLE","error":"m \u003c\u0026\u003e","changed":["a","b"]}` + "\n",
		},
		{
			"a struct whose code and error come last", func(name string) any { return changedFirst{Changed: []string{"a"}, Code: name, Error: "m"} },
			`{"type":"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#issue_cycle","title":"Conflict","status":409,` +
				`"detail":"m","changed":["a"],"code":"ISSUE_CYCLE","error":"m"}` + "\n",
		},
		{
			"a map, sorted by the encoder", func(name string) any { return map[string]any{"error": "m", "code": name, "hint": "GET /api/v2"} },
			`{"type":"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#issue_cycle","title":"Conflict","status":409,` +
				`"detail":"m","code":"ISSUE_CYCLE","error":"m","hint":"GET /api/v2"}` + "\n",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got := serve(func(w http.ResponseWriter, r *http.Request) {
				apirefusal.WriteBody(w, r, refusalform.V2Problem, apicode.ParentCycle, 0, row.build)
			})
			requireProblem(t, got, http.StatusConflict, row.want)
		})
	}
}

// ProblemOf takes a body that is a JSON object with an error string and none of the header's
// members, and nothing after it but white space.
func TestProblemOfTurnsARefusalBodyIntoAProblem(t *testing.T) {
	t.Parallel()
	const prefix = `{"type":"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#state_stale","title":"Conflict","status":409,"detail":"m"`
	for _, row := range []struct {
		name, body, want string
	}{
		{"a plain body an encoder wrote", `{"code":"STATE_STALE","error":"m"}` + "\n", prefix + `,"code":"STATE_STALE","error":"m"}` + "\n"},
		{"a rich body with no newline", `{"code":"STATE_STALE","error":"m","state":{"seq":5}}`, prefix + `,"code":"STATE_STALE","error":"m","state":{"seq":5}}` + "\n"},
		{"a body with white space around its members", ` { "code" : "STATE_STALE" , "error" : "m" } ` + "\n", prefix + `,"code":"STATE_STALE","error":"m"}` + "\n"},
	} {
		got, err := apirefusal.ProblemOf("STATE_STALE", "Conflict", http.StatusConflict, []byte(row.body))
		if err != nil || string(got) != row.want {
			t.Errorf("%s: ProblemOf = %q, %v, want %q", row.name, got, err, row.want)
		}
	}
	for _, row := range []struct {
		name, body string
	}{
		{"no JSON", "<html>Bad Gateway</html>"},
		{"an array", `["m"]`},
		{"an object cut short", `{"code":"STATE_STALE","error":"m"`},
		{"bytes after the object", `{"code":"STATE_STALE","error":"m"}{"error":"n"}`},
		{"no error member", `{"code":"STATE_STALE"}`},
		{"an error that is no string", `{"code":"STATE_STALE","error":null}`},
		{"a header member", `{"code":"STATE_STALE","error":"m","status":409}`},
		{"no code member", `{"error":"m"}`},
		{"two code members", `{"code":"OTHER","code":"STATE_STALE","error":"m"}`},
		{"two error members", `{"code":"STATE_STALE","error":"n","error":"m"}`},
	} {
		if got, err := apirefusal.ProblemOf("STATE_STALE", "Conflict", http.StatusConflict, []byte(row.body)); err == nil {
			t.Errorf("%s: ProblemOf(%q) = %q, want it refused", row.name, row.body, got)
		}
	}
}

func TestRestatedProblemMakesTheDetailAgainFromTheError(t *testing.T) {
	t.Parallel()
	const header = `{"type":"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#state_stale","title":"Conflict","status":409,`
	const kept = header + `"detail":"m names SIDE-1 (in_progress)","code":"STATE_STALE","error":"m names SIDE-1 (in_progress)","issues":[{"key":"SIDE-1"}]}` + "\n"
	const rewritten = header + `"detail":"m names SIDE-1 (in_progress)","code":"STATE_STALE","error":"m","issues":[]}` + "\n"
	const restated = header + `"detail":"m","code":"STATE_STALE","error":"m","issues":[]}` + "\n"
	if made, err := apirefusal.ProblemOf("STATE_STALE", "Conflict", http.StatusConflict, []byte(`{"code":"STATE_STALE","error":"m","issues":[]}`)); err != nil || string(made) != restated {
		t.Fatalf("ProblemOf = %q, %v, want %q", made, err, restated)
	}
	for _, row := range []struct {
		name, body, want string
	}{
		{"a problem whose error a replay rewrote", rewritten, restated},
		{"a problem as ProblemOf made it", kept, kept},
		{"a plain refusal", `{"code":"STATE_STALE","error":"m"}` + "\n", `{"code":"STATE_STALE","error":"m"}` + "\n"},
		{"a body with a detail and no problem's header", `{"code":"STATE_STALE","error":"m","detail":"d"}`, `{"code":"STATE_STALE","error":"m","detail":"d"}`},
		{"a header out of its order", `{"title":"Conflict","type":"t","status":409,"detail":"d","error":"m"}`, `{"title":"Conflict","type":"t","status":409,"detail":"d","error":"m"}`},
		{"no JSON", "<html>Bad Gateway</html>", "<html>Bad Gateway</html>"},
	} {
		if got, err := apirefusal.RestatedProblem([]byte(row.body)); err != nil || string(got) != row.want {
			t.Errorf("%s: RestatedProblem = %q, %v, want %q", row.name, got, err, row.want)
		}
	}
	for _, row := range []struct {
		name, body string
	}{
		{"no error member", header + `"detail":"d","code":"STATE_STALE"}`},
		{"an error that is no string", header + `"detail":"d","code":"STATE_STALE","error":null}`},
		{"two error members", header + `"detail":"d","code":"STATE_STALE","error":"n","error":"m"}`},
		{"no code member", header + `"detail":"d","error":"m"}`},
		{"a second detail after the header", header + `"detail":"d","code":"STATE_STALE","error":"m","detail":"again"}`},
		{"a second type after the header", header + `"detail":"d","code":"STATE_STALE","error":"m","type":"t"}`},
	} {
		if got, err := apirefusal.RestatedProblem([]byte(row.body)); err == nil {
			t.Errorf("%s: RestatedProblem(%q) = %q, want it refused", row.name, row.body, got)
		}
	}
}

func TestSplitProblemKeepsOnlyTheCanonicalRefusal(t *testing.T) {
	t.Parallel()
	const name = "ANSWER_NOT_KEPT"
	const canonical = `{"changed":[{"n":1e+02, "text":"\u003c"}],"error":"m \u003c","code":"ANSWER_NOT_KEPT"}` + "\n"
	const problem = `{"type":"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#answer_not_kept","title":"Answer Not Kept","status":201,"detail":"m \u003c","changed":[{"n":1e+02, "text":"\u003c"}],"error":"m \u003c","code":"ANSWER_NOT_KEPT"}` + "\n"
	body, representation, err := apirefusal.SplitProblem(http.StatusCreated, []byte(problem))
	if err != nil || string(body) != canonical {
		t.Fatalf("SplitProblem = %q, %v, want %q", body, err, canonical)
	}
	if representation.Name != name || representation.Title != "Answer Not Kept" {
		t.Fatalf("the representation = %+v, want %s and its status-independent title", representation, name)
	}
	if err := representation.Validate(http.StatusCreated, body); err != nil {
		t.Fatalf("Validate refused the canonical body: %v", err)
	}
	restored, err := representation.Restore(http.StatusCreated, body)
	if err != nil || string(restored) != problem {
		t.Fatalf("Restore = %q, %v, want %q", restored, err, problem)
	}
	for _, row := range []struct {
		name, body string
	}{
		{"no object", `<html>unreadable</html>`},
		{"no header", canonical},
		{"another status", strings.Replace(problem, `"status":201`, `"status":409`, 1)},
		{"another type", strings.Replace(problem, `#answer_not_kept`, `#issue_changed`, 1)},
		{"another detail", strings.Replace(problem, `"detail":"m \u003c"`, `"detail":"other"`, 1)},
		{"non-string title", strings.Replace(problem, `"title":"Answer Not Kept"`, `"title":null`, 1)},
		{"no code", strings.Replace(problem, `,"code":"ANSWER_NOT_KEPT"`, "", 1)},
		{"duplicate code", strings.Replace(problem, `"code":"ANSWER_NOT_KEPT"`, `"code":"ANSWER_NOT_KEPT","code":"ANSWER_NOT_KEPT"`, 1)},
		{"duplicate error", strings.Replace(problem, `"error":"m \u003c"`, `"error":"m \u003c","error":"m \u003c"`, 1)},
		{"duplicate header", strings.Replace(problem, `"changed":`, `"detail":"m \u003c","changed":`, 1)},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got, _, err := apirefusal.SplitProblem(http.StatusCreated, []byte(row.body)); err == nil {
				t.Errorf("SplitProblem accepted %q as %q", row.body, got)
			}
		})
	}
	for _, body := range []string{
		`{"code":"ANSWER_NOT_KEPT"}`,
		`{"code":"ANSWER_NOT_KEPT","error":null}`,
		`{"code":"ISSUE_CHANGED","error":"m"}`,
		`{"code":"ANSWER_NOT_KEPT","error":"m","detail":"d"}`,
		`{"code":"ANSWER_NOT_KEPT","error":"m","error":"n"}`,
	} {
		if err := representation.Validate(http.StatusCreated, []byte(body)); err == nil {
			t.Errorf("Validate accepted %q", body)
		}
		if got, err := representation.Restore(http.StatusCreated, []byte(body)); err == nil {
			t.Errorf("Restore accepted %q as %q", body, got)
		}
	}
}

// ObjectMembers reads the members of one JSON object in their order, each value's bytes as the
// object holds them, and refuses every other body; JoinMembers writes members back as one object
// with nothing between them.
func TestObjectMembersReadsOneObjectAndJoinMembersWritesItBack(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, body, joined string
	}{
		{"an encoder's object", `{"code":"X","error":"m","changed":["a", "b"]}` + "\n", `{"code":"X","error":"m","changed":["a", "b"]}`},
		{"white space between members", " { \"b\" : 1 ,\n\"a\" : {\"c\": null} } ", `{"b":1,"a":{"c": null}}`},
		{"a name given twice", `{"a":1,"a":2}`, `{"a":1,"a":2}`},
		{"no members", `{}`, `{}`},
	} {
		members, err := apirefusal.ObjectMembers([]byte(row.body))
		if err != nil {
			t.Errorf("%s: ObjectMembers(%q) refused it: %v", row.name, row.body, err)
			continue
		}
		if got := apirefusal.JoinMembers(members); string(got) != row.joined {
			t.Errorf("%s: the members of %q join as %q, want %q", row.name, row.body, got, row.joined)
		}
	}
	for _, row := range []struct {
		name, body string
	}{
		{"nothing", ""},
		{"no JSON", "<html>Bad Gateway</html>"},
		{"an array", `["m"]`},
		{"a string", `"m"`},
		{"an object cut short", `{"code":"X","error":"m"`},
		{"a member with no value", `{"code":"X","error":}`},
		{"a name that is no string", `{1:"m"}`},
		{"bytes after the object", `{"a":1}{"b":2}`},
	} {
		if members, err := apirefusal.ObjectMembers([]byte(row.body)); err == nil {
			t.Errorf("%s: ObjectMembers(%q) = %v, want it refused", row.name, row.body, members)
		}
	}
}

// VersionPair is the entry of a code in the table of the version a form answers: its name and
// status where that version answers it, status 0 for a code whose status is the call's, and no
// answer for a code the table does not hold, a server code among them, which RenderCode answers
// in any form.
func TestVersionPairIsTheVersionsEntryOfACode(t *testing.T) {
	t.Parallel()
	var zero apicode.Code
	for _, row := range []struct {
		kind    string
		form    refusalform.Form
		code    apicode.Code
		name    string
		status  int
		answers bool
	}{
		{"a renamed code under v1", refusalform.V1, apicode.ParentCycle, "PARENT_INPUT", 409, true},
		{"a renamed code under v2", refusalform.V2, apicode.ParentCycle, "ISSUE_CYCLE", 409, true},
		{"a renamed code as a problem", refusalform.V2Problem, apicode.ParentCycle, "ISSUE_CYCLE", 409, true},
		{"a code of v2 alone under v1", refusalform.V1, apicode.NoRoute, "", 0, false},
		{"a code of v1 alone under v2", refusalform.V2, apicode.APIV1Ended, "", 0, false},
		{"a code whose status is the call's", refusalform.V2, apicode.AnswerNotKept, apicode.AnswerNotKept.Name(), 0, true},
		{"a server code", refusalform.V2, apicode.SigninFailed, "", 0, false},
		{"the zero code", refusalform.V1, zero, "", 0, false},
	} {
		name, status, answers := apirefusal.VersionPair(row.form, row.code)
		if name != row.name || status != row.status || answers != row.answers {
			t.Errorf("%s: VersionPair(%s, %s) = %q, %d, %v, want %q, %d, %v", row.kind, row.form, row.code, name, status, answers, row.name, row.status, row.answers)
		}
	}
}

func TestRelayWritesTheBytesItIsGiven(t *testing.T) {
	t.Parallel()
	body := `{"code":"TEST_HOOK_FAILED","error":"m"}`
	got := serve(func(w http.ResponseWriter, _ *http.Request) {
		apirefusal.Relay(w, http.StatusBadGateway, []byte(body))
	})
	requireAnswer(t, got, http.StatusBadGateway, body)
}

type heldRefusal struct {
	*httptest.ResponseRecorder
	name string
}

func (h *heldRefusal) HoldRefusal(name string) { h.name = name }

func TestNoteBodyCodeReadsTheOneCodeMemberEveryReaderReads(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, body, want string
	}{
		{"a code", `{"code":"TEST_HOOK_FAILED","error":"m"}`, "TEST_HOOK_FAILED"},
		{"a code with no error", `{"code":"TEST_HOOK_FAILED"}`, "TEST_HOOK_FAILED"},
		{"a member spelled CODE", `{"CODE":"TEST_HOOK_FAILED","error":"m"}`, ""},
		{"a member spelled Code", `{"Code":"TEST_HOOK_FAILED","error":"m"}`, ""},
		{"two code members", `{"code":"FIRST_CODE","code":"TEST_HOOK_FAILED","error":"m"}`, ""},
		{"two error members", `{"code":"TEST_HOOK_FAILED","error":"m","error":"n"}`, ""},
		{"a code that is no string", `{"code":7,"error":"m"}`, ""},
		{"an empty code", `{"code":"","error":"m"}`, ""},
		{"no JSON object", "<html>Bad Gateway</html>", ""},
	} {
		held := &heldRefusal{ResponseRecorder: httptest.NewRecorder()}
		apirefusal.NoteBodyCode(held, []byte(row.body))
		if held.name != row.want {
			t.Errorf("%s: NoteBodyCode(%s) noted %q, want %q", row.name, row.body, held.name, row.want)
		}
	}
}
