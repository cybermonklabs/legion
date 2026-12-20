package webhook

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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
// row changed by change, or none when change is nil. Its route has the CI lane and the copies of CI
// deliveries on (WithCICopies), takes a status's copy from ciCopyStatusApp's webhook, and then takes
// extra, which can turn either off.
func newCILaneRig(t *testing.T, change func(*nats.StreamConfig), extra ...GitHubOption) *ciLaneRig {
	t.Helper()
	return newCILaneRigOn(t, testnats.URL(t), change, extra...)
}

func newCILaneRigOn(t *testing.T, url string, change func(*nats.StreamConfig), extra ...GitHubOption) *ciLaneRig {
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
	options := append([]GitHubOption{WithCILane(client, registry.NewCounter(ciLaneCounter, "test")), WithCICopies(true), WithStatusApp(ciCopyStatusApp)}, extra...)
	handler := GitHubHandler("s", "@legion", "", client, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), options...)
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

// ciEventsLoad is the CI events row's load of kind.
func ciEventsLoad(t *testing.T, kind string) topology.Load {
	t.Helper()
	if limit := ciEventsRow(t).Limit; limit != nil {
		for _, load := range limit.Loads {
			if load.Kind == kind {
				return load
			}
		}
	}
	t.Fatalf("the topology table's row %s sizes no load of %s", topology.CIEventsStream, kind)
	return topology.Load{}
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

// recordedRun is a workflow_run delivery of action, compact as GitHub sends a body: GitHub's
// documented example of requested or completed, and for in_progress the requested example with
// its action and its run's status in_progress, as GitHub documents no in_progress example.
func recordedRun(t *testing.T, action string) []byte {
	t.Helper()
	name := action
	if action == "in_progress" {
		name = "requested"
	}
	raw, err := os.ReadFile(filepath.Join("..", "..", "scripts", "fixtures", "github", "recorded", "workflow_run-"+name+".json"))
	if err != nil {
		t.Fatalf("read the recorded workflow_run %s: %v", name, err)
	}
	if action == "in_progress" {
		return runVariant(t, raw, func(body, run map[string]any) {
			body["action"], run["status"] = "in_progress", "in_progress"
		})
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, raw); err != nil {
		t.Fatalf("compact the recorded workflow_run %s: %v", name, err)
	}
	return compact.Bytes()
}

// runVariant is body, a workflow_run delivery, with change applied to it and to its run, encoded
// again.
func runVariant(t *testing.T, body []byte, change func(body, run map[string]any)) []byte {
	t.Helper()
	var decoded map[string]any
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatal(err)
	}
	run, ok := decoded["workflow_run"].(map[string]any)
	if !ok {
		t.Fatal("the body holds no workflow_run object")
	}
	change(decoded, run)
	encoded, err := json.Marshal(decoded)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

// pullRequestRun is the documented completed run as a pull request's run: event pull_request,
// and pull request 7 in its pull_requests.
func pullRequestRun(t *testing.T) []byte {
	t.Helper()
	return runVariant(t, recordedRun(t, "completed"), func(_, run map[string]any) {
		run["event"], run["pull_requests"] = "pull_request", []any{map[string]any{"number": 7}}
	})
}

// mergeGroupRun is the documented completed run as a merge queue's run, which names no pull
// request: event merge_group on the queue's branch for pull request 7.
func mergeGroupRun(t *testing.T) []byte {
	t.Helper()
	return runVariant(t, recordedRun(t, "completed"), func(_, run map[string]any) {
		run["event"], run["pull_requests"] = "merge_group", []any{}
		run["head_branch"] = "gh-readonly-queue/master/pr-7-" + strings.Repeat("ab", 20)
	})
}

// ciResultsRun is pullRequestRun as a run of the CI-results workflow.
func ciResultsRun(t *testing.T) []byte {
	t.Helper()
	return runVariant(t, pullRequestRun(t), func(_, run map[string]any) { run["path"] = contracts.CIResultsPath })
}

// githubLaneTopics are the topics GitHub's lane publishes a workflow_run body on, in order: those
// contracts.GithubEnvelopes gives, then the run's copy's (contracts.GithubCICopy), which every run
// has.
func githubLaneTopics(t *testing.T, delivery string, body []byte) []string {
	t.Helper()
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatal(err)
	}
	input := contracts.GithubEnvelopeInput{Event: contracts.GithubWorkflowRun, Delivery: delivery, Body: payload, EventID: "e", TraceID: "t"}
	var topics []string
	for _, item := range contracts.GithubEnvelopes(input, "@legion") {
		topics = append(topics, item.Topic)
	}
	copied, ok := contracts.GithubCICopy(input, body)
	if !ok {
		t.Fatal("contracts.GithubCICopy gives the run no copy")
	}
	return append(topics, copied.Topic)
}

