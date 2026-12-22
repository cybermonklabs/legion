package webhook

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/logtest"
)

type answeringLane struct {
	ack bus.StoredAck
	err error
}

func (l answeringLane) PublishCI(context.Context, contracts.Envelope) (bus.StoredAck, error) {
	return l.ack, l.err
}

// countedAsARefusedPublish reports whether line is one the listener's webhook-publish-refused-filter
// counts: the publish-failure filter's fields with `result=refused*`.
func countedAsARefusedPublish(line string) bool {
	words := strings.Fields(line)
	if len(words) < 5 || !filterDate.MatchString(words[0]) || !filterTime.MatchString(words[1]) {
		return false
	}
	return (words[2] == "github" || words[2] == "slack") && words[3] == "publish" && strings.HasPrefix(words[4], "refused")
}

// capturedLog reads the lines written to the standard logger since the buffer was created or last
// reset. Concurrent writes from other goroutines (such as NATS reconnect callbacks) share the
// embedded logtest.Buffer's mutex; Reset and String are called on the test goroutine alone.
type capturedLog struct {
	logtest.Buffer
	from int
}

// Reset marks the current end of the buffer so String returns only bytes logged after this call.
func (l *capturedLog) Reset() {
	l.from = l.Len()
}

// String returns everything logged since the buffer was created or last Reset.
func (l *capturedLog) String() string {
	return l.Buffer.String()[l.from:]
}

// captureDatedLog is captureLog with the date and time the alarm filters anchor a line on.
func captureDatedLog(t *testing.T) *capturedLog {
	t.Helper()
	var logged capturedLog
	previous, flags := log.Writer(), log.Flags()
	log.SetOutput(&logged)
	log.SetFlags(log.LstdFlags)
	t.Cleanup(func() { log.SetOutput(previous); log.SetFlags(flags) })
	return &logged
}

// postToLane posts body as a signed GitHub delivery of event under delivery to handler.
func postToLane(t *testing.T, handler http.Handler, event, delivery string, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/webhook/github", bytes.NewReader(body))
	req.Header.Set("X-GitHub-Delivery", delivery)
	req.Header.Set("X-GitHub-Event", event)
	req.Header.Set("X-Hub-Signature-256", githubSign("s", body))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

// loggedLines are the lines logged since logged was last reset; the tests that read them run alone.
func loggedLines(logged *capturedLog) []string {
	return strings.Split(strings.TrimSpace(logged.String()), "\n")
}

// A CI-lane publish that failed, of a workflow_job or a workflow_run, logs the line the listener's
// publish-failure alarm counts, `github publish failed: <error>` and then the delivery, its event
// and the lane subject whose publish failed, at the delivery's first failure, and the uncounted
// `redelivery <delivery>: …` line, the same line behind that prefix, at each later one; GitHub is
// answered 503 `service unavailable` and the lane's counter counts each failure under its event. A
// publish still in process under an earlier publish of the same delivery logs `github publish in
// process`, which no alarm counts.
func TestACILanePublishFailureLogsTheLineThePublishFailureAlarmCounts(t *testing.T) {
	logged := captureDatedLog(t)
	failed := errors.New("nats: no response from stream")
	inProcess := fmt.Errorf("%w: %w", bus.ErrDuplicateInProcess,
		&nats.APIError{Code: 409, ErrorCode: 10158, Description: "duplicate message id is in process"})
	for _, lane := range []struct{ event, subject string }{
		{contracts.GithubWorkflowJob, "notifications.ci.scrubbed-login-2.Hello-World.workflow_job"},
		{contracts.GithubWorkflowRun, "notifications.ci.scrubbed-login-1.octo-repo.workflow_run"},
	} {
		event := lane.event
		body := recordedJob(t, "completed")
		if event == contracts.GithubWorkflowRun {
			body = recordedRun(t, "completed")
		}
		for _, row := range []struct {
			name            string
			err             error
			counted, result string
			countedLines    int
		}{
			{"a publish that failed", failed, "failed", "failed", 1},
			{"a publish still in process", inProcess, "in process", "in_process", 0},
		} {
			t.Run(event+"/"+row.name, func(t *testing.T) {
				logged.Reset()
				registry := metrics.New()
				handler := GitHubHandler("s", "@legion", "", &mockPublisher{}, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil),
					WithCILane(answeringLane{err: row.err}, registry.NewCounter(ciLaneCounter, "test")))
				delivery := uuid.NewString()
				for attempt := range 2 {
					rec := postToLane(t, handler, event, delivery, body)
					if rec.Code != http.StatusServiceUnavailable || strings.TrimSpace(rec.Body.String()) != "service unavailable" {
						t.Fatalf("attempt %d answered %d %q, want 503 %q", attempt, rec.Code, rec.Body.String(), "service unavailable")
					}
				}
				lines := loggedLines(logged)
				first := fmt.Sprintf("github publish %s: %v delivery=%q event=%q topic=%s", row.counted, row.err, delivery, event, lane.subject)
				var counted int
				var named []string
				for _, line := range lines {
					if countedAsAFailedPublish(line) {
						counted++
					}
					if strings.Contains(line, "github publish "+row.counted+": ") {
						named = append(named, strings.SplitN(line, " ", 3)[2])
					}
				}
				if counted != row.countedLines {
					t.Fatalf("logged %d lines the publish-failure filter counts, want %d:\n%s", counted, row.countedLines, strings.Join(lines, "\n"))
				}
				if want := []string{first, "redelivery " + delivery + ": " + first}; !slices.Equal(named, want) {
					t.Fatalf("the two attempts logged %q, want %q: the counted line, then the uncounted redelivery line", named, want)
				}
				reg := ciLaneRegistryCount(registry, event, "completed", row.result)
				if reg != 2 {
					t.Fatalf("counted %d deliveries as %s under %s, want 2:\n%s", reg, row.result, event, registry.Text(ciLaneCounter))
				}
			})
		}
	}
}

