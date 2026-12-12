//go:build unix

package processor_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/intake/processor"
	"github.com/sjawhar/envoy/internal/intake/proctest"
	"github.com/sjawhar/envoy/internal/intake/receiver"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A delivery with no envelope to publish is acknowledged, counted malformed and not processed,
// publishes nothing, and is logged with its sender's id (R7): a GitHub body that is not JSON, one
// that is JSON but no object, and a message on a delivery subject that no receiver stored, which
// names no sender. A healthy delivery after them is counted processed, apart.
func TestAMalformedBodyIsAcknowledgedAndCountedApart(t *testing.T) {
	t.Parallel()
	rig := stateRig(t)
	at := rig.StartReceiver(t, intaketest.ReceiverSetup{})
	malformed := []githubDelivery{
		{event: twoEnvelopesEvent, id: "a1d2c3e4-0000-4000-8000-000000000601", body: []byte("this body is not JSON {")},
		{event: twoEnvelopesEvent, id: "a1d2c3e4-0000-4000-8000-000000000602", body: []byte(`["a JSON array, no object"]`)},
	}
	for _, d := range malformed {
		requireStored(t, send(t, at, d), "the delivery "+d.id)
	}
	_, err := rig.JS.Publish(bus.IntakeDeliverySubjects+".github."+bus.SenderToken("no-receiver-stored-this")+".attempt0", []byte("no stored delivery"))
	require.NoError(t, err)
	running := rig.StartProcessor(t, proctest.ProcessorSetup{})
	awaitAcknowledged(t, rig)
	require.Equal(t, int64(3), intaketest.Count(running.Metrics, processor.ProcessedMetric, map[string]string{"route": "github", "outcome": processor.Malformed}))
	require.Zero(t, intaketest.Count(running.Metrics, processor.ProcessedMetric, map[string]string{"outcome": processor.Processed}), "a malformed delivery was counted processed")
	require.Empty(t, rig.PublicationIDs(t), "a malformed delivery published an envelope")
	lines := intaketest.LinesOf(t, rig.Logs, processor.MalformedLine)
	require.Len(t, lines, 3, "one %q line for each malformed delivery", processor.MalformedLine)
	for _, d := range malformed {
		require.Contains(t, rig.Logs.String(), `"delivery":"`+d.id+`"`, "no line names the malformed delivery %s", d.id)
	}

	healthy := twoEnvelopes(t, "a1d2c3e4-0000-4000-8000-000000000603")
	requireStored(t, send(t, at, healthy), "the healthy delivery")
	awaitPublished(t, rig, healthy.publicationIDs(t))
	awaitAcknowledged(t, rig)
	require.Equal(t, int64(1), intaketest.Count(running.Metrics, processor.ProcessedMetric, map[string]string{"route": "github", "outcome": processor.Processed}))
	require.Equal(t, int64(3), intaketest.Count(running.Metrics, processor.ProcessedMetric, map[string]string{"outcome": processor.Malformed}))
	t.Run("direct-stored Slack non-objects and malformed JSON", malformedSlackReceipts)
}

