package webhook

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/topology"
)

// workflowJobBody is a workflow_job delivery's body of action on acme/widgets.
func workflowJobBody(action string) []byte {
	return []byte(`{"action":"` + action + `","workflow_job":{"id":11,"run_id":7,"name":"lint","status":"` + action + `"},"repository":{"name":"widgets","full_name":"acme/widgets","owner":{"login":"acme"}}}`)
}

// postWorkflowJob sends body to handler as GitHub sends a workflow_job delivery, signed with s, and
// answers the response.
func postWorkflowJob(handler http.Handler, delivery string, body []byte) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/webhook/github", bytes.NewReader(body))
	req.Header.Set("X-GitHub-Delivery", delivery)
	req.Header.Set("X-GitHub-Event", contracts.GithubWorkflowJob)
	req.Header.Set("X-Hub-Signature-256", githubSign("s", body))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

// fakeLane answers each CI-lane publish with ack and err, and keeps what it was handed.
type fakeLane struct {
	mu     sync.Mutex
	handed []contracts.Envelope
	ack    bus.StoredAck
	err    error
}

func (l *fakeLane) PublishCI(_ context.Context, item contracts.Envelope) (bus.StoredAck, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.handed = append(l.handed, item)
	return l.ack, l.err
}

// scraped is registry's text exposition.
func scraped(registry *metrics.Registry) string {
	rec := httptest.NewRecorder()
	registry.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	return rec.Body.String()
}

// A workflow_job delivery goes on the CI lane alone and is answered 200 whatever the lane
// answers, counted under the lane's result: the GitHub lane and the CI record see nothing of it,
// so a CI stream that refuses or fails never makes GitHub, or the redelivery sweep, send it again.
func TestAWorkflowJobIsAnswered200AndCountedWhateverTheCILaneAnswers(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		result string
		ack    bus.StoredAck
		err    error
	}{
		{"stored", bus.StoredAck{Sequence: 1}, nil},
		{"duplicate", bus.StoredAck{Sequence: 1, Duplicate: true}, nil},
		{"stored", bus.StoredAck{Sequence: 1, Duplicate: true, Resent: true}, nil},
		{"full", bus.StoredAck{}, fmt.Errorf("%w: maximum bytes exceeded", bus.ErrCIStreamFull)},
		{"refused", bus.StoredAck{}, fmt.Errorf("%w: 2 MiB past 1 MiB", bus.ErrTooLarge)},
		{"failed", bus.StoredAck{}, fmt.Errorf("%w: %w", bus.ErrUnacknowledged, context.DeadlineExceeded)},
		{"failed", bus.StoredAck{}, errors.New("nats: no response from stream")},
	} {
		t.Run(row.result, func(t *testing.T) {
			t.Parallel()
			registry := metrics.New()
			counted := registry.NewCounter("ci_lane", "test")
			lane := &fakeLane{ack: row.ack, err: row.err}
			publisher, recorder := &mockPublisher{}, &mockRecorder{}
			handler := GitHubHandler("s", "@legion", "", publisher, recorder, NewBodyBudget(DefaultBodyBudget, nil), WithCILane(lane, counted))
			body := workflowJobBody("completed")
			if rec := postWorkflowJob(handler, "d-"+row.result, body); rec.Code != http.StatusOK {
				t.Fatalf("status = %d %q, want 200", rec.Code, rec.Body.String())
			}
			if len(lane.handed) != 1 || lane.handed[0].Payload != string(body) || lane.handed[0].DedupeKey != "github.d-"+row.result {
				t.Fatalf("the lane was handed %+v, want one envelope carrying the body under github.d-%s", lane.handed, row.result)
			}
			if len(publisher.published) != 0 || len(recorder.calls) != 0 || len(recorder.suiteCalls) != 0 {
				t.Fatalf("the GitHub lane published %d and the CI record took %d runs and %d suites, want none", len(publisher.published), len(recorder.calls), len(recorder.suiteCalls))
			}
			text := scraped(registry)
			for _, result := range CILaneResults {
				want := 0
				if result == row.result {
					want = 1
				}
				if line := fmt.Sprintf(`ci_lane{result=%q} %d`, result, want); !strings.Contains(text, line) {
					t.Errorf("the metrics read\n%s\nwant a line %s", text, line)
				}
			}
		})
	}
}

// Without a CI lane the route publishes a workflow_job nowhere and answers it 200, as it does every
// event it does not normalize; a workflow_job whose signature does not hold is refused 401 and
// reaches no lane.
func TestAWorkflowJobWithNoLaneOrNoSignatureReachesNoLane(t *testing.T) {
	t.Parallel()
	publisher := &mockPublisher{}
	bare := GitHubHandler("s", "@legion", "", publisher, &mockRecorder{}, NewBodyBudget(DefaultBodyBudget, nil))
	if rec := postWorkflowJob(bare, "d-bare", workflowJobBody("queued")); rec.Code != http.StatusOK || len(publisher.published) != 0 {
		t.Fatalf("with no lane: status %d and %d published, want 200 and none", rec.Code, len(publisher.published))
	}
	lane := &fakeLane{}
	handler := GitHubHandler("s", "@legion", "", publisher, &mockRecorder{}, NewBodyBudget(DefaultBodyBudget, nil), WithCILane(lane, nil))
	body := workflowJobBody("queued")
	req := httptest.NewRequest(http.MethodPost, "/webhook/github", bytes.NewReader(body))
	req.Header.Set("X-GitHub-Delivery", "d-forged")
	req.Header.Set("X-GitHub-Event", contracts.GithubWorkflowJob)
	req.Header.Set("X-Hub-Signature-256", githubSign("not the secret", body))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized || len(lane.handed) != 0 {
		t.Fatalf("a forged workflow_job: status %d and %d handed to the lane, want 401 and none", rec.Code, len(lane.handed))
	}
}

