package webhook

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/topology"
)

const ciLaneCounter = "ci_lane"

// ciLaneRig is a GitHub route with the CI lane on, over a bus client of a server of the test's own,
// and that server's CI events stream as the row declares it at one copy, or none.
type ciLaneRig struct {
	client   *bus.Client
	js       nats.JetStreamContext
	handler  http.Handler
	registry *metrics.Registry
}

// newCILaneRig starts a rig on the package's shared server whose CI events stream is the declared
// row changed by change, or none when change is nil.
func newCILaneRig(t *testing.T, change func(*nats.StreamConfig)) *ciLaneRig {
	t.Helper()
	return newCILaneRigOn(t, testnats.URL(t), change)
}

// newCILaneRigOn is newCILaneRig on the server at url.
func newCILaneRigOn(t *testing.T, url string, change func(*nats.StreamConfig)) *ciLaneRig {
	t.Helper()
	client, err := connectOwningStream(t, []string{url}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect the bus: %v", err)
	}
	js := client.JS()
	if change != nil {
		config := ciEventsRow(t).Config()
		config.Replicas = 1
		change(&config)
		if _, err := js.AddStream(&config, testnats.MaxWait(t)); err != nil {
			t.Fatalf("make %s: %v", config.Name, err)
		}
	}
	registry := metrics.New()
	handler := GitHubHandler("s", "@legion", "", client, &mockRecorder{}, NewBodyBudget(DefaultBodyBudget, nil),
		WithCILane(client, registry.NewCounter(ciLaneCounter, "test")))
	return &ciLaneRig{client: client, js: js, handler: handler, registry: registry}
}

// smallStream is the declared row with a byte limit a test server holds.
func smallStream(config *nats.StreamConfig) { config.MaxBytes = 1 << 20 }

// ciEventsRow is the topology table's row of the CI events stream.
func ciEventsRow(t *testing.T) topology.Store {
	t.Helper()
	for _, store := range topology.Declared() {
		if store.Name() == topology.CIEventsStream {
			return store
		}
	}
	t.Fatalf("the topology table holds no row %s", topology.CIEventsStream)
	return topology.Store{}
}

// recordedJob is GitHub's documented workflow_job example of action, as the file holds it.
func recordedJob(t *testing.T, action string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "scripts", "fixtures", "github", "recorded", "workflow_job-"+action+".json"))
	if err != nil {
		t.Fatalf("read the recorded workflow_job %s: %v", action, err)
	}
	return raw
}

// post sends body as a signed GitHub delivery of event under delivery and returns the answer.
func (r *ciLaneRig) post(t *testing.T, event, delivery string, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/webhook/github", bytes.NewReader(body))
	req.Header.Set("X-GitHub-Delivery", delivery)
	req.Header.Set("X-GitHub-Event", event)
	req.Header.Set("X-Hub-Signature-256", githubSign("s", body))
	rec := httptest.NewRecorder()
	r.handler.ServeHTTP(rec, req)
	return rec
}

// messages are the messages the CI events stream holds, oldest first.
func (r *ciLaneRig) messages(t *testing.T) []*nats.RawStreamMsg {
	t.Helper()
	info, err := r.js.StreamInfo(topology.CIEventsStream, testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("read %s: %v", topology.CIEventsStream, err)
	}
	var held []*nats.RawStreamMsg
	for seq := info.State.FirstSeq; info.State.Msgs > 0 && seq <= info.State.LastSeq; seq++ {
		msg, err := r.js.GetMsg(topology.CIEventsStream, seq, testnats.MaxWait(t))
		if err != nil {
			t.Fatalf("read message %d of %s: %v", seq, topology.CIEventsStream, err)
		}
		held = append(held, msg)
	}
	return held
}

// counted is the counter's value for action and result.
func (r *ciLaneRig) counted(action, result string) int {
	want := ciLaneCounter + `{action="` + action + `",result="` + result + `"} `
	for line := range strings.SplitSeq(string(r.registry.Text(ciLaneCounter)), "\n") {
		if value, ok := strings.CutPrefix(line, want); ok {
			n, _ := strconv.Atoi(value)
			return n
		}
	}
	return 0
}