// The goldens of TestGithubEnvelopeGoldens, through the processor: each fixture that test maps is
// sent to the receiver under that test's delivery id, and the envelope the processor stores on the
// golden's topic carries the golden's topic, summary and payload. TestGithubEnvelopeGoldens holds
// contracts.GithubEnvelope to the golden files byte for byte, so the envelope is compared with that
// mapper's for the same fixture; the processor calls the listener's mappers, never a copy (R7).
func TestTheProcessorGivesTheListenersEnvelopes(t *testing.T) {
	t.Parallel()
	fixtures := []struct{ name, event string }{
		{"pull-request-opened", "pull_request"},
		{"pull-request-opened-dotted-repository", "pull_request"},
		{"pull-request-synchronize", "pull_request"},
		{"pull-request-closed-merged", "pull_request"},
		{"issue-comment-created", "issue_comment"},
		{"issue-comment-pr-created", "issue_comment"},
		{"issue-comment-pr-legion-footer", "issue_comment"},
		{"pull-request-review-submitted", "pull_request_review"},
		{"pull-request-review-comment-created", "pull_request_review_comment"},
		{"push", "push"},
		{"check-run-actions-job-without-pr", "check_run"},
		{"workflow-run-completed", "workflow_run"},
		{"sub-issues-added", "sub_issues"},
	}
	rig := stateRig(t)
	at := rig.StartReceiver(t, intaketest.ReceiverSetup{})
	rig.StartProcessor(t, proctest.ProcessorSetup{})
	for _, fixture := range fixtures {
		d := githubDelivery{event: fixture.event, id: "golden-" + fixture.name, body: intaketest.GitHubFixture(t, fixture.name+".json")}
		requireStored(t, send(t, at, d), fixture.name)
	}
	awaitAcknowledged(t, rig)
	published := rig.Published(t)
	for _, fixture := range fixtures {
		var body map[string]any
		require.NoError(t, json.Unmarshal(intaketest.GitHubFixture(t, fixture.name+".json"), &body))
		golden := contracts.GithubEnvelope(contracts.GithubEnvelopeInput{Event: fixture.event, Delivery: "golden-" + fixture.name, Body: body})
		var got *contracts.Envelope
		for _, msg := range published {
			var item contracts.Envelope
			require.NoError(t, json.Unmarshal(msg.Data, &item))
			if item.Topic == golden.Topic && item.DedupeKey == golden.DedupeKey {
				got = &item
				break
			}
		}
		require.NotNil(t, got, "%s: the processor stored no envelope on the golden's topic %s", fixture.name, golden.Topic)
		require.Equal(t, golden.PayloadSummary, got.PayloadSummary, "%s: the summary", fixture.name)
		require.JSONEq(t, golden.Payload, got.Payload, "%s: the payload", fixture.name)
		require.Equal(t, golden.Source, got.Source, fixture.name)
		require.Equal(t, golden.SourceEventID, got.SourceEventID, fixture.name)
	}
}

// githubHeld is a publisher whose GitHub publishes wait until released, so the GitHub route holds a
// backlog, and whose other publishes go through at once.
type githubHeld struct {
	under    processor.Publisher
	released chan struct{}
}

