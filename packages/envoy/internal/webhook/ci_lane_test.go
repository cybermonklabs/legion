package webhook

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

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

type ciLaneRig struct {
	client   *bus.Client
	js       nats.JetStreamContext
	handler  http.Handler
	registry *metrics.Registry
}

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
	if _, err := js.AddStream(&nats.StreamConfig{
		Name: "ENVOY_CI_RECEIPTS", Subjects: []string{"envoy.ci.receipts.>"}, MaxAge: 72 * time.Hour,
		Duplicates: 72 * time.Hour, Retention: nats.LimitsPolicy, Discard: nats.DiscardNew, DenyDelete: true,
	}); err != nil {
		t.Fatal(err)
	}
	if change != nil {
		config := ciEventsRow(t).Config()
		config.Replicas = 1
		change(&config)
		if _, err := js.AddStream(&config, testnats.MaxWait(t)); err != nil {
			t.Fatalf("make %s: %v", config.Name, err)
		}
	}
	registry := metrics.New()
	options := append([]GitHubOption{WithCILane(client, registry.NewCounter(ciLaneCounter, "test")), WithStatusApp(ciCopyStatusApp), WithCISessionFollowers(alwaysFollowCI)}, extra...)
	handler := GitHubHandler("s", "@legion", "", client, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), options...)
	return &ciLaneRig{client: client, js: js, handler: handler, registry: registry}
}

func smallStream(config *nats.StreamConfig) { config.MaxBytes = 1 << 20 }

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

func recordedJob(t *testing.T, action string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "scripts", "fixtures", "github", "recorded", "workflow_job-"+action+".json"))
	if err != nil {
		t.Fatalf("read the recorded workflow_job %s: %v", action, err)
	}
	return raw
}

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

func runVariant(t *testing.T, body []byte, change func(body, run map[string]any)) []byte {
	t.Helper()
	return bodyVariant(t, body, func(decoded map[string]any) {
		run, ok := decoded["workflow_run"].(map[string]any)
		if !ok {
			t.Fatal("the body holds no workflow_run object")
		}
		change(decoded, run)
	})
}

func pullRequestRun(t *testing.T) []byte {
	t.Helper()
	return runVariant(t, recordedRun(t, "completed"), func(_, run map[string]any) {
		run["event"], run["pull_requests"] = "pull_request", []any{map[string]any{"number": 7}}
	})
}

func forkPullRequestRun(t *testing.T) []byte {
	t.Helper()
	return runVariant(t, pullRequestRun(t), func(_, run map[string]any) {
		run["head_repository"] = map[string]any{"full_name": "example-fork/octo-repo"}
	})
}

func mergeGroupRun(t *testing.T) []byte {
	t.Helper()
	return runVariant(t, recordedRun(t, "completed"), func(_, run map[string]any) {
		run["event"], run["pull_requests"] = "merge_group", []any{}
		run["head_branch"] = "gh-readonly-queue/master/pr-7-" + strings.Repeat("ab", 20)
	})
}

func ciResultsRun(t *testing.T) []byte {
	t.Helper()
	return runVariant(t, pullRequestRun(t), func(_, run map[string]any) { run["path"] = contracts.CIResultsPath })
}

func githubLaneTopics(t *testing.T, delivery string, body []byte) []string {
	t.Helper()
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatal(err)
	}
	var topics []string
	for _, item := range contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{Event: contracts.GithubWorkflowRun, Delivery: delivery, Body: payload, EventID: "e", TraceID: "t"}, "@legion") {
		topics = append(topics, item.Topic)
	}
	return topics
}

func (r *ciLaneRig) notificationSubjects(t *testing.T) []string {
	t.Helper()
	var subjects []string
	for _, msg := range r.notificationMessages(t) {
		subjects = append(subjects, msg.Subject)
	}
	return subjects
}

func (r *ciLaneRig) post(t *testing.T, event, delivery string, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	return serveSigned(r.handler, event, delivery, body, "", "")
}

func (r *ciLaneRig) messages(t *testing.T) []*nats.RawStreamMsg {
	t.Helper()
	return r.streamMessages(t, topology.CIEventsStream)
}

func (r *ciLaneRig) streamMessages(t *testing.T, stream string) []*nats.RawStreamMsg {
	t.Helper()
	info, err := r.js.StreamInfo(stream, testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("read %s: %v", stream, err)
	}
	var held []*nats.RawStreamMsg
	for seq := info.State.FirstSeq; info.State.Msgs > 0 && seq <= info.State.LastSeq; seq++ {
		msg, err := r.js.GetMsg(stream, seq, testnats.MaxWait(t))
		if err != nil {
			t.Fatalf("read message %d of %s: %v", seq, stream, err)
		}
		held = append(held, msg)
	}
	return held
}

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

func envelopeOf(t *testing.T, msg *nats.RawStreamMsg) contracts.Envelope {
	t.Helper()
	var item contracts.Envelope
	if err := json.Unmarshal(msg.Data, &item); err != nil {
		t.Fatalf("decode the message at %d: %v", msg.Sequence, err)
	}
	return item
}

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

func TestEveryRunIsStoredWhetherItNamesAPullRequestOrNot(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name       string
		body       []byte
		githubLane bool
	}{
		{"the documented completed run", recordedRun(t, "completed"), true},
		{"a merge queue's run", mergeGroupRun(t), true},
		{"a pull request's run of the repository's own head", pullRequestRun(t), true},
		{"a pull request's run of a fork's head", forkPullRequestRun(t), false},
		{"a CI-results run of a pull request", ciResultsRun(t), true},
	} {
		t.Run(run.name, func(t *testing.T) {
			t.Parallel()
			rig := newCILaneRig(t, smallStream)
			delivery := uuid.NewString()
			want := githubLaneTopics(t, delivery, run.body)
			if (len(want) > 0) != run.githubLane {
				t.Fatalf("contracts.GithubEnvelopes gives %q for the body, want GitHub-lane envelopes: %t", want, run.githubLane)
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

func TestAWorkflowRunTheLaneCannotStoreIsAnswered5xxAfterItsGitHubLaneEnvelopes(t *testing.T) {
	t.Parallel()
	rig := newCILaneRig(t, nil)
	body, delivery := recordedRun(t, "completed"), uuid.NewString()
	want := githubLaneTopics(t, delivery, body)
	if len(want) == 0 {
		t.Fatal("contracts.GithubEnvelopes gives the documented completed run no envelope; the test needs one")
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
	if rec := rig.post(t, contracts.GithubWorkflowRun, delivery, body); rec.Code != http.StatusOK {
		t.Fatalf("the redelivery: status = %d %q, want 200", rec.Code, rec.Body.String())
	}
	if held := rig.messages(t); len(held) != 1 {
		t.Fatalf("%s holds %d messages after the redelivery, want one", topology.CIEventsStream, len(held))
	}
	if got := rig.notificationSubjects(t); !slices.Equal(got, want) {
		t.Errorf("after the redelivery %s holds %q, want one copy of each of %q", bus.Stream, got, want)
	}
}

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
