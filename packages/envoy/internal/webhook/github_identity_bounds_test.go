package webhook

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bodybudget"
)

func TestGitHubDeliveryLogBodyFieldsAreBounded(t *testing.T) {
	long := strings.Repeat("x", 255) + "é" + strings.Repeat("y", 20)
	want := strings.Repeat("x", 255) + "\xc3"
	for _, event := range []string{"check_run", "pull_request_review"} {
		t.Run(event, func(t *testing.T) {
			logged := captureLog(t)
			recorder := &mockRecorder{}
			handler := GitHubHandler("s", "@legion", "", &mockPublisher{}, recorder, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
			var body map[string]any
			if event == "check_run" {
				body = githubFixture(t, "check-run-first")
				setIdentityTestField(body, []string{"check_run", "head_sha"}, long)
				setIdentityTestField(body, []string{"check_run", "status"}, long)
				setIdentityTestField(body, []string{"check_run", "conclusion"}, long)
			} else {
				body = githubFixture(t, "pull-request-review-submitted")
				setIdentityTestField(body, []string{"review", "id"}, long)
				setIdentityTestField(body, []string{"review", "state"}, long)
				setIdentityTestField(body, []string{"review", "commit_id"}, long)
				setIdentityTestField(body, []string{"pull_request", "number"}, long)
			}
			body["action"] = long
			setIdentityTestField(body, []string{"repository", "full_name"}, long)
			raw, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			postDelivery(t, handler, event, "delivery", raw, appDelivery("101"))
			check := func(prefix string, fields ...string) {
				t.Helper()
				lines := linesStarting(logged.String(), prefix)
				if len(lines) != 1 {
					t.Fatalf("%s: got %d lines", prefix, len(lines))
				}
				for _, key := range fields {
					found := false
					for _, field := range logFields(lines[0]) {
						if value, ok := strings.CutPrefix(field, key+"="); ok {
							got, err := strconv.Unquote(value)
							if err != nil || got != want {
								t.Errorf("%s: %s = %q, want %q (unquote: %v)", prefix, key, got, want, err)
							}
							found = true
						}
					}
					if !found {
						t.Errorf("%s: missing %s in %s", prefix, key, lines[0])
					}
				}
			}
			check("github delivery identity ", "action", "repository", "change_key", "head_sha")
			if event == "check_run" {
				check("github recorded ", "repository", "head_sha", "status", "conclusion")
				if len(recorder.calls) != 1 || recorder.calls[0].SHA != long {
					t.Fatal("recording did not retain the full SHA")
				}
			} else {
				check("github delivery identity ", "object_id", "parent")
			}
		})
	}
}

func TestGitHubLogBodyFieldLengthBoundary(t *testing.T) {
	for _, tc := range []struct {
		name, input, want string
	}{
		{"empty", "", ""},
		{"short", "hello", "hello"},
		{"255 bytes", strings.Repeat("a", 255), strings.Repeat("a", 255)},
		{"256 bytes", strings.Repeat("a", 256), strings.Repeat("a", 256)},
		{"257 bytes", strings.Repeat("a", 256) + "b", strings.Repeat("a", 256)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := githubLogBodyField(tc.input); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}
