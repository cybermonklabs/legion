package topology_test

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
)

// ciDeliverySubject is the CI lane's subject of a delivery of event from the repository
// acme/<repo>, as the webhook listener names it (contracts.GithubCISubject).
func ciDeliverySubject(repo, event string) string {
	return "notifications.ci.acme." + repo + "." + event
}

// storeCIDelivery stores body on subject in the CI events stream through js as the webhook listener
// stores a delivery, under the message id github.<guid> and expecting that stream, and returns its
// sequence. A send that no member routes yet is sent again, and the message id keeps it one
// message.
func storeCIDelivery(t *testing.T, js nats.JetStreamContext, subject, guid string, body []byte) uint64 {
	t.Helper()
	return testwait.Until(t, "the CI events stream to store "+subject, func() (uint64, bool) {
		ack, err := js.Publish(subject, body, nats.MsgId("github."+guid), nats.ExpectStream(topology.CIEventsStream))
		if err != nil {
			return 0, false
		}
		return ack.Sequence, true
	})
}

// ciIntakeReader binds Dispatch's CI durable on conn as the CI intake does (delivery.ciIntake.Run):
// a pull subscription bound to the durable by name, with no read of its configuration, which sends
// the durable's pull alone and is answered under conn's inbox prefix.
func ciIntakeReader(t *testing.T, conn *nats.Conn) *nats.Subscription {
	t.Helper()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	sub, err := js.PullSubscribe("", topology.DispatchCIDeliveryDurable,
		nats.Bind(topology.CIEventsStream, topology.DispatchCIDeliveryDurable), nats.SkipConsumerLookup())
	if err != nil {
		t.Fatalf("bind %s on %s: %v", topology.DispatchCIDeliveryDurable, topology.CIEventsStream, err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	return sub
}

// pullOne is the CI intake's pull: one message, waited for until the test's deadline.
func pullOne(t *testing.T, sub *nats.Subscription) *nats.Msg {
	t.Helper()
	msgs, err := sub.Fetch(1, nats.Context(testwait.Context(t)))
	if err != nil || len(msgs) != 1 {
		t.Fatalf("pull one message from %s: %d messages, %v", topology.DispatchCIDeliveryDurable, len(msgs), err)
	}
	return msgs[0]
}

// awaitCIDurable waits until the admin's read of Dispatch's CI durable holds, and returns that read.
func awaitCIDurable(t *testing.T, admin nats.JetStreamContext, what string, holds func(*nats.ConsumerInfo) bool) *nats.ConsumerInfo {
	t.Helper()
	return testwait.Until(t, "the CI durable to hold "+what, func() (*nats.ConsumerInfo, bool) {
		info, err := admin.ConsumerInfo(topology.CIEventsStream, topology.DispatchCIDeliveryDurable)
		return info, err == nil && holds(info)
	})
}

// stored is the number of messages stream holds, as the admin reads it.
func (h *hub) stored(t *testing.T, stream string) uint64 {
	t.Helper()
	info, err := h.admin.StreamInfo(stream)
	if err != nil {
		t.Fatalf("read stream %s: %v", stream, err)
	}
	return info.State.Msgs
}

// pullInOrder pulls one delivery from sub for each of bodies, in order, fails t where a delivery
// holds another body, and acknowledges each.
func pullInOrder(t *testing.T, sub *nats.Subscription, bodies ...string) {
	t.Helper()
	for i, body := range bodies {
		msg := pullOne(t, sub)
		if string(msg.Data) != body {
			t.Fatalf("the durable's delivery %d is %q, want %q", i+1, msg.Data, body)
		}
		if err := msg.Ack(); err != nil {
			t.Fatalf("acknowledge %q: %v", body, err)
		}
	}
}

// Dispatch's CI durable starts at the earliest delivery the stream retains, not past it, and hands
// the CI intake the deliveries in the stream's order. A hub that holds the CI events stream an
// earlier release made, with a delivery its writer stored, takes the durable at the next apply, as
// the one change, and the intake's first pull takes that earlier delivery, then the one stored
// after the apply. Once the durable is deleted, a delivery stored while none exists is one no
// intake read; the fixed-mode apply makes the durable again, and it hands the intake the three
// deliveries the stream still holds, the two the deleted durable acknowledged and the unread one,
// skipping none. The stream keeps all three after the acknowledgements, at limits retention.
func TestTheCIDurableHandsTheIntakeEveryDeliveryTheStreamHolds(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	row := rowNamed(t, topology.CIEventsStream)
	h.applied(t, withoutConsumers([]topology.Store{row}))
	storeCIDelivery(t, h.js, ciDeliverySubject("widgets", "workflow_job"), "earlier", []byte("stored before the durable"))

	want := []reconcile.Change{{Stream: topology.CIEventsStream, Consumer: topology.DispatchCIDeliveryDurable}}
	if changes := h.applied(t, []topology.Store{row}); !slices.Equal(changes, want) {
		t.Fatalf("the apply over a stream of an earlier release made %v, want %v", changes, want)
	}
	next := storeCIDelivery(t, h.js, ciDeliverySubject("widgets", "workflow_run"), "next", []byte("stored after the durable"))
	reader := testnats.Connect(t, h.cluster.URL())
	t.Cleanup(reader.Close)
	sub := ciIntakeReader(t, reader)
	pullInOrder(t, sub, "stored before the durable", "stored after the durable")
	awaitCIDurable(t, h.admin, "both deliveries acknowledged and nothing pending", func(info *nats.ConsumerInfo) bool {
		return info.AckFloor.Stream == next && info.NumAckPending == 0 && info.NumPending == 0
	})

	if err := h.admin.DeleteConsumer(topology.CIEventsStream, topology.DispatchCIDeliveryDurable, nats.Context(testwait.Context(t))); err != nil {
		t.Fatalf("delete %s: %v", topology.DispatchCIDeliveryDurable, err)
	}
	// The durable's leader answered the delete once it applied the removal; Apply's read of the
	// durable is answered from the meta leader's assignments, which may apply it later.
	h.cluster.AwaitMetaApplied(t)
	unread := storeCIDelivery(t, h.js, ciDeliverySubject("widgets", "workflow_job"), "unread", []byte("stored while no durable was"))
	if changes := h.applied(t, []topology.Store{row}); !slices.Equal(changes, want) {
		t.Fatalf("the apply after the durable's delete made %v, want %v", changes, want)
	}
	pullInOrder(t, sub, "stored before the durable", "stored after the durable", "stored while no durable was")
	awaitCIDurable(t, h.admin, "every delivery acknowledged again and nothing pending", func(info *nats.ConsumerInfo) bool {
		return info.AckFloor.Stream == unread && info.NumAckPending == 0 && info.NumPending == 0
	})
	if stored := h.stored(t, topology.CIEventsStream); stored != 3 {
		t.Fatalf("%s holds %d messages after the acknowledgements, want all three deliveries", topology.CIEventsStream, stored)
	}
}

// Dispatch's CI durable waits for its reader for as long as none runs: it has no inactive
// threshold, so the server never removes it, and the stream's age removes the deliveries it holds
// at limits retention, never stalling the durable on a delivery it no longer holds. With the
// stream's age shortened to 1 s, a delivery the durable never handed out ages out while no reader
// runs; the durable is still there and holds nothing, and once the apply has given the stream its
// declared age back, the durable hands the reader the next delivery. A threshold set on the durable
// outside the apply is a difference Check names, and the apply removes it, after which Check names
// nothing.
func TestTheCIDurableWaitsWhileNoReaderRunsAndKeepsNoExpiry(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	short := withStream(rowNamed(t, topology.CIEventsStream), func(c *nats.StreamConfig) {
		c.MaxAge, c.Duplicates = time.Second, 100*time.Millisecond
	})
	stores := []topology.Store{short}
	h.applied(t, stores)
	storeCIDelivery(t, h.js, ciDeliverySubject("widgets", "workflow_job"), "aged", []byte("aged out unread"))
	testwait.Until(t, "the stream's age to remove the unread delivery", func() (uint64, bool) {
		stored := h.stored(t, topology.CIEventsStream)
		return stored, stored == 0
	})
	info := awaitCIDurable(t, h.admin, "nothing pending once its delivery aged out", func(info *nats.ConsumerInfo) bool {
		return info.NumPending == 0 && info.NumAckPending == 0
	})
	if info.Config.InactiveThreshold != 0 {
		t.Fatalf("the durable's inactive threshold is %s, want none", info.Config.InactiveThreshold)
	}
	// The next delivery must outlive the reader's connect and bind, however slow the runner.
	stores = []topology.Store{rowNamed(t, topology.CIEventsStream)}
	h.applied(t, stores)

	next := storeCIDelivery(t, h.js, ciDeliverySubject("widgets", "workflow_job"), "after-age", []byte("stored after the age"))
	reader := testnats.Connect(t, h.cluster.URL())
	t.Cleanup(reader.Close)
	msg := pullOne(t, ciIntakeReader(t, reader))
	if string(msg.Data) != "stored after the age" {
		t.Fatalf("the durable's delivery is %q, want the one stored after the age", msg.Data)
	}
	if err := msg.Ack(); err != nil {
		t.Fatalf("acknowledge: %v", err)
	}
	awaitCIDurable(t, h.admin, "the delivery after the age acknowledged", func(info *nats.ConsumerInfo) bool {
		return info.AckFloor.Stream == next && info.NumAckPending == 0
	})

	h.updateConsumer(t, topology.CIEventsStream, topology.DispatchCIDeliveryDurable, func(c *nats.ConsumerConfig) {
		c.InactiveThreshold = time.Hour
	})
	field := []changeKey{{topology.CIEventsStream, topology.DispatchCIDeliveryDurable, "inactive_threshold"}}
	if differences := h.check(t, stores); !slices.Equal(differenceKeys(differences), field) {
		t.Fatalf("Check of a durable given an inactive threshold found %v, want the one difference %v", differences, field)
	}
	if changes := h.applied(t, stores); !slices.Equal(changeKeys(changes), field) {
		t.Fatalf("the apply over a durable given an inactive threshold made %v, want %v", changes, field)
	}
	if threshold := h.consumer(t, topology.CIEventsStream, topology.DispatchCIDeliveryDurable).InactiveThreshold; threshold != 0 {
		t.Fatalf("after the apply the durable's inactive threshold is %s, want none", threshold)
	}
	if differences := h.check(t, stores); len(differences) > 0 {
		t.Fatalf("Check after the apply found %v, want none", differences)
	}
}

// Apply makes Dispatch's CI durable with every setting its row declares, and Check compares each of
// them: among them the deliver policy, which nats-server changes on no update, and the limit of
// deliveries awaiting acknowledgement, which Apply never lowers. A filter list widened, or cut to
// one subject, is one difference, which Check and the apply name by the row's key, filter_subjects,
// and the apply sets the declared list back in place of either key. A durable made again with
// another deliver policy and a higher limit is a difference of each, which Apply refuses, naming
// both values, and leaves, sending no write.
func TestTheCIDurablesDeclaredSettingsAreComparedAndNeverCut(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	stores := []topology.Store{rowNamed(t, topology.CIEventsStream)}
	h.applied(t, stores)
	made := h.consumer(t, topology.CIEventsStream, topology.DispatchCIDeliveryDurable)
	for _, setting := range []struct {
		name      string
		got, want any
	}{
		{"filter subjects", made.FilterSubjects, []string{"notifications.ci.*.*.workflow_run", "notifications.ci.*.*.workflow_job"}},
		{"deliver policy", made.DeliverPolicy, nats.DeliverAllPolicy},
		{"ack policy", made.AckPolicy, nats.AckExplicitPolicy},
		{"ack wait", made.AckWait, 2 * time.Minute},
		{"redelivery limit", made.MaxDeliver, -1},
		{"deliveries awaiting acknowledgement", made.MaxAckPending, 1},
		{"inactive threshold", made.InactiveThreshold, time.Duration(0)},
		{"deliver subject (a pull consumer)", made.DeliverSubject, ""},
		{"replicas", made.Replicas, 3},
	} {
		if !reflect.DeepEqual(setting.got, setting.want) {
			t.Errorf("the made durable's %s is %v, want %v", setting.name, setting.got, setting.want)
		}
	}

	filters := []changeKey{{topology.CIEventsStream, topology.DispatchCIDeliveryDurable, "filter_subjects"}}
	for _, drift := range []struct {
		name   string
		change func(*nats.ConsumerConfig)
	}{
		{"a widened list", func(c *nats.ConsumerConfig) {
			c.FilterSubjects = append(c.FilterSubjects, "notifications.ci.*.*.check_run")
		}},
		{"one subject", func(c *nats.ConsumerConfig) {
			c.FilterSubject, c.FilterSubjects = topology.CIEventsSubjects, nil
		}},
	} {
		h.updateConsumer(t, topology.CIEventsStream, topology.DispatchCIDeliveryDurable, drift.change)
		if differences := h.check(t, stores); !slices.Equal(differenceKeys(differences), filters) {
			t.Fatalf("Check of the durable's filters drifted to %s found %v, want %v", drift.name, differences, filters)
		}
		if changes := h.applied(t, stores); !slices.Equal(changeKeys(changes), filters) {
			t.Fatalf("the apply over the durable's filters drifted to %s made %v, want %v", drift.name, changes, filters)
		}
		if got := h.consumer(t, topology.CIEventsStream, topology.DispatchCIDeliveryDurable); got.FilterSubject != "" || !slices.Equal(got.FilterSubjects, made.FilterSubjects) {
			t.Fatalf("after the apply over %s the durable filters %q and %v, want the declared list %v alone", drift.name, got.FilterSubject, got.FilterSubjects, made.FilterSubjects)
		}
	}

	h.remakeConsumer(t, topology.CIEventsStream, topology.DispatchCIDeliveryDurable, func(c *nats.ConsumerConfig) {
		c.DeliverPolicy, c.MaxAckPending = nats.DeliverNewPolicy, 1000
	})
	h.settle(t, stores)
	want := []reconcile.Difference{
		{Stream: topology.CIEventsStream, Consumer: topology.DispatchCIDeliveryDurable, Field: "deliver_policy", Declared: `"all"`, Deployed: `"new"`},
		{Stream: topology.CIEventsStream, Consumer: topology.DispatchCIDeliveryDurable, Field: "max_ack_pending", Declared: "1", Deployed: "1000"},
	}
	differences := h.check(t, stores)
	if !slices.Equal(differences, want) {
		t.Fatalf("Check of the durable made again found %v, want %v", differences, want)
	}
	watch := h.watchWrites(t)
	changes, err := h.apply(t, stores)
	if len(changes) > 0 || err == nil {
		t.Fatalf("the apply over the durable made again made %v and returned %v, want no change and both refusals", changes, err)
	}
	for _, refused := range want {
		if !strings.Contains(err.Error(), refused.String()) {
			t.Errorf("the apply's error %q does not name %q", err, refused)
		}
	}
	watch.requireNone(t, "an apply whose every difference is refused")
}

// In the fresh consumer-name mode Apply never makes Dispatch's CI durable: it cannot tell a name the
// hub never held from one whose consumer was deleted, and the fresh mode creates no name twice. It
// keeps the durable a fixed-mode apply made, updating a drifted setting in place. Once the durable
// is deleted, alone or with its stream, the fresh-mode apply sends no create of it, returns no error
// and returns the durable owed to the hub's operator, and Check reports it missing, a difference
// rather than an owed consumer. The control is the fixed-mode apply, which makes it again.
func TestTheFreshModeNeverMakesDispatchsCIDurableAgain(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	stores := []topology.Store{rowNamed(t, topology.CIEventsStream)}
	h.applied(t, stores)
	durable := reconcile.Change{Stream: topology.CIEventsStream, Consumer: topology.DispatchCIDeliveryDurable}
	toOperator := []reconcile.Owed{{Stream: topology.CIEventsStream, Consumer: topology.DispatchCIDeliveryDurable, FixedName: true}}
	missing := []reconcile.Difference{{Stream: topology.CIEventsStream, Consumer: topology.DispatchCIDeliveryDurable}}

	watch := h.watchWrites(t)
	if changes, owed, err := h.applyIn(t, stores, reconcile.FreshNames); len(changes) > 0 || len(owed) > 0 || err != nil {
		t.Fatalf("the fresh-mode apply over the durable returned changes %v, owed %v and %v, want none", changes, owed, err)
	}
	watch.requireNone(t, "a fresh-mode apply over the durable a fixed-mode apply made")
	h.updateConsumer(t, topology.CIEventsStream, topology.DispatchCIDeliveryDurable, func(c *nats.ConsumerConfig) {
		c.InactiveThreshold = time.Hour
	})
	field := []changeKey{{topology.CIEventsStream, topology.DispatchCIDeliveryDurable, "inactive_threshold"}}
	if changes, owed, err := h.applyIn(t, stores, reconcile.FreshNames); !slices.Equal(changeKeys(changes), field) || len(owed) > 0 || err != nil {
		t.Fatalf("the fresh-mode apply over a drifted durable returned changes %v, owed %v and %v, want the one update %v", changes, owed, err, field)
	}

	if err := h.admin.DeleteConsumer(topology.CIEventsStream, topology.DispatchCIDeliveryDurable, nats.Context(testwait.Context(t))); err != nil {
		t.Fatalf("delete %s: %v", topology.DispatchCIDeliveryDurable, err)
	}
	// The durable's leader answered the delete once it applied the removal; Apply's read of the
	// durable is answered from the meta leader's assignments, which may apply it later.
	h.cluster.AwaitMetaApplied(t)
	watch = h.watchWrites(t)
	changes, owed, err := h.applyIn(t, stores, reconcile.FreshNames)
	if len(changes) > 0 || !slices.Equal(owed, toOperator) || err != nil {
		t.Fatalf("the fresh-mode apply after the durable's delete returned changes %v, owed %v and %v, want no change and owed %v", changes, owed, err, toOperator)
	}
	watch.requireNone(t, "a fresh-mode apply after the durable's delete")
	if differences, owed := h.checkIn(t, stores, reconcile.FreshNames); !slices.Equal(differences, missing) || len(owed) > 0 {
		t.Fatalf("fresh-mode Check after the durable's delete returned differences %v and owed %v, want %v and nothing owed", differences, owed, missing)
	}

	if err := h.admin.DeleteStream(topology.CIEventsStream); err != nil {
		t.Fatalf("delete %s: %v", topology.CIEventsStream, err)
	}
	changes, owed, err = h.applyIn(t, stores, reconcile.FreshNames)
	if !slices.Equal(changes, []reconcile.Change{{Stream: topology.CIEventsStream}}) || !slices.Equal(owed, toOperator) || err != nil {
		t.Fatalf("the fresh-mode apply after the stream's delete returned changes %v, owed %v and %v, want the stream alone and owed %v", changes, owed, err, toOperator)
	}
	h.settle(t, withoutConsumers(stores))
	if consumers := h.consumersOn(t, topology.CIEventsStream); len(consumers) > 0 {
		t.Fatalf("after the fresh-mode apply the stream made again holds the consumers %v, want none", consumers)
	}
	if differences, owed := h.checkIn(t, stores, reconcile.FreshNames); !slices.Equal(differences, missing) || len(owed) > 0 {
		t.Fatalf("fresh-mode Check after the stream's delete returned differences %v and owed %v, want %v and nothing owed", differences, owed, missing)
	}

	if changes := h.applied(t, stores); !slices.Equal(changes, []reconcile.Change{durable}) {
		t.Fatalf("control: the fixed-mode apply made %v, want the durable %v", changes, durable)
	}
}
