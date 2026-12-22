package apirefusal_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/cipher"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/logtest"
)

const (
	misuseMessage  = "dispatch: a refusal was written with a code its API version does not answer"
	notSentMessage = "dispatch: a refusal body was not sent because it does not name its code"
	notDeclared    = "dispatch: refusal code not declared by its route"
	internalBody   = `{"code":"INTERNAL","error":"internal server error"}` + "\n"
	thisFile       = "apirefusal_test.go"
)

// recordLogs makes the test's logger the default's, so a test reads the log lines the writer
// wrote, and nothing else does.
func recordLogs(t *testing.T) *logtest.Recorder {
	t.Helper()
	recorder := new(logtest.Recorder)
	logtest.SetDefault(t, recorder)
	return recorder
}

// attrsOf is the attributes of a log record, by key.
func attrsOf(record slog.Record) map[string]slog.Value {
	attrs := make(map[string]slog.Value)
	record.Attrs(func(attr slog.Attr) bool {
		attrs[attr.Key] = attr.Value
		return true
	})
	return attrs
}

// serve writes one refusal through write to a recorder, for a request to /api/scratch, and returns
// what was answered.
func serve(write func(w http.ResponseWriter, r *http.Request)) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	write(recorder, httptest.NewRequest(http.MethodGet, "/api/scratch", nil))
	return recorder
}

// plainBody is the bytes Write answers a code of name and message with.
func plainBody(name, message string) string {
	return fmt.Sprintf(`{"code":%q,"error":%q}`, name, message) + "\n"
}

// requireAnswer fails t unless the recorder holds the status and the body, under a JSON
// Content-Type.
func requireAnswer(t *testing.T, got *httptest.ResponseRecorder, status int, body string) {
	t.Helper()
	if got.Code != status || got.Body.String() != body {
		t.Errorf("answered %d %q, want %d %q", got.Code, got.Body.String(), status, body)
	}
	if contentType := got.Header().Get("Content-Type"); contentType != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", contentType)
	}
}

// problemBody is the bytes the form V2Problem answers a plain refusal of name with: the members of
// dispatchwire.Problem, as json.Marshal writes them, and a newline.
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

// requireProblem fails t unless the recorder holds the status and the body, under the Content-Type
// of an RFC 9457 problem.
func requireProblem(t *testing.T, got *httptest.ResponseRecorder, status int, body string) {
	t.Helper()
	if got.Code != status || got.Body.String() != body {
		t.Errorf("answered %d %q, want %d %q", got.Code, got.Body.String(), status, body)
	}
	if contentType := got.Header().Get("Content-Type"); contentType != "application/problem+json" {
		t.Errorf("Content-Type = %q, want application/problem+json", contentType)
	}
}

// requireMisuseLog fails t unless the records hold the one ERROR line a refusal written with a code
// its form's version does not answer makes, naming the code, the form, the call status and the
// site of the test that wrote it.
func requireMisuseLog(t *testing.T, records []slog.Record, code string, form apirefusal.Form, callStatus int) {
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

func TestWriteRendersEachVersionsPair(t *testing.T) {
	// Not parallel: it swaps the default logger (recordLogs, logtest.SetDefault).
	var zero apicode.Code
	internal := apicode.InternalError
	type answer struct {
		status int
		name   string
	}
	// each row is the answer of a code under a version, and the code the misuse line names where
	// the version does not answer it. The form V2Problem answers /api/v2's pair, as a problem.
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
		{"server beside a v1 name", apicode.TestHookTimeout, answer{504, "TEST_HOOK_TIMEOUT"}, answer{504, "TEST_HOOK_TIMEOUT"}, ""},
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
		for _, form := range []apirefusal.Form{apirefusal.V1, apirefusal.V2, apirefusal.V2Problem} {
			t.Run(fmt.Sprintf("%s under %s", row.kind, form), func(t *testing.T) {
				records := recordLogs(t)
				want := row.v1
				if form.Names() == apirefusal.V2 {
					want = row.v2
				}
				got := serve(func(w http.ResponseWriter, r *http.Request) {
					apirefusal.Write(w, r, form, row.code, "m")
				})
				if form == apirefusal.V2Problem {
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
			apirefusal.Write(w, r, apirefusal.Form(0), apicode.AcceptFailed, "m")
		})
		requireAnswer(t, got, 500, plainBody("INTERNAL", "m"))
		requireMisuseLog(t, records.Records(), apicode.AcceptFailed.String(), apirefusal.Form(0), 0)
	})

	t.Run("a server code answers under a version the package does not know", func(t *testing.T) {
		records := recordLogs(t)
		got := serve(func(w http.ResponseWriter, r *http.Request) {
			apirefusal.Write(w, r, apirefusal.Form(7), apicode.SigninFailed, "m")
		})
		requireAnswer(t, got, 502, plainBody("SIGNIN_FAILED", "m"))
		if logged := records.Records(); len(logged) != 0 {
			t.Errorf("the writer logged %d records for a server code", len(logged))
		}
	})

	t.Run("a refusal with no request is answered as any other", func(t *testing.T) {
		recordLogs(t)
		recorder := httptest.NewRecorder()
		apirefusal.Write(recorder, nil, apirefusal.V2, apicode.ParentCycle, "m")
		requireAnswer(t, recorder, 409, plainBody("ISSUE_CYCLE", "m"))
	})

	t.Run("the body escapes and ends as api.WriteJSON's encoder writes it", func(t *testing.T) {
		message := "a <b> & \"c\" é\u2028\n"
		var want strings.Builder
		if err := json.NewEncoder(&want).Encode(apirefusal.ErrorBody{Code: "ACCEPT_FAILED", Error: message}); err != nil {
			t.Fatal(err)
		}
		got := serve(func(w http.ResponseWriter, r *http.Request) {
			apirefusal.Write(w, r, apirefusal.V2, apicode.AcceptFailed, message)
		})
		const literal = `{"code":"ACCEPT_FAILED","error":"a \u003cb\u003e \u0026 \"c\" é\u2028\n"}` + "\n"
		requireAnswer(t, got, 409, literal)
		if got.Body.String() != want.String() {
			t.Errorf("body = %q, want the encoder's %q", got.Body.String(), want.String())
		}
	})
}

func TestWriteAtTakesTheCallsStatus(t *testing.T) {
	// Not parallel: it swaps the default logger (recordLogs, logtest.SetDefault).
	name := apicode.AnswerNotKept.Name()
	for _, version := range []apirefusal.Form{apirefusal.V1, apirefusal.V2} {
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
				apirefusal.WriteAt(w, r, apirefusal.V2, row.code, row.callStatus, "m")
			})
			requireAnswer(t, got, http.StatusInternalServerError, plainBody("INTERNAL", "m"))
			requireMisuseLog(t, records.Records(), row.logged, apirefusal.V2, row.callStatus)
		})
	}
}

