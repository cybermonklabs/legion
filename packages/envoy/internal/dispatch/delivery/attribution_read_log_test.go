package delivery

import (
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/logtest"
)

// attributionReadLogMessage is the line a history read whose failure leaves a pull request's
// attribution incomplete writes (attributeWithHistory), as this test matches it.
const attributionReadLogMessage = "dispatch delivery: a pull request head is attributed without its commit messages"

// TestAnAttributionReadLogsItsFailureThroughTheReadersLogger: a results read's commit-pulls read
// names a pull request past the 250 commits GitHub lists, whose comparison GitHub answers 500, so
// its attribution is left incomplete. Under a CommitMessageReads that carries a JSON logger with a
// log_id, the read writes one Info line through that logger, naming the log_id, the repository,
// the pull request's number and GitHub's error, and nothing to the default logger. A
// CommitMessageReads that carries no logger, as one a test builds as a literal, writes that line to
// the default logger, as a nil one does.
func TestAnAttributionReadLogsItsFailureThroughTheReadersLogger(t *testing.T) {
	// Not parallel: it reads what the default logger writes (logtest.SetDefault).
	pool, ctx := deliveryTestPool(t)
	fake := newFakeGitHub(t)
	commitPullsHistories(t, fake, deliveryRepo, func(w http.ResponseWriter, _ *http.Request, _ *servedHistory) bool {
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprint(w, `{"message":"Server Error"}`)
		return true
	}, longHistory(deliveryRepo, 841, ""))
	const logID = "6f1c2b8e-0d4a-4c55-9b1e-8a3f7c2d9e10"
	for _, row := range []struct {
		name string
		// reader is whether the CommitMessageReads carries a logger of its own.
		reader bool
	}{
		{"a reader's logger", true},
		{"no logger", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			defaults := &logtest.Buffer{}
			logtest.SetDefault(t, slog.NewJSONHandler(defaults, nil))
			readerLog := &logtest.Buffer{}
			messages := &CommitMessageReads{}
			if row.reader {
				messages.Logger = slog.New(slog.NewJSONHandler(readerLog, nil)).With("log_id", logID)
			}
			pulls, err := NewAttributor().ReadCommitPulls(ctx, pool, fake.newTestClient(), messages, HeadAnswers{}, deliveryRepo, sha("e"), time.Now())
			if err != nil || len(pulls.Heads) != 1 || pulls.Heads[0].AttributionComplete {
				t.Fatalf("the read answered %+v and %v, want #841 alone, its attribution incomplete", pulls.Heads, err)
			}
			written, other := readerLog, defaults
			if !row.reader {
				written, other = defaults, readerLog
			}
			var failed []map[string]any
			for _, line := range logtest.JSONLines(t, written.String()) {
				if line["msg"] == attributionReadLogMessage {
					failed = append(failed, line)
				}
			}
			if len(failed) != 1 {
				t.Fatalf("the read wrote %d lines %q, want one:\n%s", len(failed), attributionReadLogMessage, written.String())
			}
			line := failed[0]
			wantID := any(logID)
			if !row.reader {
				wantID = nil
			}
			errorText, _ := line["error"].(string)
			if line["level"] != "INFO" || line["log_id"] != wantID || line["repo"] != deliveryRepo || line["number"] != float64(841) ||
				!strings.Contains(errorText, "500") {
				t.Errorf("the line is %v, want Info, log_id %v, repo %s, number 841 and GitHub's 500", line, wantID, deliveryRepo)
			}
			if other.String() != "" {
				t.Errorf("the read wrote to the logger it was not given:\n%s", other.String())
			}
		})
	}
}
