package webhook

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/credentialform"
	"github.com/sjawhar/envoy/internal/credentialform/credentialformtest"
)

func TestGitHubDeliveryLogBodyFieldsAreBounded(t *testing.T) {
	long := strings.Repeat("x", 255) + "é" + strings.Repeat("y", 20)
	want := strings.Repeat("x", 255)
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

func TestATextOfGitHubCutForTheLogHoldsNoPartOfACredential(t *testing.T) {
	t.Parallel()
	for _, planted := range credentialformtest.Planteds(t) {
		opening := planted.Text[:4]
		for before := range 300 {
			text := strings.Repeat("x", before) + " " + planted.Text + " " + strings.Repeat("y", 300)
			if kept := githubLogBodyField(text); strings.Contains(kept, opening) || strings.Contains(kept, "Secret") {
				t.Fatalf("%s behind %d bytes is logged as %q", planted.Name, before, kept)
			}
		}
	}
}

func TestALineBeforeTheSignatureIsReadHoldsABoundedMaskedTextOfItsSender(t *testing.T) {
	logged := captureLog(t)
	const reads = 16 << 10
	token := "sk-ant-" + strings.Repeat("a", reads-100)
	planted := credentialformtest.Planteds(t)[0].Text
	request := httptest.NewRequest(http.MethodPost, "/webhook/github", iotest.ErrReader(iotest.ErrTimeout))
	request.Header.Set("X-GitHub-Delivery", strings.Repeat("d", 250)+" "+planted)
	request.Header.Set("X-GitHub-Event", token+" "+strings.Repeat("b", 1<<20))
	GitHubHandler("s", "@legion", "", &mockPublisher{}, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil)).
		ServeHTTP(httptest.NewRecorder(), request)
	want := "github body read failed delivery=" + strings.Repeat("d", 250) + " " + credentialform.Mark[:5] +
		" event=" + credentialform.Mark + " " + strings.Repeat("b", reads-len(token)-1) + " content_length="
	if line := logged.String(); !strings.Contains(line, want) {
		t.Errorf("the line of a body that did not arrive holds %d bytes, %.700q; want %q in it", len(line), line, want)
	}
}

func setIdentityTestField(body map[string]any, path []string, value any) {
	for _, key := range path[:len(path)-1] {
		body = body[key].(map[string]any)
	}
	body[path[len(path)-1]] = value
}
