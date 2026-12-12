//go:build unix

package processor_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/held"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/intake/processor"
	"github.com/sjawhar/envoy/internal/intake/proctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// revisionsStream is the stream of the fold's revisions, INFRA-8376's ENVOY_CI_REVISIONS, whose
// subjects begin bus.CIRevisionSubjectPrefix.
const revisionsStream = "ENVOY_CI_REVISIONS"

// head is the pull request head a CI delivery's observation names.
type head struct{ owner, repo, number, sha string }

// ciHead is the head of d's one CI observation.
func ciHead(t testing.TB, d githubDelivery) head {
	t.Helper()
	var body map[string]any
	require.NoError(t, json.Unmarshal(d.body, &body))
	obs := contracts.GithubCIObservations(d.event, body, "")
	require.Len(t, obs, 1, "the CI delivery maps to %d observations", len(obs))
	require.NotEmpty(t, obs[0].Number, "the CI delivery's observation names no pull request")
	return head{owner: obs[0].Owner, repo: obs[0].Repo, number: obs[0].Number, sha: obs[0].SHA}
}

// topic is the head's settled checks topic.
func (h head) topic() string {
	return contracts.GithubSubject(h.owner, h.repo, "pr."+h.number+".checks")
}

// revisionSubject reports whether subject is one of the head's revision subjects.
func (h head) revisionSubject(subject string) bool {
	return strings.HasPrefix(subject, bus.CIRevisionSubjectPrefix) && strings.Contains(subject, h.sha)
}

// settlementsOf is each settled checks envelope of h the notification stream holds, in order.
func settlementsOf(t testing.TB, rig *proctest.Rig, h head) []contracts.Envelope {
	t.Helper()
	var settled []contracts.Envelope
	for _, msg := range rig.Published(t) {
		if msg.Subject != h.topic() {
			continue
		}
		var item contracts.Envelope
		require.NoError(t, json.Unmarshal(msg.Data, &item))
		settled = append(settled, item)
	}
	return settled
}

// awaitSettlements waits until the notification stream holds n settled checks envelopes of h.
func awaitSettlements(t testing.TB, rig *proctest.Rig, h head, n int) []contracts.Envelope {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("%d settlements of %s", n, h.topic()), func() ([]contracts.Envelope, bool) {
		settled := settlementsOf(t, rig, h)
		return settled, len(settled) >= n
	})
}

// record is h's record in envoy_ci_state and its revision; a nil record where the bucket holds
// none.
func record(t testing.TB, rig *proctest.Rig, h head) (*cistore.State, uint64) {
	t.Helper()
	kv, err := rig.JS.KeyValue(bus.CIStateBucket)
	require.NoError(t, err)
	entry, err := kv.Get(cistore.Key(h.owner, h.repo, h.number, h.sha))
	if err != nil {
		require.ErrorIs(t, err, natsgo.ErrKeyNotFound)
		return nil, 0
	}
	var state cistore.State
	require.NoError(t, json.Unmarshal(entry.Value(), &state))
	return &state, entry.Revision()
}

// recordRevision is the revision of h's record in envoy_ci_state.
func recordRevision(t testing.TB, rig *proctest.Rig, h head) uint64 {
	t.Helper()
	_, revision := record(t, rig, h)
	return revision
}

// awaitRecordSettled waits until h's record is marked settled and holds no claim, and answers its
// revision.
func awaitRecordSettled(t testing.TB, rig *proctest.Rig, h head) uint64 {
	t.Helper()
	return testwait.Until(t, "the head's record marked settled", func() (uint64, bool) {
		state, revision := record(t, rig, h)
		return revision, state != nil && state.SettledEmitted && state.Claim == nil
	})
}

// requireRevisions requires that ENVOY_CI_REVISIONS holds n revisions of the fold.
func requireRevisions(t testing.TB, rig *proctest.Rig, h head, n uint64) {
	t.Helper()
	info, err := rig.JS.StreamInfo(revisionsStream, &natsgo.StreamInfoRequest{SubjectsFilter: bus.CIRevisionSubjectPrefix + ">"})
	require.NoError(t, err, "read the fold's revisions of %s/%s#%s: the fold publishes each change of a head's record on %s", h.owner, h.repo, h.number, revisionsStream)
	var held uint64
	for subject, count := range info.State.Subjects {
		if h.revisionSubject(subject) {
			held += count
		}
	}
	require.Equal(t, n, held, "the revisions of the head %s", h.sha)
}

