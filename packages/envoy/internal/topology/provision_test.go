package topology_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
)

var streamID = regexp.MustCompile(`^[0-9a-f]{32}$`)

func presenceRow(readers int) topology.Store {
	return topology.Store{
		Bucket: &nats.KeyValueConfig{
			Bucket: topology.PresenceBucket, History: 1, MaxBytes: 64 << 20,
			Storage: nats.FileStorage, Replicas: topology.Replicas,
		},
		Consumers: presenceReaders(readers),
	}
}

func presenceReaders(count int) []topology.Consumer {
	var readers []topology.Consumer
	for i := range count {
		readers = append(readers, topology.Consumer{Config: nats.ConsumerConfig{
			Durable: fmt.Sprintf("presence-%d", i), FilterSubject: "$KV." + topology.PresenceBucket + ".>",
			DeliverPolicy: nats.DeliverAllPolicy, AckPolicy: nats.AckNonePolicy, ReplayPolicy: nats.ReplayInstantPolicy,
		}})
	}
	return readers
}

func (h *hub) streamInfo(t *testing.T, stream string) *nats.StreamInfo {
	t.Helper()
	info, err := h.admin.StreamInfo(stream, nats.Context(testwait.Context(t)))
	if err != nil {
		t.Fatalf("read stream %s: %v", stream, err)
	}
	return info
}

func TestApplyProvisionsEachStoreOnAHubOfThree(t *testing.T) {
	t.Parallel()
	onHubs(t, 2, []hubRow{
		{"a presence bucket that holds no stream id is adopted, then its readers are made", applyAdoptsAPresenceBucketThatHoldsNoStreamIDAndThenMakesItsReaders},
		{"each store that the read service refuses without a stream id is given one, which stays", applyGivesEachStoreTheReadServiceReadsAStreamIDThatStays},
		{"each store is made with a fresh stream id and keeps it", applyMakesEachStoreWithAFreshStreamIDAndKeepsIt},
		{"the stream id, the recovery records and the generation are kept and other metadata removed", applyKeepsTheStreamIDTheRecoveryRecordsAndTheGenerationAndRemovesOtherMetadata},
		{"an unresolved store is left unmade, then made at a fixture capacity", applyLeavesAnUnresolvedStoreUnmadeAndMakesItWithAFixtureCapacity},
		{"ClickHouse's notifications durable is made with every filter", applyMakesClickHouseNotificationsWithEveryFilter},
		{"the keyed lanes are owed, and a listener's stream owes the protected captures alone", applyOwesTheKeyedLanesAlone},
		{"fast batches stay as the hub has them and are never named", applyLeavesFastBatchesAsTheHubHasThem},
		{"a consumer is made only once its stream's replicas are assigned and current", applyMakesAConsumerOnlyOnceItsStreamsReplicasAreAssignedAndCurrent},
		{"the inactive threshold of a consumer that is not durable is refused and kept", applyLeavesTheInactiveThresholdOfAConsumerThatIsNotDurable},
		{"a copied bucket an older create made gets its first limit and its stamps", applyLimitsAndStampsACopiedBucketAnOlderCreateMade},
		{"a reserved row's absent stream is made where nothing withholds it", applyMakesAReservedRowsAbsentStreamNothingWithholds},
		{"ENVOY_MAILBOXES is made at its starting byte limit", applyMakesTheMailboxStreamAtItsStartingLimit},
		{"the listener's ensure leaves the first-created notification stream as its row", theListenersEnsureLeavesTheFirstCreatedNotificationStreamAsItsRow},
	})
}

