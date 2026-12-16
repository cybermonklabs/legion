package webhook

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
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

// testDelivery is a GUID, as GitHub's X-GitHub-Delivery is, that names label: the same label gives
// the same GUID, so a test can name its deliveries and read them back in log lines.
func testDelivery(label string) string {
	sum := sha256.Sum256([]byte(label))
	h := hex.EncodeToString(sum[:16])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

// A workflow_job delivery goes on the CI lane alone, counted under the lane's result, and is
// answered 2xx only when the CI events stream holds it at a positive sequence: stored, or a
// duplicate of a copy the stream holds. A full stream is 503 with Retry-After and the full-stream
// text; a refusal is 422; an acknowledgement with no sequence, a storage error, a timeout and no
// stream answering are 503; a route with no CI lane (a listener with no CI signing key) is 503,
// counted unconfigured; and a delivery id that is no GUID, a GUID with text appended among them,
// is 422, counted refused, and reaches no lane. Every result's series is declared at 0 before the
// first delivery. Each of these deliveries answered non-2xx logs a line naming its delivery id; the
// listener's starting gate, ahead of the route, is not tested here. The GitHub lane and the CI
// record see nothing of any of them. Not parallel: it reads the package log's output, which it
// redirects while it runs.
func TestAWorkflowJobIs2xxOnlyWhenTheCIStreamHoldsItAtASequence(t *testing.T) {
	var logged bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(previous) })
	closedStore := &nats.APIError{Code: 503, ErrorCode: 10077, Description: "store is closed"}
	for _, row := range []struct {
		name, result string
		ack          bus.StoredAck
		err          error
		status       int
		noLane       bool
		delivery     string
	}{
		{"stored", "stored", bus.StoredAck{Sequence: 1}, nil, http.StatusOK, false, ""},
		{"duplicate", "duplicate", bus.StoredAck{Sequence: 1, Duplicate: true}, nil, http.StatusOK, false, ""},
		{"resent", "stored", bus.StoredAck{Sequence: 1, Duplicate: true, Resent: true}, nil, http.StatusOK, false, ""},
		{"no-sequence", "failed", bus.StoredAck{}, nil, http.StatusServiceUnavailable, false, ""},
		{"full", "full", bus.StoredAck{}, fmt.Errorf("%w: maximum bytes exceeded", bus.ErrCIStreamFull), http.StatusServiceUnavailable, false, ""},
		{"too-large", "refused", bus.StoredAck{}, fmt.Errorf("%w: 2 MiB past 1 MiB", bus.ErrTooLarge), http.StatusUnprocessableEntity, false, ""},
		{"timeout", "failed", bus.StoredAck{}, fmt.Errorf("%w: %w", bus.ErrUnacknowledged, context.DeadlineExceeded), http.StatusServiceUnavailable, false, ""},
		{"storage-error", "failed", bus.StoredAck{}, closedStore, http.StatusServiceUnavailable, false, ""},
		{"no-stream", "failed", bus.StoredAck{}, nats.ErrNoStreamResponse, http.StatusServiceUnavailable, false, ""},
		{"in-process", "duplicate", bus.StoredAck{}, fmt.Errorf("%w: in process", bus.ErrDuplicateInProcess), http.StatusServiceUnavailable, false, ""},
		{"no-lane", "unconfigured", bus.StoredAck{}, nil, http.StatusServiceUnavailable, true, ""},
		{"guid-with-suffix", "refused", bus.StoredAck{Sequence: 1}, nil, http.StatusUnprocessableEntity, false, testDelivery("stored") + "@1"},
		{"no-guid", "refused", bus.StoredAck{Sequence: 1}, nil, http.StatusUnprocessableEntity, false, "d-no-guid"},
	} {
		t.Run(row.name, func(t *testing.T) {
			registry := metrics.New()
			counted := registry.NewCounter("ci_lane", "test")
			lane := &fakeLane{ack: row.ack, err: row.err}
			option := WithCILane(lane, counted)
			if row.noLane {
				option = WithCILane(nil, counted)
			}
			delivery, handedOne := row.delivery, !row.noLane && row.delivery == ""
			if delivery == "" {
				delivery = testDelivery(row.name)
			}
			publisher, recorder := &mockPublisher{}, &mockRecorder{}
			handler := GitHubHandler("s", "@legion", "", publisher, recorder, NewBodyBudget(DefaultBodyBudget, nil), option)
			body := workflowJobBody("completed")
			rec := postWorkflowJob(handler, delivery, body)
			if rec.Code != row.status {
				t.Fatalf("status = %d %q, want %d", rec.Code, rec.Body.String(), row.status)
			}
			if retry := rec.Header().Get("Retry-After"); (row.result == "full") != (retry == "1") {
				t.Errorf("Retry-After = %q; want 1 for a full stream alone", retry)
			}
			if row.result == "full" && !strings.HasPrefix(rec.Body.String(), StreamFullPrefix) {
				t.Errorf("a full stream's answer reads %q, want it to open with %q", rec.Body.String(), StreamFullPrefix)
			}
			if handed := len(lane.handed); (!handedOne && handed != 0) || (handedOne && (handed != 1 || lane.handed[0].Payload != string(body) || lane.handed[0].DedupeKey != "github."+delivery)) {
				t.Fatalf("the lane was handed %+v, want one envelope carrying the body under github.%s, or none with no lane or no GUID", lane.handed, delivery)
			}
			if len(publisher.published) != 0 || len(recorder.calls) != 0 || len(recorder.suiteCalls) != 0 {
				t.Fatalf("the GitHub lane published %d and the CI record took %d runs and %d suites, want none", len(publisher.published), len(recorder.calls), len(recorder.suiteCalls))
			}
			text := scraped(registry)
			for _, result := range []string{"stored", "duplicate", "full", "refused", "failed", "unconfigured"} {
				want := 0
				if result == row.result {
					want = 1
				}
				if line := fmt.Sprintf(`ci_lane{result=%q} %d`, result, want); !strings.Contains(text, line) {
					t.Errorf("the metrics read\n%s\nwant a line %s", text, line)
				}
			}
			line := fmt.Sprintf("github ci lane %s delivery=%q", row.result, delivery)
			if logs := logged.String(); strings.Contains(logs, line) != (row.status != http.StatusOK) {
				t.Errorf("the log reads\n%s\nwant a line opening %q exactly when the answer is not 2xx", logs, line)
			}
		})
	}
}

