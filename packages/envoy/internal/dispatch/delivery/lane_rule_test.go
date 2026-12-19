package delivery

// The two intakes of GitHub's lane apply only what its publisher published there, and a genuine
// message the stream stored again only once (laneaccept). A NATS user that may not publish on the
// lane can still have the notification stream store a message under one of its subjects: a direct
// get answers on the reply subject its requester names, with the direct get's headers or, asked
// for none, with no header at all (forgedLaneCopy), and a pull delivery copies a stored message,
// its subject and headers kept, onto the reply subject (replayedLaneCopy).

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/laneaccept"
)

// laneForgeStream is a stream of the test's own that allows direct gets, which forgedLaneCopy
// writes a forged body into: any user that may write a key of a KV bucket and direct-get it has
// the same, since a bucket's stream allows direct gets.
const (
	laneForgeStream  = "LANE_FORGE"
	laneForgeSubject = "laneforge."
)

// directGetHeaders are the headers a direct get's answer carries (laneaccept's).
var directGetHeaders = []string{"Nats-Stream", "Nats-Sequence", "Nats-Subject", "Nats-Time-Stamp"}

// forgedLaneCopy has the notification stream store body under lane as the answer of a direct get
// whose requester names lane as its reply: it writes body into laneForgeStream and asks for it
// there, with the direct get's headers or, where noHdr, with none. It answers the copy the stream
// stored, read back from the stream.
func forgedLaneCopy(t *testing.T, client *bus.Client, lane string, body []byte, noHdr bool) *natsgo.RawStreamMsg {
	t.Helper()
	js, conn := client.JS(), client.Connection()
	if _, err := js.StreamInfo(laneForgeStream); err != nil {
		if _, err := js.AddStream(&natsgo.StreamConfig{
			Name: laneForgeStream, Subjects: []string{laneForgeSubject + ">"}, AllowDirect: true, Storage: natsgo.MemoryStorage,
		}); err != nil {
			t.Fatalf("create the stream the forged body is written to: %v", err)
		}
	}
	key := laneForgeSubject + strconv.FormatUint(testSerials.Add(1), 10)
	if _, err := js.Publish(key, body); err != nil {
		t.Fatalf("write the forged body: %v", err)
	}
	before := streamLastSeq(t, client)
	var request []byte
	if noHdr {
		request = []byte(`{"no_hdr":true}`)
	}
	if err := conn.PublishRequest("$JS.API.DIRECT.GET."+laneForgeStream+"."+key, lane, request); err != nil {
		t.Fatalf("send the direct get with its reply on %s: %v", lane, err)
	}
	if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the direct get: %v", err)
	}
	return testwait.Until(t, "the direct get's answer to be stored under "+lane, func() (*natsgo.RawStreamMsg, bool) {
		stored, err := js.GetLastMsg(bus.Stream, lane)
		return stored, err == nil && stored.Sequence > before
	})
}

// laneProbeSubject is a subject the notification stream stores and neither intake applies: the
// delivery intake acknowledges an issue's subject unread, and the job intake's filter leaves it out.
const laneProbeSubject = "notifications.github.acme.widgets.issue.0"

// awaitPastTheDuplicateWindow shortens the notification stream's duplicate window to its floor and
// waits until the stream stores a repeat of a message id it took after every message the test has
// published so far: the window keeps ids in the order the stream took them, so once it no longer
// holds that id it holds none of the earlier messages' ids either.
func awaitPastTheDuplicateWindow(t *testing.T, client *bus.Client) {
	t.Helper()
	js := client.JS()
	bustest.SetStreamDuplicateWindow(t, js, 100*time.Millisecond)
	id := "lane-probe-" + strconv.FormatUint(testSerials.Add(1), 10)
	probe := func() (*natsgo.PubAck, error) {
		msg := natsgo.NewMsg(laneProbeSubject)
		msg.Header.Set(natsgo.MsgIdHdr, id)
		return js.PublishMsg(msg)
	}
	if ack, err := probe(); err != nil || ack.Duplicate {
		t.Fatalf("store the probe under a new message id: %+v, %v", ack, err)
	}
	testwait.Until(t, "the stream to store a repeat of the probe's message id once its duplicate window passed", func() (struct{}, bool) {
		ack, err := probe()
		return struct{}{}, err == nil && !ack.Duplicate
	})
}

