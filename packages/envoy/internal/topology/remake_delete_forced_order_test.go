//go:build odatrace && unix

package topology_test

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/topology"
)

// A delete retry's real not-found answer can coexist with the old applied consumer. Each member
// is held before applying an earlier decoy assignment, so none can apply the durable's removal or
// answer its first delete. The meta leader still accepts that delete and tracks its in-flight
// tombstone, which makes the retry answer not found. ConsumerInfo prefers the old applied
// assignment and still reads the durable. The remake's first confirmation read must find that
// old consumer before the holds are released; it must then read not found before recreating it.
// Without that confirmation, AddConsumer reads the old configuration and refuses the new one as
// ErrConsumerNameAlreadyInUse. No request or reply is fabricated or dropped.
func TestForcedOrderTheRemakeConfirmsAnUnansweredDelete(t *testing.T) {
	// Not parallel: testnats.Hook installs the linked server's process-wide hook.
	h := startHub(t)
	h.applied(t, []topology.Store{revisionsRow(t)})
	hooks := testnats.Hook(t)
	const (
		revisions = topology.CIRevisionsStream
		durable   = topology.DispatchCIRevisionsDurable
	)
	copies := revisionsRow(t).Consumers[0].Config.Replicas
	setup := h.admin
	previous := testnats.AwaitConsumerCopies(t, setup, revisions, durable, copies)
	holds := make([]*testnats.Hold, len(h.cluster.Servers))
	for i, srv := range h.cluster.Servers {
		holds[i] = hooks.Hold(testnats.MetaApply, testnats.OnServer(srv), testnats.Stream(revisions), testnats.Consumer(remakeDecoy))
	}
	decoyMade := make(chan error, 1)
	go func() {
		decoyMade <- testnats.AwaitReply(t, "make the decoy before the held delete", func(wait time.Duration) error {
			_, err := setup.AddConsumer(revisions, &nats.ConsumerConfig{Durable: remakeDecoy, AckPolicy: nats.AckExplicitPolicy}, nats.MaxWait(wait))
			return err
		})
	}()
	for _, hold := range holds {
		t.Logf("held before the decoy assignment: %s", hold.Reached(t))
	}

	conn := testnats.Connect(t, h.cluster.URL())
	t.Cleanup(conn.Close)
	trace := &requestTrace{}
	traced, err := conn.JetStream(testnats.MaxWait(t), nats.ClientTrace{RequestSent: trace.sent, ResponseReceived: trace.answered})
	if err != nil {
		t.Fatalf("open the admin's JetStream: %v", err)
	}
	admin := &deleteConfirmationRelease{JetStreamContext: traced, t: t, trace: trace, holds: holds, previous: previous}
	h.admin = admin
	change := func(c *nats.ConsumerConfig) {
		c.AckPolicy = nats.AckAllPolicy
		c.AckWait = time.Minute
		c.MemoryStorage = true
	}
	h.remakeConsumer(t, revisions, durable, change)
	if admin.deletes != 2 || !admin.retryMissing || !admin.oldRead || !admin.removedRead {
		t.Fatalf("remake made %d delete sends, retry not found %t, confirmation read old consumer %t and then not found %t; want two sends and every observation", admin.deletes, admin.retryMissing, admin.oldRead, admin.removedRead)
	}
	if err := testwait.Receive(t, "the decoy's create", decoyMade); err != nil {
		t.Fatalf("make the decoy %s on %s: %v", remakeDecoy, revisions, err)
	}
	remade := testnats.AwaitConsumerCopies(t, setup, revisions, durable, copies)
	asked := previous.Config
	change(&asked)
	got := remade.Config
	got.Metadata = bus.OwnMetadata(got.Metadata, 0)
	asked.Metadata = bus.OwnMetadata(asked.Metadata, 0)
	if !reflect.DeepEqual(got, asked) {
		t.Fatalf("the remade durable's configuration is %s, want %s", configJSON(t, got), configJSON(t, asked))
	}
	if !remade.Created.After(previous.Created) {
		t.Fatalf("the remade durable was created at %s, not after the one it replaced, created at %s", remade.Created, previous.Created)
	}
	if remade.Delivered.Consumer != 0 || remade.AckFloor.Consumer != 0 || remade.NumAckPending != 0 || remade.NumRedelivered != 0 || remade.NumPending != 0 {
		t.Fatalf("the remade durable delivered %d, acknowledged to %d, holds %d awaiting acknowledgement, %d redelivered and %d pending, want a new consumer with none",
			remade.Delivered.Consumer, remade.AckFloor.Consumer, remade.NumAckPending, remade.NumRedelivered, remade.NumPending)
	}
}

// deleteConfirmationRelease observes real replies without replacing them. The retry must return
// not found while a separate read still finds the old consumer. Only the remake's subsequent
// ConsumerInfo confirmation releases the meta-application holds after finding the old state
// once; AddConsumer's own pre-read is internal to the embedded context and cannot release them.
// All observations and callbacks run on the test goroutine.
type deleteConfirmationRelease struct {
	nats.JetStreamContext
	t            *testing.T
	trace        *requestTrace
	holds        []*testnats.Hold
	previous     *nats.ConsumerInfo
	deletes      int
	retryMissing bool
	oldRead      bool
	removedRead  bool
}

func (a *deleteConfirmationRelease) DeleteConsumer(stream, consumer string, opts ...nats.JSOpt) error {
	a.deletes++
	err := a.JetStreamContext.DeleteConsumer(stream, consumer, opts...)
	if a.deletes == 1 {
		subject := "$JS.API.CONSUMER.DELETE." + stream + "." + consumer
		if !(errors.Is(err, nats.ErrTimeout) || errors.Is(err, context.DeadlineExceeded)) || a.trace.pending() != subject {
			a.t.Fatalf("first delete returned %v with unanswered request %q, want no answer to %s", err, a.trace.pending(), subject)
		}
		a.t.Logf("first delete %s drew no answer within its bounded wait: %v", subject, err)
		return err
	}
	if !errors.Is(err, nats.ErrConsumerNotFound) {
		a.t.Fatalf("delete retry returned %v, want the real in-flight not-found answer", err)
	}
	info, readErr := a.JetStreamContext.ConsumerInfo(stream, consumer, opts...)
	if readErr != nil || !info.Created.Equal(a.previous.Created) || info.Config.AckPolicy != a.previous.Config.AckPolicy {
		a.t.Fatalf("delete retry returned not found but the old applied consumer was not readable: info %+v, error %v", info, readErr)
	}
	a.retryMissing = true
	a.t.Logf("delete retry returned %v while ConsumerInfo still reads the old consumer created at %s", err, info.Created)
	return err
}

func (a *deleteConfirmationRelease) ConsumerInfo(stream, consumer string, opts ...nats.JSOpt) (*nats.ConsumerInfo, error) {
	info, err := a.JetStreamContext.ConsumerInfo(stream, consumer, opts...)
	if !a.retryMissing {
		return info, err
	}
	if !a.oldRead {
		if err != nil || !info.Created.Equal(a.previous.Created) || info.Config.AckPolicy != a.previous.Config.AckPolicy {
			a.t.Fatalf("the remake's first removal confirmation read info %+v, error %v, want the old applied consumer", info, err)
		}
		a.oldRead = true
		a.t.Logf("the remake read the old applied consumer after the retry's not-found answer; releasing every member's meta apply")
		for _, hold := range a.holds {
			hold.Release()
		}
	} else if errors.Is(err, nats.ErrConsumerNotFound) {
		a.removedRead = true
		a.t.Logf("the remake confirmed the applied consumer is absent: %v", err)
	}
	return info, err
}
