package webhook

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestAWorkflowRunRecordsItsSuitesEvent(t *testing.T) {
	for _, filename := range []string{"workflow_run-requested.json", "workflow_run-completed.json"} {
		t.Run(filename, func(t *testing.T) {
			logged := captureLog(t)
			body, err := os.ReadFile(filepath.Join("testdata", "ci", filename))
			if err != nil {
				t.Fatal(err)
			}
			for _, refused := range []bool{false, true} {
				logged.Reset()
				rec := &mockRecorder{}
				if refused {
					rec.suiteErr = errors.New("evidence storage refused the write")
				}
				pub := &mockPublisher{}
				handler := GitHubHandler("s", "@legion", "", "", pub, rec, NewBodyBudget(DefaultBodyBudget, nil))
				req := httptest.NewRequest(http.MethodPost, "/webhook/github", bytes.NewReader(body))
				req.Header.Set("X-GitHub-Delivery", "workflow-suite-event")
				req.Header.Set("X-GitHub-Event", "workflow_run")
				req.Header.Set("X-Hub-Signature-256", githubSign("s", body))
				rr := httptest.NewRecorder()
				handler.ServeHTTP(rr, req)
				want := http.StatusOK
				if refused {
					want = http.StatusServiceUnavailable
				}
				if rr.Code != want {
					t.Fatalf("status=%d, want %d: %s", rr.Code, want, rr.Body.String())
				}
				if len(rec.suiteCalls) != 1 {
					t.Fatalf("suite calls=%+v", rec.suiteCalls)
				}
				o := rec.suiteCalls[0]
				if o.Owner != "ci-fixture" || o.Repo != "octo-repo" || o.SHA != "3484a3fb816e0859fd6e1cea078d76385ff50625" || o.SuiteID != "4001" || o.WorkflowEvent != "repository_dispatch" || o.Status != "" {
					t.Fatalf("workflow observation=%+v", o)
				}
				if refused && len(pub.published) != 0 {
					t.Fatal("published before recording suite event")
				}
				var wantRecorded []string
				if !refused {
					wantRecorded = []string{fmt.Sprintf("github recorded delivery=%q target_id=%q kind=%q repository=%q object_id=%q head_sha=%q status=%q conclusion=%q",
						"workflow-suite-event", "", "workflow_run", "octo-org/octo-repo", "5001", o.SHA, "", "")}
				}
				if recorded := linesStarting(logged.String(), "github recorded "); !slices.Equal(recorded, wantRecorded) {
					t.Fatalf("refused=%t logged %q, want %q", refused, recorded, wantRecorded)
				}
			}
		})
	}
}
