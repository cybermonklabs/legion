package webhook

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/metrics"
)

// answeringLane answers every publish and republish with ack and err, and every read of a copy
// with stored and readErr.
type answeringLane struct {
	ack     bus.StoredAck
	err     error
	stored  bus.StoredMessage
	readErr error
}

func (l answeringLane) PublishCI(context.Context, contracts.Envelope) (bus.StoredAck, error) {
	return l.ack, l.err
}

func (l answeringLane) RepublishCI(context.Context, contracts.Envelope, uint64) (bus.StoredAck, error) {
	return l.ack, l.err
}

func (l answeringLane) StoredCI(context.Context, uint64) (bus.StoredMessage, error) {
	return l.stored, l.readErr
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
// publish-failure alarm counts, `github publish failed: <error>`, at the delivery's first failure,
// and the uncounted `redelivery <delivery>: …` line at each later one; GitHub is answered 503
// `service unavailable` and the lane's counter counts each failure under its event. A publish still
// in process under an earlier publish of the same delivery logs `github publish in process`, which
// no alarm counts.
func TestACILanePublishFailureLogsTheLineThePublishFailureAlarmCounts(t *testing.T) {
	logged := captureDatedLog(t)
	failed := errors.New("nats: no response from stream")
	inProcess := fmt.Errorf("%w: %w", bus.ErrDuplicateInProcess,
		&nats.APIError{Code: 409, ErrorCode: 10158, Description: "duplicate message id is in process"})
	for _, event := range []string{contracts.GithubWorkflowJob, contracts.GithubWorkflowRun} {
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
				handler := GitHubHandler("s", "@legion", "", &mockPublisher{}, &mockRecorder{}, NewBodyBudget(DefaultBodyBudget, nil),
					WithCILane(answeringLane{err: row.err}, registry.NewCounter(ciLaneCounter, "test")))
				delivery := uuid.NewString()
				for attempt := range 2 {
					rec := postToLane(t, handler, event, delivery, body)
					if rec.Code != http.StatusServiceUnavailable || strings.TrimSpace(rec.Body.String()) != "service unavailable" {
						t.Fatalf("attempt %d answered %d %q, want 503 %q", attempt, rec.Code, rec.Body.String(), "service unavailable")
					}
				}
				lines := loggedLines(logged)
				var counted, named int
				for _, line := range lines {
					if countedAsAFailedPublish(line) {
						counted++
					}
					if strings.Contains(line, "github publish "+row.counted+": ") {
						named++
					}
				}
				if counted != row.countedLines || named != 2 {
					t.Fatalf("logged %d lines the publish-failure filter counts (want %d) and %d naming `github publish %s` (want 2):\n%s",
						counted, row.countedLines, named, row.counted, strings.Join(lines, "\n"))
				}
				if !strings.Contains(lines[len(lines)-1], "redelivery "+delivery+": github publish "+row.counted) {
					t.Fatalf("the second attempt logged %q, want the uncounted redelivery line", lines[len(lines)-1])
				}
				reg := ciLaneRegistryCount(registry, event, "completed", row.result)
				if reg != 2 {
					t.Fatalf("counted %d deliveries as %s under %s, want 2:\n%s", reg, row.result, event, registry.Text(ciLaneCounter))
				}
			})
		}
	}
}