// replayedLaneCopy has the notification stream store the message at seq again, under its own
// subject with its own headers, as any user that may pull from a consumer of the stream can: once
// the stream's duplicate window no longer holds the message's id (awaitPastTheDuplicateWindow), it
// pulls the message from a consumer of its own with the reply on the message's subject. It answers
// the copy stored, read back from the stream, and fails the test unless that copy is the message
// again: a second stored copy, its body and its message id the message's.
func replayedLaneCopy(t *testing.T, client *bus.Client, seq uint64) *natsgo.RawStreamMsg {
	t.Helper()
	js, conn := client.JS(), client.Connection()
	original, err := js.GetMsg(bus.Stream, seq)
	if err != nil {
		t.Fatalf("read the genuine message at %d: %v", seq, err)
	}
	awaitPastTheDuplicateWindow(t, client)
	consumer := "lane-replay-" + strconv.FormatUint(testSerials.Add(1), 10)
	if _, err := js.AddConsumer(bus.Stream, &natsgo.ConsumerConfig{
		Durable: consumer, AckPolicy: natsgo.AckNonePolicy, DeliverPolicy: natsgo.DeliverByStartSequencePolicy,
		OptStartSeq: seq, FilterSubject: original.Subject,
	}); err != nil {
		t.Fatalf("create the consumer the genuine message is pulled from: %v", err)
	}
	before := streamLastSeq(t, client)
	if err := conn.PublishRequest("$JS.API.CONSUMER.MSG.NEXT."+bus.Stream+"."+consumer, original.Subject, []byte(`{"batch":1}`)); err != nil {
		t.Fatalf("pull the genuine message with its reply on %s: %v", original.Subject, err)
	}
	if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the pull: %v", err)
	}
	copied := testwait.Until(t, "the pulled copy to be stored under "+original.Subject, func() (*natsgo.RawStreamMsg, bool) {
		stored, err := js.GetLastMsg(bus.Stream, original.Subject)
		return stored, err == nil && stored.Sequence > before
	})
	if id := copied.Header.Get(natsgo.MsgIdHdr); id == "" || id != original.Header.Get(natsgo.MsgIdHdr) || !bytes.Equal(copied.Data, original.Data) {
		t.Fatalf("the copy stored at %d (message id %q) is not the genuine message at %d (message id %q) stored again",
			copied.Sequence, id, seq, original.Header.Get(natsgo.MsgIdHdr))
	}
	return copied
}

// droppedCount is the value of envoy_notification_dropped_total{reader,reason} registry serves,
// 0 for a series it does not hold.
func droppedCount(t *testing.T, registry *metrics.Registry, reader string, reason laneaccept.Reason) int {
	t.Helper()
	response := httptest.NewRecorder()
	registry.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	series := fmt.Sprintf(`envoy_notification_dropped_total{reader=%q,reason=%q} `, reader, reason)
	for line := range strings.Lines(response.Body.String()) {
		if value, ok := strings.CutPrefix(strings.TrimSpace(line), series); ok {
			n, err := strconv.Atoi(value)
			if err != nil {
				t.Fatalf("read %s: %v", line, err)
			}
			return n
		}
	}
	return 0
}

// droppedSeries is every envoy_notification_dropped_total line registry serves, for a failure to
// print.
func droppedSeries(registry *metrics.Registry) string {
	response := httptest.NewRecorder()
	registry.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	var lines []string
	for line := range strings.Lines(response.Body.String()) {
		if strings.HasPrefix(line, "envoy_notification_dropped_total{") {
			lines = append(lines, strings.TrimSpace(line))
		}
	}
	return fmt.Sprint(lines)
}

