package webhook

import (
	"net/http"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/topology"
)

// The route answers a workflow_job 2xx only for a positive sequence on the expected stream,
// ENVOY_CI_EVENTS (dispatch://INFRA-3663/artifact/plan-md, "GitHub events and recovery", item 2:
// "Require the expected stream and positive sequence before HTTP success. ... No silent 200.").
// With no CI stream on the hub, a core NATS responder on the CI subject that answers with an
// acknowledgement naming another stream at a positive sequence is no copy ENVOY_CI_EVENTS holds:
// the route answers it 503 and counts it failed, as it answers an acknowledgement with no sequence.
func TestAnAcknowledgementNamingAnotherStreamIsAnsweredNo2xx(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	client, err := connectOwningStream(t, []string{url}, bus.WithStreamMaxBytes(1<<20))
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	responder := testnats.Connect(t, url)
	t.Cleanup(responder.Close)
	ack := `{"stream":"` + bus.Stream + `","seq":7}`
	answered := make(chan string, 4)
	if _, err := responder.Subscribe(contracts.CITopicPrefix+">", func(m *nats.Msg) {
		if err := m.Respond([]byte(ack)); err == nil {
			answered <- m.Header.Get(nats.ExpectedStreamHdr)
		}
	}); err != nil {
		t.Fatalf("subscribe the responder: %v", err)
	}
	if err := responder.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the responder: %v", err)
	}
	registry := metrics.New()
	handler := GitHubHandler("s", "@legion", "", client, &mockRecorder{}, NewBodyBudget(DefaultBodyBudget, nil), WithCILane(client, registry.NewCounter("ci_lane", "test")))

	rec := postWorkflowJob(handler, "72d3162e-cc78-11e3-81ab-4c9367dc0958", workflowJobBody("queued"))
	if expected := testwait.Receive(t, "the responder's answer to the CI publish", (<-chan string)(answered)); expected != topology.CIEventsStream {
		t.Fatalf("the publish expected stream %q, want %s", expected, topology.CIEventsStream)
	}
	if rec.Code < http.StatusMultipleChoices {
		t.Errorf("an acknowledgement from %s at sequence 7, with no %s on the hub: status %d %q, want 503", bus.Stream, topology.CIEventsStream, rec.Code, rec.Body.String())
	}
	if text := scraped(registry); !strings.Contains(text, `ci_lane{result="failed"} 1`) {
		t.Errorf("the metrics read\n%s\nwant the delivery counted failed", text)
	}
}