// notificationSubjects are the subjects of the messages the notification stream holds, oldest
// first.
func (r *ciLaneRig) notificationSubjects(t *testing.T) []string {
	t.Helper()
	info, err := r.js.StreamInfo(bus.Stream, testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("read %s: %v", bus.Stream, err)
	}
	var subjects []string
	for seq := info.State.FirstSeq; info.State.Msgs > 0 && seq <= info.State.LastSeq; seq++ {
		msg, err := r.js.GetMsg(bus.Stream, seq, testnats.MaxWait(t))
		if err != nil {
			t.Fatalf("read message %d of %s: %v", seq, bus.Stream, err)
		}
		subjects = append(subjects, msg.Subject)
	}
	return subjects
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

// counted is the counter's value for event, action and result.
func (r *ciLaneRig) counted(event, action, result string) int {
	want := ciLaneCounter + `{event="` + event + `",action="` + action + `",result="` + result + `"} `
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

// Each workflow_job delivery, of every action, is stored on the CI events stream once, on its
// repository's CI-lane subject, under GitHub's delivery GUID as its message id, with GitHub's body
// byte for byte in the envelope's payload, and is answered 200 and counted stored under its action.
func TestEveryWorkflowJobActionIsStoredOnceUnderItsDeliveryGUID(t *testing.T) {
	t.Parallel()
	rig := newCILaneRig(t, smallStream)
	actions := []string{"queued", "waiting", "in_progress", "completed"}
	bodies := map[string][]byte{}
	for _, action := range actions {
		body, delivery := recordedJob(t, action), uuid.NewString()
		bodies[delivery] = body
		if rec := rig.post(t, contracts.GithubWorkflowJob, delivery, body); rec.Code != http.StatusOK {
			t.Fatalf("%s: status = %d %q, want 200", action, rec.Code, rec.Body.String())
		}
		if got := rig.counted(contracts.GithubWorkflowJob, action, "stored"); got != 1 {
			t.Errorf("%s: counted %d stored, want 1:\n%s", action, got, rig.registry.Text(ciLaneCounter))
		}
	}
	held := rig.messages(t)
	if len(held) != len(actions) {
		t.Fatalf("%s holds %d messages, want one for each of the %d deliveries", topology.CIEventsStream, len(held), len(actions))
	}
	for _, msg := range held {
		delivery := msg.Header.Get(nats.MsgIdHdr)
		body, sent := bodies[delivery]
		item := envelopeOf(t, msg)
		if !sent || !bytes.Equal([]byte(item.Payload), body) || item.SourceEventID != delivery || msg.Subject != item.Topic || !strings.HasPrefix(item.Topic, contracts.CITopicPrefix) {
			t.Errorf("the message at %d is on %s under id %q with delivery %q, want a sent delivery's body whole on its CI-lane topic under its GUID", msg.Sequence, msg.Subject, delivery, item.SourceEventID)
		}
		delete(bodies, delivery)
	}
}

// A workflow_job the lane cannot store, of any action, is answered 5xx, so GitHub's redelivery can
// send it again: with no CI events stream on the hub, and with a stream that refuses the message.
func TestAWorkflowJobTheLaneCannotStoreIsAnswered5xx(t *testing.T) {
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
		for _, action := range []string{"queued", "waiting", "in_progress", "completed"} {
			t.Run(row.name+"/"+action, func(t *testing.T) {
				t.Parallel()
				rig := newCILaneRig(t, row.change)
				rec := rig.post(t, contracts.GithubWorkflowJob, uuid.NewString(), recordedJob(t, action))
				if rec.Code < 500 {
					t.Fatalf("status = %d %q, want 5xx", rec.Code, rec.Body.String())
				}
				if got := rig.counted(contracts.GithubWorkflowJob, action, "failed"); got != 1 {
					t.Errorf("counted %d failed, want 1:\n%s", got, rig.registry.Text(ciLaneCounter))
				}
			})
		}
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
	if stored, duplicate := rig.counted(contracts.GithubWorkflowJob, "completed", "stored"), rig.counted(contracts.GithubWorkflowJob, "completed", "duplicate"); stored != 1 || duplicate != 1 {
		t.Errorf("counted %d stored and %d duplicate, want one of each", stored, duplicate)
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
	if got := rig.counted(contracts.GithubWorkflowJob, "completed", "marker"); got != 1 {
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
	if size := ciEventsLoad(t, contracts.GithubWorkflowJob).Size.Value; size != strconv.FormatUint(info.State.Bytes, 10) || info.State.Msgs != 1 {
		t.Fatalf("the stream holds %d bytes in %d messages; the row's workflow_job size reading is %s, want the bytes of the one message", info.State.Bytes, info.State.Msgs, size)
	}
}

// Each workflow_run delivery, of every action, requested, in_progress and completed, is stored on
// the CI events stream once, on its repository's workflow_run subject, under GitHub's delivery
// GUID as its message id, with GitHub's body byte for byte in the envelope's payload, and is
// answered 200 and counted stored under its event and action.
func TestEveryWorkflowRunActionIsStoredOnceUnderItsDeliveryGUID(t *testing.T) {
	t.Parallel()
	rig := newCILaneRig(t, smallStream)
	actions := []string{"requested", "in_progress", "completed"}
	bodies := map[string][]byte{}
	for _, action := range actions {
		body, delivery := recordedRun(t, action), uuid.NewString()
		bodies[delivery] = body
		if rec := rig.post(t, contracts.GithubWorkflowRun, delivery, body); rec.Code != http.StatusOK {
			t.Fatalf("%s: status = %d %q, want 200", action, rec.Code, rec.Body.String())
		}
		if got := rig.counted(contracts.GithubWorkflowRun, action, "stored"); got != 1 {
			t.Errorf("%s: counted %d stored under workflow_run, want 1:\n%s", action, got, rig.registry.Text(ciLaneCounter))
		}
	}
	held := rig.messages(t)
	if len(held) != len(actions) {
		t.Fatalf("%s holds %d messages, want one for each of the %d deliveries", topology.CIEventsStream, len(held), len(actions))
	}
	for _, msg := range held {
		delivery := msg.Header.Get(nats.MsgIdHdr)
		body, sent := bodies[delivery]
		item := envelopeOf(t, msg)
		if !sent || !bytes.Equal([]byte(item.Payload), body) || item.SourceEventID != delivery || msg.Subject != item.Topic ||
			msg.Subject != contracts.GithubCISubject("scrubbed-login-1", "octo-repo", contracts.GithubWorkflowRun) {
			t.Errorf("the message at %d is on %s under id %q with delivery %q, want a sent delivery's body whole on its repository's workflow_run subject under its GUID", msg.Sequence, msg.Subject, delivery, item.SourceEventID)
		}
		delete(bodies, delivery)
	}
}

// Every run is stored on the CI lane, whether it names a pull request or not: the documented
// completed run, a merge queue's run, a pull request's run and a CI-results run of a pull request
// each leave one message there. The GitHub lane publishes each as it did without the CI lane: the
// envelopes contracts.GithubEnvelopes gives, so none for a pull request's run, then the run's copy.
func TestEveryRunIsStoredWhetherItNamesAPullRequestOrNot(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name       string
		body       []byte
		githubLane bool
	}{
		{"the documented completed run", recordedRun(t, "completed"), true},
		{"a merge queue's run", mergeGroupRun(t), true},
		{"a pull request's run", pullRequestRun(t), false},
		{"a CI-results run of a pull request", ciResultsRun(t), true},
	} {
		t.Run(run.name, func(t *testing.T) {
			t.Parallel()
			rig := newCILaneRig(t, smallStream)
			delivery := uuid.NewString()
			want := githubLaneTopics(t, delivery, run.body)
			if (len(want) > 1) != run.githubLane {
				t.Fatalf("GitHub's lane takes %q for the body, want envelopes beside the copy: %t", want, run.githubLane)
			}
			if rec := rig.post(t, contracts.GithubWorkflowRun, delivery, run.body); rec.Code != http.StatusOK {
				t.Fatalf("status = %d %q, want 200", rec.Code, rec.Body.String())
			}
			held := rig.messages(t)
			if len(held) != 1 || held[0].Header.Get(nats.MsgIdHdr) != delivery || envelopeOf(t, held[0]).Payload != string(run.body) || !strings.HasSuffix(held[0].Subject, "."+contracts.GithubWorkflowRun) {
				t.Fatalf("%s holds %d messages, want the one run whole under its delivery on its workflow_run subject", topology.CIEventsStream, len(held))
			}
			if got := rig.notificationSubjects(t); !slices.Equal(got, want) {
				t.Errorf("%s holds %q, want the GitHub lane's %q", bus.Stream, got, want)
			}
		})
	}
}

// A workflow_run the lane cannot store is answered 5xx after the GitHub lane has stored its
// envelopes, so a failure of the CI lane holds back nothing the GitHub lane's readers take. GitHub's
// redelivery, once the stream is there, is answered 200 and stored once on the lane, and its
// GitHub-lane envelopes are duplicates the notification stream drops, so it holds one copy of each.
func TestAWorkflowRunTheLaneCannotStoreIsAnswered5xxAfterItsGitHubLaneEnvelopes(t *testing.T) {
	logged := captureDatedLog(t)
	rig := newCILaneRig(t, nil)
	body, delivery := recordedRun(t, "completed"), uuid.NewString()
	want := githubLaneTopics(t, delivery, body)
	if len(want) < 2 {
		t.Fatal("contracts.GithubEnvelopes gives the documented completed run no envelope beside its copy; the test needs one")
	}
	if rec := rig.post(t, contracts.GithubWorkflowRun, delivery, body); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("with no %s: status = %d %q, want 503", topology.CIEventsStream, rec.Code, rec.Body.String())
	}
	if got := rig.counted(contracts.GithubWorkflowRun, "completed", "failed"); got != 1 {
		t.Errorf("counted %d failed under workflow_run, want 1:\n%s", got, rig.registry.Text(ciLaneCounter))
	}
	if got := rig.notificationSubjects(t); !slices.Equal(got, want) {
		t.Fatalf("after the 503 %s holds %q, want the GitHub lane's %q", bus.Stream, got, want)
	}

	config := ciEventsRow(t).Config()
	config.Replicas = 1
	smallStream(&config)
	if _, err := rig.js.AddStream(&config, testnats.MaxWait(t)); err != nil {
		t.Fatalf("make %s: %v", config.Name, err)
	}
	logged.Reset()
	if rec := rig.post(t, contracts.GithubWorkflowRun, delivery, body); rec.Code != http.StatusOK {
		t.Fatalf("the redelivery: status = %d %q, want 200", rec.Code, rec.Body.String())
	}
	if held := rig.messages(t); len(held) != 1 {
		t.Fatalf("%s holds %d messages after the redelivery, want one", topology.CIEventsStream, len(held))
	}
	if got := rig.notificationSubjects(t); !slices.Equal(got, want) {
		t.Errorf("after the redelivery %s holds %q, want one copy of each of %q", bus.Stream, got, want)
	}
	published := 0
	for _, line := range loggedLines(logged) {
		if strings.Contains(line, fmt.Sprintf("github published delivery=%q", delivery)) {
			published++
			if !strings.Contains(line, " result=duplicate ") {
				t.Errorf("the redelivery logged %q, want result=duplicate", line)
			}
		}
	}
	if published != len(want) {
		t.Errorf("the redelivery logged %d github published lines, want one for each of %d envelopes:\n%s", published, len(want), logged.String())
	}
}

// A workflow_run whose envelope is past the hub's max payload, its head commit's message padded, is
// stored as one marker on its workflow_run subject that names the run and leaves the body out, and
// the delivery is answered 200 and counted as a marker.
func TestARunBodyPastTheHubsMaxPayloadIsStoredAsOneMarker(t *testing.T) {
	t.Parallel()
	rig := newCILaneRig(t, func(config *nats.StreamConfig) { config.MaxBytes = 8 << 20 })
	body := runVariant(t, recordedRun(t, "completed"), func(_, run map[string]any) {
		commit, _ := run["head_commit"].(map[string]any)
		commit["message"] = strings.Repeat("x", int(rig.client.Conn.MaxPayload()))
	})
	delivery := uuid.NewString()
	if rec := rig.post(t, contracts.GithubWorkflowRun, delivery, body); rec.Code != http.StatusOK {
		t.Fatalf("status = %d %q, want 200", rec.Code, rec.Body.String())
	}
	held := rig.messages(t)
	if len(held) != 1 || !strings.HasSuffix(held[0].Subject, "."+contracts.GithubWorkflowRun) {
		t.Fatalf("%s holds %d messages, want the one marker on the workflow_run subject", topology.CIEventsStream, len(held))
	}
	var marker contracts.GithubCIMarker
	if err := json.Unmarshal([]byte(envelopeOf(t, held[0]).Payload), &marker); err != nil || marker.Event != contracts.GithubWorkflowRun || marker.Delivery != delivery ||
		marker.ObjectID != "1000006" || marker.RunAttempt != "1" || marker.HeadSHA != "3484a3fb816e0859fd6e1cea078d76385ff50625" || marker.BodyBytes != len(body) || marker.BodyOmitted == "" {
		t.Fatalf("the stored payload is %+v (%v), want a marker of attempt 1 of the run 1000006 of delivery %s and its %d bytes", marker, err, delivery, len(body))
	}
	if got := rig.counted(contracts.GithubWorkflowRun, "completed", "marker"); got != 1 {
		t.Errorf("counted %d markers under workflow_run, want 1:\n%s", got, rig.registry.Text(ciLaneCounter))
	}
}

// The signature covers the body and not X-GitHub-Event, so a signed body sent again under the other
// CI-lane event holds no object of that event: such a delivery is refused 422 and counted refused
// under the event it named, and the lane holds nothing. The same body under its own event is
// stored, so the refusal is the event's, not the body's.
func TestACILaneBodyThatHoldsNoObjectOfItsEventIsRefused(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		body          []byte
		named, actual string
	}{
		{"a job's body sent as a run", recordedJob(t, "completed"), contracts.GithubWorkflowRun, contracts.GithubWorkflowJob},
		{"a run's body sent as a job", recordedRun(t, "completed"), contracts.GithubWorkflowJob, contracts.GithubWorkflowRun},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newCILaneRig(t, smallStream)
			if rec := rig.post(t, row.named, uuid.NewString(), row.body); rec.Code != http.StatusUnprocessableEntity {
				t.Fatalf("sent as %s: status = %d %q, want 422", row.named, rec.Code, rec.Body.String())
			}
			if got := rig.counted(row.named, "completed", "refused"); got != 1 {
				t.Errorf("counted %d refused under %s, want 1:\n%s", got, row.named, rig.registry.Text(ciLaneCounter))
			}
			if held := rig.messages(t); len(held) != 0 {
				t.Fatalf("%s holds %d messages after the refusal, first on %s, want none", topology.CIEventsStream, len(held), held[0].Subject)
			}
			if rec := rig.post(t, row.actual, uuid.NewString(), row.body); rec.Code != http.StatusOK {
				t.Fatalf("sent as %s: status = %d %q, want 200", row.actual, rec.Code, rec.Body.String())
			}
			if held := rig.messages(t); len(held) != 1 || !strings.HasSuffix(held[0].Subject, "."+row.actual) {
				t.Fatalf("%s holds %d messages after the delivery under its own event, want one on its %s subject", topology.CIEventsStream, len(held), row.actual)
			}
		})
	}
}