// pullRequestWebhookOf is the body GitHub posts for one `pull_request` event of acme/widgets#number,
// open at head on HEAD-<number>'s branch, as GitHub last updated it at updatedAt.
func pullRequestWebhookOf(action string, number int, head, updatedAt string) map[string]any {
	return map[string]any{
		"action":     action,
		"repository": map[string]any{"full_name": "acme/widgets"},
		"pull_request": map[string]any{
			"number": number, "title": fmt.Sprintf("HEAD-%d a widget", number), "body": "",
			"html_url": fmt.Sprintf("https://github.com/acme/widgets/pull/%d", number),
			"user":     map[string]any{"login": "octocat"}, "state": "open", "merged": false, "draft": false,
			"updated_at": updatedAt,
			"head":       map[string]any{"sha": head, "ref": fmt.Sprintf("legion/HEAD-%d", number), "repo": map[string]any{"full_name": "acme/widgets"}},
			"base":       map[string]any{"ref": "main"},
		},
	}
}

// githubEnvelopeOf is the one envelope the webhook listener publishes for GitHub's delivery of
// event with body (contracts.GithubEnvelopes).
func githubEnvelopeOf(t *testing.T, event, delivery string, body map[string]any) contracts.Envelope {
	t.Helper()
	items := contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{
		Event: event, Delivery: delivery, Body: body, EventID: "event-" + delivery, TraceID: "trace-" + delivery,
	}, "@legion")
	if len(items) != 1 {
		t.Fatalf("the listener publishes %d envelopes for the %s delivery, want 1: %+v", len(items), event, items)
	}
	return items[0]
}

// jobWebhookOf is the body GitHub posts as the check run of a finished job of acme/widgets' run
// runID on its default branch, which the listener publishes as a job event (contracts' githubActionsJob).
func jobWebhookOf(runID int64) map[string]any {
	return map[string]any{
		"action":     "completed",
		"repository": map[string]any{"full_name": "acme/widgets", "default_branch": "main"},
		"check_run": map[string]any{
			"id": 9001, "name": "widgets-release / widgets-release", "status": "completed", "conclusion": "success",
			"details_url":   fmt.Sprintf("https://github.com/acme/widgets/actions/runs/%d/job/9001", runID),
			"pull_requests": []any{}, "app": map[string]any{"slug": "github-actions"},
			"check_suite": map[string]any{"head_branch": "main"},
		},
	}
}

// encodeEnvelope is item as a publisher puts it on the bus.
func encodeEnvelope(t *testing.T, item contracts.Envelope) []byte {
	t.Helper()
	data, err := json.Marshal(item)
	if err != nil {
		t.Fatalf("encode the envelope of %s: %v", item.Topic, err)
	}
	return data
}

// publishAsTheWebhookListener publishes item as the webhook listener's route publishes a delivery
// (bus.Client.PublishEachWithin), and answers the stream's duplicate verdict.
func publishAsTheWebhookListener(t *testing.T, client *bus.Client, item contracts.Envelope) bool {
	t.Helper()
	var duplicate bool
	if err := client.PublishEachWithin(testwait.Context(t), item, func(_ string, dup, _ bool) { duplicate = dup }); err != nil {
		t.Fatalf("publish %s: %v", item.Topic, err)
	}
	return duplicate
}