func (p githubHeld) PublishEachWithin(ctx context.Context, item contracts.Envelope, published func(topic string, duplicate, resent bool)) error {
	if item.Source == "github" {
		select {
		case <-p.released:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return p.under.PublishEachWithin(ctx, item, published)
}

// GitHub deliveries and Slack events have a durable each, so a GitHub backlog never delays a Slack
// event (R7): the GitHub route's bound of unacknowledged deliveries is full of deliveries whose
// publishes wait, more wait behind them in the stream, and a Slack event sent then is published
// and acknowledged while they wait; once released, every GitHub delivery is processed.
func TestASlackEventIsNotDelayedByAGitHubBacklog(t *testing.T) {
	t.Parallel()
	rig := stateRig(t, intaketest.Unacknowledged(delivery.GitHub, 2))
	at := rig.StartReceiver(t, intaketest.ReceiverSetup{})
	held := githubHeld{released: make(chan struct{})}
	running := rig.StartProcessor(t, proctest.ProcessorSetup{Publisher: func(under processor.Publisher) processor.Publisher {
		held.under = under
		return held
	}})
	var backlog []githubDelivery
	for _, id := range []string{"a1d2c3e4-0000-4000-8000-000000000701", "a1d2c3e4-0000-4000-8000-000000000702", "a1d2c3e4-0000-4000-8000-000000000703", "a1d2c3e4-0000-4000-8000-000000000704"} {
		d := twoEnvelopes(t, id)
		backlog = append(backlog, d)
		requireStored(t, send(t, at, d), "the GitHub delivery "+id)
	}
	testwait.Until(t, "the GitHub route's bound full", func() (int, bool) {
		pending := rig.Durable(t, delivery.GitHub).NumAckPending
		return pending, pending == 2
	})
	eventID := "Ev0BEHINDNOBACKLOG"
	requireStored(t, sendSlack(t, at, slackBody(t, eventID), time.Now()), "the Slack event")
	awaitPublished(t, rig, []string{listenerKey(delivery.Slack, eventID, slackTopic(t))})
	testwait.Until(t, "the Slack event acknowledged", func() (int64, bool) {
		n := intaketest.Count(running.Metrics, processor.ProcessedMetric, map[string]string{"route": "slack", "outcome": processor.Processed})
		return n, n == 1
	})
	require.Equal(t, uint64(len(backlog)), rig.Stored(t), "a GitHub delivery left the backlog before its release")
	close(held.released)
	for _, d := range backlog {
		awaitPublished(t, rig, d.publicationIDs(t))
	}
	awaitAcknowledged(t, rig)
}

// objectSubjects is each subject of the body store bucket's stream and the messages it holds: its
// chunk subjects and its meta subjects.
func objectSubjects(t testing.TB, rig *proctest.Rig, bucket string) map[string]uint64 {
	t.Helper()
	info, err := rig.JS.StreamInfo("OBJ_"+bucket, &natsgo.StreamInfoRequest{SubjectsFilter: "$O." + bucket + ".>"})
	require.NoError(t, err)
	return info.State.Subjects
}

// A large delivery's object is deleted once its delivery is processed (R7): its envelopes
// published from the body read back whole, the delivery acknowledged, and then neither the
// object nor any chunk or meta record of it is left in the body store.
func TestALargeBodyIsDeletedOnceItsDeliveryIsProcessed(t *testing.T) {
	t.Parallel()
	rig := stateRig(t)
	d := large(t, twoEnvelopes(t, "a1d2c3e4-0000-4000-8000-000000000801"))
	requireStored(t, send(t, rig.StartReceiver(t, intaketest.ReceiverSetup{}), d), "the large delivery")
	requireObjectOf(t, awaitObjects(t, rig, 1)[0], d)
	running := rig.StartProcessor(t, proctest.ProcessorSetup{})
	awaitPublished(t, rig, d.publicationIDs(t))
	awaitAcknowledged(t, rig)
	awaitObjects(t, rig, 0)
	require.Empty(t, objectSubjects(t, rig, bus.IntakeBodiesBucket), "a chunk or meta record of the processed delivery's object is left")
	require.Equal(t, int64(1), intaketest.Count(running.Metrics, processor.ProcessedMetric, map[string]string{"route": "github", "outcome": processor.Processed}))
	t.Run("missing-ID Slack object", largeBodyTokenProcessing)
}

// readObject is the body the object name of the body store holds, read whole.
func readObject(t testing.TB, rig *proctest.Rig, name string) []byte {
	t.Helper()
	store, err := rig.JS.ObjectStore(bus.IntakeBodiesBucket)
	require.NoError(t, err)
	result, err := store.Get(name)
	require.NoError(t, err)
	defer result.Close()
	body, err := io.ReadAll(result)
	require.NoError(t, err)
	return body
}

// A large delivery waits in a backlog, and is sent again once refused at a full store, once as a
// duplicate within the intake stream's window and once after it (R7): each attempt's object is its
// own, so the refused and the duplicate copies' objects go and the first copy's object stays and
// reads back whole beside the later copy's; when processed, the first copy's body reads back whole,
// its envelopes publish once, and both objects are deleted.
func TestADuplicateOfAPendingLargeDeliveryKeepsTheFirstBody(t *testing.T) {
	t.Parallel()
	window := time.Second
	rig := stateRig(t, intaketest.DuplicateWindow(window))
	at := rig.StartReceiver(t, intaketest.ReceiverSetup{})
	d := large(t, twoEnvelopes(t, "a1d2c3e4-0000-4000-8000-000000000901"))
	requireStored(t, send(t, at, d), "the first copy, which waits in a backlog")
	first := awaitObjects(t, rig, 1)
	requireAnswered(t, http.StatusServiceUnavailable, send(t, rig.StartReceiver(t, intaketest.ReceiverSetup{Store: refusing(receiver.ErrStoreFull)}), d), "the copy at a full store")
	require.Equal(t, first, rig.Objects(t), "the refused copy's object stayed, or the first's went")
	requireStored(t, send(t, at, d), "the duplicate within the window")
	require.Equal(t, first, awaitObjects(t, rig, 1), "the duplicate's object stayed, or the first's went")
	afterTheWindow(window)
	requireStored(t, send(t, at, d), "the copy after the window")
	awaitStored(t, rig, 2)
	objects := awaitObjects(t, rig, 2)
	require.Contains(t, objects, first[0], "the first copy's object went when a later copy was stored")
	for _, name := range objects {
		requireObjectOf(t, name, d)
		body := readObject(t, rig, name)
		sum := sha256.Sum256(body)
		require.Equal(t, d.digest(), hex.EncodeToString(sum[:]), "the object %s does not read back whole", name)
	}
	rig.StartProcessor(t, proctest.ProcessorSetup{})
	awaitPublished(t, rig, d.publicationIDs(t))
	awaitAcknowledged(t, rig)
	awaitObjects(t, rig, 0)
}

// Each write of the processor that a full store refuses is counted by its store, logged once, and
// tried again, and the delivery is acknowledged once the store has room (R6): a publish to a full
// ENVOY_NOTIFICATIONS and a CI record into a full envoy_ci_state.
func TestAFullStoreWriteOfTheProcessorIsCountedByStore(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		store   string
		options []intaketest.Option
		fold    bool
		fill    func(t *testing.T, rig *proctest.Rig) (free func())
		d       func(t *testing.T) githubDelivery
	}{
		{
			store: bus.Stream,
			fill: func(t *testing.T, rig *proctest.Rig) func() {
				// notifications.github.> is a subject the notification stream captures.
				return fillStream(t, rig, bus.Stream, "notifications.github.intake-fill", 256<<10)
			},
			d: func(t *testing.T) githubDelivery { return twoEnvelopes(t, "a1d2c3e4-0000-4000-8000-000000001001") },
		},
		{
			store:   bus.CIStateBucket,
			options: []intaketest.Option{proctest.CIStateLimit(256 << 10)},
			fold:    true,
			fill: func(t *testing.T, rig *proctest.Rig) func() {
				return fillStream(t, rig, "KV_"+bus.CIStateBucket, "$KV."+bus.CIStateBucket+".intake-fill", 0)
			},
			d: func(t *testing.T) githubDelivery {
				return githubDelivery{event: ciEvent, id: "a1d2c3e4-0000-4000-8000-000000001002", body: intaketest.GitHubFixture(t, ciFixture)}
			},
		},
	} {
		t.Run(c.store, func(t *testing.T) {
			t.Parallel()
			rig := stateRig(t, c.options...)
			free := c.fill(t, rig)
			d := c.d(t)
			requireStored(t, send(t, rig.StartReceiver(t, intaketest.ReceiverSetup{}), d), "the delivery")
			running := rig.StartProcessor(t, proctest.ProcessorSetup{Fold: c.fold})
			testwait.Until(t, "two refusals of the full store "+c.store+" counted", func() (int64, bool) {
				n := intaketest.Count(running.Metrics, processor.StoreFullMetric, map[string]string{"store": c.store})
				return n, n >= 2
			})
			require.Equal(t, uint64(1), rig.Stored(t), "a delivery whose write a full store refused was acknowledged")
			free()
			awaitAcknowledged(t, rig)
			lines := intaketest.LinesOf(t, rig.Logs, processor.StoreFullLine)
			require.Len(t, lines, 1, "the full store %s was logged %d times, want once", c.store, len(lines))
			require.Equal(t, c.store, lines[0]["store"])
			require.Equal(t, "ERROR", lines[0]["level"])
			require.Equal(t, int64(1), intaketest.Count(running.Metrics, processor.ProcessedMetric, map[string]string{"outcome": processor.Processed}))
		})
	}
}

// fillStream gives stream a byte limit of limit, where limit is above 0, fills it to that limit
// through subject (testnats.FillStream), and answers a function that frees it, raising its limit.
func fillStream(t *testing.T, rig *proctest.Rig, stream, subject string, limit int64) (free func()) {
	t.Helper()
	info, err := rig.JS.StreamInfo(stream)
	require.NoError(t, err)
	held := info.Config
	if limit > 0 {
		limited := held
		limited.MaxBytes = limit
		_, err = rig.JS.UpdateStream(&limited)
		require.NoError(t, err)
	}
	testnats.FillStream(t, rig.JS, stream, subject)
	return func() {
		roomy := held
		roomy.MaxBytes = 16 << 20
		_, err := rig.JS.UpdateStream(&roomy)
		require.NoError(t, err, "free the stream %s", stream)
	}
}