func applyAdoptsAPresenceBucketThatHoldsNoStreamIDAndThenMakesItsReaders(t *testing.T, h *hub) {
	h.api = underSettledLeaders(t, h.api)
	row := presenceRow(2)
	made := row.Config()
	made.Metadata = nil
	h.cluster.CreateStream(t, made)
	h.cluster.AwaitStream(t, row.Name(), "$KV."+topology.PresenceBucket+".settled")
	for _, key := range []string{"ses_a", "ses_b"} {
		if _, err := h.admin.Publish("$KV."+topology.PresenceBucket+"."+key, []byte("present")); err != nil {
			t.Fatalf("put %s: %v", key, err)
		}
	}
	before := h.streamInfo(t, row.Name())
	if id := before.Config.Metadata[topology.StreamIDMetadataKey]; id != "" {
		t.Fatalf("the bucket that an older table made holds %s %q before the adoption", topology.StreamIDMetadataKey, id)
	}

	changes, err := h.apply(t, []topology.Store{row})
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	h.settle(t, []topology.Store{row})
	adopted := slices.IndexFunc(changes, func(c reconcile.Change) bool {
		return c.Stream == row.Name() && c.Consumer == "" && c.Field == "metadata."+topology.StreamIDMetadataKey
	})
	readers := slices.IndexFunc(changes, func(c reconcile.Change) bool { return c.Consumer != "" })
	if adopted < 0 || readers < adopted {
		t.Fatalf("apply returned %v, want the stream id written before the readers are made", changes)
	}
	after := h.streamInfo(t, row.Name())
	id := after.Config.Metadata[topology.StreamIDMetadataKey]
	if !streamID.MatchString(id) {
		t.Fatalf("after the adoption the bucket holds %s %q, want a fresh 32-hex identity", topology.StreamIDMetadataKey, id)
	}
	if !after.Created.Equal(before.Created) || after.State.Msgs != before.State.Msgs || after.State.LastSeq != before.State.LastSeq {
		t.Fatalf("the adoption made the bucket again or lost keys: created %s and %d messages through %d before, %s and %d through %d after",
			before.Created, before.State.Msgs, before.State.LastSeq, after.Created, after.State.Msgs, after.State.LastSeq)
	}
	for _, reader := range row.Consumers {
		held := h.consumer(t, row.Name(), reader.Config.Durable)
		if held.DeliverSubject != "" || held.AckPolicy != nats.AckNonePolicy || held.DeliverPolicy != nats.DeliverAllPolicy ||
			held.InactiveThreshold != 0 || held.FilterSubject != "$KV."+topology.PresenceBucket+".>" {
			t.Errorf("the reader %s is %+v, want a pull consumer of every key, ack none, deliver all and no inactive threshold", reader.Config.Durable, held)
		}
	}

	watch := h.watchWrites(t)
	if changes, err := h.apply(t, []topology.Store{row}); err != nil || len(changes) > 0 {
		t.Fatalf("the second apply returned %v (%v), want nothing", changes, err)
	}
	watch.requireNone(t, "the second apply")
	if again := h.streamInfo(t, row.Name()).Config.Metadata[topology.StreamIDMetadataKey]; again != id {
		t.Fatalf("the second apply moved the stream id from %s to %s", id, again)
	}
	if differences := h.check(t, []topology.Store{row}); len(differences) > 0 {
		t.Fatalf("after the adoption Check returned %v, want nothing", differences)
	}
}

// The read service refuses each of these stores without an identity. The breaks this catches are an Apply that
// leaves a store without one, and one that takes away or replaces the one it holds.
func applyGivesEachStoreTheReadServiceReadsAStreamIDThatStays(t *testing.T, h *hub) {
	h.api = underSettledLeaders(t, h.api)
	for _, name := range []string{"KV_" + topology.SessionRecordsBucket, topology.MailboxStream, "KV_envoy_transfers"} {
		row := rowNamed(t, name)
		made := row.Config()
		made.Metadata = nil
		h.cluster.CreateStream(t, made)
		h.cluster.AwaitStream(t, name, strings.TrimSuffix(made.Subjects[0], ">")+"settled")
		identity := func() string {
			t.Helper()
			h.applied(t, []topology.Store{row})
			return h.streamInfo(t, name).Config.Metadata[topology.StreamIDMetadataKey]
		}
		given := identity()
		if !streamID.MatchString(given) {
			t.Errorf("after an apply %s holds %s %q, want a fresh 32-hex identity", name, topology.StreamIDMetadataKey, given)
			continue
		}
		if again := identity(); again != given {
			t.Errorf("a second apply moved the stream id of %s from %s to %q", name, given, again)
		}
	}
}

// Each store Apply makes holds an identity of its own, whether or not a reader needs one yet, and a
// second Apply keeps it. The breaks it catches are a store made with none, one identity given to two
// stores, and a new identity at a later run.
func applyMakesEachStoreWithAFreshStreamIDAndKeepsIt(t *testing.T, h *hub) {
	stores := []topology.Store{presenceRow(1), rowNamed(t, topology.Stream), rowNamed(t, topology.MeasureStream), rowNamed(t, "KV_"+topology.SessionRecordsBucket), rowNamed(t, "KV_envoy_transfers")}
	identities := func() map[string]string {
		t.Helper()
		h.applied(t, stores)
		ids := map[string]string{}
		for _, store := range stores {
			ids[store.Name()] = h.streamInfo(t, store.Name()).Config.Metadata[topology.StreamIDMetadataKey]
		}
		return ids
	}
	made := identities()
	holders := map[string]string{}
	for name, id := range made {
		if !streamID.MatchString(id) {
			t.Errorf("%s was made with %s %q, want a fresh 32-hex identity", name, topology.StreamIDMetadataKey, id)
		}
		if other, held := holders[id]; held {
			t.Errorf("%s and %s were made with the identity %s, want one of their own each", name, other, id)
		}
		holders[id] = name
	}
	if again := identities(); !maps.Equal(again, made) {
		t.Errorf("after a second apply the identities are %v, want them kept at %v", again, made)
	}
}