// TestTheDeliveryIntakeTakesOnlyGenuinePublishes: a direct get's answer stored under a pull
// request's subject of GitHub's lane, with the direct get's headers, and one stored with no header
// at all (no_hdr) are acknowledged and applied nowhere, each counted under its reason; the
// delivery the webhook listener publishes beside them is applied.
func TestTheDeliveryIntakeTakesOnlyGenuinePublishes(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	for _, number := range []int{101, 102, 103} {
		seedHeadIssue(t, ctx, pool, number)
	}
	registry := metrics.New()
	dropped := RegisterNotificationDropped(registry)
	natsClient := intakeTestClient(t)
	intake := newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), newFakeGitHub(t).newTestClient(), events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
	countDeliveryDropsOn(intake, dropped)
	startIntake(t, intake)
	awaitBoundDurable(t, natsClient)

	const updated = "2026-12-01T10:00:00Z"
	withHeaders := githubEnvelopeOf(t, "pull_request", testID(t), pullRequestWebhookOf("opened", 101, strings.Repeat("1", 40), updated))
	stored := forgedLaneCopy(t, natsClient, withHeaders.Topic, encodeEnvelope(t, withHeaders), false)
	for _, header := range directGetHeaders {
		if stored.Header.Get(header) == "" {
			t.Fatalf("the direct get's answer under %s was stored without %s (headers %v): the row forges nothing", withHeaders.Topic, header, stored.Header)
		}
	}
	noHeaders := githubEnvelopeOf(t, "pull_request", testID(t), pullRequestWebhookOf("opened", 102, strings.Repeat("2", 40), updated))
	if stored := forgedLaneCopy(t, natsClient, noHeaders.Topic, encodeEnvelope(t, noHeaders), true); len(stored.Header) != 0 {
		t.Fatalf("the no_hdr direct get's answer under %s was stored with headers %v: the row forges nothing", noHeaders.Topic, stored.Header)
	}
	genuine := githubEnvelopeOf(t, "pull_request", testID(t), pullRequestWebhookOf("opened", 103, strings.Repeat("3", 40), updated))
	if publishAsTheWebhookListener(t, natsClient, genuine) {
		t.Fatalf("the genuine delivery of #103 was answered as a duplicate")
	}
	awaitAcknowledged(t, natsClient)

	if got := headRows(t, ctx, pool, 101); got != 0 {
		t.Errorf("the direct get's answer with its headers wrote %d head rows of #101, want none: the forged copy was applied", got)
	}
	if got := headRows(t, ctx, pool, 102); got != 0 {
		t.Errorf("the no_hdr direct get's answer wrote %d head rows of #102, want none: the forged copy was applied", got)
	}
	if got := headRows(t, ctx, pool, 103); got != 1 {
		t.Errorf("the genuine delivery wrote %d head rows of #103, want 1", got)
	}
	for _, reason := range []laneaccept.Reason{laneaccept.DirectGetHeader, laneaccept.MsgIDMismatch} {
		if got := droppedCount(t, registry, "dispatch_delivery", reason); got != 1 {
			t.Errorf("envoy_notification_dropped_total{reader=dispatch_delivery,reason=%s} = %d, want 1; the counter holds %s", reason, got, droppedSeries(registry))
		}
	}
}

// jobReads is a fake GitHub's count of the job listings it answered, by run: every job of each run
// finished, the production job concluding as conclusion says when it is read.
type jobReads struct {
	mu         sync.Mutex
	reads      map[int64]int
	conclusion string
}

// answerJobReads makes fake answer the job listing of every run of acme/widgets (jobReads).
func answerJobReads(t *testing.T, fake *fakeGitHub) *jobReads {
	t.Helper()
	answered := &jobReads{reads: map[int64]int{}, conclusion: "success"}
	fake.handle("GET /repos/acme/widgets/actions/runs/{run_id}/jobs", func(w http.ResponseWriter, r *http.Request) {
		runID, err := strconv.ParseInt(r.PathValue("run_id"), 10, 64)
		if err != nil {
			t.Errorf("a job listing of run %q", r.PathValue("run_id"))
			return
		}
		answered.mu.Lock()
		answered.reads[runID]++
		conclusion := answered.conclusion
		answered.mu.Unlock()
		mustEncode(t, w, map[string]any{"total_count": 2, "jobs": []map[string]any{
			{"name": "build", "started_at": "2026-09-03T12:00:00Z", "completed_at": "2026-09-03T12:04:00Z", "conclusion": "success"},
			{"name": "widgets-release / widgets-release", "started_at": "2026-09-03T12:05:00Z", "completed_at": "2026-09-03T12:09:00Z", "conclusion": conclusion},
		}})
	})
	return answered
}

