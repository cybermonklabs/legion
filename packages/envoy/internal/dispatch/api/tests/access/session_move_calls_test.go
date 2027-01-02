//go:build testhooks

package access_test

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

type moveCall func(fields map[string]string) (method, path string, body map[string]string)

func (call moveCall) by(t *testing.T, handler http.Handler, token string, fields map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	method, path, body := call(fields)
	return apitest.AgentRequest(t, handler, method, path, body, token)
}

type moveCalls struct {
	reserve, consume, assign moveCall
	noProof, noSandbox       string
	unfit, unfitWords        string
	onRequests               []string
}

func posted(path string) moveCall {
	return func(fields map[string]string) (string, string, map[string]string) {
		return http.MethodPost, "/api/v2/session-moves" + path, fields
	}
}

func atTheSession(method, state string) moveCall {
	return func(fields map[string]string) (string, string, map[string]string) {
		body := maps.Clone(fields)
		delete(body, "session_id")
		if state != "" {
			body["state"] = state
		}
		return method, "/api/internal/session-moves/" + url.PathEscape(fields["session_id"]), body
	}
}

var (
	postedMoves = moveCalls{
		reserve: func(fields map[string]string) (string, string, map[string]string) {
			body := maps.Clone(fields)
			delete(body, "session_id")
			return posted("")(body)
		},
		consume: posted("/consume"), assign: posted("/assign"), noProof: "NOT_AUTHOR", noSandbox: "INVALID_ASK",
		onRequests: []string{"POST /api/v2/session-moves", "POST /api/v2/session-moves/consume", "POST /api/v2/session-moves/assign"},
		unfit:      "INVALID_JSON", unfitWords: "invalid session move reservation body",
	}
	internalMoves = moveCalls{
		reserve: atTheSession(http.MethodPut, ""), consume: atTheSession(http.MethodPatch, "consumed"), assign: atTheSession(http.MethodPatch, "assigned"),
		noProof: "INVALID_INPUT", noSandbox: "INVALID_INPUT", unfit: "INVALID_INPUT",
		unfitWords: "body: it does not fit what this operation takes, and it can hold a secret, so this refusal quotes nothing of it",
	}
)

func atEachMoveAddress(t *testing.T, test func(t *testing.T, calls moveCalls)) {
	t.Helper()
	for name, calls := range map[string]moveCalls{"api v2": postedMoves, "api internal": internalMoves} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			test(t, calls)
		})
	}
}