// A completed workflow_job whose delivery id is no GUID logs the line the listener's
// webhook-refused alarm counts, `github publish refused: …` and then the delivery and its event,
// with no topic since the lane built no envelope, and is answered 422.
func TestACILaneDeliveryIDThatIsNoGUIDLogsTheLineTheRefusedAlarmCounts(t *testing.T) {
	logged := captureDatedLog(t)
	handler := GitHubHandler("s", "@legion", "", &mockPublisher{}, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil),
		WithCILane(answeringLane{}, metrics.New().NewCounter(ciLaneCounter, "test")))
	if rec := postToLane(t, handler, contracts.GithubWorkflowJob, "not-a-guid", recordedJob(t, "completed")); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("answered %d %q, want 422", rec.Code, rec.Body.String())
	}
	want := fmt.Sprintf("github publish refused: %v delivery=%q event=%q", errCILaneNoGUID, "not-a-guid", contracts.GithubWorkflowJob)
	var counted []string
	for _, line := range loggedLines(logged) {
		if countedAsARefusedPublish(line) {
			counted = append(counted, strings.SplitN(line, " ", 3)[2])
		}
	}
	if !slices.Equal(counted, []string{want}) {
		t.Fatalf("logged %q as the lines the webhook-refused filter counts, want only %q:\n%s", counted, want, logged.String())
	}
}

// A completed workflow_job the lane stored is the delivery's effect: its outcome line says
// `published`, not `ignored`.
func TestACompletedJobTheLaneStoredLogsItsOutcomeAsPublished(t *testing.T) {
	logged := captureDatedLog(t)
	handler := GitHubHandler("s", "@legion", "", &mockPublisher{}, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil),
		WithCILane(answeringLane{ack: bus.StoredAck{Sequence: 1}}, metrics.New().NewCounter(ciLaneCounter, "test")))
	delivery := uuid.NewString()
	if rec := postToLane(t, handler, contracts.GithubWorkflowJob, delivery, recordedJob(t, "completed")); rec.Code != http.StatusOK {
		t.Fatalf("answered %d %q, want 200", rec.Code, rec.Body.String())
	}
	want := fmt.Sprintf("github delivery outcome delivery=%q", delivery)
	for _, line := range loggedLines(logged) {
		if strings.Contains(line, want) {
			if !strings.Contains(line, `effect="published"`) {
				t.Fatalf("the outcome line is %q, want effect=\"published\"", line)
			}
			return
		}
	}
	t.Fatalf("logged no outcome line for %s:\n%s", delivery, logged.String())
}

// Each CI-lane delivery the lane stored, or found it already holds, names on its `github ci lane`
// line the App whose webhook delivered it, as target_id, as a `github published` line does: the
// GitHub lane publishes no workflow_job, and no workflow_run that names a pull request outside the
// CI results workflows, so for those deliveries this line is the only publish line that can tell
// two Apps' copies apart. A target that holds a quote is escaped, so it adds no field.
func TestACILaneLineNamesTheAppThatDeliveredIt(t *testing.T) {
	for _, tc := range []struct {
		event, result string
		body          func(*testing.T) []byte
		ack           bus.StoredAck
	}{
		{contracts.GithubWorkflowJob, "stored", func(t *testing.T) []byte { return recordedJob(t, "completed") }, bus.StoredAck{Sequence: 7}},
		{contracts.GithubWorkflowJob, "duplicate", func(t *testing.T) []byte { return recordedJob(t, "completed") }, bus.StoredAck{Sequence: 7, Duplicate: true}},
		{contracts.GithubWorkflowRun, "stored", func(t *testing.T) []byte { return recordedRun(t, "completed") }, bus.StoredAck{Sequence: 8}},
		{contracts.GithubWorkflowRun, "duplicate", func(t *testing.T) []byte { return recordedRun(t, "completed") }, bus.StoredAck{Sequence: 8, Duplicate: true}},
	} {
		for _, target := range []string{"5341240", `app id="202"`} {
			t.Run(tc.event+" "+tc.result+" "+target, func(t *testing.T) {
				logged := captureLog(t)
				handler := GitHubHandler("s", "@legion", "", &mockPublisher{}, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil),
					WithCILane(answeringLane{ack: tc.ack}, metrics.New().NewCounter(ciLaneCounter, "test")))
				delivery := uuid.NewString()
				postDelivery(t, handler, tc.event, delivery, tc.body(t), appDelivery(target))
				want := fmt.Sprintf("github ci lane %s delivery=%q target_id=%q subject=notifications.ci.", tc.result, delivery, target)
				lines := linesStarting(logged.String(), "github ci lane ")
				if len(lines) != 1 || !strings.HasPrefix(lines[0], want) {
					t.Errorf("ci lane lines = %q; want one starting %q", lines, want)
				}
			})
		}
	}
}

func ciLaneRegistryCount(registry *metrics.Registry, event, action, result string) int {
	rig := &ciLaneRig{registry: registry}
	return rig.counted(event, action, result)
}