// edit is a refusal body with members of its own beside the two every refusal has.
type edit struct {
	Code    string   `json:"code"`
	Error   string   `json:"error"`
	Changed []string `json:"changed"`
}

func TestWriteBodyKeepsTheBuiltBody(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name    string
		version apirefusal.Form
		code    apicode.Code
		status  int
		wire    string
	}{
		{"v1 name", apirefusal.V1, apicode.ParentCycle, 409, "PARENT_INPUT"},
		{"v2 name", apirefusal.V2, apicode.ParentCycle, 409, "ISSUE_CYCLE"},
		{"a server code", apirefusal.V2, apicode.GitHubUpstream, 502, "GITHUB_UPSTREAM"},
		{"a relayed code", apirefusal.V1, apicode.Relayed("DECIDE_ON_BROKER_PAGE", http.StatusForbidden), 403, "DECIDE_ON_BROKER_PAGE"},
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
			apirefusal.WriteBody(w, r, apirefusal.V2, apicode.AcceptFailed, 0, func(name string) any {
				return map[string]any{"error": "m <&>", "code": name, "hint": []int{1}}
			})
		})
		requireAnswer(t, got, 409, `{"code":"ACCEPT_FAILED","error":"m \u003c\u0026\u003e","hint":[1]}`+"\n")
	})

	t.Run("a code member beside members that spell it another way is the code", func(t *testing.T) {
		t.Parallel()
		got := serve(func(w http.ResponseWriter, r *http.Request) {
			apirefusal.WriteBody(w, r, apirefusal.V2, apicode.AcceptFailed, 0, func(name string) any {
				return map[string]any{"error": "m", "code": name, "Code": "OTHER", "CODE": "OTHER"}
			})
		})
		requireAnswer(t, got, 409, `{"CODE":"OTHER","Code":"OTHER","code":"ACCEPT_FAILED","error":"m"}`+"\n")
	})

	t.Run("a refusal with no request keeps its body", func(t *testing.T) {
		t.Parallel()
		recorder := httptest.NewRecorder()
		apirefusal.WriteBody(recorder, nil, apirefusal.V2, apicode.AcceptFailed, 0, func(name string) any {
			return edit{Code: name, Error: "m"}
		})
		requireAnswer(t, recorder, 409, `{"code":"ACCEPT_FAILED","error":"m","changed":null}`+"\n")
	})
}

func TestWriteBodyTakesTheCallsStatus(t *testing.T) {
	// Not parallel: it swaps the default logger (recordLogs, logtest.SetDefault).
	body := func(name string) any { return edit{Code: name, Error: "m", Changed: []string{"x"}} }
	name := apicode.AnswerNotKept.Name()
	for _, status := range []int{http.StatusOK, http.StatusAccepted, http.StatusConflict} {
		t.Run(fmt.Sprintf("a call-status code at %d", status), func(t *testing.T) {
			records := recordLogs(t)
			got := serve(func(w http.ResponseWriter, r *http.Request) {
				apirefusal.WriteBody(w, r, apirefusal.V2, apicode.AnswerNotKept, status, body)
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
				apirefusal.WriteBody(w, r, apirefusal.V2, row.code, row.callStatus, body)
			})
			requireAnswer(t, got, http.StatusInternalServerError, `{"code":"INTERNAL","error":"m","changed":["x"]}`+"\n")
			requireMisuseLog(t, records.Records(), row.code.String(), apirefusal.V2, row.callStatus)
		})
	}
}

// recordingWriter is a response writer that keeps the refusal written to it as a status-change
// route's does, with the order of what the writer did.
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

func TestARecordedRefusalKeepsItsCodeAndCallStatus(t *testing.T) {
	// Not parallel: it swaps the default logger (recordLogs, logtest.SetDefault).
	for _, row := range []struct {
		kind       string
		version    apirefusal.Form
		code       apicode.Code
		callStatus int
		wantCode   apicode.Code
		wantStatus int
		wantName   string
	}{
		{"an ordinary code", apirefusal.V1, apicode.ParentCycle, 0, apicode.ParentCycle, 409, "PARENT_INPUT"},
		{"a call-status code", apirefusal.V2, apicode.AnswerNotKept, http.StatusAccepted, apicode.AnswerNotKept, 202, apicode.AnswerNotKept.Name()},
		{"a server code", apirefusal.V2, apicode.SigninFailed, 0, apicode.SigninFailed, 502, "SIGNIN_FAILED"},
		{"a relayed code", apirefusal.V1, apicode.Relayed("PROOF_INVALID", http.StatusForbidden), 0, apicode.Relayed("PROOF_INVALID", http.StatusForbidden), 403, "PROOF_INVALID"},
		{"a code the version does not answer", apirefusal.V1, apicode.NoRoute, 0, apicode.InternalError, 500, "INTERNAL"},
		{"a call status the code does not take", apirefusal.V2, apicode.AcceptFailed, http.StatusConflict, apicode.InternalError, 500, "INTERNAL"},
	} {
		t.Run(row.kind, func(t *testing.T) {
			recordLogs(t)
			first := &recordingWriter{ResponseRecorder: httptest.NewRecorder()}
			request := httptest.NewRequest(http.MethodGet, "/api/scratch", nil)
			apirefusal.WriteAt(first, request, row.version, row.code, row.callStatus, "m")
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

			// The layer that answers the recorded refusal again writes what was recorded, with the
			// members of its own, and the second answer keeps the first's status and code.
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
			apirefusal.Write(w, r, apirefusal.V1, apicode.ParentCycle, "m")
		})
		requireAnswer(t, got, 409, plainBody("PARENT_INPUT", "m"))
	})
}