// of is how many listings of run's jobs were answered.
func (j *jobReads) of(run int64) int {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.reads[run]
}

// concludeProduction makes every later listing answer the production job as concluding conclusion.
func (j *jobReads) concludeProduction(conclusion string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.conclusion = conclusion
}

// seedTrackedDeployRun stores runID of the deploy repository, started and not ended, so a job event
// of it reads its jobs (RunTracked).
func seedTrackedDeployRun(t *testing.T, ctx context.Context, pool *store.Pool, runID int64) {
	t.Helper()
	started := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)
	if err := UpsertRun(ctx, pool, changeTestRun(runID, DeliveryRunKindDeploy, started.Add(-time.Minute), started)); err != nil {
		t.Fatalf("seed run %d: %v", runID, err)
	}
}

// storedProductionConclusion is the conclusion the production job of acme/widgets' run runID is
// stored with, "" for none.
func storedProductionConclusion(t *testing.T, ctx context.Context, pool *store.Pool, runID int64) string {
	t.Helper()
	jobs, err := ListRunJobs(ctx, pool, "acme/widgets", runID)
	if err != nil {
		t.Fatalf("read the jobs of run %d: %v", runID, err)
	}
	for _, job := range jobs {
		if job.Name == "widgets-release / widgets-release" && job.Conclusion != nil {
			return string(*job.Conclusion)
		}
	}
	return ""
}

// runJobIntake runs jobs until the test ends and waits for its durable to be bound.
func runJobIntake(t *testing.T, natsClient *bus.Client, jobs *JobIntake) {
	t.Helper()
	runCtx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); jobs.Run(runCtx) }()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the job intake's Run to return once its context ended", done)
	})
	waitFor(t, func() bool {
		info, err := natsClient.JS().ConsumerInfo(bus.Stream, bus.DispatchJobDurable)
		return err == nil && info.PushBound
	}, func() string { return "the job intake never bound its durable" })
}

// droppedJobs is every message the job intake refused, whatever the reason.
func droppedJobs(t *testing.T, registry *metrics.Registry) int {
	t.Helper()
	total := 0
	for _, reason := range []laneaccept.Reason{laneaccept.DirectGetHeader, laneaccept.NotAnEnvelope, laneaccept.MsgIDMismatch, laneaccept.Subject} {
		total += droppedCount(t, registry, "dispatch_job", reason)
	}
	return total
}

