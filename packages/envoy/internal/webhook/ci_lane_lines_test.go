package webhook

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/listenerwire"
)

type answeringLane struct {
	ack bus.StoredAck
	err error
}

func (l answeringLane) PublishCI(context.Context, contracts.Envelope) (bus.StoredAck, error) {
	return l.ack, l.err
}

func countedAsARefusedPublish(line string) bool {
	words := strings.Fields(line)
	if len(words) < 5 || !filterDate.MatchString(words[0]) || !filterTime.MatchString(words[1]) {
		return false
	}
	return (words[2] == "github" || words[2] == "slack") && words[3] == "publish" && strings.HasPrefix(words[4], "refused")
}

func captureDatedLog(t *testing.T) *capturedLog {
	t.Helper()
	var logged capturedLog
	previous, flags := log.Writer(), log.Flags()
	log.SetOutput(&logged)
	log.SetFlags(log.LstdFlags)
	t.Cleanup(func() { log.SetOutput(previous); log.SetFlags(flags) })
	return &logged
}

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

func loggedLines(logged *capturedLog) []string {
	return strings.Split(strings.TrimSpace(logged.String()), "\n")
}

// If this test fails because it is brittle, delete it.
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
			code            string
		}{
			{"a publish that failed", failed, "failed", "failed", 1, listenerwire.CodeBusUnanswered},
			{"a publish still in process", inProcess, "in process", "in_process", 0, listenerwire.CodeMaybeStored},
		} {
			t.Run(event+"/"+row.name, func(t *testing.T) {
				logged.Reset()
				registry := metrics.New()
				handler := GitHubHandler("s", "@legion", "", &mockPublisher{}, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil),
					WithCILane(answeringLane{err: row.err}, registry.NewCounter(ciLaneCounter, "test")))
				delivery := uuid.NewString()
				for attempt := range 2 {
					rec := postToLane(t, handler, event, delivery, body)
					wantFailureAnswer(t, fmt.Sprintf("attempt %d", attempt), rec, "service unavailable", row.code)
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

// wantFailureAnswer holds a delivery's failure to a 503 in the listener's refusal form: JSON whose
// error is words and whose code is the listenerwire code given.
func wantFailureAnswer(t *testing.T, name string, rec *httptest.ResponseRecorder, words, code string) {
	t.Helper()
	var answer listenerwire.APIError
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Content-Type") != "application/json" ||
		json.Unmarshal(rec.Body.Bytes(), &answer) != nil || answer.Error != words || answer.Code != code {
		t.Fatalf("%s answered %d (Content-Type %q) %q, want 503 application/json with the error %q and the code %s",
			name, rec.Code, rec.Header().Get("Content-Type"), rec.Body.String(), words, code)
	}
}

// A delivery the route could not take answers 503 with the code that names why, as the /v1 routes
// name the same answer of the bus: an earlier publish of the same delivery still in process, or one
// whose acknowledgement was lost, may have stored it; a full store stored nothing, and the error says
// that it is full; a subject the deployed stream does not capture sent nothing; a record that changed
// under every write is a store conflict; anything else is a bus that did not answer. Both of the
// routes' failure writers answer so. A delivery the bus refused is a 422 in plain text, as before.
func TestADeliveryThatFailedNamesItsCauseInItsCode(t *testing.T) {
	captureDatedLog(t)
	failers := []struct {
		name string
		fail func(http.ResponseWriter, error)
	}{
		{"slack", func(w http.ResponseWriter, err error) {
			deliveryFailed(w, "slack publish", err, failedOn{delivery: "Ev-1", event: "message"})
		}},
		{"github", func(w http.ResponseWriter, err error) {
			newFailedDeliveries(githubFailuresKept, githubFailureAge).deliveryFailed(w, githubPublishAction, err, failedOn{delivery: "d", event: "push"})
		}},
	}
	for _, row := range []struct {
		name  string
		err   error
		words string
		code  string
	}{
		{"a bus that did not answer", errors.New("nats: timeout"), "service unavailable", listenerwire.CodeBusUnanswered},
		{"an earlier publish still in process", fmt.Errorf("%w: duplicate message id is in process", bus.ErrDuplicateInProcess), "service unavailable", listenerwire.CodeMaybeStored},
		{"a lost acknowledgement", fmt.Errorf("%w: nats: timeout", bus.ErrUnacknowledged), "service unavailable", listenerwire.CodeMaybeStored},
		{"a full stream", fmt.Errorf("%w: maximum bytes exceeded", bus.ErrStreamFull), bus.StoreFullPrefix + ": " + bus.ErrStreamFull.Error() + ": maximum bytes exceeded", listenerwire.CodeStreamFull},
		{"a full bucket", fmt.Errorf("record the suite: %w", bus.ErrStoreFull), bus.StoreFullPrefix + ": record the suite: " + bus.ErrStoreFull.Error(), listenerwire.CodeStreamFull},
		{"a full stream whose acknowledgement was lost", fmt.Errorf("%w: %w", bus.ErrUnacknowledged, bus.ErrStreamFull), bus.StoreFullPrefix + ": " + bus.ErrUnacknowledged.Error() + ": " + bus.ErrStreamFull.Error(), listenerwire.CodeMaybeStored},
		{"a subject the stream does not capture", fmt.Errorf("publish: %w", bus.ErrSubjectNotDeployed), "service unavailable", listenerwire.CodeNotSent},
		{"a record that moved under every write", fmt.Errorf("record the suite: %w", nats.ErrKeyExists), "service unavailable", listenerwire.CodeStoreConflict},
	} {
		for _, failer := range failers {
			rec := httptest.NewRecorder()
			failer.fail(rec, row.err)
			wantFailureAnswer(t, failer.name+": "+row.name, rec, row.words, row.code)
		}
	}
	for _, failer := range failers {
		rec := httptest.NewRecorder()
		failer.fail(rec, fmt.Errorf("%w: invalid subject", bus.ErrRefused))
		if rec.Code != http.StatusUnprocessableEntity || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/plain") ||
			strings.TrimSpace(rec.Body.String()) != "refused: invalid subject" {
			t.Fatalf("%s: a refused delivery answered %d (Content-Type %q) %q, want 422 in plain text naming the refusal",
				failer.name, rec.Code, rec.Header().Get("Content-Type"), rec.Body.String())
		}
	}
}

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

func TestACILaneLogKeepsTheHookTargetInOneField(t *testing.T) {
	logged := captureLog(t)
	handler := GitHubHandler("s", "@legion", "", &mockPublisher{}, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil),
		WithCILane(answeringLane{ack: bus.StoredAck{Sequence: 7}}, metrics.New().NewCounter(ciLaneCounter, "test")))
	const target = `app id="202" subject=forged`
	postDelivery(t, handler, contracts.GithubWorkflowJob, sharedDelivery, recordedJob(t, "completed"), appDelivery(target))
	lines := linesStarting(logged.String(), "github ci lane ")
	if len(lines) != 1 {
		t.Fatalf("CI lane log lines = %q, want one", lines)
	}
	fields := logFields(lines[0])
	if fieldCount(fields, "target_id") != 1 || !slices.Contains(fields, "target_id="+strconv.Quote(target)) || fieldCount(fields, "subject") != 1 {
		t.Errorf("hook target %q escaped its field in %q", target, lines[0])
	}
}

func ciLaneRegistryCount(registry *metrics.Registry, event, action, result string) int {
	rig := &ciLaneRig{registry: registry}
	return rig.counted(event, action, result)
}
