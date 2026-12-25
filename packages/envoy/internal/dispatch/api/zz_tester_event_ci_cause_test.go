package api

import (
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/logtest"
)

func TestZZTesterEventModeCIMapFailureWritesACauseLine(t *testing.T) {
	t.Parallel()
	for _, fail := range []bool{false, true} {
		name := "control: the CI map read succeeds"
		if fail {
			name = "the CI map read fails"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			record := newCIRecordRig(t)
			options, _ := resultsGitHubCountedOptions(t, map[string]bool{"acme/widgets": true}, nil, "main",
				func(string, string) (int, string) { return http.StatusOK, "diverged" })
			options.ciRecord = record
			marker := "zz-never-matches"
			if fail {
				marker = "ci_check_map_heads"
			}
			failing := &failingStatement{marker: marker}
			options.tracer = failing
			logged := &logtest.Buffer{}
			options.logger = slog.New(slog.NewJSONHandler(logged, nil))
			handler, database, _, _ := newRegisteredTestServer(t, options)
			issue := issueInRepository(t, handler, "ZZECI", "acme/widgets", "A check CI proves")
			uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", ciEachHeadVerification)
			writeHead(t, database, "acme/widgets", 70, ciEachHeadH1, "open", issue.Key)
			deliverCIRuns(t, record, "acme/widgets", ciEachHeadH1, []map[string]any{completedRun(91, "go-checks", "success")})
			mark := logged.Len()
			answer := readResults(t, handler, issue.Key)
			lines := logtest.JSONLines(t, logged.String()[mark:])
			ci := checkOf(t, answer, "c1").CI
			t.Logf("statements failed: %d; c1 CI: state=%s case=%s detail=%q", failing.failed.Load(), ci.State, ci.Case, ci.Detail)
			requestLines, causeLines := 0, 0
			for _, line := range lines {
				switch line["msg"] {
				case accesslog.Message:
					requestLines++
					t.Logf("request line: ci_heads_failed=%v ci_heads_whole=%v log_id=%v", line["ci_heads_failed"], line["ci_heads_whole"], line["log_id"])
				case resultsCauseMessage:
					causeLines++
					t.Logf("cause line: %v", line)
				}
			}
			if requestLines == 0 {
				t.Fatalf("setup: the log holds no request line of the read; it holds:\n%s", logged.String()[mark:])
			}
			if !fail {
				if ci.State == model.CIStateUnread {
					t.Fatalf("control: c1's CI reads unread (%+v) with no failed statement", *ci)
				}
				return
			}
			if failing.failed.Load() == 0 {
				t.Fatal("setup: no CI map statement failed")
			}
			if ci.State != model.CIStateUnread || !strings.Contains(ci.Detail, "CI checks map") {
				t.Fatalf("c1's CI reads %+v, want unread naming the CI checks map", *ci)
			}
			if causeLines == 0 {
				t.Errorf("c1's CI reads unread (%s) but the read wrote no %q line, which access-log.md:30-31 promises for each check whose CI reads unread", ci.Case, resultsCauseMessage)
			}
		})
	}
}