// settlementStop is a processor's publisher that publishes as the one under it does, but stops at
// its first settled checks envelope after the publish: the call waits for the processor's kill,
// so the processor never marks the settlement it published.
type settlementStop struct {
	under     processor.Publisher
	once      sync.Once
	published chan struct{}
}

func (p *settlementStop) PublishEachWithin(ctx context.Context, item contracts.Envelope, published func(topic string, duplicate, resent bool)) error {
	if !strings.HasSuffix(item.Topic, ".checks") {
		return p.under.PublishEachWithin(ctx, item, published)
	}
	if err := p.under.PublishEachWithin(ctx, item, published); err != nil {
		return err
	}
	p.once.Do(func() { close(p.published) })
	<-ctx.Done()
	return ctx.Err()
}

// settlementWatch is a processor's publisher that publishes as the one under it does and keeps
// each settled checks envelope whose publish the publisher under it answered without error. A row
// reads from it the settlements that processor itself published, which no copy another processor
// left on the stream can stand in for.
type settlementWatch struct {
	under   processor.Publisher
	mu      sync.Mutex
	settled []contracts.Envelope
}

func (p *settlementWatch) PublishEachWithin(ctx context.Context, item contracts.Envelope, published func(topic string, duplicate, resent bool)) error {
	if err := p.under.PublishEachWithin(ctx, item, published); err != nil {
		return err
	}
	if strings.HasSuffix(item.Topic, ".checks") {
		p.mu.Lock()
		p.settled = append(p.settled, item)
		p.mu.Unlock()
	}
	return nil
}

// published is each settled checks envelope the publisher under the watch published, in order.
func (p *settlementWatch) published() []contracts.Envelope {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.settled)
}

// crashAfterPublish runs the row "crash after publish" on rig up to the next processor's mark: a
// processor that publishes the head's settlement and is killed before its mark, then a next
// processor whose publisher next builds over a settlementWatch on the real publisher. It answers
// the head, the one settlement the killed processor stored, and the watch.
func crashAfterPublish(t *testing.T, rig *proctest.Rig, id string, next func(*settlementWatch) processor.Publisher) (head, contracts.Envelope, *settlementWatch) {
	t.Helper()
	d := githubDelivery{event: ciEvent, id: id, body: intaketest.GitHubFixture(t, ciFixture)}
	h := ciHead(t, d)
	requireStored(t, send(t, rig.StartReceiver(t, intaketest.ReceiverSetup{}), d), "the check run")
	stop := &settlementStop{published: make(chan struct{})}
	crashed := rig.StartProcessor(t, proctest.ProcessorSetup{Holder: "crashed", Fold: true, Publisher: func(under processor.Publisher) processor.Publisher {
		stop.under = under
		return stop
	}})
	testwait.Receive(t, "the settlement published and not marked", stop.published)
	crashed.Kill(t)
	first := settlementsOf(t, rig, h)
	require.Len(t, first, 1)
	watch := &settlementWatch{}
	rig.StartProcessor(t, proctest.ProcessorSetup{Holder: "next", Fold: true, Publisher: func(under processor.Publisher) processor.Publisher {
		watch.under = under
		return next(watch)
	}})
	awaitRecordSettled(t, rig, h)
	return h, first[0], watch
}

// requireSameSettlement requires that got carries want's settlement identity: its EventID,
// DedupeKey and Payload.
func requireSameSettlement(t *testing.T, want, got contracts.Envelope, what string) {
	t.Helper()
	require.Equal(t, want.EventID, got.EventID, "the EventID of %s", what)
	require.Equal(t, want.DedupeKey, got.DedupeKey, "the DedupeKey of %s", what)
	require.Equal(t, want.Payload, got.Payload, "the Payload of %s", what)
}

