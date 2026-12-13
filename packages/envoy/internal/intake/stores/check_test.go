//go:build unix

package stores_test

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/intake/stores"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
)

// used names each store and durable each program checks at its start: the receiver's delivery
// stream, both route durables and the body store, and every store and durable of the declaration
// for the processor, those four among them. No row names envoy_ci_evidence: intake declares none.
var used = map[stores.Program][]string{
	stores.Receiver: {
		bus.IntakeDeliveriesStream, bus.IntakeGitHubDurable, bus.IntakeSlackDurable,
		bus.IntakeBodiesBucket,
	},
	stores.Processor: {
		bus.IntakeDeliveriesStream, bus.IntakeGitHubDurable, bus.IntakeSlackDurable,
		bus.IntakeBodiesBucket,
		bus.IntakeHeldBucket,
		bus.IntakeCIPendingStream, bus.IntakeCIPendingDurable,
		bus.IntakeCIPendingBodiesBucket,
		bus.IntakeStateBucket,
		bus.WebhookRedeliveryBucket,
	},
}

// programs is each intake program whose start the tests check.
var programs = []stores.Program{stores.Receiver, stores.Processor}

// declaredNames is the name of each store of the declaration and of each of its durables.
func declaredNames() []string {
	var names []string
	for _, store := range stores.Declared(stores.Copies) {
		names = append(names, store.Name)
		for _, consumer := range store.Consumers {
			names = append(names, consumer.Durable)
		}
	}
	return names
}

// account is a NATS account of a test's own that holds the stores of the declaration.
type account struct {
	conn   *natsgo.Conn
	js     natsgo.JetStreamContext
	bodies natsgo.ObjectStore
}

// newAccount makes the stores of the declaration on a NATS account of t's own, as provisioning
// makes them (intaketest.MakeStores), each changed by options.
func newAccount(t *testing.T, options ...intaketest.Option) account {
	t.Helper()
	conn := testnats.Connect(t, testnats.URL(t))
	t.Cleanup(conn.Close)
	intaketest.MakeStores(t, conn, options...)
	js, err := conn.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	bodies, err := js.ObjectStore(bus.IntakeBodiesBucket)
	require.NoError(t, err)
	return account{conn: conn, js: js, bodies: bodies}
}

// streamOf is the stream store keeps its messages in: a stream's own, a bucket's or an object
// store's.
func streamOf(store stores.Store) string {
	switch {
	case store.KeyValue != nil:
		return "KV_" + store.KeyValue.Bucket
	case store.Object != nil:
		return "OBJ_" + store.Object.Bucket
	}
	return store.Stream.Name
}

// remove deletes the store or the durable the declaration names name.
func (a account) remove(t *testing.T, name string) {
	t.Helper()
	for _, store := range stores.Declared(stores.Copies) {
		if store.Name == name {
			require.NoError(t, a.js.DeleteStream(streamOf(store)), "delete %s", name)
			return
		}
		for _, consumer := range store.Consumers {
			if consumer.Durable == name {
				require.NoError(t, a.js.DeleteConsumer(streamOf(store), name), "delete %s", name)
				return
			}
		}
	}
	t.Fatalf("the declaration names no store %s", name)
}

// held is every stream the account holds and every consumer of each, each with its configuration,
// so a row can see that a check made and changed none.
func (a account) held(t *testing.T) []string {
	t.Helper()
	var held []string
	for info := range a.js.StreamsInfo() {
		config, err := json.Marshal(info.Config)
		require.NoError(t, err)
		held = append(held, info.Config.Name+" "+string(config))
		for consumer := range a.js.ConsumersInfo(info.Config.Name) {
			config, err := json.Marshal(consumer.Config)
			require.NoError(t, err)
			held = append(held, info.Config.Name+" > "+consumer.Name+" "+string(config))
		}
	}
	slices.Sort(held)
	return held
}

// checked is one run of stores.Check: its answer, the lines it wrote and the counter it counted
// in.
type checked struct {
	err      error
	logs     *logtest.Buffer
	registry *metrics.Registry
}