// Without a CI lane the route stores no workflow_job, so it answers it 503 and publishes it
// nowhere; a workflow_job whose signature does not hold is refused 401 and reaches no lane.
func TestAWorkflowJobWithNoLaneOrNoSignatureReachesNoLane(t *testing.T) {
	t.Parallel()
	publisher := &mockPublisher{}
	bare := GitHubHandler("s", "@legion", "", publisher, &mockRecorder{}, NewBodyBudget(DefaultBodyBudget, nil))
	if rec := postWorkflowJob(bare, "d-bare", workflowJobBody("queued")); rec.Code != http.StatusServiceUnavailable || len(publisher.published) != 0 {
		t.Fatalf("with no lane: status %d and %d published, want 503 and none", rec.Code, len(publisher.published))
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
// workflow_job is stored on the CI stream once, raw, under the message id the listener's key derives
// for its subject and delivery and signed by that key, and a resend of the same delivery is a
// duplicate; once the CI
// stream is full (the negative control of c-ci-queue) the route answers each workflow_job 503 with
// Retry-After and counts it full, the CI stream keeps every message it held, and the notification
// stream still stores a push. With no CI stream at all a workflow_job is answered 503 and counted
// failed.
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

	body, stored := workflowJobBody("queued"), testDelivery("stored")
	for range 2 {
		if rec := postWorkflowJob(handler, stored, body); rec.Code != http.StatusOK {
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
	if id := testCISigner.MessageID(msg.Subject, stored); held.Payload != string(body) || msg.Header.Get(nats.MsgIdHdr) != id {
		t.Fatalf("stored payload %q under id %q, want the body under %s", held.Payload, msg.Header.Get(nats.MsgIdHdr), id)
	}
	keys, err := contracts.ParseCIVerifyKeys(testCISigner.KeyID())
	if err != nil {
		t.Fatal(err)
	}
	if verified, err := contracts.VerifyCIMessage(keys, msg.Subject, msg.Header, msg.Data); err != nil || verified.Delivery != stored {
		t.Fatalf("the stored workflow_job verifies as %+v, %v; want delivery %s", verified, err, stored)
	}
	if info, err := js.StreamInfo(bus.Stream); err != nil || info.State.Msgs != 0 {
		t.Fatalf("the notification stream holds %+v (%v), want no CI event", info, err)
	}

	testnats.FillStream(t, js, topology.CIEventsStream, "notifications.ci.fill")
	before, err := js.StreamInfo(topology.CIEventsStream)
	if err != nil {
		t.Fatal(err)
	}
	full := postWorkflowJob(handler, testDelivery("full"), workflowJobBody("completed"))
	if full.Code != http.StatusServiceUnavailable || full.Header().Get("Retry-After") != "1" || !strings.HasPrefix(full.Body.String(), StreamFullPrefix) {
		t.Fatalf("into the full CI stream: status = %d, Retry-After %q, body %q; want 503, 1 and the full-stream text", full.Code, full.Header().Get("Retry-After"), full.Body.String())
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
	if rec := postWorkflowJob(handler, testDelivery("no-stream"), body); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("with no CI stream: status = %d %q, want 503", rec.Code, rec.Body.String())
	}
	if text := scraped(registry); !strings.Contains(text, `ci_lane{result="failed"} 1`) {
		t.Errorf("the metrics read\n%s\nwant the workflow_job with no CI stream counted failed", text)
	}
}