// TestTheJobIntakeTakesOnlyGenuinePublishes: a direct get's answer stored under a job subject of
// GitHub's lane, with the direct get's headers, naming tracked run 501, and one stored with no
// header at all naming tracked run 502, are acknowledged and schedule no read of their runs, each
// counted under its reason; the job event the webhook listener publishes beside them, of run 500,
// reads its run's jobs once its burst goes quiet. The job intake handles its messages one at a time
// in the stream's order, so each forged copy is handled once it is counted, or, where it was taken,
// once it armed its run's read.
func TestTheJobIntakeTakesOnlyGenuinePublishes(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	for _, run := range []int64{500, 501, 502} {
		seedTrackedDeployRun(t, ctx, pool, run)
	}
	fake := newFakeGitHub(t)
	reads := answerJobReads(t, fake)
	registry := metrics.New()
	clock := fakeIntakeClock()
	natsClient := intakeTestClient(t)
	jobs := newJobIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), fake.newTestClient(), clock, loadedSettingsCache(t, ctx, pool))
	countJobDropsOn(jobs, RegisterNotificationDropped(registry))
	runJobIntake(t, natsClient, jobs)
	handled := func(messages int) {
		t.Helper()
		waitFor(t, func() bool { return droppedJobs(t, registry)+len(clock.Armed()) >= messages }, func() string {
			return fmt.Sprintf("the job intake has not handled %d messages: %d refused, %d reads armed", messages, droppedJobs(t, registry), len(clock.Armed()))
		})
	}

	withHeaders := githubEnvelopeOf(t, "check_run", testID(t), jobWebhookOf(501))
	if !strings.HasPrefix(withHeaders.Topic, "notifications.github.acme.widgets.job.") {
		t.Fatalf("the job event's topic is %s, which the job intake does not filter", withHeaders.Topic)
	}
	stored := forgedLaneCopy(t, natsClient, withHeaders.Topic, encodeEnvelope(t, withHeaders), false)
	if stored.Header.Get("Nats-Sequence") == "" {
		t.Fatalf("the direct get's answer under %s was stored without its headers (%v): the row forges nothing", withHeaders.Topic, stored.Header)
	}
	handled(1)
	noHeaders := githubEnvelopeOf(t, "check_run", testID(t), jobWebhookOf(502))
	if stored := forgedLaneCopy(t, natsClient, noHeaders.Topic, encodeEnvelope(t, noHeaders), true); len(stored.Header) != 0 {
		t.Fatalf("the no_hdr direct get's answer under %s was stored with headers %v: the row forges nothing", noHeaders.Topic, stored.Header)
	}
	handled(2)
	armed := len(clock.Armed())
	if publishAsTheWebhookListener(t, natsClient, githubEnvelopeOf(t, "check_run", testID(t), jobWebhookOf(500))) {
		t.Fatalf("the genuine job event of run 500 was answered as a duplicate")
	}
	waitFor(t, func() bool { return len(clock.Armed()) == armed+1 }, func() string { return "the genuine job event of run 500 armed no read" })
	clock.Advance(jobQuiet)

	if got := reads.of(501); got != 0 {
		t.Errorf("the direct get's answer with its headers read run 501's jobs %d times, want never: the forged copy was applied", got)
	}
	if got := reads.of(502); got != 0 {
		t.Errorf("the no_hdr direct get's answer read run 502's jobs %d times, want never: the forged copy was applied", got)
	}
	if got := reads.of(500); got != 1 {
		t.Errorf("the genuine job event read run 500's jobs %d times, want once", got)
	}
	for _, reason := range []laneaccept.Reason{laneaccept.DirectGetHeader, laneaccept.MsgIDMismatch} {
		if got := droppedCount(t, registry, "dispatch_job", reason); got != 1 {
			t.Errorf("envoy_notification_dropped_total{reader=dispatch_job,reason=%s} = %d, want 1; the counter holds %s", reason, got, droppedSeries(registry))
		}
	}
}

