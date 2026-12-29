//go:build testhooks

package routes_test

import (
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

type writtenRefusal struct {
	status int
	code   string
	body   string
}

func writeUnder(t *testing.T, version core.ApiVersionForTest, write http.HandlerFunc) writtenRefusal {
	t.Helper()
	handler := write
	if version != 0 {
		handler = api.WithAPIVersionForTest(version, write)
	}
	response := httptest.NewRecorder()
	handler(response, httptest.NewRequest(http.MethodPost, "/api/scratch", nil))
	var body routing.ErrorBody
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode %s: %v", response.Body.String(), err)
	}
	return writtenRefusal{status: response.Code, code: body.Code, body: response.Body.String()}
}

func TestWriteErrorAnswersTheRequestsVersion(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		what    string
		write   http.HandlerFunc
		v1, v2  writtenRefusal
		v1Exact string
	}{
		{
			what: "a body past its bound, CAP_EXCEEDED under /api/v1",
			write: func(w http.ResponseWriter, r *http.Request) {
				core.WriteErrorForTest(w, r, apicode.CapExceededTooLarge, "too big")
			},
			v1:      writtenRefusal{status: http.StatusRequestEntityTooLarge, code: "CAP_EXCEEDED"},
			v2:      writtenRefusal{status: http.StatusRequestEntityTooLarge, code: "REQUEST_TOO_LARGE"},
			v1Exact: `{"code":"CAP_EXCEEDED","error":"too big"}` + "\n",
		},
		{
			what: "a parent loop, returned as an error",
			write: func(w http.ResponseWriter, r *http.Request) {
				api.ServerWriteHandlerErrorForTest((&api.ServerForTest{Server: &core.Server{}}), w, r, core.ErrorfForTest(apicode.ParentCycle, "loop"))
			},
			v1: writtenRefusal{status: http.StatusConflict, code: "PARENT_INPUT"},
			v2: writtenRefusal{status: http.StatusConflict, code: "ISSUE_CYCLE"},
		},
		{
			what: "a code both versions answer alike",
			write: func(w http.ResponseWriter, r *http.Request) {
				core.WriteErrorForTest(w, r, apicode.IssueNotFound, "no issue")
			},
			v1: writtenRefusal{status: http.StatusNotFound, code: "ISSUE_NOT_FOUND"},
			v2: writtenRefusal{status: http.StatusNotFound, code: "ISSUE_NOT_FOUND"},
		},
		{
			what: "a v2-only code",
			write: func(w http.ResponseWriter, r *http.Request) {
				core.WriteErrorForTest(w, r, apicode.NoRoute, "no such route")
			},
			v1: writtenRefusal{status: http.StatusInternalServerError, code: "INTERNAL"},
			v2: writtenRefusal{status: http.StatusNotFound, code: "NO_ROUTE"},
		},
		{
			what: "a v1-only code",
			write: func(w http.ResponseWriter, r *http.Request) {
				core.WriteErrorForTest(w, r, apicode.APIV1Ended, "ended")
			},
			v1: writtenRefusal{status: http.StatusGone, code: "API_V1_ENDED"},
			v2: writtenRefusal{status: http.StatusInternalServerError, code: "INTERNAL"},
		},
		{
			what:  "the zero Code",
			write: func(w http.ResponseWriter, r *http.Request) { core.WriteErrorForTest(w, r, apicode.Code{}, "none") },
			v1:    writtenRefusal{status: http.StatusInternalServerError, code: "INTERNAL"},
			v2:    writtenRefusal{status: http.StatusInternalServerError, code: "INTERNAL"},
		},
		{
			what: "the code whose status is the call's",
			write: func(w http.ResponseWriter, r *http.Request) {
				core.WriteErrorAtForTest(w, r, apicode.AnswerNotKept, http.StatusTeapot, "not kept")
			},
			v1: writtenRefusal{status: http.StatusTeapot, code: "ANSWER_NOT_KEPT"},
			v2: writtenRefusal{status: http.StatusTeapot, code: "ANSWER_NOT_KEPT"},
		},
		{
			what: "that code given no status",
			write: func(w http.ResponseWriter, r *http.Request) {
				core.WriteErrorForTest(w, r, apicode.AnswerNotKept, "not kept")
			},
			v1: writtenRefusal{status: http.StatusInternalServerError, code: "INTERNAL"},
			v2: writtenRefusal{status: http.StatusInternalServerError, code: "INTERNAL"},
		},
		{
			what: "another code given a status",
			write: func(w http.ResponseWriter, r *http.Request) {
				core.WriteErrorAtForTest(w, r, apicode.IssueNotFound, http.StatusTeapot, "no issue")
			},
			v1: writtenRefusal{status: http.StatusInternalServerError, code: "INTERNAL"},
			v2: writtenRefusal{status: http.StatusInternalServerError, code: "INTERNAL"},
		},
	} {
		t.Run(test.what, func(t *testing.T) {
			for _, version := range []core.ApiVersionForTest{0, core.ApiV1ForTest, core.ApiV2ForTest} {
				want := test.v1
				if version == core.ApiV2ForTest {
					want = test.v2
				}
				got := writeUnder(t, version, test.write)
				if got.status != want.status || got.code != want.code {
					t.Errorf("version %d: answered %d %s (%s), want %d %s", version, got.status, got.code, got.body, want.status, want.code)
				}
				if test.v1Exact != "" && version != core.ApiV2ForTest && got.body != test.v1Exact {
					t.Errorf("version %d: body %q, want the bytes /api/v1 always wrote, %q", version, got.body, test.v1Exact)
				}
			}
		})
	}
}
