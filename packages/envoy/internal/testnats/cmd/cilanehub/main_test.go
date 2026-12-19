package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/topology"
)

func TestMain(m *testing.M) { os.Exit(testnats.Main(m)) }

// testLane is a test account's CI lane, topology.CIEventsStream on its subjects with the
// stream's two-minute duplicate window, and the directory and -sent file of what the test sent.
type testLane struct {
	t      *testing.T
	js     jetstream.JetStream
	bodies string
	sent   string
}

func newTestLane(t *testing.T) *testLane {
	t.Helper()
	conn := testnats.Connect(t, testnats.URL(t))
	t.Cleanup(conn.Close)
	js, err := jetstream.New(conn, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.CreateStream(testnats.Context(t), jetstream.StreamConfig{
		Name: topology.CIEventsStream, Subjects: []string{topology.CIEventsSubjects},
		Storage: jetstream.FileStorage, Duplicates: 2 * time.Minute, MaxBytes: 64 << 20,
	}); err != nil {
		t.Fatalf("make %s: %v", topology.CIEventsStream, err)
	}
	dir := t.TempDir()
	return &testLane{t: t, js: js, bodies: filepath.Join(dir, "bodies"), sent: filepath.Join(dir, "sent.jsonl")}
}

// testDelivery is one GitHub delivery of a kind the test made: its delivery id, its body's file
// name less .json, and the body.
type testDelivery struct {
	kind, guid, file string
	body             []byte
}

// body writes the n-th body of kind into the lane's bodies directory and returns its delivery.
func (l *testLane) body(kind string, n int) testDelivery {
	l.t.Helper()
	return l.bodyOf(kind, n, fmt.Appendf(nil, `{"action":"completed","repository":{"full_name":"octo/repo"},%q:{"id":%d}}`, kind, n))
}

// bodyOf writes body as the n-th body of kind into the lane's bodies directory and returns its
// delivery.
func (l *testLane) bodyOf(kind string, n int, body []byte) testDelivery {
	l.t.Helper()
	if err := os.MkdirAll(l.bodies, 0o755); err != nil {
		l.t.Fatal(err)
	}
	file := fmt.Sprintf("%s-%d", kind, n)
	d := testDelivery{kind: kind, guid: uuid.NewSHA1(uuid.NameSpaceURL, []byte(file)).String(), file: file, body: body}
	if err := os.WriteFile(filepath.Join(l.bodies, d.file+".json"), d.body, 0o644); err != nil {
		l.t.Fatal(err)
	}
	return d
}

// send records d as sent and answered 200, in the replay's -sent form; redelivery marks a second
// send under the same delivery id.
func (l *testLane) send(d testDelivery, redelivery bool) { l.sendAnswered(d, 200, redelivery) }

// sendAnswered records d as sent and answered status.
func (l *testLane) sendAnswered(d testDelivery, status int, redelivery bool) {
	l.t.Helper()
	line, err := json.Marshal(sentLine{Class: d.kind, Event: d.kind, Action: "completed", GUID: d.guid, File: d.file, Status: status, Redelivery: redelivery, SHA256: sha(d.body)})
	if err != nil {
		l.t.Fatal(err)
	}
	f, err := os.OpenFile(l.sent, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		l.t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.Write(append(line, '\n')); err != nil {
		l.t.Fatal(err)
	}
}

// store publishes d's CI-lane envelope, the one contracts.GithubCIEnvelope gives, under msgID, as
// the listener publishes a delivery under its GUID.
func (l *testLane) store(d testDelivery, msgID string) {
	l.t.Helper()
	l.storeWith(msgID, l.envelope(d, msgID))
}

// envelope is the envelope the listener publishes for d under msgID.
func (l *testLane) envelope(d testDelivery, msgID string) contracts.Envelope {
	l.t.Helper()
	var body map[string]any
	if err := json.Unmarshal(d.body, &body); err != nil {
		l.t.Fatal(err)
	}
	return contracts.GithubCIEnvelope(contracts.GithubEnvelopeInput{Event: d.kind, Delivery: msgID, Body: body}, d.body)
}

// storeWith publishes env on its topic under msgID.
func (l *testLane) storeWith(msgID string, env contracts.Envelope) {
	l.t.Helper()
	data, err := json.Marshal(env)
	if err != nil {
		l.t.Fatal(err)
	}
	if _, err := l.js.Publish(testnats.Context(l.t), env.Topic, data, jetstream.WithMsgID(msgID)); err != nil {
		l.t.Fatalf("publish %s: %v", msgID, err)
	}
}

// verify runs verify over the lane's stream from its first message, the notification stream left
// unread, judging kinds (or with none, every kind sent or stored), and returns its report and what
// it printed.
func (l *testLane) verify(kinds ...string) (verifyReport, string) {
	l.t.Helper()
	var out bytes.Buffer
	report, err := runVerify(testnats.Context(l.t), l.js, verifyOptions{sent: []string{l.sent}, bodies: []string{l.bodies}, fromSeq: 1, kinds: kinds, kindsNamed: len(kinds) > 0}, &out)
	if err != nil {
		l.t.Fatalf("verify: %v\n%s", err, out.String())
	}
	return report, out.String()
}

// kind is the report's counts of kind, failing t when it has none.
func kind(t *testing.T, report verifyReport, name string) *kindCounts {
	t.Helper()
	k := report.Kinds[name]
	if k == nil {
		t.Fatalf("the report holds no kind %s: %v", name, report.Kinds)
	}
	return k
}

// verify counts each subject kind on its own: deliveries of three kinds, one of them published
// twice under its GUID, each count under its own kind, the second publish dropped by the stream's
// duplicate window so no id is stored twice, an id no -sent line names counted once as not sent,
// and a message whose id is no delivery GUID (a publisher's own, such as a repair's) counted
// apart from both.
func TestVerifyCountsEachKindOnce(t *testing.T) {
	lane := newTestLane(t)
	jobs := []testDelivery{lane.body(contracts.GithubWorkflowJob, 1), lane.body(contracts.GithubWorkflowJob, 2)}
	runs := []testDelivery{lane.body(contracts.GithubWorkflowRun, 1)}
	checks := []testDelivery{lane.body("check_run", 1), lane.body("check_run", 2), lane.body("check_run", 3)}
	for _, d := range append(append(append([]testDelivery(nil), jobs...), runs...), checks...) {
		lane.send(d, false)
		lane.store(d, d.guid)
	}
	lane.send(jobs[0], true)
	lane.store(jobs[0], jobs[0].guid)
	stray := lane.body(contracts.GithubWorkflowRun, 9)
	lane.store(stray, stray.guid)
	repair := lane.body("repair", 1)
	lane.store(repair, "repair:"+repair.guid)

	report, out := lane.verify(contracts.GithubWorkflowJob, contracts.GithubWorkflowRun, "check_run")
	type want struct{ distinct, storedOnce, byteForByte, redelivered, msgs int }
	for name, w := range map[string]want{
		contracts.GithubWorkflowJob: {2, 2, 2, 1, 2},
		contracts.GithubWorkflowRun: {1, 1, 1, 0, 2},
		"check_run":                 {3, 3, 3, 0, 3},
	} {
		k := kind(t, report, name)
		got := want{k.DistinctIDs, k.StoredOnce, k.PayloadByteForByte, k.RedeliveredIDs, k.Msgs}
		if got != w || k.SubjectOrDeliveryMismatch != 0 || k.EnvelopeMismatch != 0 || k.Verdict != "PASS" {
			t.Errorf("%s: distinct, stored once, byte for byte, redelivered, msgs = %v, want %v; mismatch %d, envelope mismatch %d, verdict %q",
				name, got, w, k.SubjectOrDeliveryMismatch, k.EnvelopeMismatch, k.Verdict)
		}
	}
	if s := report.Stream; s.StoredIDNotSent != 1 || s.StoredIDNotADelivery != 1 || s.IDsStoredMoreThanOnce != 0 || s.Msgs != 8 {
		t.Errorf("stream: not sent %d, not a delivery %d, stored more than once %d, msgs %d; want 1, 1, 0 and 8 (six deliveries, the stray and the repair; the second publish dropped)",
			s.StoredIDNotSent, s.StoredIDNotADelivery, s.IDsStoredMoreThanOnce, s.Msgs)
	}
	if t.Failed() {
		t.Logf("verify printed:\n%s", out)
	}
}

// A kind verify is asked to judge that no -sent line names is UNKNOWN, never a pass: zero sends
// stored zero times is no evidence that the kind is stored once. A kind sent and stored once
// beside it passes.
func TestVerifySaysUnknownForAKindItNeverSent(t *testing.T) {
	lane := newTestLane(t)
	job := lane.body(contracts.GithubWorkflowJob, 1)
	lane.send(job, false)
	lane.store(job, job.guid)

	report, out := lane.verify(contracts.GithubWorkflowJob, contracts.GithubWorkflowRun)
	if got := kind(t, report, contracts.GithubWorkflowRun).Verdict; got != "UNKNOWN" {
		t.Errorf("workflow_run's verdict is %q, want UNKNOWN for a kind with no send", got)
	}
	if !strings.Contains(out, "workflow_run: UNKNOWN") {
		t.Errorf("verify printed no UNKNOWN line for workflow_run:\n%s", out)
	}
	if got := kind(t, report, contracts.GithubWorkflowJob).Verdict; got != "PASS" {
		t.Errorf("workflow_job's verdict is %q, want PASS", got)
	}
}

// A delivery the listener never answered 2xx and that the lane does not hold, as a 503 under
// load leaves it, does not fail its kind: the listener did not take it. One never answered 2xx
// that the lane holds anyway does.
func TestVerifyJudgesOnlyWhatTheListenerTook(t *testing.T) {
	t.Run("refused and not stored", func(t *testing.T) {
		lane := newTestLane(t)
		taken, refused := lane.body(contracts.GithubWorkflowJob, 1), lane.body(contracts.GithubWorkflowJob, 2)
		lane.send(taken, false)
		lane.store(taken, taken.guid)
		lane.sendAnswered(refused, 503, false)
		report, out := lane.verify(contracts.GithubWorkflowJob)
		if got := kind(t, report, contracts.GithubWorkflowJob).Verdict; got != "PASS" {
			t.Errorf("workflow_job's verdict is %q, want PASS\n%s", got, out)
		}
		if !strings.Contains(out, "never_2xx_not_stored=1") {
			t.Errorf("verify's line does not name the delivery never answered 2xx:\n%s", out)
		}
	})
	t.Run("refused and stored", func(t *testing.T) {
		lane := newTestLane(t)
		taken, refused := lane.body(contracts.GithubWorkflowJob, 1), lane.body(contracts.GithubWorkflowJob, 2)
		lane.send(taken, false)
		lane.store(taken, taken.guid)
		lane.sendAnswered(refused, 503, false)
		lane.store(refused, refused.guid)
		if report, _ := lane.verify(contracts.GithubWorkflowJob); kind(t, report, contracts.GithubWorkflowJob).Verdict != "FAIL" {
			t.Errorf("workflow_job's verdict is %q, want FAIL for a delivery answered 503 and stored", kind(t, report, contracts.GithubWorkflowJob).Verdict)
		}
	})
	t.Run("every send refused", func(t *testing.T) {
		lane := newTestLane(t)
		refused := lane.body(contracts.GithubWorkflowJob, 1)
		lane.sendAnswered(refused, 503, false)
		if report, _ := lane.verify(contracts.GithubWorkflowJob); kind(t, report, contracts.GithubWorkflowJob).Verdict != "UNKNOWN" {
			t.Errorf("workflow_job's verdict is %q, want UNKNOWN: the listener took no delivery to judge", kind(t, report, contracts.GithubWorkflowJob).Verdict)
		}
	})
}

// Asked to judge no kind in particular, verify judges every kind a -sent line names as well as
// every kind stored: a kind sent, answered 2xx and never stored fails rather than going unjudged.
// Asked to judge none, it judges no kind and says so.
func TestVerifyJudgesASentKindTheLaneNeverHeld(t *testing.T) {
	lane := newTestLane(t)
	job, run := lane.body(contracts.GithubWorkflowJob, 1), lane.body(contracts.GithubWorkflowRun, 1)
	lane.send(job, false)
	lane.store(job, job.guid)
	lane.send(run, false)
	report, out := lane.verify()
	if got := kind(t, report, contracts.GithubWorkflowRun).Verdict; got != "FAIL" {
		t.Errorf("workflow_run's verdict is %q, want FAIL for a run answered 2xx and never stored\n%s", got, out)
	}
	if got := kind(t, report, contracts.GithubWorkflowJob).Verdict; got != "PASS" {
		t.Errorf("workflow_job's verdict is %q, want PASS", got)
	}
	var none bytes.Buffer
	report, err := runVerify(testnats.Context(t), lane.js, verifyOptions{sent: []string{lane.sent}, bodies: []string{lane.bodies}, fromSeq: 1, kindsNamed: true}, &none)
	if err != nil {
		t.Fatal(err)
	}
	if got := kind(t, report, contracts.GithubWorkflowRun).Verdict; got != "NOT JUDGED" || strings.Contains(none.String(), "FAIL") {
		t.Errorf("judging no kind, workflow_run's verdict is %q and verify printed:\n%s\nwant NOT JUDGED and no FAIL line", got, none.String())
	}
}

// A delivery answered 2xx whose stored payload is not the body sent fails its kind.
func TestVerifyFailsAPayloadThatIsNotTheBodySent(t *testing.T) {
	lane := newTestLane(t)
	job := lane.body(contracts.GithubWorkflowJob, 1)
	lane.send(job, false)
	env := lane.envelope(job, job.guid)
	env.Payload = env.Payload[:len(env.Payload)-1]
	lane.storeWith(job.guid, env)
	report, out := lane.verify(contracts.GithubWorkflowJob)
	if k := kind(t, report, contracts.GithubWorkflowJob); k.Verdict != "FAIL" || k.PayloadNotByteForByte != 1 {
		t.Errorf("verdict %q, payload not byte for byte %d, want FAIL and 1\n%s", k.Verdict, k.PayloadNotByteForByte, out)
	}
}

// A delivery answered 2xx stored on another kind's subject fails its kind.
func TestVerifyFailsADeliveryOnAnotherKindsSubject(t *testing.T) {
	lane := newTestLane(t)
	job := lane.body(contracts.GithubWorkflowJob, 1)
	lane.send(job, false)
	env := lane.envelope(job, job.guid)
	env.Topic = contracts.GithubCISubject("octo", "repo", contracts.GithubWorkflowRun)
	lane.storeWith(job.guid, env)
	report, out := lane.verify(contracts.GithubWorkflowJob)
	if k := kind(t, report, contracts.GithubWorkflowJob); k.Verdict != "FAIL" || k.SubjectOrDeliveryMismatch != 1 {
		t.Errorf("verdict %q, mismatch %d, want FAIL and 1\n%s", k.Verdict, k.SubjectOrDeliveryMismatch, out)
	}
}

// A delivery whose envelope names another source, dedupe key or summary than the listener's
// envelope of its body fails its kind.
func TestVerifyFailsAnEnvelopeThatIsNotTheListenersOwn(t *testing.T) {
	lane := newTestLane(t)
	job := lane.body(contracts.GithubWorkflowJob, 1)
	lane.send(job, false)
	env := lane.envelope(job, job.guid)
	env.PayloadSummary += " (edited)"
	lane.storeWith(job.guid, env)
	report, out := lane.verify(contracts.GithubWorkflowJob)
	if k := kind(t, report, contracts.GithubWorkflowJob); k.Verdict != "FAIL" || k.EnvelopeMismatch != 1 {
		t.Errorf("verdict %q, envelope mismatch %d, want FAIL and 1\n%s", k.Verdict, k.EnvelopeMismatch, out)
	}
}

// A delivery whose body is in no -bodies directory fails its kind, though its payload matches the
// SHA-256 its -sent line gives: its envelope cannot be checked, so it is not judged clean.
func TestVerifyFailsADeliveryWhoseBodyIsUnknown(t *testing.T) {
	lane := newTestLane(t)
	job := lane.body(contracts.GithubWorkflowJob, 1)
	lane.send(job, false)
	env := lane.envelope(job, job.guid)
	env.Topic = contracts.GithubCISubject("octo", "repo", contracts.GithubWorkflowRun)
	lane.storeWith(job.guid, env)
	if err := os.Remove(filepath.Join(lane.bodies, job.file+".json")); err != nil {
		t.Fatal(err)
	}
	report, out := lane.verify(contracts.GithubWorkflowJob)
	if k := kind(t, report, contracts.GithubWorkflowJob); k.Verdict != "FAIL" || k.BodyUnknown != 1 || k.PayloadByteForByte != 1 {
		t.Errorf("verdict %q, body unknown %d, byte for byte %d, want FAIL, 1 and 1\n%s", k.Verdict, k.BodyUnknown, k.PayloadByteForByte, out)
	}
}

// A delivery sent with other bytes than its body's file, as the replay's -heads-every sends a check
// run under a new id, is judged by the bytes sent: its envelope, built by the listener from those
// bytes, is its own and the kind passes.
func TestVerifyJudgesAVariedBodyByTheBytesSent(t *testing.T) {
	lane := newTestLane(t)
	job := lane.body(contracts.GithubWorkflowJob, 1)
	varied := job
	varied.body = []byte(`{"action":"completed","repository":{"full_name":"octo/repo"},"workflow_job":{"id":1,"run_id":777}}`)
	lane.send(varied, false)
	lane.store(varied, varied.guid)
	report, out := lane.verify(contracts.GithubWorkflowJob)
	if k := kind(t, report, contracts.GithubWorkflowJob); k.Verdict != "PASS" || k.EnvelopeMismatch != 0 || k.PayloadByteForByte != 1 {
		t.Errorf("verdict %q, envelope mismatch %d, byte for byte %d, want PASS, 0 and 1\n%s", k.Verdict, k.EnvelopeMismatch, k.PayloadByteForByte, out)
	}
}

// A delivery stored twice, past the stream's duplicate window, fails its kind, counted as stored
// more than once and not as stored once, and the stream counts one id stored more than once.
func TestVerifyFailsADeliveryStoredTwice(t *testing.T) {
	lane := newTestLane(t)
	if _, err := lane.js.UpdateStream(testnats.Context(t), jetstream.StreamConfig{
		Name: topology.CIEventsStream, Subjects: []string{topology.CIEventsSubjects},
		Storage: jetstream.FileStorage, Duplicates: 100 * time.Millisecond, MaxBytes: 64 << 20,
	}); err != nil {
		t.Fatalf("shorten the duplicate window: %v", err)
	}
	job := lane.body(contracts.GithubWorkflowJob, 1)
	lane.send(job, false)
	lane.store(job, job.guid)
	time.Sleep(time.Second)
	lane.send(job, true)
	lane.store(job, job.guid)
	report, out := lane.verify(contracts.GithubWorkflowJob)
	if report.Stream.Msgs != 2 {
		t.Fatalf("control: the stream holds %d messages, want 2 (the window did not lapse)", report.Stream.Msgs)
	}
	k := kind(t, report, contracts.GithubWorkflowJob)
	if k.Verdict != "FAIL" || k.StoredMore != 1 || k.StoredOnce != 0 || report.Stream.IDsStoredMoreThanOnce != 1 {
		t.Errorf("verdict %q, stored more %d, stored once %d, ids stored more than once %d; want FAIL, 1, 0 and 1\n%s",
			k.Verdict, k.StoredMore, k.StoredOnce, report.Stream.IDsStoredMoreThanOnce, out)
	}
}

// githubLane makes the lane's notification stream, bus.Stream on GitHub's subjects.
func (l *testLane) githubLane() {
	l.t.Helper()
	if _, err := l.js.CreateStream(testnats.Context(l.t), jetstream.StreamConfig{
		Name: bus.Stream, Subjects: []string{"notifications.github.>"}, Storage: jetstream.FileStorage, MaxBytes: 64 << 20,
	}); err != nil {
		l.t.Fatalf("make %s: %v", bus.Stream, err)
	}
}

// verifyGithubLane runs verify judging name, the notification stream read from its first message.
func (l *testLane) verifyGithubLane(name string) (*kindCounts, string) {
	l.t.Helper()
	var out bytes.Buffer
	report, err := runVerify(testnats.Context(l.t), l.js, verifyOptions{sent: []string{l.sent}, bodies: []string{l.bodies}, fromSeq: 1, notifFromSeq: 1, kinds: []string{name}, kindsNamed: true}, &out)
	if err != nil {
		l.t.Fatalf("verify: %v\n%s", err, out.String())
	}
	return kind(l.t, report, name), out.String()
}

// A delivery whose GitHub-lane messages are as many as contracts.GithubEnvelopes gives, but on other
// topics with no envelope, fails its kind's GitHub lane; the envelopes GithubEnvelopes gives, each on
// its topic, pass.
func TestVerifyComparesGitHubLaneTopics(t *testing.T) {
	body := []byte(`{"action":"opened","issue":{"number":7,"title":"t","body":"b","user":{"login":"u"}},"repository":{"full_name":"octo/repo","name":"repo","owner":{"login":"octo"}}}`)
	for _, tc := range []struct {
		name  string
		wrong bool
		want  string
	}{{"its own envelopes", false, "PASS"}, {"as many messages on other topics", true, "FAIL"}} {
		t.Run(tc.name, func(t *testing.T) {
			lane := newTestLane(t)
			lane.githubLane()
			d := lane.bodyOf("issues", 1, body)
			lane.send(d, false)
			var input map[string]any
			if err := json.Unmarshal(body, &input); err != nil {
				t.Fatal(err)
			}
			envelopes := contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{Event: "issues", Delivery: d.guid, Body: input, EventID: "e", TraceID: "t"}, "@legion")
			if len(envelopes) == 0 {
				t.Fatal("control: GithubEnvelopes gives the issues body no envelope, so nothing is compared")
			}
			for i, env := range envelopes {
				data, _ := json.Marshal(env)
				topic := env.Topic
				if tc.wrong {
					topic, data = fmt.Sprintf("notifications.github.not.a.topic.%d", i), []byte(`{"not":"an envelope"}`)
				}
				if _, err := lane.js.Publish(testnats.Context(t), topic, data, jetstream.WithMsgID(bus.ForwardMsgID("github."+d.guid, topic))); err != nil {
					t.Fatalf("publish %s: %v", topic, err)
				}
			}
			if k, out := lane.verifyGithubLane("issues"); k.GithubLane != tc.want {
				t.Errorf("github lane %q (as given %d, differs %d), want %s\n%s", k.GithubLane, k.GithubLaneAsGiven, k.GithubLaneDiffers, tc.want, out)
			}
		})
	}
}

// A GitHub lane that gave no message is UNKNOWN, never a pass, even for a kind that gives no
// GitHub-lane envelope: a count over nothing read is no evidence.
func TestVerifySaysUnknownForAGitHubLaneThatGaveNothing(t *testing.T) {
	lane := newTestLane(t)
	lane.githubLane()
	job := lane.body(contracts.GithubWorkflowJob, 1)
	lane.send(job, false)
	lane.store(job, job.guid)
	if k, out := lane.verifyGithubLane(contracts.GithubWorkflowJob); k.GithubLane != "UNKNOWN" {
		t.Errorf("github lane %q with no message read, want UNKNOWN\n%s", k.GithubLane, out)
	}
}