// envelopeOf decodes a stored message's envelope.
func envelopeOf(t *testing.T, msg *nats.RawStreamMsg) contracts.Envelope {
	t.Helper()
	var item contracts.Envelope
	if err := json.Unmarshal(msg.Data, &item); err != nil {
		t.Fatalf("decode the message at %d: %v", msg.Sequence, err)
	}
	return item
}

// A completed workflow_job is stored on the CI events stream once, on its repository's CI-lane
// subject, under GitHub's delivery GUID as its message id, with GitHub's body byte for byte in the
// envelope's payload, and is answered 200 and counted stored.
func TestACompletedWorkflowJobIsStoredUnderItsDeliveryGUID(t *testing.T) {
	t.Parallel()
	rig := newCILaneRig(t, smallStream)
	body, delivery := recordedJob(t, "completed"), uuid.NewString()
	if rec := rig.post(t, contracts.GithubWorkflowJob, delivery, body); rec.Code != http.StatusOK {
		t.Fatalf("status = %d %q, want 200", rec.Code, rec.Body.String())
	}
	held := rig.messages(t)
	if len(held) != 1 {
		t.Fatalf("%s holds %d messages, want the delivery's one", topology.CIEventsStream, len(held))
	}
	if id := held[0].Header.Get(nats.MsgIdHdr); id != delivery {
		t.Errorf("the stored message's id is %q, want the delivery GUID %q", id, delivery)
	}
	item := envelopeOf(t, held[0])
	if !bytes.Equal([]byte(item.Payload), body) || item.SourceEventID != delivery || held[0].Subject != item.Topic || !strings.HasPrefix(item.Topic, contracts.CITopicPrefix) {
		t.Errorf("the stored envelope is on %s with topic %q and delivery %q, want GitHub's body whole on its CI-lane topic", held[0].Subject, item.Topic, item.SourceEventID)
	}
	if got := rig.counted("completed", "stored"); got != 1 {
		t.Errorf("counted %d completed deliveries stored, want 1:\n%s", got, rig.registry.Text(ciLaneCounter))
	}
}

// Every action but completed is answered 200, counted under its action, and stored nowhere: a
// completed delivery carries the job's times and steps, which the others do not add to.
func TestEveryOtherWorkflowJobActionIsAnsweredAndCountedAndNotStored(t *testing.T) {
	t.Parallel()
	rig := newCILaneRig(t, smallStream)
	for _, action := range []string{"queued", "in_progress", "waiting"} {
		if rec := rig.post(t, contracts.GithubWorkflowJob, uuid.NewString(), recordedJob(t, action)); rec.Code != http.StatusOK {
			t.Fatalf("%s: status = %d %q, want 200", action, rec.Code, rec.Body.String())
		}
		if got := rig.counted(action, "skipped"); got != 1 {
			t.Errorf("%s: counted %d skipped, want 1:\n%s", action, got, rig.registry.Text(ciLaneCounter))
		}
	}
	if held := rig.messages(t); len(held) != 0 {
		t.Fatalf("%s holds %d messages, want none", topology.CIEventsStream, len(held))
	}
}

// A completed workflow_job the lane cannot store is answered 5xx, so GitHub's redelivery can send
// it again: with no CI events stream on the hub, and with a stream that refuses the message.
func TestACompletedWorkflowJobTheLaneCannotStoreIsAnswered5xx(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		change func(*nats.StreamConfig)
	}{
		{"no stream", nil},
		{"a stream that refuses the message", func(config *nats.StreamConfig) {
			smallStream(config)
			config.MaxMsgSize = 1024
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newCILaneRig(t, row.change)
			rec := rig.post(t, contracts.GithubWorkflowJob, uuid.NewString(), recordedJob(t, "completed"))
			if rec.Code < 500 {
				t.Fatalf("status = %d %q, want 5xx", rec.Code, rec.Body.String())
			}
			if got := rig.counted("completed", "failed"); got != 1 {
				t.Errorf("counted %d failed, want 1:\n%s", got, rig.registry.Text(ciLaneCounter))
			}
		})
	}
}