// An update that took the inactive threshold off a consumer that is not durable would leave it
// nats-server's 5 seconds, so Apply refuses the threshold with the name and sends no update.
func applyLeavesTheInactiveThresholdOfAConsumerThatIsNotDurable(t *testing.T, h *hub) {
	const stream, durable = topology.CIEventsStream, topology.ClickHouseCIDurable
	stores := []topology.Store{eventsRow(t)}
	h.applied(t, stores)
	h.remakeConsumer(t, stream, durable, func(c *nats.ConsumerConfig) {
		c.Durable, c.Name, c.InactiveThreshold = "", durable, time.Hour
	})
	watch := h.watchWrites(t)
	changes, err := h.apply(t, stores)
	watch.requireNone(t, "Apply")
	got := findingsOf(err)
	want := []changeKey{{stream, durable, "durable_name"}, {stream, durable, "inactive_threshold"}}
	if keys := refusedKeys(got); !slices.Equal(keys, want) || len(changes)+len(got.missing)+len(got.rooms)+len(got.other) > 0 {
		t.Fatalf("apply returned %v (%v), want the name and the threshold refused alone", changes, err)
	}
	if held := h.consumer(t, stream, durable).InactiveThreshold; held != time.Hour {
		t.Fatalf("after the apply the consumer holds the inactive threshold %s, want the hour it was made with", held)
	}
}

func applyKeepsTheStreamIDTheRecoveryRecordsAndTheGenerationAndRemovesOtherMetadata(t *testing.T, h *hub) {
	row := rowNamed(t, topology.MeasureStream)
	h.applied(t, []topology.Store{row})
	kept := map[string]string{
		"envoy_stream_id":        "0123456789abcdef0123456789abcdef",
		"envoy_recovery.before":  "fedcba9876543210fedcba9876543210",
		"envoy_recovery.through": "7",
		"envoy_recovery.gaps.0123456789abcdef0123456789abcdef": "{}",
		topology.StreamGenerationMetadataKey:                   "9",
	}
	removed := []string{"envoy.test.other", "envoy_recovery."}
	h.updateStream(t, row.Name(), func(c *nats.StreamConfig) {
		for key, value := range kept {
			c.Metadata[key] = value
		}
		for _, key := range removed {
			c.Metadata[key] = "planted"
		}
	})
	var want []changeKey
	for _, key := range slices.Sorted(slices.Values(removed)) {
		want = append(want, changeKey{row.Name(), "", "metadata." + key})
	}
	if got := differenceKeys(h.check(t, []topology.Store{row})); !slices.Equal(got, want) {
		t.Fatalf("Check returned %v, want the undeclared keys %v alone", got, want)
	}
	changes, err := h.apply(t, []topology.Store{row})
	if err != nil || !slices.Equal(changeKeys(changes), want) {
		t.Fatalf("apply returned %v (%v), want the removal of %v alone", changes, err, want)
	}
	metadata := h.streamInfo(t, row.Name()).Config.Metadata
	for key, value := range kept {
		if metadata[key] != value {
			t.Errorf("after the apply %s is %q, want it kept at %q", key, metadata[key], value)
		}
	}
	for _, key := range removed {
		if _, held := metadata[key]; held {
			t.Errorf("after the apply the stream still holds %s", key)
		}
	}
	if differences := h.check(t, []topology.Store{row}); len(differences) > 0 {
		t.Fatalf("after the apply Check returned %v, want nothing", differences)
	}
}

