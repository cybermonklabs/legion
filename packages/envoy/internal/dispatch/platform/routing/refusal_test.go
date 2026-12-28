package routing

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/logtest"
)

func TestAModulesRefusalCarriesItsCodeAndMessage(t *testing.T) {
	err := fmt.Errorf("read the window: %w", Errorf(apicode.InvalidQuery, "window must be %s, got %q", "whole hours", "1.5"))
	var refusal *CodeError
	if !errors.As(err, &refusal) {
		t.Fatalf("%v holds no *CodeError, so the server's mapping cannot read its code", err)
	}
	if refusal.Code != apicode.InvalidQuery || refusal.Error() != `window must be whole hours, got "1.5"` {
		t.Errorf("the refusal is %s %q, want INVALID_QUERY and the formatted message", refusal.Code, refusal.Error())
	}
	if refusal.StatusOverride != 0 || refusal.RetryAfter != 0 || refusal.Scope != "" {
		t.Errorf("the refusal carries %+v, want no status, retry or scope of its own", refusal)
	}
}

func TestACodeRendersAsItsVersionAnswersIt(t *testing.T) {
	for _, test := range []struct {
		name       string
		version    int
		code       apicode.Code
		callStatus int
		want       string
		status     int
		logged     bool
	}{
		{"a renamed code at /api/v1", 1, apicode.CapExceededTooLarge, 0, "CAP_EXCEEDED", http.StatusRequestEntityTooLarge, false},
		{"a renamed code at /api/v2", 2, apicode.CapExceededTooLarge, 0, "REQUEST_TOO_LARGE", http.StatusRequestEntityTooLarge, false},
		{"a code of /api/v2 alone at /api/v1", 1, apicode.NoRoute, 0, "INTERNAL", http.StatusInternalServerError, true},
		{"a code of /api/v1 alone at /api/v2", 2, apicode.APIV1Ended, 0, "INTERNAL", http.StatusInternalServerError, true},
		{"no code", 2, apicode.Code{}, 0, "INTERNAL", http.StatusInternalServerError, true},
		{"a code whose status is the call's", 2, apicode.AnswerNotKept, http.StatusTeapot, "ANSWER_NOT_KEPT", http.StatusTeapot, false},
		{"that code given no status", 2, apicode.AnswerNotKept, 0, "INTERNAL", http.StatusInternalServerError, true},
		{"another code given a status", 1, apicode.IssueNotFound, http.StatusTeapot, "INTERNAL", http.StatusInternalServerError, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			logged := &logtest.Buffer{}
			logtest.SetDefault(t, slog.NewJSONHandler(logged, nil))
			_, file, line, _ := runtime.Caller(0)
			name, status := RenderCode(test.version, test.code, test.callStatus)
			if name != test.want || status != test.status {
				t.Errorf("RenderCode = %s %d, want %s %d", name, status, test.want, test.status)
			}
			if !test.logged {
				if logged.Len() != 0 {
					t.Errorf("it logged %s, want nothing for a code the version answers", logged)
				}
				return
			}
			var entry struct {
				Level string `json:"level"`
				Site  string `json:"site"`
			}
			if err := json.Unmarshal([]byte(strings.TrimSpace(logged.String())), &entry); err != nil {
				t.Fatalf("it logged %q, want one line: %v", logged, err)
			}
			if want := fmt.Sprintf("%s:%d", filepath.Base(file), line+1); entry.Level != "ERROR" || filepath.Base(entry.Site) != want {
				t.Errorf("the line is %s at %s, want ERROR at the caller, %s", entry.Level, entry.Site, want)
			}
		})
	}
}