// The same delivery sent again within the stream's duplicate window leaves one message, and both
// sends are answered 200.
func TestADeliverySentAgainWithinTheWindowLeavesOneMessage(t *testing.T) {
	t.Parallel()
	rig := newCILaneRig(t, smallStream)
	body, delivery := recordedJob(t, "completed"), uuid.NewString()
	for range 2 {
		if rec := rig.post(t, contracts.GithubWorkflowJob, delivery, body); rec.Code != http.StatusOK {
			t.Fatalf("status = %d %q, want 200", rec.Code, rec.Body.String())
		}
	}
	if held := rig.messages(t); len(held) != 1 {
		t.Fatalf("%s holds %d messages, want one", topology.CIEventsStream, len(held))
	}
	if stored, duplicate := rig.counted("completed", "stored"), rig.counted("completed", "duplicate"); stored != 1 || duplicate != 1 {
		t.Errorf("counted %d stored and %d duplicate, want one of each", stored, duplicate)
	}
}

// A full stream drops its oldest message to take a new one: every delivery is answered 200, and
// the stream no longer holds the first.
func TestAFullCILaneDropsItsOldestMessage(t *testing.T) {
	t.Parallel()
	rig := newCILaneRig(t, func(config *nats.StreamConfig) { config.MaxBytes = 64 << 10 })
	body := recordedJob(t, "completed")
	first := uuid.NewString()
	for i := range 12 {
		delivery := uuid.NewString()
		if i == 0 {
			delivery = first
		}
		if rec := rig.post(t, contracts.GithubWorkflowJob, delivery, body); rec.Code != http.StatusOK {
			t.Fatalf("delivery %d: status = %d %q, want 200", i, rec.Code, rec.Body.String())
		}
	}
	held := rig.messages(t)
	if len(held) == 0 || len(held) >= 12 {
		t.Fatalf("%s holds %d messages, want fewer than the 12 sent and at least one", topology.CIEventsStream, len(held))
	}
	if held[0].Header.Get(nats.MsgIdHdr) == first {
		t.Errorf("the full stream still holds the first delivery")
	}
}

// A body whose envelope is past the hub's max payload is stored as one marker envelope that names
// the delivery and leaves the body out, and the delivery is answered 200.
func TestABodyPastTheHubsMaxPayloadIsStoredAsOneMarker(t *testing.T) {
	t.Parallel()
	rig := newCILaneRig(t, func(config *nats.StreamConfig) { config.MaxBytes = 8 << 20 })
	var job map[string]any
	if err := json.Unmarshal(recordedJob(t, "completed"), &job); err != nil {
		t.Fatal(err)
	}
	maxPayload := rig.client.Conn.MaxPayload()
	job["padding"] = strings.Repeat("x", int(maxPayload))
	body, err := json.Marshal(job)
	if err != nil {
		t.Fatal(err)
	}
	delivery := uuid.NewString()
	if rec := rig.post(t, contracts.GithubWorkflowJob, delivery, body); rec.Code != http.StatusOK {
		t.Fatalf("status = %d %q, want 200", rec.Code, rec.Body.String())
	}
	held := rig.messages(t)
	if len(held) != 1 {
		t.Fatalf("%s holds %d messages, want the one marker", topology.CIEventsStream, len(held))
	}
	var marker contracts.GithubCIMarker
	if err := json.Unmarshal([]byte(envelopeOf(t, held[0]).Payload), &marker); err != nil || marker.Delivery != delivery || marker.BodyBytes != len(body) || marker.BodyOmitted == "" {
		t.Fatalf("the stored payload is %+v (%v), want a marker of delivery %s and its %d bytes", marker, err, delivery, len(body))
	}
	if got := rig.counted("completed", "marker"); got != 1 {
		t.Errorf("counted %d markers, want 1:\n%s", got, rig.registry.Text(ciLaneCounter))
	}
}