// check runs stores.Check for program on the account, with a logger and a counter of its own.
func (a account) check(t *testing.T, program stores.Program) checked {
	t.Helper()
	logs := &logtest.Buffer{}
	registry := metrics.New()
	differences := registry.NewCounter(stores.DifferencesMetric, "Each setting of an intake store that differs from its declaration.")
	err := stores.Check(testnats.Context(t), a.js, program, slog.New(slog.NewJSONHandler(logs, nil)), differences)
	return checked{err: err, logs: logs, registry: registry}
}

// difference is one setting of one store, or of one durable, that differs from the declaration,
// and value its declared value and the value the store holds, as the check's line writes them.
type (
	difference struct{ store, setting string }
	value      struct{ declared, actual string }
)

// differences is each difference the check's lines report, each requiring one line at ERROR and
// one count, by store and setting, and nothing else counted.
func (c checked) differences(t *testing.T) map[difference]value {
	t.Helper()
	got := map[difference]value{}
	for _, line := range intaketest.LinesOf(t, c.logs, stores.DifferenceLine) {
		require.Equal(t, "ERROR", line["level"], "the line %v", line)
		key := difference{fmt.Sprint(line["store"]), fmt.Sprint(line["setting"])}
		require.NotContains(t, got, key, "two lines of %v:\n%s", key, c.logs.String())
		got[key] = value{fmt.Sprint(line["declared"]), fmt.Sprint(line["actual"])}
		require.Equal(t, int64(1), intaketest.Count(c.registry, stores.DifferencesMetric, map[string]string{"store": key.store, "setting": key.setting}),
			"the count of %v:\n%s", key, c.registry.Text(stores.DifferencesMetric))
	}
	require.Equal(t, int64(len(got)), intaketest.Count(c.registry, stores.DifferencesMetric, nil),
		"a count with no line:\n%s", c.registry.Text(stores.DifferencesMetric))
	return got
}

// declaredBytes is store's declared byte limit; 0 where the declaration gives none.
func declaredBytes(store stores.Store) int64 {
	switch {
	case store.KeyValue != nil:
		return store.KeyValue.MaxBytes
	case store.Object != nil:
		return store.Object.MaxBytes
	}
	return store.Stream.MaxBytes
}

// made is what each check of program reads on stores the test made (newAccount) as they are: each
// store and each durable the program uses holds one copy where the declaration holds
// stores.Copies, and each store whose declared byte limit the test's server cannot reserve holds
// the limit the test made it with.
func (a account) made(t *testing.T, program stores.Program) map[difference]value {
	t.Helper()
	want := map[difference]value{}
	copies := value{strconv.Itoa(stores.Copies), "1"}
	for _, store := range stores.Declared(stores.Copies) {
		if !slices.Contains(used[program], store.Name) {
			continue
		}
		want[difference{store.Name, "num_replicas"}] = copies
		for _, consumer := range store.Consumers {
			want[difference{consumer.Durable, "num_replicas"}] = copies
		}
		info, err := a.js.StreamInfo(streamOf(store))
		require.NoError(t, err)
		if declared := declaredBytes(store); declared > 0 && info.Config.MaxBytes != declared {
			want[difference{store.Name, "max_bytes"}] = value{strconv.FormatInt(declared, 10), strconv.FormatInt(info.Config.MaxBytes, 10)}
		}
	}
	return want
}

// requirePlanted requires that each program's check starts on the account and reports what the
// test's own stores hold (made) and each planted difference of a store it uses, and nothing else.
func (a account) requirePlanted(t *testing.T, planted map[difference]value) {
	t.Helper()
	before := a.held(t)
	for _, program := range programs {
		c := a.check(t, program)
		require.NoError(t, c.err, "a setting that differs refused the %s's start", program)
		want := a.made(t, program)
		for key, v := range planted {
			if slices.Contains(used[program], key.store) {
				want[key] = v
			}
		}
		require.Equal(t, want, c.differences(t), "the %s's check:\n%s", program, c.logs.String())
		require.Equal(t, before, a.held(t), "the %s's check made or changed a store", program)
	}
}