func TestRenderHasNoTrailingNewline(t *testing.T) {
	// Not parallel: it swaps the default logger (recordLogs, logtest.SetDefault).
	t.Run("an answered code", func(t *testing.T) {
		records := recordLogs(t)
		status, body := apirefusal.Render(apirefusal.V2, apicode.ParentCycle, "a <b>")
		want, err := json.Marshal(apirefusal.ErrorBody{Code: "ISSUE_CYCLE", Error: "a <b>"})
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
		status, body := apirefusal.Render(apirefusal.V1, apicode.ParentCycle, "m")
		if status != http.StatusConflict || string(body) != `{"code":"PARENT_INPUT","error":"m"}` {
			t.Errorf("Render = %d %q, want 409 PARENT_INPUT", status, body)
		}
	})
	t.Run("a server code", func(t *testing.T) {
		recordLogs(t)
		status, body := apirefusal.Render(apirefusal.V2, apicode.TestHookTimeout, "m")
		if status != http.StatusGatewayTimeout || string(body) != `{"code":"TEST_HOOK_TIMEOUT","error":"m"}` {
			t.Errorf("Render = %d %q, want 504 TEST_HOOK_TIMEOUT", status, body)
		}
	})
	t.Run("a code the version does not answer", func(t *testing.T) {
		records := recordLogs(t)
		status, body := apirefusal.Render(apirefusal.V1, apicode.NoRoute, "m")
		if status != http.StatusInternalServerError || string(body) != `{"code":"INTERNAL","error":"m"}` {
			t.Errorf("Render = %d %q, want 500 INTERNAL", status, body)
		}
		requireMisuseLog(t, records.Records(), apicode.NoRoute.String(), apirefusal.V1, 0)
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
			status, body := apirefusal.Render(apirefusal.V2, apicode.Relayed("EDGE", test.status), "m")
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

func TestARichBodyNamingAnotherCodeIsNotSent(t *testing.T) {
	// Not parallel: it swaps the default logger (recordLogs, logtest.SetDefault).
	const canary = "canary-member-of-the-built-body"
	type spelled struct {
		Code  string
		Error string
	}
	code := apicode.AcceptFailed
	for _, row := range []struct {
		kind  string
		build func(name string) any
		// problem is the words of the log line that say why the body was not sent.
		problem string
	}{
		{"a struct naming another code", func(string) any { return edit{Code: "OTHER_CODE", Error: canary} }, "another"},
		{"a struct naming the code of another version", func(string) any { return edit{Code: apicode.ParentCycle.V1Name(), Error: canary} }, "another"},
		{"a map with no code", func(string) any { return map[string]any{"error": canary} }, "no code member"},
		{"a map naming another code", func(string) any { return map[string]any{"code": "OTHER_CODE", "error": canary} }, "another"},
		{"a struct whose field is encoded as Code", func(name string) any { return spelled{Code: name, Error: canary} }, "no code member"},
		{"a map with the member spelled CODE", func(name string) any { return map[string]any{"CODE": name, "error": canary} }, "no code member"},
		{"a code that is no string", func(string) any { return map[string]any{"code": 409, "error": canary} }, "another"},
		{"a code that is null", func(string) any { return map[string]any{"code": nil, "error": canary} }, "another"},
		{"a code with the name's letters in another case", func(name string) any { return map[string]any{"code": strings.ToLower(name), "error": canary} }, "another"},
		{"a body that is no object", func(string) any { return []string{canary} }, "no JSON object"},
		{"a nil body", func(string) any { return nil }, "no code member"},
		{"a body that does not encode", func(string) any { return map[string]any{"code": "ACCEPT_FAILED", "error": make(chan int)} }, "does not encode"},
	} {
		t.Run(row.kind, func(t *testing.T) {
			records := recordLogs(t)
			var violations []apirefusal.Violation
			policy := &apirefusal.RoutePolicy{
				Route:        "POST /api/v2/scratch",
				HandlerCodes: map[apicode.Code]bool{code: true, apicode.InternalError: true},
				Report:       func(v apirefusal.Violation) { violations = append(violations, v) },
			}
			request := httptest.NewRequest(http.MethodPost, "/api/v2/scratch", nil)
			request = request.WithContext(apirefusal.WithHandlerScope(apirefusal.WithRoutePolicy(request.Context(), policy)))
			recorder := &recordingWriter{ResponseRecorder: httptest.NewRecorder()}
			apirefusal.WriteBody(recorder, request, apirefusal.V2, code, 0, row.build)

			requireAnswer(t, recorder.ResponseRecorder, http.StatusInternalServerError, internalBody)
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
			if !strings.Contains(attrs["problem"].String(), row.problem) {
				t.Errorf("problem = %q, want it to say %q", attrs["problem"].String(), row.problem)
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
		})
	}

	t.Run("a body whose code is the name is written unchanged", func(t *testing.T) {
		records := recordLogs(t)
		var violations []apirefusal.Violation
		policy := &apirefusal.RoutePolicy{
			Route:        "POST /api/v2/scratch",
			HandlerCodes: map[apicode.Code]bool{code: true},
			Report:       func(v apirefusal.Violation) { violations = append(violations, v) },
		}
		request := httptest.NewRequest(http.MethodPost, "/api/v2/scratch", nil)
		request = request.WithContext(apirefusal.WithHandlerScope(apirefusal.WithRoutePolicy(request.Context(), policy)))
		got := serve(func(w http.ResponseWriter, _ *http.Request) {
			apirefusal.WriteBody(w, request, apirefusal.V2, code, 0, func(name string) any {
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
			HandlerCodes: map[apicode.Code]bool{code: true, apicode.InternalError: true},
			Report:       func(v apirefusal.Violation) { reported = append(reported, v) },
		}
		request := httptest.NewRequest(http.MethodPost, "/api/v2/scratch", nil)
		ctx := apirefusal.WithHandlerScope(apirefusal.WithRoutePolicy(request.Context(), policy))
		ctx = apirefusal.WithViolationReport(ctx, func(v apirefusal.Violation) { received = append(received, v) })
		got := serve(func(w http.ResponseWriter, _ *http.Request) {
			apirefusal.WriteBody(w, request.WithContext(ctx), apirefusal.V2, code, 0, func(string) any {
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
			apirefusal.WriteBody(w, r, apirefusal.V2, code, 0, func(string) any { return edit{Code: "OTHER_CODE", Error: canary} })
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
					apirefusal.WriteAt(w, r, apirefusal.V2Problem, code, status, message)
					return
				}
				apirefusal.Write(w, r, apirefusal.V2Problem, code, message)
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
				apirefusal.WriteBody(w, r, apirefusal.V2Problem, apicode.ParentCycle, 0, row.build)
			})
			requireProblem(t, got, http.StatusConflict, row.want)
		})
	}
}

// A body in the form V2Problem that holds a member of the problem's header, which the header would
// write a second time, or whose error member is missing or no string, which the header's detail
// repeats, is not sent: the writer answers 500 INTERNAL in its place and logs it as it logs a body
// that names another code. The same body is sent as built in the form V1.
func TestABodyHoldingAProblemMemberIsInternal(t *testing.T) {
	// Not parallel: it swaps the default logger (recordLogs, logtest.SetDefault).
	const canary = "canary-member-of-the-built-body"
	code := apicode.AcceptFailed
	for _, row := range []struct {
		kind  string
		build func(name string) any
		// problem is the words of the log line that say why the body was not sent.
		problem string
		v1      string
	}{
		{"a type", func(name string) any { return map[string]any{"code": name, "error": "m", "type": canary} }, "header",
			`{"code":"ACCEPT_FAILED","error":"m","type":"` + canary + `"}`},
		{"a title", func(name string) any { return map[string]any{"code": name, "error": "m", "title": canary} }, "header",
			`{"code":"ACCEPT_FAILED","error":"m","title":"` + canary + `"}`},
		{"a status", func(name string) any { return map[string]any{"code": name, "error": "m", "status": 409} }, "header",
			`{"code":"ACCEPT_FAILED","error":"m","status":409}`},
		{"a detail", func(name string) any { return map[string]any{"code": name, "error": "m", "detail": canary} }, "header",
			`{"code":"ACCEPT_FAILED","detail":"` + canary + `","error":"m"}`},
		{"no error", func(name string) any { return map[string]any{"code": name, "message": canary} }, "error member",
			`{"code":"ACCEPT_FAILED","message":"` + canary + `"}`},
		{"an error that is no string", func(name string) any { return map[string]any{"code": name, "error": []string{canary}} }, "error member",
			`{"code":"ACCEPT_FAILED","error":["` + canary + `"]}`},
	} {
		t.Run(row.kind, func(t *testing.T) {
			records := recordLogs(t)
			var violations []apirefusal.Violation
			policy := &apirefusal.RoutePolicy{
				Route:        "POST /api/v2/scratch",
				HandlerCodes: map[apicode.Code]bool{code: true, apicode.InternalError: true},
				Report:       func(v apirefusal.Violation) { violations = append(violations, v) },
			}
			request := httptest.NewRequest(http.MethodPost, "/api/v2/scratch", nil)
			request = request.WithContext(apirefusal.WithHandlerScope(apirefusal.WithRoutePolicy(request.Context(), policy)))
			recorder := &recordingWriter{ResponseRecorder: httptest.NewRecorder()}
			apirefusal.WriteBody(recorder, request, apirefusal.V2Problem, code, 0, row.build)

			requireProblem(t, recorder.ResponseRecorder, http.StatusInternalServerError,
				problemBody(t, "INTERNAL", "Internal Server Error", http.StatusInternalServerError, "internal server error"))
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
			if !strings.Contains(attrs["problem"].String(), row.problem) || attrs["form"].String() != apirefusal.V2Problem.String() {
				t.Errorf("problem = %q and form = %q, want it to say %q in the form %s", attrs["problem"], attrs["form"], row.problem, apirefusal.V2Problem)
			}
			if site := attrs["site"].String(); !strings.Contains(site, thisFile+":") {
				t.Errorf("site = %q, want a line of this test", site)
			}
			if strings.Contains(fmt.Sprint(logged[0]), canary) {
				t.Errorf("the log line %v holds a member of the built body", logged[0])
			}
			if len(violations) != 1 || violations[0].Code != code || violations[0].Scope != apirefusal.ScopeHandler {
				t.Errorf("the policy recorded %+v, want one violation of %s by the handler", violations, code)
			}

			got := serve(func(w http.ResponseWriter, r *http.Request) {
				apirefusal.WriteBody(w, r, apirefusal.V1, code, 0, row.build)
			})
			requireAnswer(t, got, http.StatusConflict, row.v1+"\n")
		})
	}
}

// ProblemOf is the one maker of a problem's bytes, for the live writer and for the replay of a
// refusal an earlier build kept: a body is a JSON object with an error string and none of the
// header's members, and nothing after it but white space.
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
	} {
		if got, err := apirefusal.ProblemOf("STATE_STALE", "Conflict", http.StatusConflict, []byte(row.body)); err == nil {
			t.Errorf("%s: ProblemOf(%q) = %q, want it refused", row.name, row.body, got)
		}
	}
}

func TestWriteChecksTheCodeAgainstItsRoutesPolicy(t *testing.T) {
	// Not parallel: it swaps the default logger (recordLogs, logtest.SetDefault).
	handlerCodes := map[apicode.Code]bool{apicode.AcceptFailed: true, apicode.ParentCycle: true, apicode.InternalError: true}
	layerCodes := map[apicode.Code]bool{apicode.OriginRefused: true, apicode.InternalError: true}
	for _, row := range []struct {
		kind       string
		inHandler  bool
		checkLayer bool
		code       apicode.Code
		// violation is whether the write is outside its scope's set.
		violation bool
	}{
		{"a handler write of a declared code", true, true, apicode.AcceptFailed, false},
		{"a handler write of a code only the layers declare", true, true, apicode.OriginRefused, true},
		{"a handler write of an undeclared code", true, true, apicode.IssueNotFound, true},
		{"a handler write of a code that shares the name of a declared one", true, true, apicode.DependencyCycle, true},
		{"a handler write of the other code of that name", true, true, apicode.ParentCycle, false},
		{"a handler write of a server code", true, true, apicode.SigninFailed, true},
		{"a layer write of a declared code", false, true, apicode.OriginRefused, false},
		{"a layer write of a code only the handler declares", false, true, apicode.AcceptFailed, true},
		{"a layer write of an undeclared code", false, true, apicode.IssueNotFound, true},
		{"a layer write on a route whose layers are not checked", false, false, apicode.IssueNotFound, false},
		{"a handler write on a route whose layers are not checked", true, false, apicode.IssueNotFound, true},
	} {
		t.Run(row.kind, func(t *testing.T) {
			records := recordLogs(t)
			var violations []apirefusal.Violation
			policy := &apirefusal.RoutePolicy{
				Route:        "GET /api/v2/scratch",
				HandlerCodes: handlerCodes,
				LayerCodes:   layerCodes,
				CheckLayer:   row.checkLayer,
				Report:       func(v apirefusal.Violation) { violations = append(violations, v) },
			}
			request := httptest.NewRequest(http.MethodGet, "/api/v2/scratch", nil)
			ctx := apirefusal.WithRoutePolicy(request.Context(), policy)
			if row.inHandler {
				ctx = apirefusal.WithHandlerScope(ctx)
			}
			got := serve(func(w http.ResponseWriter, _ *http.Request) {
				apirefusal.Write(w, request.WithContext(ctx), apirefusal.V2, row.code, "m")
			})
			// The answer is the code's own, declared or not.
			name, status, _, _ := apirefusal.RenderCode(apirefusal.V2, row.code, 0)
			requireAnswer(t, got, status, plainBody(name, "m"))
			if !row.violation {
				if len(violations) != 0 {
					t.Errorf("recorded %+v, want no violation", violations)
				}
				if logged := records.Records(); len(logged) != 0 {
					t.Errorf("the writer logged %d records for a declared code", len(logged))
				}
				return
			}
			wantScope := apirefusal.ScopeLayer
			if row.inHandler {
				wantScope = apirefusal.ScopeHandler
			}
			if len(violations) != 1 || violations[0].Route != "GET /api/v2/scratch" || violations[0].Scope != wantScope || violations[0].Code != row.code {
				t.Errorf("recorded %+v, want one violation of %s by the %s", violations, row.code, wantScope)
			}
			if logged := records.Records(); len(logged) != 0 {
				t.Errorf("the writer logged %d records for a violation its policy reports", len(logged))
			}
		})
	}

	t.Run("a policy with no reporter logs the violation and answers unchanged", func(t *testing.T) {
		records := recordLogs(t)
		policy := &apirefusal.RoutePolicy{Route: "GET /api/v2/scratch", HandlerCodes: handlerCodes}
		request := httptest.NewRequest(http.MethodGet, "/api/v2/scratch", nil)
		ctx := apirefusal.WithHandlerScope(apirefusal.WithRoutePolicy(request.Context(), policy))
		got := serve(func(w http.ResponseWriter, _ *http.Request) {
			apirefusal.Write(w, request.WithContext(ctx), apirefusal.V2, apicode.IssueNotFound, "m")
		})
		requireAnswer(t, got, http.StatusNotFound, plainBody(apicode.IssueNotFound.Name(), "m"))
		logged := records.Records()
		if len(logged) != 1 || logged[0].Level != slog.LevelError || logged[0].Message != notDeclared {
			t.Fatalf("the writer logged %d records, want the one ERROR %q", len(logged), notDeclared)
		}
		attrs := attrsOf(logged[0])
		if attrs["route"].String() != "GET /api/v2/scratch" || attrs["scope"].String() != "handler" || attrs["code"].String() != apicode.IssueNotFound.String() {
			t.Errorf("the line names route %q, scope %q and code %q", attrs["route"], attrs["scope"], attrs["code"])
		}
	})

	t.Run("a code the writer replaces with INTERNAL is checked as INTERNAL", func(t *testing.T) {
		recordLogs(t)
		var violations []apirefusal.Violation
		policy := &apirefusal.RoutePolicy{
			Route:        "GET /api/v2/scratch",
			HandlerCodes: map[apicode.Code]bool{apicode.AcceptFailed: true},
			Report:       func(v apirefusal.Violation) { violations = append(violations, v) },
		}
		request := httptest.NewRequest(http.MethodGet, "/api/v2/scratch", nil)
		ctx := apirefusal.WithHandlerScope(apirefusal.WithRoutePolicy(request.Context(), policy))
		got := serve(func(w http.ResponseWriter, _ *http.Request) {
			apirefusal.Write(w, request.WithContext(ctx), apirefusal.V2, apicode.InvalidFrame, "m")
		})
		requireAnswer(t, got, http.StatusInternalServerError, plainBody("INTERNAL", "m"))
		if len(violations) != 1 || violations[0].Code != apicode.InternalError {
			t.Errorf("recorded %+v, want the one violation of INTERNAL", violations)
		}
	})

	t.Run("each request's own receiver hears that request's violations beside the route's report", func(t *testing.T) {
		records := recordLogs(t)
		var reported []apirefusal.Violation
		policy := &apirefusal.RoutePolicy{
			Route:        "GET /api/v2/scratch",
			HandlerCodes: handlerCodes,
			Report:       func(v apirefusal.Violation) { reported = append(reported, v) },
		}
		heard := map[apicode.Code][]apirefusal.Violation{}
		for _, code := range []apicode.Code{apicode.IssueNotFound, apicode.AcceptFailed} {
			request := httptest.NewRequest(http.MethodGet, "/api/v2/scratch", nil)
			ctx := apirefusal.WithHandlerScope(apirefusal.WithRoutePolicy(request.Context(), policy))
			ctx = apirefusal.WithViolationReport(ctx, func(v apirefusal.Violation) { heard[code] = append(heard[code], v) })
			got := serve(func(w http.ResponseWriter, _ *http.Request) {
				apirefusal.Write(w, request.WithContext(ctx), apirefusal.V2, code, "m")
			})
			name, status, _, _ := apirefusal.RenderCode(apirefusal.V2, code, 0)
			requireAnswer(t, got, status, plainBody(name, "m"))
		}
		want := []apirefusal.Violation{{Route: "GET /api/v2/scratch", Scope: apirefusal.ScopeHandler, Code: apicode.IssueNotFound, Detail: "the code is not declared by its route"}}
		if !slices.Equal(heard[apicode.IssueNotFound], want) {
			t.Errorf("the receiver of the request that wrote %s heard %+v, want %+v", apicode.IssueNotFound, heard[apicode.IssueNotFound], want)
		}
		if got := heard[apicode.AcceptFailed]; len(got) != 0 {
			t.Errorf("the receiver of the request that wrote the declared %s heard %+v, want nothing", apicode.AcceptFailed, got)
		}
		if !slices.Equal(reported, want) {
			t.Errorf("the route's report heard %+v, want %+v", reported, want)
		}
		if logged := records.Records(); len(logged) != 0 {
			t.Errorf("the writer logged %d records for a violation its policy reports", len(logged))
		}
	})

	t.Run("a policy with no report still logs the violation its request's receiver hears", func(t *testing.T) {
		records := recordLogs(t)
		var received []apirefusal.Violation
		policy := &apirefusal.RoutePolicy{Route: "GET /api/v2/scratch", HandlerCodes: handlerCodes}
		request := httptest.NewRequest(http.MethodGet, "/api/v2/scratch", nil)
		ctx := apirefusal.WithHandlerScope(apirefusal.WithRoutePolicy(request.Context(), policy))
		ctx = apirefusal.WithViolationReport(ctx, func(v apirefusal.Violation) { received = append(received, v) })
		serve(func(w http.ResponseWriter, _ *http.Request) {
			apirefusal.Write(w, request.WithContext(ctx), apirefusal.V2, apicode.IssueNotFound, "m")
		})
		if len(received) != 1 || received[0].Code != apicode.IssueNotFound || received[0].Scope != apirefusal.ScopeHandler {
			t.Errorf("the request's receiver heard %+v, want the one violation of %s by the handler", received, apicode.IssueNotFound)
		}
		if logged := records.Records(); len(logged) != 1 || logged[0].Message != notDeclared {
			t.Errorf("the writer logged %d records, want the one %q", len(logged), notDeclared)
		}
	})

	t.Run("a nil policy holds a request to none", func(t *testing.T) {
		records := recordLogs(t)
		var received []apirefusal.Violation
		request := httptest.NewRequest(http.MethodGet, "/api/v2/scratch", nil)
		ctx := apirefusal.WithHandlerScope(apirefusal.WithRoutePolicy(request.Context(), nil))
		ctx = apirefusal.WithViolationReport(ctx, func(v apirefusal.Violation) { received = append(received, v) })
		got := serve(func(w http.ResponseWriter, _ *http.Request) {
			apirefusal.Write(w, request.WithContext(ctx), apirefusal.V2, apicode.IssueNotFound, "m")
		})
		requireAnswer(t, got, http.StatusNotFound, plainBody(apicode.IssueNotFound.Name(), "m"))
		if logged := records.Records(); len(logged) != 0 {
			t.Errorf("the writer logged %d records for a request with no policy", len(logged))
		}
		if len(received) != 0 {
			t.Errorf("the request's receiver heard %+v for a request with no policy", received)
		}
	})
}

func TestTheRouteContextHelpers(t *testing.T) {
	t.Parallel()
	t.Run("the handler scope is the context's own", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		if apirefusal.InHandlerScope(ctx) {
			t.Error("a bare context is in the handler's scope")
		}
		inHandler := apirefusal.WithHandlerScope(ctx)
		if !apirefusal.InHandlerScope(inHandler) {
			t.Error("the context WithHandlerScope made is not in the handler's scope")
		}
		if apirefusal.InHandlerScope(ctx) {
			t.Error("WithHandlerScope marked the context it was given")
		}
		type key struct{}
		if !apirefusal.InHandlerScope(context.WithValue(inHandler, key{}, 1)) {
			t.Error("a context derived from the handler's is not in its scope")
		}
	})
	t.Run("a scope prints as its name", func(t *testing.T) {
		t.Parallel()
		if got := fmt.Sprint(apirefusal.ScopeHandler, apirefusal.ScopeLayer); got != "handler layer" {
			t.Errorf("the scopes print as %q, want %q", got, "handler layer")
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

// writeError is a forwarder of this package's, which it registers (Forwards), so the writer skips
// it when it names the site of a refusal.
func writeError(w http.ResponseWriter, r *http.Request, code apicode.Code) {
	apirefusal.Write(w, r, apirefusal.V1, code, "m")
}

// NotFound shares its short name with net/http's NotFound, which this package registers as a
// forwarder too, and is no forwarder itself, so the site of its refusal is its own line, which it
// answers.
func NotFound(w http.ResponseWriter, r *http.Request, code apicode.Code) (line int) {
	_, _, line, _ = runtime.Caller(0)
	apirefusal.Write(w, r, apirefusal.V1, code, "m")
	return line + 1
}

func init() { apirefusal.Forwards(writeError, http.NotFound) }

// A refusal's site is the caller of a forwarder its package registered, and the line of a function
// that only shares a registered forwarder's short name, in another package.
func TestARefusalsSiteIsTheCallerOutsideTheWriters(t *testing.T) {
	// Not parallel: it swaps the default logger (recordLogs, logtest.SetDefault).
	records := recordLogs(t)
	_, file, line, _ := runtime.Caller(0)
	writeError(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil), apicode.NoRoute)
	lookalike := NotFound(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil), apicode.NoRoute)
	logged := records.Records()
	if len(logged) != 2 {
		t.Fatalf("the writer logged %d records, want two", len(logged))
	}
	for i, want := range []struct {
		line    int
		meaning string
	}{
		{line + 1, "the call of the registered forwarder"},
		{lookalike, "the write inside the function that only shares a forwarder's short name"},
	} {
		if site, wantSite := attrsOf(logged[i])["site"].String(), fmt.Sprintf("%s:%d", file, want.line); site != wantSite {
			t.Errorf("site of record %d = %q, want %s, %q", i, site, want.meaning, wantSite)
		}
	}
	if site := apirefusal.CallerSite(); !strings.Contains(site, thisFile+":") {
		t.Errorf("CallerSite = %q, want a line of this test", site)
	}
}

// loop is an error that wraps another, which a test can make wrap itself.
type loop struct{ next error }

func (e *loop) Error() string { return "loop" }
func (e *loop) Unwrap() error { return e.next }

// sliceError is an error whose value cannot be compared or used as a map key.
type sliceError struct{ parts []string }

func (e sliceError) Error() string { return strings.Join(e.parts, ",") }
func (e sliceError) Unwrap() error { return io.ErrUnexpectedEOF }

// ownFields is an error type of the test's own that gives fields of its own
// (apirefusal.RefusalLogFielder) beside text it was given, as a type of a package that calls
// another system does.
type ownFields struct {
	text  string
	pairs []any
	next  error
}

func (e *ownFields) Error() string           { return e.text }
func (e *ownFields) Unwrap() error           { return e.next }
func (e *ownFields) RefusalLogFields() []any { return e.pairs }

// fieldsOf is the pairs LogFields gives, by key.
func fieldsOf(t *testing.T, fields []any) map[string]any {
	t.Helper()
	if len(fields)%2 != 0 {
		t.Fatalf("LogFields gave %d values, which are not pairs", len(fields))
	}
	byKey := make(map[string]any)
	for i := 0; i < len(fields); i += 2 {
		key, ok := fields[i].(string)
		if !ok {
			t.Fatalf("LogFields' value %d is %T, not a key", i, fields[i])
		}
		if _, repeated := byKey[key]; repeated {
			t.Errorf("LogFields gave %s twice", key)
		}
		byKey[key] = fields[i+1]
	}
	return byKey
}

func TestARefusalsLogFieldsHoldNoErrorText(t *testing.T) {
	t.Parallel()
	const canary = "sk-canary-7f3a9c-an-upstream-secret"
	pgError := &pgconn.PgError{
		Severity: "ERROR", Code: "23505", Message: canary, Detail: canary, Hint: canary, Where: canary,
		SchemaName: canary, ColumnName: canary, DataTypeName: canary, InternalQuery: canary,
		ConstraintName: "issues_key_key", TableName: "issues",
	}
	statusError := &githubapp.StatusError{Status: http.StatusBadGateway, Body: canary}
	rateLimit := &githubapp.RateLimitError{Status: http.StatusTooManyRequests, Wait: 90 * time.Second, Body: canary, Scope: "search", Held: true}
	brokerError := &cipher.Error{Status: http.StatusForbidden, Code: "PROOF_INVALID", Body: json.RawMessage(`{"error":"` + canary + `"}`), RetryAfter: "30"}
	selfWrapping := &loop{}
	selfWrapping.next = selfWrapping
	first, second := &loop{}, &loop{}
	first.next, second.next = second, first
	deep := errors.New(canary)
	for range 100 {
		deep = fmt.Errorf("wrap %s: %w", canary, deep)
	}
	deepCanceled := error(context.Canceled)
	for range 100 {
		deepCanceled = fmt.Errorf("wrap: %w", deepCanceled)
	}

	for _, row := range []struct {
		kind  string
		err   error
		check func(t *testing.T, fields map[string]any)
	}{
		{"a Postgres error", fmt.Errorf("insert: %w", pgError), func(t *testing.T, fields map[string]any) {
			if want := []string{"*fmt.wrapError", "*pgconn.PgError"}; !slices.Equal(fields["error_types"].([]string), want) {
				t.Errorf("error_types = %v, want %v", fields["error_types"], want)
			}
			if fields["pg_code"] != "23505" || fields["pg_constraint"] != "issues_key_key" || fields["pg_table"] != "issues" {
				t.Errorf("fields = %v, want the SQLSTATE, the constraint and the table", fields)
			}
		}},
		{"a Postgres error that names no constraint or table", &pgconn.PgError{Code: "57014", Message: canary}, func(t *testing.T, fields map[string]any) {
			if fields["pg_code"] != "57014" {
				t.Errorf("fields = %v, want the SQLSTATE", fields)
			}
			if _, ok := fields["pg_constraint"]; ok {
				t.Errorf("fields = %v, want no constraint", fields)
			}
			if _, ok := fields["pg_table"]; ok {
				t.Errorf("fields = %v, want no table", fields)
			}
		}},
		{"a GitHub status error", fmt.Errorf("mint: %w", statusError), func(t *testing.T, fields map[string]any) {
			if want := []string{"*fmt.wrapError", "*githubapp.StatusError"}; !slices.Equal(fields["error_types"].([]string), want) {
				t.Errorf("error_types = %v, want %v", fields["error_types"], want)
			}
			if fields["upstream_status"] != http.StatusBadGateway {
				t.Errorf("fields = %v, want upstream_status 502", fields)
			}
		}},
		{"a GitHub rate limit", rateLimit, func(t *testing.T, fields map[string]any) {
			if fields["upstream_status"] != http.StatusTooManyRequests || fields["rate_limit_wait_ms"] != int64(90000) || fields["rate_limit_scope"] != "search" || fields["rate_limit_held"] != true {
				t.Errorf("fields = %v, want the status, the wait in milliseconds, the scope and held", fields)
			}
		}},
		{"a broker error", fmt.Errorf("relay: %w", brokerError), func(t *testing.T, fields map[string]any) {
			if fields["upstream_status"] != http.StatusForbidden || fields["upstream_code"] != "PROOF_INVALID" {
				t.Errorf("fields = %v, want the status and the code", fields)
			}
		}},
		{"an error of its own type that gives its fields, outside one that gives the same key", &ownFields{
			text: canary, pairs: []any{"upstream_status", http.StatusTeapot, "own_reason", "quota"}, next: fmt.Errorf("mint: %w", statusError),
		}, func(t *testing.T, fields map[string]any) {
			if fields["upstream_status"] != http.StatusTeapot || fields["own_reason"] != "quota" {
				t.Errorf("fields = %v, want the outer error's own fields, its status over the GitHub error's", fields)
			}
		}},
		{"a join of errors", errors.Join(fmt.Errorf("a: %w", brokerError), fmt.Errorf("b: %w", context.DeadlineExceeded)), func(t *testing.T, fields map[string]any) {
			types := fields["error_types"].([]string)
			for _, want := range []string{"*cipher.Error", "context.deadlineExceededError"} {
				if !slices.Contains(types, want) {
					t.Errorf("error_types = %v, want %s among them", types, want)
				}
			}
			if types[0] != "*errors.joinError" {
				t.Errorf("error_types = %v, want the join first", types)
			}
			if fields["upstream_code"] != "PROOF_INVALID" {
				t.Errorf("fields = %v, want the broker's code beside the deadline", fields)
			}
			if !slices.Equal(fields["sentinels"].([]string), []string{"context.DeadlineExceeded"}) {
				t.Errorf("sentinels = %v, want the deadline", fields["sentinels"])
			}
		}},
		{"a cancelled context", fmt.Errorf("read: %w", context.Canceled), func(t *testing.T, fields map[string]any) {
			if !slices.Equal(fields["sentinels"].([]string), []string{"context.Canceled"}) {
				t.Errorf("sentinels = %v, want the cancel", fields["sentinels"])
			}
		}},
		{"a cancel and a deadline", errors.Join(context.Canceled, context.DeadlineExceeded), func(t *testing.T, fields map[string]any) {
			if !slices.Equal(fields["sentinels"].([]string), []string{"context.Canceled", "context.DeadlineExceeded"}) {
				t.Errorf("sentinels = %v, want both", fields["sentinels"])
			}
		}},
		{"an error of a kind it does not know", errors.New(canary), func(t *testing.T, fields map[string]any) {
			if want := []string{"*errors.errorString"}; !slices.Equal(fields["error_types"].([]string), want) {
				t.Errorf("error_types = %v, want %v", fields["error_types"], want)
			}
			if _, ok := fields["sentinels"]; ok {
				t.Errorf("fields = %v, want no sentinels", fields)
			}
			if len(fields) != 2 {
				t.Errorf("fields = %v, want the types and the site alone", fields)
			}
		}},
		{"an error that wraps itself", selfWrapping, func(t *testing.T, fields map[string]any) {
			if want := []string{"*apirefusal_test.loop"}; !slices.Equal(fields["error_types"].([]string), want) {
				t.Errorf("error_types = %v, want %v", fields["error_types"], want)
			}
		}},
		{"two errors that wrap each other", first, func(t *testing.T, fields map[string]any) {
			if want := []string{"*apirefusal_test.loop", "*apirefusal_test.loop"}; !slices.Equal(fields["error_types"].([]string), want) {
				t.Errorf("error_types = %v, want %v", fields["error_types"], want)
			}
		}},
		{"an error that cannot be compared", sliceError{parts: []string{canary}}, func(t *testing.T, fields map[string]any) {
			if want := []string{"apirefusal_test.sliceError", "*errors.errorString"}; !slices.Equal(fields["error_types"].([]string), want) {
				t.Errorf("error_types = %v, want %v", fields["error_types"], want)
			}
		}},
		{"a chain a hundred errors deep", deep, func(t *testing.T, fields map[string]any) {
			if n := len(fields["error_types"].([]string)); n == 0 || n >= 100 {
				t.Errorf("error_types holds %d types, want a bounded chain", n)
			}
		}},
		{"a cancel a hundred errors deep", deepCanceled, func(t *testing.T, fields map[string]any) {
			if !slices.Equal(fields["sentinels"].([]string), []string{"context.Canceled"}) {
				t.Errorf("sentinels = %v, want the cancel at the end of the chain", fields["sentinels"])
			}
		}},
		{"a pointer to no error", (*pgconn.PgError)(nil), func(t *testing.T, fields map[string]any) {
			if _, ok := fields["pg_code"]; ok {
				t.Errorf("fields = %v, want no SQLSTATE", fields)
			}
		}},
	} {
		t.Run(row.kind, func(t *testing.T) {
			t.Parallel()
			fields := apirefusal.LogFields(row.err)
			byKey := fieldsOf(t, fields)
			if site, _ := byKey["site"].(string); !strings.Contains(site, thisFile+":") {
				t.Errorf("site = %v, want the line of this test", byKey["site"])
			}
			row.check(t, byKey)
			for _, shown := range []string{fmt.Sprint(fields...), fmt.Sprintf("%v", fields), fmt.Sprintf("%+v", fields), fmt.Sprintf("%#v", fields)} {
				if strings.Contains(shown, canary) {
					t.Errorf("the fields %q hold error text", shown)
				}
			}
		})
	}

	t.Run("no error has no types", func(t *testing.T) {
		t.Parallel()
		byKey := fieldsOf(t, apirefusal.LogFields(nil))
		if _, ok := byKey["error_types"]; ok || len(byKey) != 1 {
			t.Errorf("fields = %v, want the site alone", byKey)
		}
	})
}