// A CI-lane delivery whose every publish the stream answers as a duplicate of a copy that is not the
// route's own logs a WARN line for each copy but the last and `github publish maybe stored: …`,
// which no alarm counts, at each attempt, and is answered 503 and counted maybe_stored. A read of
// the copy a duplicate acknowledgement names that fails logs the line the publish-failure alarm
// counts, `github publish failed: …`, at the delivery's first failure, and is answered 503 and
// counted failed.
func TestACILaneDuplicateTheRouteCannotSettleLogsItsLine(t *testing.T) {
	logged := captureDatedLog(t)
	planted := bus.StoredMessage{Sequence: 7, Subject: "notifications.ci.octo-org.octo-repo.workflow_job", Data: []byte("plant")}
	for _, row := range []struct {
		name            string
		lane            answeringLane
		counted, result string
		countedLines    int
		warned          int
	}{
		{"every copy planted", answeringLane{ack: bus.StoredAck{Sequence: 7, Duplicate: true}, stored: planted}, "maybe stored", "maybe_stored", 0, 2 * (ciLaneChecks - 1)},
		{"a read of the copy that fails", answeringLane{ack: bus.StoredAck{Sequence: 7, Duplicate: true}, readErr: errors.New("nats: timeout")}, "failed", "failed", 1, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			logged.Reset()
			registry := metrics.New()
			handler := GitHubHandler("s", "@legion", "", &mockPublisher{}, &mockRecorder{}, NewBodyBudget(DefaultBodyBudget, nil),
				WithCILane(row.lane, registry.NewCounter(ciLaneCounter, "test")))
			delivery := uuid.NewString()
			for attempt := range 2 {
				rec := postToLane(t, handler, contracts.GithubWorkflowJob, delivery, recordedJob(t, "completed"))
				if rec.Code != http.StatusServiceUnavailable || strings.TrimSpace(rec.Body.String()) != "service unavailable" {
					t.Fatalf("attempt %d answered %d %q, want 503 %q", attempt, rec.Code, rec.Body.String(), "service unavailable")
				}
			}
			lines := loggedLines(logged)
			var counted, named, warned int
			for _, line := range lines {
				if countedAsAFailedPublish(line) {
					counted++
				}
				if strings.Contains(line, "github publish "+row.counted+": ") {
					named++
				}
				if strings.Contains(line, "WARN github ci lane republished delivery=") {
					warned++
				}
			}
			if counted != row.countedLines || named != 2 || warned != row.warned {
				t.Fatalf("logged %d lines the publish-failure filter counts (want %d), %d naming `github publish %s` (want 2) and %d WARN lines (want %d):\n%s",
					counted, row.countedLines, named, row.counted, warned, row.warned, strings.Join(lines, "\n"))
			}
			if got := ciLaneRegistryCount(registry, contracts.GithubWorkflowJob, "completed", row.result); got != 2 {
				t.Fatalf("counted %d deliveries as %s, want 2:\n%s", got, row.result, registry.Text(ciLaneCounter))
			}
		})
	}
}

// A completed workflow_job whose delivery id is no GUID logs the line the listener's
// webhook-refused alarm counts, `github publish refused: …`, and is answered 422.
func TestACILaneDeliveryIDThatIsNoGUIDLogsTheLineTheRefusedAlarmCounts(t *testing.T) {
	logged := captureDatedLog(t)
	handler := GitHubHandler("s", "@legion", "", &mockPublisher{}, &mockRecorder{}, NewBodyBudget(DefaultBodyBudget, nil),
		WithCILane(answeringLane{}, metrics.New().NewCounter(ciLaneCounter, "test")))
	if rec := postToLane(t, handler, contracts.GithubWorkflowJob, "not-a-guid", recordedJob(t, "completed")); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("answered %d %q, want 422", rec.Code, rec.Body.String())
	}
	var counted int
	for _, line := range loggedLines(logged) {
		if countedAsARefusedPublish(line) {
			counted++
		}
	}
	if counted != 1 {
		t.Fatalf("logged %d lines the webhook-refused filter counts, want 1:\n%s", counted, logged.String())
	}
}

// A completed workflow_job the lane stored is the delivery's effect: its outcome line says
// `published`, not `ignored`.
func TestACompletedJobTheLaneStoredLogsItsOutcomeAsPublished(t *testing.T) {
	logged := captureDatedLog(t)
	handler := GitHubHandler("s", "@legion", "", &mockPublisher{}, &mockRecorder{}, NewBodyBudget(DefaultBodyBudget, nil),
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

func ciLaneRegistryCount(registry *metrics.Registry, event, action, result string) int {
	rig := &ciLaneRig{registry: registry}
	return rig.counted(event, action, result)
}