// onStore is an option that changes the store the declaration names name.
func onStore(name string, change func(*stores.Store)) intaketest.Option {
	return func(store *stores.Store) {
		if store.Name == name {
			change(store)
		}
	}
}

// onDurable is an option that changes the durable the declaration names durable.
func onDurable(durable string, change func(*natsgo.ConsumerConfig)) intaketest.Option {
	return func(store *stores.Store) {
		for i := range store.Consumers {
			if store.Consumers[i].Durable == durable {
				change(&store.Consumers[i])
			}
		}
	}
}

// Startup refuses each absent store or durable without changing topology.
func TestEachProgramRefusesToStartWithoutItsStores(t *testing.T) {
	t.Parallel()
	for _, name := range declaredNames() {
		require.True(t, slices.ContainsFunc(programs, func(program stores.Program) bool { return slices.Contains(used[program], name) }),
			"the declaration's %s is a store no program of this test uses", name)
	}
	for _, program := range programs {
		for _, name := range used[program] {
			require.Contains(t, declaredNames(), name, "the declaration lacks the %s's %s, so no row starts the %s without it", program, name, program)
		}
	}

	t.Run("every store present: each program starts", func(t *testing.T) {
		t.Parallel()
		a := newAccount(t)
		before := a.held(t)
		for _, program := range programs {
			require.NoError(t, a.check(t, program).err, "the %s refused to start beside every store", program)
			require.Equal(t, before, a.held(t), "the %s's check made or changed a store", program)
		}
	})

	for _, name := range declaredNames() {
		t.Run(name+" absent", func(t *testing.T) {
			t.Parallel()
			a := newAccount(t)
			a.remove(t, name)
			before := a.held(t)
			for _, program := range programs {
				err := a.check(t, program).err
				if slices.Contains(used[program], name) {
					require.ErrorContains(t, err, name, "the %s's refusal does not name the absent store", program)
					require.ErrorIs(t, err, stores.ErrAbsent, "the %s's refusal does not call the store absent", program)
				} else {
					require.NoError(t, err, "the %s refused to start without a store it does not use", program)
				}
				require.Equal(t, before, a.held(t), "the %s's check made or changed a store", program)
			}
		})
	}

	t.Run("every store absent: each program names each store it uses", func(t *testing.T) {
		t.Parallel()
		conn := testnats.Connect(t, testnats.URL(t))
		t.Cleanup(conn.Close)
		js, err := conn.JetStream(testnats.MaxWait(t))
		require.NoError(t, err)
		a := account{js: js}
		for _, program := range programs {
			err := a.check(t, program).err
			require.Error(t, err, "the %s started with no store", program)
			require.ErrorIs(t, err, stores.ErrAbsent, "the %s's refusal does not call the stores absent", program)
			for _, store := range stores.Declared(stores.Copies) {
				if slices.Contains(used[program], store.Name) {
					require.ErrorContains(t, err, store.Name, "the %s's refusal does not name the absent store", program)
				}
			}
			require.Empty(t, a.held(t), "the %s's check made a store", program)
		}
	})

	t.Run("stores the check cannot read: each program refuses, naming each, and calls none absent", func(t *testing.T) {
		t.Parallel()
		a := newAccount(t)
		conn := testnats.Connect(t, testnats.URL(t))
		js, err := conn.JetStream(testnats.MaxWait(t))
		require.NoError(t, err)
		conn.Close()
		for _, program := range programs {
			err := stores.Check(testnats.Context(t), js, program, slog.New(slog.NewJSONHandler(&logtest.Buffer{}, nil)), metrics.New().NewCounter(stores.DifferencesMetric, "differences"))
			require.ErrorIs(t, err, natsgo.ErrConnectionClosed, "the %s's refusal does not carry the read's error", program)
			require.NotErrorIs(t, err, stores.ErrAbsent, "the %s's refusal calls a store it could not read absent", program)
			for _, store := range stores.Declared(stores.Copies) {
				if slices.Contains(used[program], store.Name) {
					require.ErrorContains(t, err, store.Name, "the %s's refusal does not name the store it could not read", program)
				}
			}
		}
		for _, program := range programs {
			require.NoError(t, a.check(t, program).err, "control: the stores the %s uses are there", program)
		}
	})
}

