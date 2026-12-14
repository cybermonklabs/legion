//go:build odatrace && unix

package topology_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/topology"
)

// remakeCycles is how many times TestForcedOrderTheRemakeSendsAgainTheConsumerReadNoMemberAnswers
// deletes Dispatch's durable and makes it again on one hub (remakeConsumer); forcedCycle is the one
// cycle in which no member answers AddConsumer's read of the durable; unansweredWait is the longest
// the forced cycle's unanswered send may take: testnats' readWait (10 s), which remakeConsumer gives
// each send, and 5 s for the scheduler.
const (
	remakeCycles   = 200
	forcedCycle    = 1
	unansweredWait = 15 * time.Second
)

// Dispatch's durable, deleted and made again 200 times on one three-member hub (remakeConsumer), is
// each time a new consumer: created after the one it replaced, with nothing delivered or
// acknowledged, every copy current, and exactly the configuration the cycle asked for, the last
// one's with a new ack wait and the other storage.
//
// One early cycle forces the order in which no member answers AddConsumer's read of the durable
// after the delete. Once every member has applied the removal (testnats.Cluster.AwaitMetaApplied),
// none holds the durable's assignment: the meta leader answers a read of it "consumer not found",
// and the other members answer no read of a consumer they hold no assignment of while the meta
// group has a leader (nats-server v2.15.1 jsConsumerInfoRequest). The cycle holds that read on the
// meta leader before it is served (testnats.APIWorker), as a meta leader whose API queue keeps the
// read past its client's wait does. The admin's JetStream context traces each request
// (nats.ClientTrace). Once AddConsumer has drawn no answer within its wait, it releases the hold
// and gives remakeConsumer that send's error, naming the request that drew no answer. The cycle
// then requires that request to be AddConsumer's read of the durable, the one request with no
// answer, its send to have ended within unansweredWait, and the remake to have made the durable
// all the same.
//
// The cycle holds the read, not the meta leader's apply of the removal, the order remakeConsumer
// names: a meta leader that still holds the deleted durable's assignment answers no read of it only
// while its copy of the group names a leader. The leader's stop hands the group to a follower
// (consumer.go stopWithFlags, raft.go StepDown), whose campaign, or the meta leader's own election
// timeout, leaves that copy with none, and once JetStream has run 10 s the meta leader answers
// 10008 (isGroupLeaderless), which AwaitReply sends again as it does a timeout.
//
// The controls are testnats.AwaitReply without its second send, and remakeConsumer's AddConsumer
// without its bound: the forced cycle then fails, the first once the read's wait (testnats'
// readWait, 10 s) ends, the second once the read has waited past unansweredWait for the test's
// deadline, each naming the read of the durable that drew no answer.
func TestForcedOrderTheRemakeSendsAgainTheConsumerReadNoMemberAnswers(t *testing.T) {
	// Not parallel: testnats.Hook installs the linked server's process-wide hook.
	h := startHub(t)
	h.applied(t, topology.Declared())
	hooks := testnats.Hook(t)
	const (
		revisions = topology.CIRevisionsStream
		durable   = topology.DispatchCIRevisionsDurable
	)
	copies := revisionsRow(t).Consumers[0].Config.Replicas
	setup := h.admin
	traced, trace := tracedAdminOn(t, h.cluster.URL())
	admin := &unansweredRelease{JetStreamContext: traced, t: t, cluster: h.cluster, hooks: hooks, trace: trace}
	h.admin = admin

	previous := testnats.AwaitConsumerCopies(t, setup, revisions, durable, copies)
	for cycle := range remakeCycles {
		change := func(c *nats.ConsumerConfig) {
			c.AckWait = time.Minute + time.Duration(cycle)*time.Second
			c.MemoryStorage = cycle%2 == 0
		}
		admin.forced = cycle == forcedCycle
		h.remakeConsumer(t, revisions, durable, change)
		if cycle == forcedCycle {
			read := "$JS.API.CONSUMER.INFO." + revisions + "." + durable
			if !slices.Equal(admin.unanswered, []string{read}) {
				t.Fatalf("cycle %d: the requests that drew no answer while the meta leader held the read were %q, want AddConsumer's read of the durable alone, %s", cycle, admin.unanswered, read)
			}
		}
		remade := testnats.AwaitConsumerCopies(t, setup, revisions, durable, copies)
		if err := checkRemadeConsumer(t, previous, remade, change); err != nil {
			t.Fatalf("cycle %d: %v", cycle, err)
		}
		previous = remade
	}
	t.Logf("made %s on %s again %d times on one hub; in cycle %d no member answered AddConsumer's read of it", durable, revisions, remakeCycles, forcedCycle)
}

// tracedAdminOn opens an admin connection to url, closed when t ends, and traces its JetStream
// requests with the test's own wait.
func tracedAdminOn(t *testing.T, url string) (nats.JetStreamContext, *requestTrace) {
	t.Helper()
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	trace := &requestTrace{}
	traced, err := conn.JetStream(testnats.MaxWait(t), nats.ClientTrace{RequestSent: trace.sent, ResponseReceived: trace.answered})
	if err != nil {
		t.Fatalf("open the admin's JetStream: %v", err)
	}
	return traced, trace
}

