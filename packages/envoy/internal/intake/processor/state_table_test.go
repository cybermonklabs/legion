//go:build unix

package processor_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/held"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/intake/processor"
	"github.com/sjawhar/envoy/internal/intake/proctest"
	"github.com/sjawhar/envoy/internal/intake/receiver"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMain(m *testing.M) {
	if role := os.Getenv(memoryProofRole); role != "" {
		if err := runMemoryProofHelper(role); err != nil {
			fmt.Fprintln(os.Stderr, "memory proof helper:", err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(testnats.Main(m))
}

// The deliveries the rows send: a GitHub delivery whose body maps to two envelopes, so a row can
// stop the processor between them; a check run's, which maps to one CI observation and no
// envelope; and a Slack event.
const (
	twoEnvelopesEvent   = "workflow_run"
	twoEnvelopesFixture = "workflow-run-default-branch-push.json"
	ciEvent             = "check_run"
	ciFixture           = "recorded/check_run-completed.json"
	slackEventID        = "Ev0PV52K21"
)

// slackEvent is an event_callback whose event_id is slackEventID, Slack's own published body.
const slackEvent = `{"token":"z26uFbvR1xHJEdHE1OQiO6t8","team_id":"T061EG9RZ","api_app_id":"A0FFV41KK","event":{"type":"app_mention","user":"U061F7AUR","text":"<@U0LAN0Z89> is it everything a river should be?","ts":"1515449522.000016","channel":"C123ABC456","event_ts":"1515449522000016"},"type":"event_callback","event_id":"Ev0PV52K21","event_time":1515449522000016,"authed_users":["U0LAN0Z89"]}`

// stateRig is one row's webhook intake (proctest.Rig), its durables' acknowledgement wait 1
// second, so a delivery a killed processor took comes back within the row.
func stateRig(t *testing.T, options ...intaketest.Option) *proctest.Rig {
	t.Helper()
	return proctest.NewRig(t, append([]intaketest.Option{intaketest.AckWait(time.Second)}, options...)...)
}

// githubDelivery is a GitHub delivery a row sends: its event, its id and its body.
type githubDelivery struct {
	event, id string
	body      []byte
}

// twoEnvelopes is a delivery of id whose body maps to two envelopes.
func twoEnvelopes(t *testing.T, id string) githubDelivery {
	t.Helper()
	return githubDelivery{event: twoEnvelopesEvent, id: id, body: intaketest.GitHubFixture(t, twoEnvelopesFixture)}
}

// large is d with its body padded past delivery.InlineLimit by a field no mapper reads, so the
// receiver stores it as an object.
func large(t *testing.T, d githubDelivery) githubDelivery {
	t.Helper()
	var body map[string]any
	require.NoError(t, json.Unmarshal(d.body, &body))
	body["intake_test_padding"] = strings.Repeat("x", delivery.InlineLimit+64<<10)
	padded, err := json.Marshal(body)
	require.NoError(t, err)
	d.body = padded
	return d
}

// digest is the sha256 of d's body, in hex, as its object's name holds it.
func (d githubDelivery) digest() string {
	sum := sha256.Sum256(d.body)
	return hex.EncodeToString(sum[:])
}

// publicationIDs is each publication id the processor publishes d's envelopes under: one for each
// topic, keyed on the sender's id, as the listener publishes them.
func (d githubDelivery) publicationIDs(t *testing.T) []string {
	t.Helper()
	var body map[string]any
	require.NoError(t, json.Unmarshal(d.body, &body))
	var ids []string
	for _, item := range contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{Event: d.event, Delivery: d.id, Body: body, EventID: "e", TraceID: "t"}, "") {
		ids = append(ids, bus.ForwardMsgID(item.DedupeKey, item.Topic))
	}
	require.NotEmpty(t, ids, "the delivery %s of %s maps to no envelope", d.id, d.event)
	return ids
}

// send sends d to the receiver, and answers the status: 0 where no answer came within the
// request's bound, as from a receiver a row killed.
func send(t *testing.T, to *intaketest.Receiver, d githubDelivery) int {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	request := intaketest.GitHubRequest(t, to.URL(t, delivery.GitHub), d.event, d.id, d.body, nil)
	return intaketest.Send(t, request.WithContext(ctx))
}

// requireStored requires a 2xx answer.
func requireStored(t *testing.T, status int, what string) {
	t.Helper()
	require.True(t, status >= 200 && status < 300, "%s was answered %d, want 2xx", what, status)
}

// awaitPublished waits until the notification stream holds a message under each of ids, and
// requires each once.
func awaitPublished(t *testing.T, rig *proctest.Rig, ids []string) {
	t.Helper()
	got := testwait.Until(t, fmt.Sprintf("an envelope under each of %q", ids), func() (map[string]int, bool) {
		published := rig.PublicationIDs(t)
		return published, !slices.ContainsFunc(ids, func(id string) bool { return published[id] == 0 })
	})
	for _, id := range ids {
		require.Equal(t, 1, got[id], "the envelope %s was published %d times", id, got[id])
	}
}

// awaitAcknowledged waits until the delivery stream holds no delivery: an interest stream keeps a
// delivery until its route's durable acknowledges it.
func awaitAcknowledged(t *testing.T, rig *proctest.Rig) {
	t.Helper()
	testwait.Until(t, "every stored delivery acknowledged", func() (uint64, bool) {
		stored := rig.Stored(t)
		return stored, stored == 0
	})
}

// awaitObjects waits until the body store holds n objects, and answers their names.
func awaitObjects(t *testing.T, rig *proctest.Rig, n int) []string {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("%d objects in the body store", n), func() ([]string, bool) {
		objects := rig.Objects(t)
		return objects, len(objects) == n
	})
}

// requireObjectOf requires that name is an object of d's own attempt: its name holds the route,
// the sender's token and the body's digest, and never the sender's id itself.
func requireObjectOf(t *testing.T, name string, d githubDelivery) {
	t.Helper()
	for _, part := range []string{string(delivery.GitHub), bus.SenderToken(d.id), d.digest()} {
		require.Contains(t, name, part, "the object %s is not named by the route, the sender's token and the digest", name)
	}
	require.NotContains(t, name, d.id, "the object %s names the sender's id", name)
}

// blockingStore is a receiver's store that answers each call as the store under it does, but for
// the publish block decides.
type blockingStore struct {
	receiver.Store
	publish func(ctx context.Context, msg *natsgo.Msg, under receiver.Store) (bool, error)
}

func (s blockingStore) Publish(ctx context.Context, msg *natsgo.Msg) (bool, error) {
	return s.publish(ctx, msg, s.Store)
}

// killedAt is a store that stands for a receiver killed at a point: its publish never returns
// until the row ends, after the stream's acknowledgement where stored, so the receiver neither
// answers nor deletes anything.
func killedAt(t *testing.T, stored bool) func(receiver.Store) receiver.Store {
	ended := make(chan struct{})
	t.Cleanup(func() { close(ended) })
	return func(under receiver.Store) receiver.Store {
		return blockingStore{Store: under, publish: func(ctx context.Context, msg *natsgo.Msg, under receiver.Store) (bool, error) {
			if stored {
				if _, err := under.Publish(ctx, msg); err != nil {
					return false, err
				}
			}
			<-ended
			return false, context.Canceled
		}}
	}
}

// refusing is a store whose publish the stream refuses with err after the object is stored.
func refusing(err error) func(receiver.Store) receiver.Store {
	return func(under receiver.Store) receiver.Store {
		return blockingStore{Store: under, publish: func(context.Context, *natsgo.Msg, receiver.Store) (bool, error) { return false, err }}
	}
}

// lateAcknowledgement is a store whose publish the stream acknowledges only after the request's
// bound has ended: the receiver answers a timeout, and the stream still stores the delivery.
func lateAcknowledgement(under receiver.Store) receiver.Store {
	return blockingStore{Store: under, publish: func(ctx context.Context, msg *natsgo.Msg, under receiver.Store) (bool, error) {
		<-ctx.Done()
		late, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, _ = under.Publish(late, msg)
		return false, ctx.Err()
	}}
}

// stoppingPublisher is a processor's publisher that publishes as the one under it does until its
// stop: where publishBefore is false, the publish of its stop-th envelope does not happen, and
// where true it does; either way that call then waits for the processor's kill, so the processor
// never acknowledges the delivery.
type stoppingPublisher struct {
	under         processor.Publisher
	stop          int
	publishBefore bool
	reached       chan struct{}
	mu            sync.Mutex
	calls         int
}

func (p *stoppingPublisher) PublishEachWithin(ctx context.Context, item contracts.Envelope, published func(topic string, duplicate, resent bool)) error {
	p.mu.Lock()
	p.calls++
	call := p.calls
	p.mu.Unlock()
	if call < p.stop {
		return p.under.PublishEachWithin(ctx, item, published)
	}
	if p.publishBefore {
		if err := p.under.PublishEachWithin(ctx, item, published); err != nil {
			return err
		}
	}
	if call == p.stop {
		close(p.reached)
	}
	<-ctx.Done()
	return ctx.Err()
}

// stopping is a ProcessorSetup's publisher that stops at its stop-th envelope (stoppingPublisher).
func stopping(stop int, publishBefore bool) (*stoppingPublisher, func(processor.Publisher) processor.Publisher) {
	p := &stoppingPublisher{stop: stop, publishBefore: publishBefore, reached: make(chan struct{})}
	return p, func(under processor.Publisher) processor.Publisher {
		p.under = under
		return p
	}
}

// refusedForGood is a publisher NATS refuses each envelope of for good (bus.ErrRefused).
func refusedForGood(processor.Publisher) processor.Publisher { return refusedPublisher{} }

type refusedPublisher struct{}

func (refusedPublisher) PublishEachWithin(context.Context, contracts.Envelope, func(string, bool, bool)) error {
	return fmt.Errorf("%w: the envelope's subject is one the grant refuses", bus.ErrRefused)
}

// A delivery (R4, R5 and R7), one row for each of its states and events:
// received, its signature checked, its body read, its object stored under its attempt's own name
// where it is large, stored under its route and sender's id, answered, taken by its durable, each
// envelope published, each CI observation recorded, acknowledged, its object deleted; a receiver
// killed before and after the stream's acknowledgement, a processor killed between two publishes
// and after its last, a stream that refuses or acknowledges late, copies within and after the
// duplicate window and after 72 hours, a body that does not decode, an envelope refused for good,
// and the objects the reclaim keeps. Each row runs a receiver through httptest and processors on a
// real NATS server, on the stores of the declaration on an account of its own (proctest.Rig).
func TestTheDeliveryStateTable(t *testing.T) {
	t.Parallel()

	t.Run("a delivery: stored under its route and sender's token, answered, each envelope published, acknowledged", func(t *testing.T) {
		t.Parallel()
		rig := stateRig(t)
		at := rig.StartReceiver(t, intaketest.ReceiverSetup{})
		d := twoEnvelopes(t, "a1d2c3e4-0000-4000-8000-000000000001")
		requireStored(t, send(t, at, d), "the delivery")
		require.Equal(t, uint64(1), rig.Stored(t), "the 2xx came before the stream held the delivery")
		stored, err := rig.JS.GetLastMsg(bus.IntakeDeliveriesStream, delivery.Filter(delivery.GitHub))
		require.NoError(t, err)
		identity := intaketest.Identity(t, delivery.GitHub, d.id, d.digest())
		require.Equal(t, delivery.MessageID(identity), stored.Header.Get(natsgo.MsgIdHdr), "the delivery's message id")
		require.True(t, strings.HasPrefix(stored.Subject, strings.TrimSuffix(delivery.Filter(delivery.GitHub), ">")+identity.Token()+"."),
			"the delivery's subject %s is not its route's and its sender's token's", stored.Subject)
		require.NotContains(t, stored.Subject, d.id, "the delivery's subject names the sender's id")
		for name, values := range stored.Header {
			require.NotContains(t, strings.Join(values, " "), d.id, "the delivery's header %s names the sender's id", name)
		}
		require.Contains(t, string(stored.Data), d.id, "the stored delivery does not carry the sender's id in its content")
		require.Empty(t, rig.Objects(t), "a small body was stored as an object")
		rig.StartProcessor(t, proctest.ProcessorSetup{})
		awaitPublished(t, rig, d.publicationIDs(t))
		awaitAcknowledged(t, rig)
	})

	t.Run("a large delivery: its object stored under its attempt's own name, read back whole, then deleted", func(t *testing.T) {
		t.Parallel()
		rig := stateRig(t)
		at := rig.StartReceiver(t, intaketest.ReceiverSetup{})
		d := large(t, twoEnvelopes(t, "a1d2c3e4-0000-4000-8000-000000000002"))
		requireStored(t, send(t, at, d), "the large delivery")
		objects := rig.Objects(t)
		require.Len(t, objects, 1, "the 2xx came before the body store held the body")
		requireObjectOf(t, objects[0], d)
		rig.StartProcessor(t, proctest.ProcessorSetup{})
		awaitPublished(t, rig, d.publicationIDs(t))
		awaitAcknowledged(t, rig)
		awaitObjects(t, rig, 0)
	})

	t.Run("a CI delivery: each observation recorded before its acknowledgement", func(t *testing.T) {
		t.Parallel()
		rig := stateRig(t)
		at := rig.StartReceiver(t, intaketest.ReceiverSetup{})
		d := githubDelivery{event: ciEvent, id: "a1d2c3e4-0000-4000-8000-000000000003", body: intaketest.GitHubFixture(t, ciFixture)}
		var body map[string]any
		require.NoError(t, json.Unmarshal(d.body, &body))
		want := contracts.GithubCIObservations(ciEvent, body, "")
		require.NotEmpty(t, want, "the CI fixture maps to no observation")
		requireStored(t, send(t, at, d), "the CI delivery")
		rig.StartProcessor(t, proctest.ProcessorSetup{})
		awaitAcknowledged(t, rig)
		require.Equal(t, want, rig.CI.Runs(), "the observations the processor recorded before it acknowledged")
	})

	t.Run("a Slack event: stored within its bound, answered, published, acknowledged", func(t *testing.T) {
		t.Parallel()
		rig := stateRig(t)
		at := rig.StartReceiver(t, intaketest.ReceiverSetup{})
		status := intaketest.Send(t, intaketest.SlackRequest(t, at.URL(t, delivery.Slack), []byte(slackEvent), time.Now()))
		requireStored(t, status, "the Slack event")
		require.Equal(t, uint64(1), rig.Stored(t))
		var body map[string]any
		require.NoError(t, json.Unmarshal([]byte(slackEvent), &body))
		var ids []string
		for _, item := range contracts.SlackEnvelopes(contracts.SlackEnvelopeInput{Body: body, EventID: "e", TraceID: "t"}) {
			ids = append(ids, bus.ForwardMsgID(item.DedupeKey, item.Topic))
		}
		require.NotEmpty(t, ids)
		rig.StartProcessor(t, proctest.ProcessorSetup{})
		awaitPublished(t, rig, ids)
		awaitAcknowledged(t, rig)
	})

	t.Run("receiver killed after the object's acknowledgement and before the stream's: GitHub's redelivery is processed once", func(t *testing.T) {
		t.Parallel()
		rig := stateRig(t)
		d := large(t, twoEnvelopes(t, "a1d2c3e4-0000-4000-8000-000000000004"))
		killed := rig.StartReceiver(t, intaketest.ReceiverSetup{Store: killedAt(t, false)})
		require.Zero(t, send(t, killed, d), "a killed receiver answered")
		require.Zero(t, rig.Stored(t), "the stream holds a delivery the killed receiver never stored")
		first := awaitObjects(t, rig, 1)
		requireStored(t, send(t, rig.StartReceiver(t, intaketest.ReceiverSetup{}), d), "GitHub's redelivery")
		rig.StartProcessor(t, proctest.ProcessorSetup{})
		awaitPublished(t, rig, d.publicationIDs(t))
		awaitAcknowledged(t, rig)
		require.Equal(t, first, awaitObjects(t, rig, 1), "the processor deleted another attempt's object, or not its own")
	})

	t.Run("receiver killed after the stream's acknowledgement and before the answer: the delivery is processed, its redelivery a duplicate", func(t *testing.T) {
		t.Parallel()
		rig := stateRig(t)
		d := twoEnvelopes(t, "a1d2c3e4-0000-4000-8000-000000000005")
		require.Zero(t, send(t, rig.StartReceiver(t, intaketest.ReceiverSetup{Store: killedAt(t, true)}), d), "a killed receiver answered")
		require.Equal(t, uint64(1), rig.Stored(t))
		again := rig.StartReceiver(t, intaketest.ReceiverSetup{})
		requireStored(t, send(t, again, d), "GitHub's redelivery within the window")
		require.Equal(t, int64(1), intaketest.Count(again.Metrics, receiver.DeliveriesMetric, map[string]string{"route": "github", "outcome": "duplicate"}))
		require.Equal(t, uint64(1), rig.Stored(t), "the redelivery within the window added a copy")
		rig.StartProcessor(t, proctest.ProcessorSetup{})
		awaitPublished(t, rig, d.publicationIDs(t))
		awaitAcknowledged(t, rig)
	})

	for name, publishBefore := range map[string]bool{
		"processor killed after its take, between two publishes": false,
		"redelivered after a publish":                            true,
	} {
		t.Run(name+": each envelope published once, then acknowledged", func(t *testing.T) {
			t.Parallel()
			rig := stateRig(t)
			d := twoEnvelopes(t, "a1d2c3e4-0000-4000-8000-00000000000"+map[bool]string{false: "6", true: "7"}[publishBefore])
			requireStored(t, send(t, rig.StartReceiver(t, intaketest.ReceiverSetup{}), d), "the delivery")
			stop := 2
			stopped, publisher := stopping(stop, publishBefore)
			first := rig.StartProcessor(t, proctest.ProcessorSetup{Holder: "processor-a", Publisher: publisher})
			testwait.Receive(t, "the processor to reach its envelope "+fmt.Sprint(stop), stopped.reached)
			first.Kill(t)
			require.Equal(t, uint64(1), rig.Stored(t), "the killed processor acknowledged the delivery")
			rig.StartProcessor(t, proctest.ProcessorSetup{Holder: "processor-b"})
			awaitPublished(t, rig, d.publicationIDs(t))
			awaitAcknowledged(t, rig)
		})
	}

	for name, refusal := range map[string]error{
		"full":  receiver.ErrStoreFull,
		"error": errors.Join(receiver.ErrRefused, errors.New("the stream answered an error")),
	} {
		t.Run("the stream refuses ("+name+") after the object is stored: the receiver deletes its own object", func(t *testing.T) {
			t.Parallel()
			rig := stateRig(t)
			d := large(t, twoEnvelopes(t, "a1d2c3e4-0000-4000-8000-0000000000"+map[string]string{"full": "08", "error": "09"}[name]))
			status := send(t, rig.StartReceiver(t, intaketest.ReceiverSetup{Store: refusing(refusal)}), d)
			require.Equal(t, http.StatusServiceUnavailable, status)
			require.Zero(t, rig.Stored(t))
			require.Empty(t, rig.Objects(t), "the receiver kept its own attempt's object after the stream refused the delivery")
		})
	}

	t.Run("a store timeout, then the stream's late acknowledgement: the object stays, and the delivery is processed", func(t *testing.T) {
		t.Parallel()
		rig := stateRig(t)
		d := large(t, twoEnvelopes(t, "a1d2c3e4-0000-4000-8000-000000000010"))
		status := send(t, rig.StartReceiver(t, intaketest.ReceiverSetup{Store: lateAcknowledgement, GitHubBound: 500 * time.Millisecond}), d)
		require.Equal(t, http.StatusServiceUnavailable, status, "a delivery stored after its bound was answered %d", status)
		testwait.Until(t, "the late delivery stored", func() (uint64, bool) { n := rig.Stored(t); return n, n == 1 })
		awaitObjects(t, rig, 1)
		rig.StartProcessor(t, proctest.ProcessorSetup{})
		awaitPublished(t, rig, d.publicationIDs(t))
		awaitAcknowledged(t, rig)
		awaitObjects(t, rig, 0)
	})

	t.Run("a copy within the 2-minute window: the receiver deletes the copy's own object", func(t *testing.T) {
		t.Parallel()
		rig := stateRig(t)
		at := rig.StartReceiver(t, intaketest.ReceiverSetup{})
		d := large(t, twoEnvelopes(t, "a1d2c3e4-0000-4000-8000-000000000011"))
		requireStored(t, send(t, at, d), "the delivery")
		first := rig.Objects(t)
		requireStored(t, send(t, at, d), "its copy within the window")
		require.Equal(t, int64(1), intaketest.Count(at.Metrics, receiver.DeliveriesMetric, map[string]string{"route": "github", "outcome": "duplicate"}))
		require.Equal(t, uint64(1), rig.Stored(t))
		require.Equal(t, first, awaitObjects(t, rig, 1), "the copy's object outlived its duplicate answer, or the first's went")
		rig.StartProcessor(t, proctest.ProcessorSetup{})
		awaitPublished(t, rig, d.publicationIDs(t))
		awaitAcknowledged(t, rig)
		awaitObjects(t, rig, 0)
	})

	t.Run("a copy of a large delivery waiting in a backlog, refused at a full store, then sent again within and after the window: the first body reads back whole", func(t *testing.T) {
		t.Parallel()
		window := time.Second
		rig := stateRig(t, intaketest.DuplicateWindow(window))
		at := rig.StartReceiver(t, intaketest.ReceiverSetup{})
		d := large(t, twoEnvelopes(t, "a1d2c3e4-0000-4000-8000-000000000012"))
		requireStored(t, send(t, at, d), "the delivery, which waits in a backlog")
		first := rig.Objects(t)
		require.Len(t, first, 1)
		require.Equal(t, http.StatusServiceUnavailable, send(t, rig.StartReceiver(t, intaketest.ReceiverSetup{Store: refusing(receiver.ErrStoreFull)}), d), "the copy at a full store")
		require.Equal(t, first, rig.Objects(t), "the refused copy's object stayed, or the first's went")
		requireStored(t, send(t, at, d), "the copy within the window")
		require.Equal(t, first, awaitObjects(t, rig, 1), "the duplicate's object stayed, or the first's went")
		time.Sleep(window + 500*time.Millisecond) // The stream's own duplicate window, on its clock.
		requireStored(t, send(t, at, d), "the copy after the window")
		require.Equal(t, uint64(2), rig.Stored(t), "the copy after the window is not stored again")
		require.Len(t, rig.Objects(t), 2)
		rig.StartProcessor(t, proctest.ProcessorSetup{})
		awaitPublished(t, rig, d.publicationIDs(t))
		awaitAcknowledged(t, rig)
		awaitObjects(t, rig, 0)
	})

	t.Run("a copy after the window within 72 hours: no new envelope", func(t *testing.T) {
		t.Parallel()
		window := time.Second
		rig := stateRig(t, intaketest.DuplicateWindow(window))
		at := rig.StartReceiver(t, intaketest.ReceiverSetup{})
		d := twoEnvelopes(t, "a1d2c3e4-0000-4000-8000-000000000013")
		requireStored(t, send(t, at, d), "the delivery")
		running := rig.StartProcessor(t, proctest.ProcessorSetup{})
		awaitPublished(t, rig, d.publicationIDs(t))
		awaitAcknowledged(t, rig)
		time.Sleep(window + 500*time.Millisecond) // The stream's own duplicate window, on its clock.
		requireStored(t, send(t, at, d), "the copy after the window")
		awaitAcknowledged(t, rig)
		awaitPublished(t, rig, d.publicationIDs(t))
		require.Zero(t, intaketest.Count(running.Metrics, processor.LateCopiesMetric, nil), "a copy within 72 hours was counted late")
	})

	t.Run("a copy taken more than 72 hours after it was stored: counted by its hook", func(t *testing.T) {
		t.Parallel()
		rig := stateRig(t)
		stored := time.Now()
		at := rig.StartReceiver(t, intaketest.ReceiverSetup{Clock: clocktest.New(stored)})
		d := twoEnvelopes(t, "a1d2c3e4-0000-4000-8000-000000000014")
		requireStored(t, send(t, at, d), "the delivery")
		late := rig.StartProcessor(t, proctest.ProcessorSetup{Clock: clocktest.New(stored.Add(processor.LateCopyAge + time.Minute))})
		awaitAcknowledged(t, rig)
		hook := delivery.HookLabel(proctest.GitHubHeaders(proctest.FirstApp.Hook)["X-GitHub-Hook-ID"])
		require.Equal(t, int64(1), intaketest.Count(late.Metrics, processor.LateCopiesMetric, map[string]string{"hook": hook}),
			"%s:\n%s", processor.LateCopiesMetric, late.Metrics.Text(processor.LateCopiesMetric))
	})

	t.Run("a body that does not decode: acknowledged, counted malformed and not processed, logged with its sender's id", func(t *testing.T) {
		t.Parallel()
		rig := stateRig(t)
		d := githubDelivery{event: twoEnvelopesEvent, id: "a1d2c3e4-0000-4000-8000-000000000015", body: []byte("this body is not JSON {")}
		requireStored(t, send(t, rig.StartReceiver(t, intaketest.ReceiverSetup{}), d), "the delivery whose body does not decode")
		running := rig.StartProcessor(t, proctest.ProcessorSetup{})
		awaitAcknowledged(t, rig)
		require.Equal(t, int64(1), intaketest.Count(running.Metrics, processor.ProcessedMetric, map[string]string{"route": "github", "outcome": processor.Malformed}))
		require.Zero(t, intaketest.Count(running.Metrics, processor.ProcessedMetric, map[string]string{"route": "github", "outcome": processor.Processed}))
		require.Empty(t, rig.PublicationIDs(t), "a body that does not decode published an envelope")
		require.Contains(t, rig.Logs.String(), d.id, "no line names the malformed delivery's sender id")
	})

	t.Run("an envelope refused for good: the delivery held, then acknowledged", func(t *testing.T) {
		t.Parallel()
		rig := stateRig(t)
		d := twoEnvelopes(t, "a1d2c3e4-0000-4000-8000-000000000016")
		requireStored(t, send(t, rig.StartReceiver(t, intaketest.ReceiverSetup{}), d), "the delivery")
		running := rig.StartProcessor(t, proctest.ProcessorSetup{Publisher: refusedForGood})
		awaitAcknowledged(t, rig)
		require.Equal(t, []string{held.Key(intaketest.Identity(t, delivery.GitHub, d.id, d.digest()))}, rig.HeldKeys(t), "the delivery was acknowledged with no held record")
		awaitCount(t, running.Metrics, processor.ProcessedMetric, map[string]string{"route": "github", "outcome": processor.Held}, 1)
	})

	t.Run("an object whose delivery waits in a backlog: not reclaimed", func(t *testing.T) {
		t.Parallel()
		rig := stateRig(t)
		clk := clocktest.New(time.Now())
		d := large(t, twoEnvelopes(t, "a1d2c3e4-0000-4000-8000-000000000017"))
		requireStored(t, send(t, rig.StartReceiver(t, intaketest.ReceiverSetup{}), d), "the delivery, which waits in a backlog")
		backlog := rig.NewProcessor(t, proctest.ProcessorSetup{Clock: clk})
		reclaimPass(t, backlog, 0)
		clk.Advance(2 * processor.ReclaimAge)
		deleted, err := backlog.Reclaim(t.Context())
		require.NoError(t, err)
		require.Zero(t, deleted, "the reclaim deleted the object of a delivery that waits in a backlog")
		require.Len(t, rig.Objects(t), 1)
	})

	t.Run("an object a held record names: not reclaimed", func(t *testing.T) {
		t.Parallel()
		rig := stateRig(t)
		clk := clocktest.New(time.Now())
		d := large(t, twoEnvelopes(t, "a1d2c3e4-0000-4000-8000-000000000018"))
		requireStored(t, send(t, rig.StartReceiver(t, intaketest.ReceiverSetup{}), d), "the delivery")
		holding := rig.StartProcessor(t, proctest.ProcessorSetup{Publisher: refusedForGood})
		awaitAcknowledged(t, rig)
		holding.Kill(t)
		require.Len(t, rig.HeldKeys(t), 1)
		later := rig.NewProcessor(t, proctest.ProcessorSetup{Clock: clk})
		reclaimPass(t, later, 0)
		clk.Advance(2 * processor.ReclaimAge)
		deleted, err := later.Reclaim(t.Context())
		require.NoError(t, err)
		require.Zero(t, deleted, "the reclaim deleted the object a held record names")
		require.Len(t, rig.Objects(t), 1)
	})
}