// ciEventsReading is the value of the reading name in topology/testdata/ci-events-readings.json,
// the readings the CI events row's byte limit is sized from.
func ciEventsReading(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "topology", "testdata", "ci-events-readings.json"))
	if err != nil {
		t.Fatalf("read the CI events readings: %v", err)
	}
	var fixture struct {
		Readings []struct{ Name, Value string } `json:"readings"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("decode the CI events readings: %v", err)
	}
	for _, reading := range fixture.Readings {
		if reading.Name == name {
			return reading.Value
		}
	}
	t.Fatalf("the CI events readings hold no %s", name)
	return ""
}

// The stream stores GitHub's documented completed workflow_run, compact as GitHub sends a body, in
// the bytes the readings name workflow_run.exampleSize, and the row's workflow_run size, a run of
// the deployment, is at least that.
func TestACompletedRunTakesItsExampleSizeOnTheStream(t *testing.T) {
	t.Parallel()
	rig := newCILaneRig(t, smallStream)
	if rec := rig.post(t, contracts.GithubWorkflowRun, uuid.NewString(), recordedRun(t, "completed")); rec.Code != http.StatusOK {
		t.Fatalf("status = %d %q, want 200", rec.Code, rec.Body.String())
	}
	info, err := rig.js.StreamInfo(topology.CIEventsStream, testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	example := ciEventsReading(t, "workflow_run.exampleSize")
	if stored := strconv.FormatUint(info.State.Bytes, 10); stored != example || info.State.Msgs != 1 {
		t.Fatalf("the stream holds %s bytes in %d messages, want the example's %s in one", stored, info.State.Msgs, example)
	}
	size, err := strconv.ParseUint(ciEventsLoad(t, contracts.GithubWorkflowRun).Size.Value, 10, 64)
	if err != nil || size < info.State.Bytes {
		t.Fatalf("the row's workflow_run size is %d (%v), want at least the example's %d", size, err, info.State.Bytes)
	}
}