// The marker threshold is the connected hub's max payload as the server announces it: a body of
// 100 KiB is stored as a marker on a hub that takes 64 KiB, and whole on one that takes the
// default 1 MiB.
func TestTheMarkerThresholdIsTheConnectedHubsMaxPayload(t *testing.T) {
	t.Parallel()
	var job map[string]any
	if err := json.Unmarshal(recordedJob(t, "completed"), &job); err != nil {
		t.Fatal(err)
	}
	job["padding"] = strings.Repeat("x", 100<<10)
	body, err := json.Marshal(job)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name, config string
		maxPayload   int64
		marker       bool
	}{
		{"a hub of 64 KiB", "host: 127.0.0.1\nmax_payload: 65536\n", 64 << 10, true},
		{"a hub of the default 1 MiB", "host: 127.0.0.1\n", 1 << 20, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			_, url := testnats.StartConfig(t, row.config, []string{"-js"}, true)
			rig := newCILaneRigOn(t, url, smallStream)
			if got := rig.client.Conn.MaxPayload(); got != row.maxPayload {
				t.Fatalf("the hub announces a max payload of %d, want %d", got, row.maxPayload)
			}
			if rec := rig.post(t, contracts.GithubWorkflowJob, uuid.NewString(), body); rec.Code != http.StatusOK {
				t.Fatalf("status = %d %q, want 200", rec.Code, rec.Body.String())
			}
			held := rig.messages(t)
			if len(held) != 1 {
				t.Fatalf("%s holds %d messages, want one", topology.CIEventsStream, len(held))
			}
			payload := envelopeOf(t, held[0]).Payload
			var marker contracts.GithubCIMarker
			isMarker := json.Unmarshal([]byte(payload), &marker) == nil && marker.BodyOmitted != ""
			if isMarker != row.marker {
				t.Fatalf("the stored payload is a marker: %t, want %t (%d bytes stored)", isMarker, row.marker, len(held[0].Data))
			}
			if !row.marker && payload != string(body) {
				t.Fatalf("the stored payload differs from the %d-byte body GitHub sent", len(body))
			}
		})
	}
}

// A delivery id that is no GUID is refused 422 before anything is published: the body's signature
// does not cover X-GitHub-Delivery, and the stream keys each delivery by GitHub's GUID.
func TestADeliveryIDThatIsNoGUIDIsRefusedAndNotStored(t *testing.T) {
	t.Parallel()
	rig := newCILaneRig(t, smallStream)
	if rec := rig.post(t, contracts.GithubWorkflowJob, "not-a-guid", recordedJob(t, "completed")); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d %q, want 422", rec.Code, rec.Body.String())
	}
	if held := rig.messages(t); len(held) != 0 {
		t.Fatalf("%s holds %d messages, want none", topology.CIEventsStream, len(held))
	}
}

// The stream stores a completed workflow_job of GitHub's documented example, compact as GitHub
// sends a body, in the bytes the row's byte limit takes as its size, so the limit is sized from
// what this route stores.
func TestACompletedJobTakesTheRowsSizeOnTheStream(t *testing.T) {
	t.Parallel()
	rig := newCILaneRig(t, smallStream)
	var compact bytes.Buffer
	if err := json.Compact(&compact, recordedJob(t, "completed")); err != nil {
		t.Fatal(err)
	}
	if rec := rig.post(t, contracts.GithubWorkflowJob, uuid.NewString(), compact.Bytes()); rec.Code != http.StatusOK {
		t.Fatalf("status = %d %q, want 200", rec.Code, rec.Body.String())
	}
	info, err := rig.js.StreamInfo(topology.CIEventsStream, testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if limit := ciEventsRow(t).Limit; limit == nil || limit.Size.Value != strconv.FormatUint(info.State.Bytes, 10) || info.State.Msgs != 1 {
		t.Fatalf("the stream holds %d bytes in %d messages; the row's size reading is %+v, want the bytes of the one message", info.State.Bytes, info.State.Msgs, limit)
	}
}