// The settlements the processor publishes from the fold it hosts on envoy_ci_state, one row for
// each state of a head's settlement: a check run recorded, then settled once and marked; and its
// row "crash after publish", a processor killed between its settlement's publish and its mark,
// after which the next processor takes over the claim and publishes the head's settlement itself
// under the same identity, so its own publish and every stored settlement carry the first's
// EventID, DedupeKey, and Payload. The stream may hold the settlement twice; each copy carries
// that one identity, so a reader that drops a repeated dedupe key reads it once. A control row
// gives the next processor a publisher that answers each settlement published without sending
// it: the record is marked and the stream's one copy still carries the first's identity, so only
// the watch on the real publisher tells that processor from one that published.
func TestTheSettlementStateTable(t *testing.T) {
	t.Parallel()

	t.Run("a check run recorded: settled once and marked", func(t *testing.T) {
		t.Parallel()
		rig := stateRig(t)
		d := githubDelivery{event: ciEvent, id: "a1d2c3e4-0000-4000-8000-000000000401", body: intaketest.GitHubFixture(t, ciFixture)}
		h := ciHead(t, d)
		requireStored(t, send(t, rig.StartReceiver(t, intaketest.ReceiverSetup{}), d), "the check run")
		rig.StartProcessor(t, proctest.ProcessorSetup{Fold: true})
		awaitAcknowledged(t, rig)
		awaitSettlements(t, rig, h, 1)
		awaitRecordSettled(t, rig, h)
		require.Len(t, settlementsOf(t, rig, h), 1)
	})

	t.Run("crash after publish: the next processor settles under the same identity", func(t *testing.T) {
		t.Parallel()
		rig := stateRig(t)
		h, first, watch := crashAfterPublish(t, rig, "a1d2c3e4-0000-4000-8000-000000000402", func(watch *settlementWatch) processor.Publisher {
			return watch
		})
		// The next processor marks the record only after its publish returns, so the watch holds
		// that publish by the time the mark is read.
		own := watch.published()
		require.NotEmpty(t, own, "the next processor marked the head's settlement with no successful publish of its own")
		for _, env := range own {
			requireSameSettlement(t, first, env, "the next processor's own settlement")
		}
		settled := settlementsOf(t, rig, h)
		require.GreaterOrEqual(t, len(settled), 1, "the next processor left no stored settlement")
		for _, env := range settled {
			requireSameSettlement(t, first, env, "a stored settlement")
		}
	})

	t.Run("control: a next processor that marks with no publish of its own is caught", func(t *testing.T) {
		t.Parallel()
		rig := stateRig(t)
		h, first, watch := crashAfterPublish(t, rig, "a1d2c3e4-0000-4000-8000-000000000403", func(watch *settlementWatch) processor.Publisher {
			return publisherFunc(func(ctx context.Context, item contracts.Envelope, published func(string, bool, bool)) error {
				if strings.HasSuffix(item.Topic, ".checks") {
					return nil
				}
				return watch.PublishEachWithin(ctx, item, published)
			})
		})
		// The stored-copy checks of the row above accept this stream: its one copy is the killed
		// processor's. Only the watch shows that the next processor sent nothing.
		settled := settlementsOf(t, rig, h)
		require.Len(t, settled, 1, "a settlement reached the stream past the publisher that sends none")
		requireSameSettlement(t, first, settled[0], "the killed processor's stored settlement")
		require.Empty(t, watch.published(), "the watch counted a settlement the real publisher never received")
	})
}

type revisionWire struct {
	mu       sync.Mutex
	sent     []*natsgo.Msg
	answered []revisionAnswer
}

type revisionAnswer struct {
	request *natsgo.Msg
	ack     natsgo.PubAck
}

func watchRevisions(proxy *proctest.WireProxy, h head, drop bool) *revisionWire {
	w := &revisionWire{}
	proxy.Set(func(msg *natsgo.Msg) bool {
		if !h.revisionSubject(msg.Subject) {
			return true
		}
		w.mu.Lock()
		w.sent = append(w.sent, msg)
		w.mu.Unlock()
		return !drop
	}, func(request *natsgo.Msg, reply []byte) {
		var ack natsgo.PubAck
		if !h.revisionSubject(request.Subject) || json.Unmarshal(reply, &ack) != nil {
			return
		}
		w.mu.Lock()
		w.answered = append(w.answered, revisionAnswer{request: request, ack: ack})
		w.mu.Unlock()
	})
	return w
}

func (w *revisionWire) awaitSent(t testing.TB, what string) *natsgo.Msg {
	t.Helper()
	return testwait.Until(t, what, func() (*natsgo.Msg, bool) {
		w.mu.Lock()
		defer w.mu.Unlock()
		if len(w.sent) == 0 {
			return nil, false
		}
		return w.sent[0], true
	})
}

func (w *revisionWire) stored() []revisionAnswer {
	w.mu.Lock()
	defer w.mu.Unlock()
	var stored []revisionAnswer
	for _, answer := range w.answered {
		if answer.ack.Stream == revisionsStream && answer.ack.Sequence > 0 {
			stored = append(stored, answer)
		}
	}
	return stored
}

func (w *revisionWire) awaitStored(t testing.TB, what string) revisionAnswer {
	t.Helper()
	return testwait.Until(t, what, func() (revisionAnswer, bool) {
		stored := w.stored()
		if len(stored) == 0 {
			return revisionAnswer{}, false
		}
		return stored[0], true
	})
}