// ciEventsStream makes the table's ENVOY_CI_EVENTS on js, with one copy for a one-server hub and
// limit in place of the table's byte limit, so a test can fill it.
func ciEventsStream(t *testing.T, js nats.JetStreamContext, limit int64) {
	t.Helper()
	for _, store := range topology.Declared() {
		if store.Name() != topology.CIEventsStream {
			continue
		}
		config := store.Config()
		config.Replicas, config.MaxBytes = 1, limit
		if _, err := js.AddStream(&config); err != nil {
			t.Fatalf("make %s: %v", topology.CIEventsStream, err)
		}
		return
	}
	t.Fatalf("the table declares no %s", topology.CIEventsStream)
}

// On a real server holding the notification stream and the table's CI events stream: a
// workflow_job is stored on the CI stream once, under github.<delivery>, raw, and a resend of the
// same delivery is a duplicate; once the CI stream is full the route counts each refusal and still
// answers 200, the CI stream keeps every message it held, and the notification stream still
// stores a push. With no CI stream at all a workflow_job is counted failed and answered 200.
func TestTheCILaneStoresEachWorkflowJobOnItsOwnStreamAndAFullOneRefusesNothingElse(t *testing.T) {
	t.Parallel()
	client, err := connectOwningStream(t, []string{testnats.URL(t)}, bus.WithStreamMaxBytes(1<<20))
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	js := client.JS()
	ciEventsStream(t, js, 64<<10)
	registry := metrics.New()
	handler := GitHubHandler("s", "@legion", "", client, &mockRecorder{}, NewBodyBudget(DefaultBodyBudget, nil), WithCILane(client, registry.NewCounter("ci_lane", "test")))

	body := workflowJobBody("queued")
	for range 2 {
		if rec := postWorkflowJob(handler, "d-stored", body); rec.Code != http.StatusOK {
			t.Fatalf("status = %d %q, want 200", rec.Code, rec.Body.String())
		}
	}
	msg, err := js.GetLastMsg(topology.CIEventsStream, "notifications.ci.acme.widgets.workflow_job")
	if err != nil {
		t.Fatalf("read the stored workflow_job: %v", err)
	}
	var held contracts.Envelope
	if err := json.Unmarshal(msg.Data, &held); err != nil {
		t.Fatalf("decode the stored message: %v", err)
	}
	if held.Payload != string(body) || msg.Header.Get(nats.MsgIdHdr) != "github.d-stored" {
		t.Fatalf("stored payload %q under id %q, want the body under github.d-stored", held.Payload, msg.Header.Get(nats.MsgIdHdr))
	}
	if info, err := js.StreamInfo(bus.Stream); err != nil || info.State.Msgs != 0 {
		t.Fatalf("the notification stream holds %+v (%v), want no CI event", info, err)
	}

	testnats.FillStream(t, js, topology.CIEventsStream, "notifications.ci.fill")
	before, err := js.StreamInfo(topology.CIEventsStream)
	if err != nil {
		t.Fatal(err)
	}
	if rec := postWorkflowJob(handler, "d-full", workflowJobBody("completed")); rec.Code != http.StatusOK {
		t.Fatalf("into the full CI stream: status = %d %q, want 200", rec.Code, rec.Body.String())
	}
	after, err := js.StreamInfo(topology.CIEventsStream)
	if err != nil {
		t.Fatal(err)
	}
	if after.State.Msgs != before.State.Msgs || after.State.FirstSeq != before.State.FirstSeq {
		t.Fatalf("the full CI stream moved from %+v to %+v, want it to keep every message it held", before.State, after.State)
	}
	push := []byte(`{"ref":"refs/heads/main","repository":{"name":"widgets","owner":{"login":"acme"},"full_name":"acme/widgets"}}`)
	req := httptest.NewRequest(http.MethodPost, "/webhook/github", bytes.NewReader(push))
	req.Header.Set("X-GitHub-Delivery", "d-push")
	req.Header.Set("X-GitHub-Event", "push")
	req.Header.Set("X-Hub-Signature-256", githubSign("s", push))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("a push beside the full CI stream: status = %d %q, want 200", rec.Code, rec.Body.String())
	}
	if info, err := js.StreamInfo(bus.Stream); err != nil || info.State.Msgs != 1 {
		t.Fatalf("the notification stream holds %+v (%v), want the push", info, err)
	}
	text := scraped(registry)
	for _, line := range []string{`ci_lane{result="stored"} 1`, `ci_lane{result="duplicate"} 1`, `ci_lane{result="full"} 1`} {
		if !strings.Contains(text, line) {
			t.Errorf("the metrics read\n%s\nwant a line %s", text, line)
		}
	}

	if err := js.DeleteStream(topology.CIEventsStream); err != nil {
		t.Fatal(err)
	}
	if rec := postWorkflowJob(handler, "d-no-stream", body); rec.Code != http.StatusOK {
		t.Fatalf("with no CI stream: status = %d %q, want 200", rec.Code, rec.Body.String())
	}
	if text := scraped(registry); !strings.Contains(text, `ci_lane{result="failed"} 1`) {
		t.Errorf("the metrics read\n%s\nwant the workflow_job with no CI stream counted failed", text)
	}
}