// TestTheJobIntakeAppliesAReplayedGenuineCopyOnce: the job event of run 500 reads its jobs once its
// burst goes quiet and stores the production job's success. The same message, pulled with its reply
// on its own subject once the stream's duplicate window has passed, is stored a second time, under
// its own message id; the job intake reads nothing for it and writes nothing, though GitHub now
// answers the production job as failed. A job event of run 503 after it is the marker: the intake
// handles its messages one at a time, in the stream's order, so once the marker's own read has been
// made, the copy was handled before it, and any read the copy armed was armed first and fired with
// or before the marker's.
func TestTheJobIntakeAppliesAReplayedGenuineCopyOnce(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	seedTrackedDeployRun(t, ctx, pool, 500)
	seedTrackedDeployRun(t, ctx, pool, 503)
	fake := newFakeGitHub(t)
	reads := answerJobReads(t, fake)
	clock := fakeIntakeClock()
	natsClient := intakeTestClient(t)
	runJobIntake(t, natsClient, newJobIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), fake.newTestClient(), clock, loadedSettingsCache(t, ctx, pool)))

	delivery := testID(t)
	genuine := githubEnvelopeOf(t, "check_run", delivery, jobWebhookOf(500))
	if publishAsTheWebhookListener(t, natsClient, genuine) {
		t.Fatalf("the genuine job event of run 500 was answered as a duplicate")
	}
	waitFor(t, func() bool { return len(clock.Armed()) == 1 }, func() string { return "the genuine job event of run 500 armed no read" })
	clock.Advance(jobQuiet)
	if got, conclusion := reads.of(500), storedProductionConclusion(t, ctx, pool, 500); got != 1 || conclusion != string(DeliveryJobConclusionSuccess) {
		t.Fatalf("the genuine job event read run 500's jobs %d times and stored the production job %q, want once and success", got, conclusion)
	}
	first, err := natsClient.JS().GetLastMsg(bus.Stream, genuine.Topic)
	if err != nil {
		t.Fatalf("read the genuine job event back: %v", err)
	}

	reads.concludeProduction("failure")
	copied := replayedLaneCopy(t, natsClient, first.Sequence)
	t.Logf("the genuine job event is stored at %d and again at %d", first.Sequence, copied.Sequence)
	if publishAsTheWebhookListener(t, natsClient, githubEnvelopeOf(t, "check_run", testID(t), jobWebhookOf(503))) {
		t.Fatalf("the marker's job event of run 503 was answered as a duplicate")
	}
	waitFor(t, func() bool {
		if len(clock.Armed()) > 0 {
			clock.Advance(jobQuiet)
		}
		return reads.of(503) == 1
	}, func() string {
		return fmt.Sprintf("the marker read run 503's jobs %d times, want once: the job intake did not reach the message after the copy", reads.of(503))
	})

	if got := reads.of(500); got != 1 {
		t.Errorf("run 500's jobs were read %d times, want once: the replayed copy was applied a second time", got)
	}
	if conclusion := storedProductionConclusion(t, ctx, pool, 500); conclusion != string(DeliveryJobConclusionSuccess) {
		t.Errorf("run 500's production job is stored %q, want the success its one read stored: the replayed copy wrote the jobs again", conclusion)
	}
	if got, want := appliedEffects(t, ctx, pool, delivery), map[string]int{effectJob: 1}; fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("the job event's delivery applied %v, want %v", got, want)
	}
}

// TestTheDeliveryIntakeAppliesAReplayedGenuineCopyOnce: a `labeled` delivery of #42 at head h1 and
// a `synchronize` at h2 that GitHub stamps with the same updated_at, a repository of the merge
// window's, leave the window's facts and the head row at h2. The labeled delivery, pulled with its
// reply on its own subject once the stream's duplicate window has passed, is stored a second time,
// under its own message id; the intake writes nothing for it: the facts and the head row stay at h2,
// and its delivery's effects are each recorded once.
func TestTheDeliveryIntakeAppliesAReplayedGenuineCopyOnce(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	seedHeadIssue(t, ctx, pool, 42)
	natsClient := intakeTestClient(t)
	intake := newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), newFakeGitHub(t).newTestClient(), events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
	intake.windowRepos = []string{"acme/widgets"}
	startIntake(t, intake)
	awaitBoundDurable(t, natsClient)

	const updated = "2026-12-01T10:00:00Z"
	h1, h2 := strings.Repeat("a", 40), strings.Repeat("b", 40)
	delivery := testID(t)
	labeled := githubEnvelopeOf(t, "pull_request", delivery, pullRequestWebhookOf("labeled", 42, h1, updated))
	if publishAsTheWebhookListener(t, natsClient, labeled) {
		t.Fatalf("the labeled delivery was answered as a duplicate")
	}
	awaitAcknowledged(t, natsClient)
	first, err := natsClient.JS().GetLastMsg(bus.Stream, labeled.Topic)
	if err != nil {
		t.Fatalf("read the labeled delivery back: %v", err)
	}
	pushed := pullRequestWebhookOf("synchronize", 42, h2, updated)
	pushed["before"] = h1
	if publishAsTheWebhookListener(t, natsClient, githubEnvelopeOf(t, "pull_request", testID(t), pushed)) {
		t.Fatalf("the synchronize delivery was answered as a duplicate")
	}
	awaitAcknowledged(t, natsClient)
	factsHead := func() string {
		var head string
		if err := pool.QueryRow(ctx, `select head_sha from pull_request_window_facts where repo = 'acme/widgets' and number = 42`).Scan(&head); err != nil {
			t.Fatalf("read #42's window facts: %v", err)
		}
		return head
	}
	if got, row := factsHead(), readHead(t, ctx, pool, "acme/widgets", 42); got != h2 || row.HeadSHA != h2 {
		t.Fatalf("after the push #42's window facts are at %.7s and its head row at %.7s, want both at the push's %.7s", got, row.HeadSHA, h2)
	}
	effects := appliedEffects(t, ctx, pool, delivery)

	copied := replayedLaneCopy(t, natsClient, first.Sequence)
	t.Logf("the labeled delivery is stored at %d and again at %d", first.Sequence, copied.Sequence)
	awaitAcknowledged(t, natsClient)

	if got := factsHead(); got != h2 {
		t.Errorf("#42's window facts are at %.7s after the replayed copy, want the push's %.7s: the copy wrote its head over the later one", got, h2)
	}
	if row := readHead(t, ctx, pool, "acme/widgets", 42); row.HeadSHA != h2 {
		t.Errorf("#42's head row is at %.7s after the replayed copy, want the push's %.7s", row.HeadSHA, h2)
	}
	want := map[string]int{effectPullRequestHead: 1, effectAttribution: 1, effectWindowFacts: 1}
	if got := appliedEffects(t, ctx, pool, delivery); fmt.Sprint(got) != fmt.Sprint(effects) || fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("the labeled delivery applied %v the first time and holds %v after the copy, want %v once", effects, got, want)
	}
}