func killAfterARevisionSend(t *testing.T, rig *proctest.Rig, id string, drop bool) (head, *natsgo.Msg) {
	t.Helper()
	d := githubDelivery{event: ciEvent, id: id, body: intaketest.GitHubFixture(t, ciFixture)}
	h := ciHead(t, d)
	requireStored(t, send(t, rig.StartReceiver(t, intaketest.ReceiverSetup{}), d), "the check run")
	proxy := proctest.StartWireProxy(t, rig.URL)
	wire := watchRevisions(proxy, h, drop)
	recorded := rig.StartProcessor(t, proctest.ProcessorSetup{Holder: "recorded", Fold: true, URL: proxy.URL()})
	awaitAcknowledged(t, rig)
	var sent *natsgo.Msg
	if drop {
		sent = wire.awaitSent(t, "the recorded processor's send of the head's revision, dropped at its proxy")
	} else {
		sent = wire.awaitStored(t, "the recorded processor's send of the head's revision, stored in "+revisionsStream).request
	}
	recorded.Kill(t)
	state, _ := record(t, rig, h)
	require.NotNil(t, state, "the killed processor recorded nothing")
	require.False(t, state.SettledEmitted, "the head settled before the kill, so the restart owes nothing")
	require.Empty(t, settlementsOf(t, rig, h))
	return h, sent
}

func restartWithNoDelivery(t *testing.T, rig *proctest.Rig, h head, drop bool) (*revisionWire, *proctest.Processor) {
	t.Helper()
	proxy := proctest.StartWireProxy(t, rig.URL)
	wire := watchRevisions(proxy, h, drop)
	restarted := rig.StartProcessor(t, proctest.ProcessorSetup{Holder: "restarted", Fold: true, URL: proxy.URL()})
	awaitSettlements(t, rig, h, 1)
	awaitRecordSettled(t, rig, h)
	return wire, restarted
}

// A stream count alone accepts a predecessor's copy even when restart recovery publishes nothing.
func TestTheProcessorFindsOwedRevisionsAfterARestart(t *testing.T) {
	t.Parallel()

	t.Run("a revision owed at the kill: the restarted processor stores it itself", func(t *testing.T) {
		t.Parallel()
		rig := stateRig(t)
		h, owed := killAfterARevisionSend(t, rig, "a1d2c3e4-0000-4000-8000-000000000501", true)
		requireRevisions(t, rig, h, 0)

		wire, restarted := restartWithNoDelivery(t, rig, h, false)
		own := wire.awaitStored(t, "the restarted processor's own send of the owed revision, stored in "+revisionsStream)
		require.NotEmpty(t, owed.Header.Get(natsgo.MsgIdHdr), "the killed processor's send of the revision carries no message id")
		require.Equal(t, owed.Header.Get(natsgo.MsgIdHdr), own.request.Header.Get(natsgo.MsgIdHdr), "the restarted processor's first stored revision is not the one the killed processor owed")
		require.Equal(t, owed.Data, own.request.Data, "the restarted processor sent the owed revision with other text")
		require.False(t, own.ack.Duplicate, "the stream answered the restarted processor's send as a copy of a revision it already held")
		requireRevisions(t, rig, h, 1)
		last, err := rig.JS.GetLastMsg(revisionsStream, own.request.Subject)
		require.NoError(t, err)
		require.Equal(t, own.ack.Sequence, last.Sequence, "the head's one revision on the stream is not the one the restarted processor stored")
		require.Zero(t, intaketest.Count(restarted.Metrics, processor.ProcessedMetric, nil), "the restarted processor processed a delivery")
	})

	t.Run("control: a restarted processor that stores no revision of its own is caught", func(t *testing.T) {
		t.Parallel()
		rig := stateRig(t)
		h, _ := killAfterARevisionSend(t, rig, "a1d2c3e4-0000-4000-8000-000000000502", false)
		requireRevisions(t, rig, h, 1)

		wire, _ := restartWithNoDelivery(t, rig, h, true)
		// The predecessor's copy satisfies the old count without any successor publish.
		requireRevisions(t, rig, h, 1)
		require.Empty(t, wire.stored(), "the wire counted a revision its proxy never passed on")
	})
}

