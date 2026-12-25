package topology_test

import (
	"context"
	"encoding/json"
	"errors"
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

func fanoutBucketRow(bucket string, ttl time.Duration, partitions int) topology.Store {
	return topology.Store{
		Bucket: &nats.KeyValueConfig{
			Bucket: bucket, History: 1, TTL: ttl, MaxBytes: 64 << 20,
			Storage: nats.FileStorage, Replicas: topology.Replicas,
		},
		Consumers: topology.FanoutReaders(bucket, partitions),
		Owner:     "INFRA-8633",
	}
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
		{"each identified store is made with a fresh stream id, given one where it holds none, and keeps the one it holds", applyGivesEachIdentifiedStoreOneStreamID},
		{"the stream id, the recovery records and the generation are kept and other metadata removed", applyKeepsTheStreamIDTheRecoveryRecordsAndTheGenerationAndRemovesOtherMetadata},
		{"an unresolved store is left unmade, then made at a fixture capacity", applyLeavesAnUnresolvedStoreUnmadeAndMakesItWithAFixtureCapacity},
		{"an owed max_msg_size is left as the hub holds it", applyLeavesAnOwedMaxMsgSizeAsTheHubHoldsIt},
		{"ClickHouse's notifications durable is made with every filter", applyMakesClickHouseNotificationsWithEveryFilter},
		{"the keyed lanes and fast batches are left to the held update and a missing owner capture refused", applyLeavesTheKeyedLanesAndFastBatchesToTheHeldUpdateAndRefusesAMissingOwnerCapture},
		{"a consumer is made only once its stream's replicas are assigned and current", applyMakesAConsumerOnlyOnceItsStreamsReplicasAreAssignedAndCurrent},
		{"a copied bucket an older create made is stamped, its refused limit kept", applyStampsACopiedBucketAnOlderCreateMadeAndKeepsOnlyItsRefusedLimit},
		{"a reserved row's absent stream is made once admitted", applyMakesAReservedRowsAbsentStreamOnceAdmitted},
		{"ENVOY_MAILBOXES is made once admitted at a fixture capacity", applyMakesTheMailboxStreamOnceAdmittedAtAFixtureCapacity},
		{"the listener's ensure leaves the first-created notification stream as its row", theListenersEnsureLeavesTheFirstCreatedNotificationStreamAsItsRow},
	})
}