func applyLeavesAnUnresolvedStoreUnmadeAndMakesItWithAFixtureCapacity(t *testing.T, h *hub) {
	row := plainRow("WAITING", 0)
	row.Stream.Replicas = topology.Replicas
	const source = "a stand-in of this test"
	row.Sizing = &topology.Sizing{Source: source, Terms: []topology.Term{
		{What: "records", Size: topology.Number{Value: "512", Source: source}, Count: &topology.Number{Source: "not known yet: the count of records"}},
		{What: "markers", Size: topology.Number{Value: "64", Source: source}, Count: &topology.Number{Source: "not known yet: the count of markers"}},
	}}
	if !row.Unresolved() {
		t.Fatalf("%s's row states a byte limit, want it unresolved", row.Name())
	}
	changes, err := reconcile.Apply(testwait.Context(t), h.api, []topology.Store{row}, reconcile.Options{})
	if err != nil || len(changes) != 1 || changes[0].Stream != row.Name() || changes[0].Owing != reconcile.OwedUnresolved ||
		!strings.Contains(changes[0].String(), row.Name()) || !strings.Contains(changes[0].Owed, "the count of records") || !strings.Contains(changes[0].Owed, "the count of markers") {
		t.Fatalf("apply returned %v (%v), want one change that leaves %s unmade and names the numbers that its byte limit waits for", changes, err, row.Name())
	}
	if _, err := h.admin.StreamInfo(row.Name()); !errors.Is(err, nats.ErrStreamNotFound) {
		t.Fatalf("after the apply %s reads %v, want no stream", row.Name(), err)
	}
	differences, err := reconcile.Check(testwait.Context(t), h.api, []topology.Store{row}, reconcile.Options{})
	if err != nil || len(differences) != 1 || differences[0].Field != "" || differences[0].Owed == "" {
		t.Fatalf("Check returned %v (%v), want %s missing and owed", differences, err, row.Name())
	}

	fixture := row
	stream := *row.Stream
	stream.MaxBytes = 64 << 20
	fixture.Stream = &stream
	h.applied(t, []topology.Store{fixture})
	if config := h.streamInfo(t, row.Name()).Config; config.MaxBytes != 64<<20 || !slices.Equal(config.Subjects, row.Stream.Subjects) {
		t.Fatalf("the fixture's %s holds %+v, want its row's settings at the fixture capacity", row.Name(), config)
	}
	ack, err := h.admin.Publish("test.WAITING.record", []byte("record"))
	if err != nil || ack.Stream != row.Name() {
		t.Fatalf("publish on %s: ack %v, error %v; want it stored", row.Name(), ack, err)
	}
	if differences := h.check(t, []topology.Store{row}); len(differences) > 0 {
		t.Fatalf("the row against the fixture's stream differs in %v, want nothing but its owed byte limit", differences)
	}
}

func applyMakesClickHouseNotificationsWithEveryFilter(t *testing.T, h *hub) {
	row := rowNamed(t, topology.Stream)
	h.applied(t, []topology.Store{row})
	held := h.consumer(t, row.Name(), topology.ClickHouseNotificationsDurable)
	want := bus.ClickHouseDurableConfig()
	if !sameSet(held.FilterSubjects, want.FilterSubjects) || held.Durable != want.Durable ||
		held.DeliverSubject != "" || held.AckPolicy != want.AckPolicy || held.DeliverPolicy != want.DeliverPolicy || held.ReplayPolicy != want.ReplayPolicy ||
		held.MaxDeliver != want.MaxDeliver || held.MaxAckPending != want.MaxAckPending || held.AckWait != want.AckWait {
		t.Fatalf("Apply made %s as %+v, want internal/bus's %+v", topology.ClickHouseNotificationsDurable, held, want)
	}
}