// An interest stream needs both route durables before the receiver may store.
func TestTheReceiverRefusesToStartWithoutTheProcessorsDurables(t *testing.T) {
	t.Parallel()
	durables := []string{bus.IntakeGitHubDurable, bus.IntakeSlackDurable}
	for _, row := range []struct {
		name   string
		absent []string
	}{
		{"the GitHub durable absent", []string{bus.IntakeGitHubDurable}},
		{"the Slack durable absent", []string{bus.IntakeSlackDurable}},
		{"both durables absent", durables},
		{"control: both durables present", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			a := newAccount(t)
			for _, name := range row.absent {
				a.remove(t, name)
			}
			before := a.held(t)
			err := a.check(t, stores.Receiver).err
			if !slices.ContainsFunc(row.absent, func(name string) bool { return slices.Contains(durables, name) }) {
				require.NoError(t, err, "the receiver refused to start beside both durables")
			}
			for _, name := range durables {
				if slices.Contains(row.absent, name) {
					require.ErrorContains(t, err, name, "the receiver's refusal does not name the absent durable")
					require.ErrorIs(t, err, stores.ErrAbsent, "the receiver's refusal does not call the durable absent")
				} else if err != nil {
					require.NotContains(t, err.Error(), name, "the receiver's refusal names a durable that is there")
				}
			}
			require.Equal(t, before, a.held(t), "the receiver's check made or changed a durable")
		})
	}
}

// Delivery and body stores have no age limit, and route durables never expire.
func TestTheDeliveryStoreHasNoAgeLimit(t *testing.T) {
	t.Parallel()

	t.Run("the declaration: no age limit on a stream or a body store, no inactivity limit on a durable", func(t *testing.T) {
		t.Parallel()
		found := map[string]bool{}
		for _, store := range stores.Declared(stores.Copies) {
			switch store.Name {
			case bus.IntakeDeliveriesStream:
				found[store.Name] = true
				require.Zero(t, store.Stream.MaxAge, "the delivery stream's age limit")
				require.Len(t, store.Consumers, 2)
				for _, consumer := range store.Consumers {
					require.Zero(t, consumer.InactiveThreshold, "the inactivity limit of %s", consumer.Durable)
				}
			case bus.IntakeBodiesBucket:
				found[store.Name] = true
				require.Zero(t, store.Object.TTL, "the body store's age limit")
			}
		}
		require.Len(t, found, 2, "the declaration lacks the delivery stream or body store")
	})

	t.Run("the stores made from it hold none", func(t *testing.T) {
		t.Parallel()
		a := newAccount(t)
		info, err := a.js.StreamInfo(bus.IntakeDeliveriesStream)
		require.NoError(t, err)
		require.Zero(t, info.Config.MaxAge, "the delivery stream's age limit")
		for _, durable := range []string{bus.IntakeGitHubDurable, bus.IntakeSlackDurable} {
			consumer, err := a.js.ConsumerInfo(bus.IntakeDeliveriesStream, durable)
			require.NoError(t, err)
			require.Zero(t, consumer.Config.InactiveThreshold, "the inactivity limit of %s", durable)
		}
		bodies, err := a.js.StreamInfo("OBJ_" + bus.IntakeBodiesBucket)
		require.NoError(t, err)
		require.Zero(t, bodies.Config.MaxAge, "the body store's age limit")
	})

	t.Run("a delivery stream with an age limit is logged and counted at each program's start", func(t *testing.T) {
		t.Parallel()
		a := newAccount(t, onStore(bus.IntakeDeliveriesStream, func(s *stores.Store) { s.Stream.MaxAge = 72 * time.Hour }))
		a.requirePlanted(t, map[difference]value{{bus.IntakeDeliveriesStream, "max_age"}: {"none", "72h0m0s"}})
	})

	t.Run("a durable the server ends once idle is logged and counted at each program's start", func(t *testing.T) {
		t.Parallel()
		a := newAccount(t, onDurable(bus.IntakeGitHubDurable, func(c *natsgo.ConsumerConfig) { c.InactiveThreshold = time.Hour }))
		a.requirePlanted(t, map[difference]value{{bus.IntakeGitHubDurable, "inactive_threshold"}: {"none", "1h0m0s"}})
	})

	t.Run("a body store with an age limit is logged and counted at each program's start", func(t *testing.T) {
		t.Parallel()
		a := newAccount(t, onStore(bus.IntakeBodiesBucket, func(s *stores.Store) { s.Object.TTL = time.Hour }))
		a.requirePlanted(t, map[difference]value{{bus.IntakeBodiesBucket, "max_age"}: {"none", "1h0m0s"}})
	})

}