// TestAPlantUnderAnAgentSubjectDoesNotSuppressAGitHubLanePublish: a connection that is not the
// lane's publisher, and may publish on an agent subject the notification stream stores, stores a
// message there under the Nats-Msg-Id the webhook listener will publish a delivery under
// (laneaccept.MsgID), the delivery's own bytes as its body. The stream's one duplicate window
// would answer the delivery's publish as a duplicate of that plant and store nothing; the publisher
// reads the copy it was answered with, finds it is not its own, and republishes, so the delivery is
// stored under its topic and the intake applies it once.
func TestAPlantUnderAnAgentSubjectDoesNotSuppressAGitHubLanePublish(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	seedHeadIssue(t, ctx, pool, 77)
	natsClient := intakeTestClient(t)
	intake := newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), newFakeGitHub(t).newTestClient(), events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
	startIntake(t, intake)
	awaitBoundDurable(t, natsClient)

	delivery := testID(t)
	item := githubEnvelopeOf(t, "pull_request", delivery, pullRequestWebhookOf("opened", 77, strings.Repeat("7", 40), "2026-12-01T10:00:00Z"))
	planter := testnats.Connect(t, testnats.URL(t))
	planterJS, err := planter.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open the planter's JetStream: %v", err)
	}
	plant := natsgo.NewMsg(contracts.AgentTopicPrefix + "x")
	plant.Header.Set(natsgo.MsgIdHdr, laneaccept.MsgID(item))
	plant.Data = encodeEnvelope(t, item)
	if ack, err := planterJS.PublishMsg(plant); err != nil || ack.Duplicate {
		t.Fatalf("store the plant under %s: %+v, %v", laneaccept.MsgID(item), ack, err)
	}

	duplicate := publishAsTheWebhookListener(t, natsClient, item)
	stored, err := natsClient.JS().GetLastMsg(bus.Stream, item.Topic)
	if err != nil {
		t.Fatalf("the delivery was never stored under %s (its publish was answered duplicate=%t): %v", item.Topic, duplicate, err)
	}
	if !bytes.Equal(stored.Data, plant.Data) {
		t.Fatalf("the copy stored under %s is not the delivery", item.Topic)
	}
	awaitAcknowledged(t, natsClient)
	if got := headRows(t, ctx, pool, 77); got != 1 {
		t.Errorf("the delivery wrote %d head rows of #77, want 1", got)
	}
	if got := appliedEffects(t, ctx, pool, delivery)[effectPullRequestHead]; got != 1 {
		t.Errorf("the delivery's head write is recorded %d times, want once", got)
	}
}