// Apply makes ENVOY_NOTIFICATIONS with every capture but its two keyed lanes, so that Check owes the
// lanes and finds nothing else. On a stream with the captures a listener makes it with, as
// production's is, Check asks about the protected captures the row adds and about no other, and finds
// nothing that is not owed. On a stream that holds the lanes, Apply and Check find nothing. The breaks
// it catches are a keyed lane made or refused, and a capture in the row that is neither production's
// nor one of those families.
func applyOwesTheKeyedLanesAlone(t *testing.T, h *hub) {
	row := rowNamed(t, topology.Stream)
	h.applied(t, []topology.Store{row})
	modern, err := h.modernAdmin(t).Stream(testwait.Context(t), row.Name())
	if err != nil {
		t.Fatalf("read %s: %v", row.Name(), err)
	}
	made := modern.CachedInfo().Config
	lanes := []string{"notifications.envoy.brokerwake.>", "notifications.envoy.notice.>"}
	for _, subject := range lanes {
		if slices.Contains(made.Subjects, subject) {
			t.Fatalf("Apply made %s with the keyed lane %s", row.Name(), subject)
		}
	}
	if !streamID.MatchString(made.Metadata[topology.StreamIDMetadataKey]) {
		t.Fatalf("Apply made %s with stream id %q, want a fresh identity", row.Name(), made.Metadata[topology.StreamIDMetadataKey])
	}
	differences, err := reconcile.Check(testwait.Context(t), h.api, []topology.Store{row}, reconcile.Options{})
	if err != nil {
		t.Fatalf("check: %v", err)
	}
	var owed []string
	for _, difference := range differences {
		if difference.Owed == "" {
			t.Errorf("Check returned the difference %v, want only owed ones", difference)
		}
		owed = append(owed, difference.Field+" "+difference.Declared)
	}
	wantOwed := []string{`subjects "notifications.envoy.brokerwake.>"`, `subjects "notifications.envoy.notice.>"`}
	if !slices.Equal(owed, wantOwed) {
		t.Fatalf("Check owes %v, want %v", owed, wantOwed)
	}

	listeners := made
	listeners.Subjects = bus.StreamCarriedSubjects()
	if _, err := h.modernAdmin(t).UpdateStream(testwait.Context(t), listeners); err != nil {
		t.Fatalf("give %s the captures of a listener's stream: %v", row.Name(), err)
	}
	h.settle(t, []topology.Store{row})
	asked := withholding{answer: func([]string) string { return "withheld" }}
	differences, err = reconcile.Check(testwait.Context(t), h.api, []topology.Store{row}, reconcile.Options{Withheld: asked.why})
	if err != nil || slices.ContainsFunc(differences, func(d reconcile.Difference) bool { return d.Owed == "" }) {
		t.Fatalf("Check on a listener's stream returned %v (%v), want only owed differences", differences, err)
	}
	protected := []string{"notifications.envoy.agentinput.cut", "notifications.envoy.deadletter.*.*"}
	if captures := slices.Concat(asked.asked...); len(asked.asked) != len(protected) || !sameSet(captures, protected) {
		t.Fatalf("Check on a listener's stream asked about the captures %v, want each of %v alone", asked.asked, protected)
	}

	held := made
	held.Subjects = append(slices.Clone(made.Subjects), lanes...)
	if _, err := h.modernAdmin(t).UpdateStream(testwait.Context(t), held); err != nil {
		t.Fatalf("add the keyed lanes to %s: %v", row.Name(), err)
	}
	h.settle(t, []topology.Store{row})
	if changes, err := h.apply(t, []topology.Store{row}); err != nil || len(changes) > 0 {
		t.Fatalf("on a stream that holds the lanes apply returned %v (%v), want nothing", changes, err)
	}
	if subjects := h.stream(t, row.Name()).Subjects; !sameSet(subjects, held.Subjects) {
		t.Fatalf("after the apply %s holds the subjects %v, want the lanes kept", row.Name(), subjects)
	}
	if differences, err := reconcile.Check(testwait.Context(t), h.api, []topology.Store{row}, reconcile.Options{}); err != nil || len(differences) > 0 {
		t.Fatalf("on a stream that holds the lanes Check returned %v (%v), want nothing", differences, err)
	}
}

// ENVOY_NOTIFICATIONS' row names no fast batches, so Apply makes the stream without them, Check reports
// them in neither state, and an update of another setting carries on what the hub has.
func applyLeavesFastBatchesAsTheHubHasThem(t *testing.T, h *hub) {
	row := rowNamed(t, topology.Stream)
	stores := []topology.Store{row}
	h.applied(t, stores)
	for _, batched := range []bool{false, true} {
		held, err := h.modernAdmin(t).Stream(testwait.Context(t), row.Name())
		if err != nil {
			t.Fatalf("read %s: %v", row.Name(), err)
		}
		config := held.CachedInfo().Config
		if config.AllowBatchPublish {
			t.Fatalf("Apply turned fast batches on in %s", row.Name())
		}
		config.AllowBatchPublish, config.MaxBytes = batched, row.Config().MaxBytes/2
		if _, err := h.modernAdmin(t).UpdateStream(testwait.Context(t), config); err != nil {
			t.Fatalf("set fast batches %t on %s: %v", batched, row.Name(), err)
		}
		h.settle(t, stores)
		differences, err := reconcile.Check(testwait.Context(t), h.api, stores, reconcile.Options{})
		if err != nil || slices.ContainsFunc(differences, func(d reconcile.Difference) bool { return d.Field == "allow_batched" }) {
			t.Fatalf("with fast batches %t Check returned %v (%v), want them unnamed", batched, differences, err)
		}
		if changes, err := h.apply(t, stores); err != nil || !slices.Equal(changeKeys(changes), []changeKey{{row.Name(), "", "max_bytes"}}) {
			t.Fatalf("with fast batches %t apply returned %v (%v), want the byte limit raised alone", batched, changes, err)
		}
		after, err := h.modernAdmin(t).Stream(testwait.Context(t), row.Name())
		if err != nil {
			t.Fatalf("read %s: %v", row.Name(), err)
		}
		if got := after.CachedInfo().Config.AllowBatchPublish; got != batched {
			t.Fatalf("after an apply that raised the byte limit fast batches are %t, want them left %t", got, batched)
		}
	}
}