// Startup logs at ERROR and counts every differing declared setting.
func TestADifferentStoreSettingIsLoggedAndCounted(t *testing.T) {
	t.Parallel()
	const (
		deliveries     = bus.IntakeDeliveriesStream
		github         = bus.IntakeGitHubDurable
		slack          = bus.IntakeSlackDurable
		heldBucket     = bus.IntakeHeldBucket
		pending        = bus.IntakeCIPendingStream
		pendingDurable = bus.IntakeCIPendingDurable
		pendingBodies  = bus.IntakeCIPendingBodiesBucket
		stateBucket    = bus.IntakeStateBucket
		redelivery     = bus.WebhookRedeliveryBucket
	)
	githubSubjects, slackSubjects := delivery.Filter(delivery.GitHub), delivery.Filter(delivery.Slack)
	fenceSubject := bus.IntakeDeliveryFenceSubject
	otherSubjects := bus.IntakeDeliverySubjects + ".other.>"
	pendingSubjects, pendingFence := stores.PendingFilter, bus.IntakeCIPendingFenceSubject
	withoutSubject := func(stream, subject string) intaketest.Option {
		return onStore(stream, func(s *stores.Store) {
			s.Stream.Subjects = slices.DeleteFunc(s.Stream.Subjects, func(held string) bool { return held == subject })
		})
	}

	t.Run("the test's stores of one copy: each copy count below three is logged and counted", func(t *testing.T) {
		t.Parallel()
		a := newAccount(t)
		before := a.held(t)
		for _, program := range programs {
			c := a.check(t, program)
			require.NoError(t, c.err, "a setting that differs refused the %s's start", program)
			got := c.differences(t)
			for _, name := range used[program] {
				require.Equal(t, value{"3", "1"}, got[difference{name, "num_replicas"}], "the copy count of %s in the %s's check", name, program)
			}
			require.Equal(t, a.made(t, program), got, "the %s's check:\n%s", program, c.logs.String())
			require.Equal(t, before, a.held(t), "the %s's check made or changed a store", program)
		}
	})

	for _, row := range []struct {
		name    string
		option  intaketest.Option
		planted map[difference]value
	}{
		{
			"a delivery stream with no message limit",
			onStore(deliveries, func(s *stores.Store) { s.Stream.MaxMsgs = -1 }),
			map[difference]value{{deliveries, "max_msgs"}: {"1600000", "none"}},
		},
		{
			"a delivery stream of limits retention",
			onStore(deliveries, func(s *stores.Store) { s.Stream.Retention = natsgo.LimitsPolicy }),
			map[difference]value{{deliveries, "retention"}: {"interest", "limits"}},
		},
		{
			"a delivery stream that discards its oldest deliveries",
			onStore(deliveries, func(s *stores.Store) { s.Stream.Discard = natsgo.DiscardOld }),
			map[difference]value{{deliveries, "discard"}: {"new", "old"}},
		},
		{
			"a delivery stream with a smaller largest message",
			onStore(deliveries, func(s *stores.Store) { s.Stream.MaxMsgSize = 512 << 10 }),
			map[difference]value{{deliveries, "max_msg_size"}: {"1048576", "524288"}},
		},
		{
			"a delivery stream with another duplicate window",
			intaketest.DuplicateWindow(time.Minute),
			map[difference]value{{deliveries, "duplicate_window"}: {"2m0s", "1m0s"}},
		},
		{
			"a delivery stream with a subject more",
			onStore(deliveries, func(s *stores.Store) { s.Stream.Subjects = append(s.Stream.Subjects, otherSubjects) }),
			map[difference]value{{deliveries, "subjects"}: {
				fenceSubject + "," + githubSubjects + "," + slackSubjects,
				fenceSubject + "," + githubSubjects + "," + otherSubjects + "," + slackSubjects,
			}},
		},
		{
			"a delivery stream without its GitHub subject",
			withoutSubject(deliveries, githubSubjects),
			map[difference]value{{deliveries, "subjects"}: {fenceSubject + "," + githubSubjects + "," + slackSubjects, fenceSubject + "," + slackSubjects}},
		},
		{
			"a delivery stream without its fence subject",
			withoutSubject(deliveries, fenceSubject),
			map[difference]value{{deliveries, "subjects"}: {fenceSubject + "," + githubSubjects + "," + slackSubjects, githubSubjects + "," + slackSubjects}},
		},
		{
			"a delivery stream in memory",
			onStore(deliveries, func(s *stores.Store) { s.Stream.Storage = natsgo.MemoryStorage }),
			map[difference]value{{deliveries, "storage"}: {"file", "memory"}},
		},
		{
			"a body store with no byte limit",
			onStore(bus.IntakeBodiesBucket, func(s *stores.Store) { s.Object.MaxBytes = -1 }),
			map[difference]value{{bus.IntakeBodiesBucket, "max_bytes"}: {"3335520256", "none"}},
		},
		{
			"a GitHub durable with a smaller bound of unacknowledged deliveries",
			intaketest.Unacknowledged(delivery.GitHub, 10),
			map[difference]value{{github, "max_ack_pending"}: {"1000", "10"}},
		},
		{
			"durables with another acknowledgement wait",
			intaketest.AckWait(time.Second),
			map[difference]value{{github, "ack_wait"}: {"30s", "1s"}, {slack, "ack_wait"}: {"30s", "1s"}, {pendingDurable, "ack_wait"}: {"30s", "1s"}},
		},
		{
			"a Slack durable with a delivery limit",
			onDurable(slack, func(c *natsgo.ConsumerConfig) { c.MaxDeliver = 5 }),
			map[difference]value{{slack, "max_deliver"}: {"none", "5"}},
		},
		{
			"a GitHub durable on every route's deliveries",
			onDurable(github, func(c *natsgo.ConsumerConfig) { c.FilterSubject = bus.IntakeDeliverySubjects + ".>" }),
			map[difference]value{{github, "filter_subject"}: {githubSubjects, bus.IntakeDeliverySubjects + ".>"}},
		},
		{
			"a Slack durable that takes only new deliveries",
			onDurable(slack, func(c *natsgo.ConsumerConfig) { c.DeliverPolicy = natsgo.DeliverNewPolicy }),
			map[difference]value{{slack, "deliver_policy"}: {"all", "new"}},
		},
		{
			"a GitHub durable whose acknowledgement acknowledges every delivery before it",
			onDurable(github, func(c *natsgo.ConsumerConfig) { c.AckPolicy = natsgo.AckAllPolicy }),
			map[difference]value{{github, "ack_policy"}: {"explicit", "all"}},
		},
		{
			"a held bucket that keeps more than one value of a key",
			onStore(heldBucket, func(s *stores.Store) { s.KeyValue.History = 5 }),
			map[difference]value{{heldBucket, "max_msgs_per_subject"}: {"1", "5"}},
		},
		{
			"a held bucket with a smaller largest value",
			onStore(heldBucket, func(s *stores.Store) { s.KeyValue.MaxValueSize = 512 << 10 }),
			map[difference]value{{heldBucket, "max_msg_size"}: {"1048576", "524288"}},
		},
		{
			"a held bucket with an age limit",
			onStore(heldBucket, func(s *stores.Store) { s.KeyValue.TTL = time.Hour }),
			map[difference]value{{heldBucket, "max_age"}: {"none", "1h0m0s"}},
		},
		{
			"a held bucket with no byte limit",
			onStore(heldBucket, func(s *stores.Store) { s.KeyValue.MaxBytes = -1 }),
			map[difference]value{{heldBucket, "max_bytes"}: {"2621440000", "none"}},
		},
		{
			"a held bucket in memory",
			onStore(heldBucket, func(s *stores.Store) { s.KeyValue.Storage = natsgo.MemoryStorage }),
			map[difference]value{{heldBucket, "storage"}: {"file", "memory"}},
		},
		{
			"a state bucket that keeps more than one value of a key",
			onStore(stateBucket, func(s *stores.Store) { s.KeyValue.History = 2 }),
			map[difference]value{{stateBucket, "max_msgs_per_subject"}: {"1", "2"}},
		},
		{
			"a state bucket with an age limit",
			onStore(stateBucket, func(s *stores.Store) { s.KeyValue.TTL = time.Hour }),
			map[difference]value{{stateBucket, "max_age"}: {"none", "1h0m0s"}},
		},
		{
			"a state bucket with no byte limit",
			onStore(stateBucket, func(s *stores.Store) { s.KeyValue.MaxBytes = -1 }),
			map[difference]value{{stateBucket, "max_bytes"}: {"67108864", "none"}},
		},
		{
			"a state bucket in memory",
			onStore(stateBucket, func(s *stores.Store) { s.KeyValue.Storage = natsgo.MemoryStorage }),
			map[difference]value{{stateBucket, "storage"}: {"file", "memory"}},
		},
		{
			"a redelivery bucket that keeps a key a day",
			onStore(redelivery, func(s *stores.Store) { s.KeyValue.TTL = 24 * time.Hour }),
			map[difference]value{{redelivery, "max_age"}: {"72h0m0s", "24h0m0s"}},
		},
		{
			"a redelivery bucket in memory",
			onStore(redelivery, func(s *stores.Store) { s.KeyValue.Storage = natsgo.MemoryStorage }),
			map[difference]value{{redelivery, "storage"}: {"file", "memory"}},
		},
		{
			"a pending stream with no byte limit",
			onStore(pending, func(s *stores.Store) { s.Stream.MaxBytes = -1 }),
			map[difference]value{{pending, "max_bytes"}: {"28991029248", "none"}},
		},
		{
			"a pending stream with no message limit",
			onStore(pending, func(s *stores.Store) { s.Stream.MaxMsgs = -1 }),
			map[difference]value{{pending, "max_msgs"}: {"1600000", "none"}},
		},
		{
			"a pending stream of limits retention",
			onStore(pending, func(s *stores.Store) { s.Stream.Retention = natsgo.LimitsPolicy }),
			map[difference]value{{pending, "retention"}: {"interest", "limits"}},
		},
		{
			"a pending stream that discards its oldest copies",
			onStore(pending, func(s *stores.Store) { s.Stream.Discard = natsgo.DiscardOld }),
			map[difference]value{{pending, "discard"}: {"new", "old"}},
		},
		{
			"a pending stream with a smaller largest message",
			onStore(pending, func(s *stores.Store) { s.Stream.MaxMsgSize = 512 << 10 }),
			map[difference]value{{pending, "max_msg_size"}: {"1048576", "524288"}},
		},
		{
			"a pending stream with another duplicate window",
			onStore(pending, func(s *stores.Store) { s.Stream.Duplicates = time.Minute }),
			map[difference]value{{pending, "duplicate_window"}: {"2m0s", "1m0s"}},
		},
		{
			"a pending stream with an age limit",
			onStore(pending, func(s *stores.Store) { s.Stream.MaxAge = 72 * time.Hour }),
			map[difference]value{{pending, "max_age"}: {"none", "72h0m0s"}},
		},
		{
			"a pending stream without its fence subject",
			withoutSubject(pending, pendingFence),
			map[difference]value{{pending, "subjects"}: {pendingFence + "," + pendingSubjects, pendingSubjects}},
		},
		{
			"a pending stream in memory",
			onStore(pending, func(s *stores.Store) { s.Stream.Storage = natsgo.MemoryStorage }),
			map[difference]value{{pending, "storage"}: {"file", "memory"}},
		},
		{
			"a pending durable with a smaller bound of unacknowledged copies",
			onDurable(pendingDurable, func(c *natsgo.ConsumerConfig) { c.MaxAckPending = 10 }),
			map[difference]value{{pendingDurable, "max_ack_pending"}: {"1000", "10"}},
		},
		{
			"a pending durable with a delivery limit",
			onDurable(pendingDurable, func(c *natsgo.ConsumerConfig) { c.MaxDeliver = 5 }),
			map[difference]value{{pendingDurable, "max_deliver"}: {"none", "5"}},
		},
		{
			"a pending durable that also takes the fence",
			onDurable(pendingDurable, func(c *natsgo.ConsumerConfig) { c.FilterSubject = bus.IntakeCIPendingSubjects + ".>" }),
			map[difference]value{{pendingDurable, "filter_subject"}: {pendingSubjects, bus.IntakeCIPendingSubjects + ".>"}},
		},
		{
			"a pending durable that takes only new copies",
			onDurable(pendingDurable, func(c *natsgo.ConsumerConfig) { c.DeliverPolicy = natsgo.DeliverNewPolicy }),
			map[difference]value{{pendingDurable, "deliver_policy"}: {"all", "new"}},
		},
		{
			"a pending durable whose acknowledgement acknowledges every copy before it",
			onDurable(pendingDurable, func(c *natsgo.ConsumerConfig) { c.AckPolicy = natsgo.AckAllPolicy }),
			map[difference]value{{pendingDurable, "ack_policy"}: {"explicit", "all"}},
		},
		{
			"a pending durable the server ends once idle",
			onDurable(pendingDurable, func(c *natsgo.ConsumerConfig) { c.InactiveThreshold = time.Hour }),
			map[difference]value{{pendingDurable, "inactive_threshold"}: {"none", "1h0m0s"}},
		},
		{
			"a pending body store with no byte limit",
			onStore(pendingBodies, func(s *stores.Store) { s.Object.MaxBytes = -1 }),
			map[difference]value{{pendingBodies, "max_bytes"}: {"3335520256", "none"}},
		},
		{
			"a pending body store with an age limit",
			onStore(pendingBodies, func(s *stores.Store) { s.Object.TTL = time.Hour }),
			map[difference]value{{pendingBodies, "max_age"}: {"none", "1h0m0s"}},
		},
		{
			"a pending body store in memory",
			onStore(pendingBodies, func(s *stores.Store) { s.Object.Storage = natsgo.MemoryStorage }),
			map[difference]value{{pendingBodies, "storage"}: {"file", "memory"}},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			newAccount(t, row.option).requirePlanted(t, row.planted)
		})
	}

	t.Run("body stores of interest retention are logged and counted at each program's start", func(t *testing.T) {
		t.Parallel()
		// nats.go makes every object store of limits retention, so the row changes the stores it made.
		a := newAccount(t)
		planted := map[difference]value{}
		for _, bucket := range []string{bus.IntakeBodiesBucket, pendingBodies} {
			info, err := a.js.StreamInfo("OBJ_" + bucket)
			require.NoError(t, err)
			config := info.Config
			config.Retention = natsgo.InterestPolicy
			_, err = a.js.UpdateStream(&config)
			require.NoError(t, err)
			planted[difference{bucket, "retention"}] = value{"limits", "interest"}
		}
		a.requirePlanted(t, planted)
	})

	t.Run("body stores that discard their oldest objects are logged and counted at each program's start", func(t *testing.T) {
		t.Parallel()
		// nats.go makes every object store of discard new, so the row changes the stores it made.
		a := newAccount(t)
		planted := map[difference]value{}
		for _, bucket := range []string{bus.IntakeBodiesBucket, pendingBodies} {
			info, err := a.js.StreamInfo("OBJ_" + bucket)
			require.NoError(t, err)
			require.Equal(t, natsgo.DiscardNew, info.Config.Discard, "the object store %s as nats.go made it", bucket)
			config := info.Config
			config.Discard = natsgo.DiscardOld
			_, err = a.js.UpdateStream(&config)
			require.NoError(t, err)
			planted[difference{bucket, "discard"}] = value{"new", "old"}
		}
		a.requirePlanted(t, planted)
	})
}
