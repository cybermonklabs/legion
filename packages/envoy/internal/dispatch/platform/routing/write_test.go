//go:build testhooks

package routing

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/platform/refusalform"
	"github.com/sjawhar/envoy/internal/logtest"
)

func TestATypedHandlersErrorWithNoMappingIsAPlain500(t *testing.T) {
	for name, ctx := range map[string]context.Context{
		"no request value":                    t.Context(),
		"a request value that has no mapping": WithRequest(t.Context(), &Request{Version: 2}),
	} {
		t.Run(name, func(t *testing.T) {
			logged := &logtest.Buffer{}
			logtest.SetDefault(t, slog.NewJSONHandler(logged, nil))
			problem := ProblemFor(ctx, "getApiV2Things", &http.MaxBytesError{Limit: 7})
			if body := (refusalform.ErrorBody{Code: "INTERNAL", Error: "internal server error"}); problem.GetStatus() != http.StatusInternalServerError ||
				problem.Code() != body.Code || problem.Body() != body {
				t.Errorf("ProblemFor answered %d %v, want the server's plain 500", problem.GetStatus(), problem.Body())
			}
			lines := logtest.JSONLines(t, logged.String())
			if len(lines) != 1 || lines[0]["level"] != "ERROR" || lines[0]["site"] != "getApiV2Things" || lines[0]["error_type"] != "*http.MaxBytesError" {
				t.Errorf("ProblemFor logged %v, want one ERROR line that names the operation and the error's type", lines)
			}
			if strings.Contains(logged.String(), "too large") {
				t.Errorf("ProblemFor logged the error's text: %s", logged)
			}
		})
	}
}

func TestAnErrorOutsideARequestIsItsOwnStatusAndMessage(t *testing.T) {
	refusal := ErrorOf(nil, http.StatusBadRequest, "the operation states no answer")
	if refusal.GetStatus() != http.StatusBadRequest || refusal.Error() != "the operation states no answer" {
		t.Errorf("an error with no request is %d %q, want the status and the message given", refusal.GetStatus(), refusal.Error())
	}
}