// checkRemadeConsumer requires the changed configuration, a later creation time and no delivery
// or acknowledgement state. It formats a diagnostic only when an invariant fails.
func checkRemadeConsumer(t *testing.T, previous, remade *nats.ConsumerInfo, change func(*nats.ConsumerConfig)) error {
	t.Helper()
	asked := previous.Config
	change(&asked)
	got := remade.Config
	got.Metadata = bus.OwnMetadata(got.Metadata, 0)
	asked.Metadata = bus.OwnMetadata(asked.Metadata, 0)
	if !reflect.DeepEqual(got, asked) {
		return fmt.Errorf("the remade durable's configuration is %s, want %s", configJSON(t, got), configJSON(t, asked))
	}
	if !remade.Created.After(previous.Created) {
		return fmt.Errorf("the remade durable was created at %s, not after the one it replaced, created at %s", remade.Created, previous.Created)
	}
	if remade.Delivered.Consumer != 0 || remade.AckFloor.Consumer != 0 || remade.NumAckPending != 0 || remade.NumRedelivered != 0 || remade.NumPending != 0 {
		return fmt.Errorf("the remade durable delivered %d, acknowledged to %d, holds %d awaiting acknowledgement, %d redelivered and %d pending, want a new consumer with none",
			remade.Delivered.Consumer, remade.AckFloor.Consumer, remade.NumAckPending, remade.NumRedelivered, remade.NumPending)
	}
	return nil
}

// unansweredRelease is the admin's JetStream context in the forced row. The forced cycle's first
// AddConsumer waits until every running member has applied the meta group, holds the meta leader's
// read of the consumer before it is served (testnats.APIWorker) and, once that send drew no answer
// within its wait, records the request that drew none (requestTrace), releases the hold and returns
// that send's error, naming the request. Every other AddConsumer is the embedded context's.
type unansweredRelease struct {
	nats.JetStreamContext
	t       *testing.T
	cluster *testnats.Cluster
	hooks   *testnats.Hooks
	trace   *requestTrace
	// forced is set during the forced cycle.
	forced bool
	// hold parks the meta leader's read of the consumer, nil before the forced cycle's first
	// AddConsumer.
	hold *testnats.Hold
	// unanswered are the subjects of the requests that drew no answer while hold held.
	unanswered []string
}

func (a *unansweredRelease) AddConsumer(stream string, config *nats.ConsumerConfig, opts ...nats.JSOpt) (*nats.ConsumerInfo, error) {
	if !a.forced || a.hold != nil {
		return a.JetStreamContext.AddConsumer(stream, config, opts...)
	}
	a.cluster.AwaitMetaApplied(a.t)
	meta := a.cluster.MetaLeader()
	if meta < 0 {
		a.t.Fatal("no running member leads the meta group")
	}
	metaName := a.cluster.Name(meta)
	read := "$JS.API.CONSUMER.INFO." + stream + "." + config.Durable
	a.hold = a.hooks.Hold(testnats.APIWorker, testnats.OnServer(a.cluster.Servers[meta]), testnats.Subject(read))
	sent := time.Now()
	info, err := a.JetStreamContext.AddConsumer(stream, config, opts...)
	if !errors.Is(err, nats.ErrTimeout) && !errors.Is(err, context.DeadlineExceeded) {
		a.hold.Release()
		a.t.Fatalf("AddConsumer returned %v while the meta leader %s held its read %s, want that read to draw no answer", err, metaName, read)
	}
	subject := a.trace.pending()
	a.unanswered = append(a.unanswered, subject)
	waited := time.Since(sent)
	if waited > unansweredWait {
		a.hold.Release()
		a.t.Fatalf("AddConsumer's request %s drew no answer and its send ended after %s, past %s: each send of the remake must wait testnats' readWait at most, not the test's deadline",
			subject, waited.Round(time.Millisecond), unansweredWait)
	}
	a.t.Logf("AddConsumer's request %s drew no answer; its bounded wait ended after %s (%v); releasing the meta leader %s, held at %s", subject, waited.Round(time.Millisecond), err, metaName, a.hold.Reached(a.t))
	a.hold.Release()
	return info, fmt.Errorf("%s drew no answer: %w", subject, err)
}

// requestTrace is the subject of the JetStream API request a context sent last, while that request
// has had no answer, and "" once it has (nats.ClientTrace).
type requestTrace struct {
	subject string
}

func (r *requestTrace) sent(subject string, _ []byte) {
	r.subject = subject
}

func (r *requestTrace) answered(string, []byte, nats.Header) {
	r.subject = ""
}

func (r *requestTrace) pending() string {
	return r.subject
}

// configJSON is config as the consumer API writes it, for a failure.
func configJSON(t *testing.T, config nats.ConsumerConfig) string {
	t.Helper()
	data, err := json.Marshal(config)
	if err != nil {
		t.Fatalf("encode a consumer configuration: %v", err)
	}
	return string(data)
}