// A held delivery may map to CI after a restart. Both recorder methods must use the
// hosted fold, just as a new delivery from the durable does, with Config.CI unset.
func TestAHeldDeliveryAfterRestartRecordsIntoTheHostedFold(t *testing.T) {
	t.Parallel()
	for _, event := range []string{"check_run", "check_suite"} {
		t.Run(event, func(t *testing.T) {
			t.Parallel()
			rig := stateRig(t)
			base := time.Now().UTC()
			clk := clocktest.New(base)
			body := intaketest.GitHubFixture(t, ciFixture)
			if event == "check_suite" {
				body = actionsSuite(t)
			}
			normal := githubDelivery{event: event, id: "a1d2c3e4-0000-4000-8000-000000000601", body: body}
			var payload map[string]any
			require.NoError(t, json.Unmarshal(body, &payload))
			payload[event].(map[string]any)["head_sha"] = strings.Repeat("a", 40)
			replayedBody, err := json.Marshal(payload)
			require.NoError(t, err)
			replayed := githubDelivery{event: event, id: "a1d2c3e4-0000-4000-8000-000000000602", body: replayedBody}
			h := ciHead(t, replayed)
			observations := contracts.GithubCIObservations(event, payload, "")
			require.Len(t, observations, 1)
			want := observations[0]

			first := rig.StartProcessor(t, proctest.ProcessorSetup{Holder: "before-restart", Fold: true, Clock: clk})
			testwait.Receive(t, "the first processor's hosted fold", first.Started())
			kv, err := bus.OpenKeyValue(testwait.Context(t), rig.Conn, rig.JS, bus.IntakeHeldBucket)
			require.NoError(t, err)
			store, err := held.Open(kv, clk)
			require.NoError(t, err)
			heldDelivery := intaketest.Delivery(delivery.GitHub, replayed.id, replayed.body)
			heldDelivery.Event, heldDelivery.Received = event, base
			written, err := store.Hold(testwait.Context(t), heldDelivery, "publish_denied")
			require.NoError(t, err)
			require.True(t, written)
			require.Len(t, rig.HeldKeys(t), 1)
			first.Kill(t)
			require.Zero(t, recordRevision(t, rig, h), "the held delivery ran before the restart")

			restarted := rig.StartProcessor(t, proctest.ProcessorSetup{
				Holder: "after-restart", Fold: true, Clock: clocktest.New(base.Add(2 * held.LeaseTerm)),
			})
			testwait.Receive(t, "the restarted processor's hosted fold", restarted.Started())
			testwait.Until(t, "the persisted held delivery to finish processing", func() (int64, bool) {
				n := intaketest.Count(restarted.Metrics, processor.ProcessedMetric, map[string]string{"route": "github", "outcome": processor.Processed})
				return n, n == 1
			})
			require.Empty(t, rig.HeldKeys(t), "the successfully recorded held delivery remains held")
			got, revision := record(t, rig, h)
			require.NotNil(t, got, "the hosted fold wrote no CI record")
			require.Positive(t, revision)
			require.Equal(t, h.owner, got.Owner)
			require.Equal(t, h.repo, got.Repo)
			require.Equal(t, h.number, got.Number)
			require.Equal(t, h.sha, got.SHA)
			require.True(t, got.Webhook)
			require.Equal(t, base.Add(2*held.LeaseTerm).UnixMilli(), got.WebhookAt)
			require.Equal(t, 1, got.Schema)
			if event == "check_run" {
				require.Len(t, got.Checks, 1)
				require.Empty(t, got.Suites)
				check, ok := got.Checks[want.CheckName]
				require.True(t, ok)
				require.Equal(t, want.CheckName, check.Name)
				require.Equal(t, want.CheckRunID, uint64(check.CheckRunID))
				require.Equal(t, want.URL, check.URL)
				require.Equal(t, want.Status, check.Status)
				require.Equal(t, want.Conclusion, check.Conclusion)
				require.Equal(t, want.ObservedAt, check.ObservedAt)
				require.Equal(t, want.AppID, check.AppID)
			} else {
				require.Empty(t, got.Checks)
				require.Equal(t, map[string]cistore.Suite{want.SuiteID: {
					ID: want.SuiteID, AppID: want.AppID, Status: want.Status, Conclusion: want.Conclusion,
					ObservedAt: want.ObservedAt, NoPullRequest: want.SuiteListsNoPullRequest,
				}}, got.Suites)
			}

			requireStored(t, send(t, rig.StartReceiver(t, intaketest.ReceiverSetup{}), normal), "a normal durable CI delivery")
			awaitAcknowledged(t, rig)
			durable, _ := record(t, rig, ciHead(t, normal))
			require.NotNil(t, durable)
			require.Equal(t, durable.Checks, got.Checks, "held replay and durable processing used different check recording")
			require.Equal(t, durable.Suites, got.Suites, "held replay and durable processing used different suite recording")
			require.Empty(t, rig.CI.Runs(), "hosted processing used the rig's injected recorder")
		})
	}
}