func sameSet(a, b []string) bool {
	return slices.Equal(slices.Sorted(slices.Values(a)), slices.Sorted(slices.Values(b)))
}

type assignmentHub struct {
	reconcile.Requester
	mu      sync.Mutex
	answers []func(*nats.StreamInfo)
	sent    []string
}

func (a *assignmentHub) RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	a.mu.Lock()
	a.sent = append(a.sent, subject)
	var answer func(*nats.StreamInfo)
	if strings.HasPrefix(subject, "$JS.API.STREAM.INFO.") && len(a.answers) > 0 && slices.Contains(a.sent[:len(a.sent)-1], "$JS.API.CONSUMER.INFO."+strings.TrimPrefix(subject, "$JS.API.STREAM.INFO.")+".reader") {
		answer, a.answers = a.answers[0], a.answers[1:]
	}
	a.mu.Unlock()
	msg, err := a.Requester.RequestWithContext(ctx, subject, data)
	if err != nil || answer == nil {
		return msg, err
	}
	var info nats.StreamInfo
	if err := json.Unmarshal(msg.Data, &info); err != nil {
		return nil, err
	}
	answer(&info)
	data, err = json.Marshal(info)
	if err != nil {
		return nil, err
	}
	return &nats.Msg{Subject: msg.Subject, Data: data}, nil
}

func applyMakesAConsumerOnlyOnceItsStreamsReplicasAreAssignedAndCurrent(t *testing.T, h *hub) {
	row := topology.Store{
		Stream: &nats.StreamConfig{
			Name: "ASSIGNED", Subjects: []string{"assigned.>"}, Retention: nats.LimitsPolicy, Storage: nats.FileStorage,
			Replicas: 3, Discard: nats.DiscardNew, MaxBytes: 1 << 20,
		},
		Consumers: []topology.Consumer{{Config: nats.ConsumerConfig{Durable: "reader", AckPolicy: nats.AckExplicitPolicy, FilterSubject: "assigned.>"}}},
	}
	stream := row
	stream.Consumers = nil
	h.applied(t, []topology.Store{stream})
	hub := &assignmentHub{Requester: h.api, answers: []func(*nats.StreamInfo){
		func(info *nats.StreamInfo) { info.Cluster.Desired = &nats.DesiredClusterInfo{Name: info.Cluster.Name} },
		func(info *nats.StreamInfo) { info.Cluster.Leader = "" },
		func(info *nats.StreamInfo) { info.Cluster.Replicas = nil },
		func(info *nats.StreamInfo) {
			info.Cluster.Replicas = []*nats.PeerInfo{{Name: "lagging", Current: false}, {Name: "current", Current: true}}
		},
	}}
	changes, err := reconcile.Apply(testwait.Context(t), hub, []topology.Store{row}, reconcile.Options{})
	if err != nil || !slices.Equal(changeKeys(changes), []changeKey{{"ASSIGNED", "reader", ""}}) {
		t.Fatalf("apply returned %v (%v), want the reader made", changes, err)
	}
	hub.mu.Lock()
	defer hub.mu.Unlock()
	if len(hub.answers) > 0 {
		t.Fatalf("apply made the reader with %d assignments still unsettled", len(hub.answers))
	}
	create := slices.IndexFunc(hub.sent, func(subject string) bool {
		return strings.HasPrefix(subject, "$JS.API.CONSUMER.CREATE.ASSIGNED.reader")
	})
	if create < 0 {
		t.Fatalf("apply sent %v, want a create of the reader", hub.sent)
	}
	infos := 0
	for _, subject := range hub.sent[:create] {
		if subject == "$JS.API.STREAM.INFO.ASSIGNED" {
			infos++
		}
	}
	if infos < 6 {
		t.Fatalf("apply sent %v, want the create after the stream's read and at least five assignment reads, the last settled", hub.sent)
	}
}