func applyAdoptsAPresenceBucketThatHoldsNoStreamIDAndThenMakesItsReaders(t *testing.T, h *hub) {
	row := fanoutBucketRow(topology.PresenceBucket, 0, 2)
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
		t.Fatalf("the bucket INFRA-9444's table made holds %s %q before the adoption", topology.StreamIDMetadataKey, id)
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

func applyGivesEachIdentifiedStoreOneStreamID(t *testing.T, h *hub) {
	atFixtureCapacity := func(name string) topology.Store {
		row := atFixtureMsgSize(rowNamed(t, name))
		stream := *row.Stream
		stream.MaxBytes = 64 << 20
		row.Stream = &stream
		return row
	}
	identified := []topology.Store{
		atFixtureCapacity(topology.MailboxStream), atFixtureCapacity(topology.ControlStream),
		rowNamed(t, "KV_"+topology.FanoutStateBucket),
		fanoutBucketRow(topology.PresenceBucket, 0, 1), fanoutBucketRow(topology.PositionsBucket, 72*time.Hour, 1),
	}
	measure := rowNamed(t, topology.MeasureStream)
	stores := append(slices.Clone(identified), measure)
	identities := func(after string) map[string]string {
		t.Helper()
		held, holders := map[string]string{}, map[string]string{}
		for _, store := range identified {
			id := h.streamInfo(t, store.Name()).Config.Metadata[topology.StreamIDMetadataKey]
			if !streamID.MatchString(id) {
				t.Errorf("after %s %s holds %s %q, want a fresh 32-hex identity", after, store.Name(), topology.StreamIDMetadataKey, id)
			}
			if other := holders[id]; other != "" {
				t.Errorf("after %s %s and %s hold one identity, %s", after, other, store.Name(), id)
			}
			held[store.Name()], holders[id] = id, store.Name()
		}
		if id := h.streamInfo(t, measure.Name()).Config.Metadata[topology.StreamIDMetadataKey]; id != "" {
			t.Errorf("after %s %s, which carries no identity, holds %s %q", after, measure.Name(), topology.StreamIDMetadataKey, id)
		}
		return held
	}
	admin := h.modernAdmin(t)
	setMetadata := func(set func(metadata map[string]string)) {
		t.Helper()
		for _, store := range identified {
			held, err := admin.Stream(testwait.Context(t), store.Name())
			if err != nil {
				t.Fatalf("read %s: %v", store.Name(), err)
			}
			config := held.CachedInfo().Config
			set(config.Metadata)
			if _, err := admin.UpdateStream(testwait.Context(t), config); err != nil {
				t.Fatalf("set %s's metadata: %v", store.Name(), err)
			}
		}
	}
	h.applied(t, stores)
	made := identities("the apply that makes them")

	setMetadata(func(metadata map[string]string) { delete(metadata, topology.StreamIDMetadataKey) })
	h.applied(t, stores)
	given := identities("the apply that finds them with none")
	for name, id := range given {
		if id == made[name] {
			t.Errorf("%s holds its first identity %s again, so the apply found one on it", name, id)
		}
	}

	watch := h.watchWrites(t)
	if changes, err := h.apply(t, stores); err != nil || len(changes) > 0 {
		t.Fatalf("a second apply returned %v (%v), want nothing", changes, err)
	}
	watch.requireNone(t, "the second apply")
	if again := identities("the second apply"); !maps.Equal(again, given) {
		t.Fatalf("the second apply moved the identities from %v to %v", given, again)
	}

	const deployed, undeclared = "Deployed-By.An_Older-Build", "envoy.test.other"
	recovery := topology.RecoveryMetadataPrefix + deployed
	setMetadata(func(metadata map[string]string) {
		metadata[topology.StreamIDMetadataKey] = deployed
		metadata[recovery] = `{"restored_through":7}`
		metadata[undeclared] = "planted"
	})
	var removed []changeKey
	for _, store := range identified {
		removed = append(removed, changeKey{store.Name(), "", "metadata." + undeclared})
	}
	changes, err := h.apply(t, stores)
	if err != nil || !slices.Equal(changeKeys(changes), removed) {
		t.Fatalf("the apply of stores that hold an identity returned %v (%v), want the removal of %s from each alone", changes, err, undeclared)
	}
	for _, store := range identified {
		metadata := h.streamInfo(t, store.Name()).Config.Metadata
		if metadata[topology.StreamIDMetadataKey] != deployed || metadata[recovery] != `{"restored_through":7}` {
			t.Errorf("the apply that wrote %s left it the metadata %v, want its identity %s and its recovery record kept", store.Name(), metadata, deployed)
		}
	}
}

func applyKeepsTheStreamIDTheRecoveryRecordsAndTheGenerationAndRemovesOtherMetadata(t *testing.T, h *hub) {
	row := rowNamed(t, topology.MeasureStream)
	h.applied(t, []topology.Store{row})
	kept := map[string]string{
		topology.StreamIDMetadataKey:                         "0123456789abcdef0123456789abcdef",
		topology.RecoveryMetadataPrefix + "fedcba9876543210": `{"previous_stream_id":"0123","restored_through":7}`,
		topology.StreamGenerationMetadataKey:                 "9",
	}
	removed := []string{"envoy.test.other", topology.RecoveryMetadataPrefix}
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
	row := rowNamed(t, topology.ControlStream)
	if !row.Unresolved() {
		t.Fatalf("%s's row states a byte limit, want it unresolved", row.Name())
	}
	changes, err := reconcile.Apply(testwait.Context(t), h.api, []topology.Store{row}, reconcile.Options{})
	if err != nil || len(changes) != 1 || changes[0].Stream != row.Name() || changes[0].Owed == "" ||
		!strings.Contains(changes[0].String(), row.Name()) || !strings.Contains(changes[0].Owed, "INFRA-8632") || !strings.Contains(changes[0].Owed, "INFRA-8633") {
		t.Fatalf("apply returned %v (%v), want one change that leaves %s unmade and names what its owners owe", changes, err, row.Name())
	}
	if _, err := h.admin.StreamInfo(row.Name()); !errors.Is(err, nats.ErrStreamNotFound) {
		t.Fatalf("after the apply %s reads %v, want no stream", row.Name(), err)
	}
	differences, err := reconcile.Check(testwait.Context(t), h.api, []topology.Store{row})
	if err != nil || len(differences) != 1 || differences[0].Field != "" || differences[0].Owed == "" {
		t.Fatalf("Check returned %v (%v), want %s missing and owed", differences, err, row.Name())
	}

	fixture := row
	stream := *row.Stream
	stream.MaxBytes = 64 << 20
	fixture.Stream = &stream
	h.applied(t, []topology.Store{fixture})
	config := h.streamInfo(t, row.Name()).Config
	if !slices.Equal(config.Subjects, []string{"notifications.envoy.control.>"}) || !config.DenyDelete || !config.DenyPurge || config.AllowMsgTTL ||
		config.MaxMsgsPerSubject != -1 || config.Discard != nats.DiscardNew || config.Replicas != 3 || config.Storage != nats.FileStorage ||
		config.MaxAge != 48*time.Hour || config.Placement != nil || config.MaxBytes != 64<<20 {
		t.Fatalf("the fixture's %s holds %+v, want its row's settings at the fixture capacity", row.Name(), config)
	}
	for _, subject := range []string{"notifications.envoy.control.catchup.witness", "notifications.envoy.control.catchup.visibility"} {
		ack, err := h.admin.Publish(subject, []byte("record"))
		if err != nil || ack.Stream != row.Name() {
			t.Fatalf("publish on %s: ack %v, error %v; want it stored in %s", subject, ack, err, row.Name())
		}
	}
	if stored := h.streamInfo(t, row.Name()).State.Msgs; stored != 2 {
		t.Fatalf("%s holds %d records, want both catch-up records", row.Name(), stored)
	}
	if differences := h.check(t, []topology.Store{row}); len(differences) > 0 {
		t.Fatalf("the production row against the fixture's stream differs in %v, want nothing but its owed byte limit", differences)
	}
}

// ENVOY_NOTIFICATIONS' row, whose max_msg_size waits for production's measurement, is unresolved:
// under the hold before the cut, Apply leaves its absent stream unmade as unresolved, asks Admit
// nothing and makes none of its consumers, and Check reports the stream and its consumer missing
// and owed. On a stream the hub holds, made at a fixture max_msg_size, Check owes the max_msg_size
// as unresolved, and Apply, held or not, sends nothing, keeps the hub's max_msg_size and returns it
// owed as unresolved. The breaks it catches are a stream made, or a max_msg_size written or
// reported as a plain difference, while its max_msg_size is owed.
func applyLeavesAnOwedMaxMsgSizeAsTheHubHoldsIt(t *testing.T, h *hub) {
	row := rowNamed(t, topology.Stream)
	var asked admissions
	changes, err := reconcile.Apply(testwait.Context(t), h.api, []topology.Store{row}, reconcile.Options{Hold: true, BeforeCut: true, Admit: asked.admit})
	unmade := []reconcile.Change{{Stream: row.Name(), Owed: "its max_msg_size waits for INFRA-7052's input, so no apply makes it", Owing: reconcile.OwedUnresolved}}
	if err != nil || !slices.Equal(changes, unmade) || len(asked.streams()) != 0 {
		t.Fatalf("apply returned %v (%v), asking Admit for %v; want %v and Admit asked nothing", changes, err, asked.streams(), unmade)
	}
	if _, err := h.admin.StreamInfo(row.Name()); !errors.Is(err, nats.ErrStreamNotFound) {
		t.Fatalf("after the apply %s reads %v, want no stream", row.Name(), err)
	}
	differences, err := reconcile.Check(testwait.Context(t), h.api, []topology.Store{row})
	if err != nil || len(differences) != 2 || differences[0].Field != "" || differences[0].Owing != reconcile.OwedUnresolved || differences[1].Owing != reconcile.OwedUnresolved {
		t.Fatalf("Check returned %v (%v), want %s and its consumer missing and owed as unresolved", differences, err, row.Name())
	}

	fixture := atFixtureMsgSize(row)
	if _, err := reconcile.Apply(testwait.Context(t), h.api, []topology.Store{fixture}, reconcile.Options{Hold: true, BeforeCut: true}); err != nil {
		t.Fatalf("make %s at a fixture max_msg_size: %v", row.Name(), err)
	}
	h.settle(t, []topology.Store{fixture})
	const owed = "its max_msg_size waits for INFRA-7052's input, so apply keeps the hub's"
	owedSize := reconcile.Difference{Stream: row.Name(), Field: "max_msg_size", Declared: "at least 87791", Deployed: "1048576", Owed: owed, Owing: reconcile.OwedUnresolved}
	differences, err = reconcile.Check(testwait.Context(t), h.api, []topology.Store{row})
	if err != nil || !slices.Contains(differences, owedSize) || slices.ContainsFunc(differences, func(d reconcile.Difference) bool { return d.Owed == "" }) {
		t.Fatalf("Check returned %v (%v), want owed differences alone, the max_msg_size among them as %+v", differences, err, owedSize)
	}
	keptSize := reconcile.Change{Stream: row.Name(), Field: "max_msg_size", From: "1048576", To: "at least 87791", Owed: owed, Owing: reconcile.OwedUnresolved}
	for _, options := range []reconcile.Options{{Hold: true}, {}} {
		watch := h.watchWrites(t)
		changes, err := reconcile.Apply(testwait.Context(t), h.api, []topology.Store{row}, options)
		watch.requireNone(t, "an apply of the row whose max_msg_size is owed")
		if err != nil || !slices.Contains(changes, keptSize) {
			t.Fatalf("apply under %+v returned %v (%v), want the max_msg_size owed as %+v", options, changes, err, keptSize)
		}
		if size := h.stream(t, row.Name()).MaxMsgSize; size != fixtureMsgSize {
			t.Fatalf("after the apply under %+v %s holds a max_msg_size of %d, want the hub's %d kept", options, row.Name(), size, fixtureMsgSize)
		}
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

// Apply makes ENVOY_NOTIFICATIONS, at a fixture max_msg_size, with every capture but its two keyed
// lanes, the owner captures included, and with no fast batches, so that Check owes the lanes and
// the fast batches to the held streams update and finds nothing else. On a stream that exists
// without an owner capture, Apply adds none and refuses it, and Check names it as a difference, not
// as owed. Once the held update adds all of them, Apply and Check find nothing. The break it catches
// is an owner capture left out of the create or owed rather than refused, and a keyed lane made or
// refused.
func applyLeavesTheKeyedLanesAndFastBatchesToTheHeldUpdateAndRefusesAMissingOwnerCapture(t *testing.T, h *hub) {
	row := atFixtureMsgSize(rowNamed(t, topology.Stream))
	h.applied(t, []topology.Store{row})
	modern, err := h.modernAdmin(t).Stream(testwait.Context(t), row.Name())
	if err != nil {
		t.Fatalf("read %s: %v", row.Name(), err)
	}
	made := modern.CachedInfo().Config
	lanes := []string{"notifications.envoy.brokerwake.>", "notifications.envoy.notice.>"}
	owners := []string{"notifications.envoy.mark.owner.>", "notifications.envoy.ownerwake.>"}
	for _, subject := range lanes {
		if slices.Contains(made.Subjects, subject) {
			t.Fatalf("Apply made %s with the keyed lane %s", row.Name(), subject)
		}
	}
	for _, subject := range owners {
		if !slices.Contains(made.Subjects, subject) {
			t.Fatalf("Apply made %s without the owner capture %s", row.Name(), subject)
		}
	}
	if made.AllowBatchPublish || !streamID.MatchString(made.Metadata[topology.StreamIDMetadataKey]) {
		t.Fatalf("Apply made %s with fast batches %t and stream id %q, want none and a fresh identity", row.Name(), made.AllowBatchPublish, made.Metadata[topology.StreamIDMetadataKey])
	}
	differences, err := reconcile.Check(testwait.Context(t), h.api, []topology.Store{row})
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
	wantOwed := []string{`allow_batched true`, `subjects "notifications.envoy.brokerwake.>"`, `subjects "notifications.envoy.notice.>"`}
	if !slices.Equal(owed, wantOwed) {
		t.Fatalf("Check owes %v, want %v", owed, wantOwed)
	}

	without := made
	without.Subjects = slices.DeleteFunc(slices.Clone(made.Subjects), func(subject string) bool { return subject == "notifications.envoy.ownerwake.>" })
	if _, err := h.modernAdmin(t).UpdateStream(testwait.Context(t), without); err != nil {
		t.Fatalf("drop the owner capture of %s: %v", row.Name(), err)
	}
	h.settle(t, []topology.Store{row})
	missing := changeKey{row.Name(), "", "subjects"}
	if got := differenceKeys(h.check(t, []topology.Store{row})); !slices.Equal(got, []changeKey{missing}) {
		t.Fatalf("Check on the stream without its owner capture returned %v, want the subjects difference alone, not owed", got)
	}
	changes, err := h.apply(t, []topology.Store{row})
	refused := findingsOf(err)
	if len(changes) > 0 || len(refused.refused) != 1 || len(refused.other)+len(refused.rooms)+len(refused.missing) > 0 ||
		refused.refused[0].Field != "subjects" || refused.refused[0].Declared != `"notifications.envoy.ownerwake.>"` {
		t.Fatalf("apply on the stream without its owner capture returned %v (%v), want the capture refused alone", changes, err)
	}
	if config := h.stream(t, row.Name()); slices.Contains(config.Subjects, "notifications.envoy.ownerwake.>") {
		t.Fatalf("apply added the owner capture to %s, which only the held update adds", row.Name())
	}

	held := made
	held.Subjects = append(slices.Clone(made.Subjects), lanes...)
	held.AllowBatchPublish = true
	if _, err := h.modernAdmin(t).UpdateStream(testwait.Context(t), held); err != nil {
		t.Fatalf("the held update of %s: %v", row.Name(), err)
	}
	h.settle(t, []topology.Store{row})
	if changes, err := h.apply(t, []topology.Store{row}); err != nil || len(changes) > 0 {
		t.Fatalf("after the held update apply returned %v (%v), want nothing", changes, err)
	}
	after, err := h.modernAdmin(t).Stream(testwait.Context(t), row.Name())
	if err != nil {
		t.Fatalf("read %s: %v", row.Name(), err)
	}
	if config := after.CachedInfo().Config; !config.AllowBatchPublish || !sameSet(config.Subjects, held.Subjects) {
		t.Fatalf("after the apply %s holds fast batches %t and subjects %v, want the held update's kept", row.Name(), config.AllowBatchPublish, config.Subjects)
	}
	if differences, err := reconcile.Check(testwait.Context(t), h.api, []topology.Store{row}); err != nil || len(differences) > 0 {
		t.Fatalf("after the held update Check returned %v (%v), want nothing", differences, err)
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
