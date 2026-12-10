package topology_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math/big"
	"os"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/legiontasks"
	"github.com/sjawhar/envoy/topology"
)

// revisionsMaxBytes is R2's byte limit at the fixture's readings: ⌈3,600 × 10 × r × s ÷ 0.7⌉,
// rounded up to 48,424 MiB.
const revisionsMaxBytes = 50_776_244_224

// inputsOfNone is the value of envoy.topology.inputs for an apply that takes no inputs: "sha256:"
// and the lowercase hex SHA-256 of the bytes `{}`.
func inputsOfNone() string {
	sum := sha256.Sum256([]byte("{}"))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// revisionsRow is the table's row of ENVOY_CI_REVISIONS.
func revisionsRow(t *testing.T) topology.Store {
	t.Helper()
	return rowNamed(t, topology.CIRevisionsStream)
}

// rowNamed is the table's row whose stream is name.
func rowNamed(t *testing.T, name string) topology.Store {
	t.Helper()
	for _, store := range topology.Declared() {
		if store.Name() == name {
			return store
		}
	}
	t.Fatalf("the table holds no row %s", name)
	return topology.Store{}
}

// The table holds exactly four stores and one durable in declaration order, with the declared
// settings, each row naming its owner and the source of its settings; the revisions subjects
// lie outside the notification stream's.
func TestTheTableDeclaresExactlyTheFourStoresAndOneDurable(t *testing.T) {
	t.Parallel()
	stores := topology.Declared()
	var names, consumers []string
	for i, store := range stores {
		if (store.Stream == nil) == (store.Bucket == nil) {
			t.Fatalf("row %d sets a stream (%t) and a bucket (%t); a row is exactly one of them", i, store.Stream != nil, store.Bucket != nil)
		}
		names = append(names, store.Name())
		if store.Owner == "" || store.Source == "" {
			t.Errorf("row %s names owner %q and source %q, want both", store.Name(), store.Owner, store.Source)
		}
		for _, consumer := range store.Consumers {
			consumers = append(consumers, store.Name()+"/"+consumer.Config.Durable)
			if consumer.Owner == "" || consumer.Source == "" {
				t.Errorf("consumer %s on %s names owner %q and source %q, want both", consumer.Config.Durable, store.Name(), consumer.Owner, consumer.Source)
			}
		}
	}
	if want := []string{"ENVOY_CI_REVISIONS", "KV_envoy_listener", "ENVOY_MEASURE", "KV_legion_tasks"}; !slices.Equal(names, want) {
		t.Fatalf("Declared() names %v, want exactly %v", names, want)
	}
	if want := []string{"ENVOY_CI_REVISIONS/dispatch-ci-revisions"}; !slices.Equal(consumers, want) {
		t.Fatalf("Declared() declares the consumers %v, want exactly %v", consumers, want)
	}

	revisions, listener, measure, tasks := stores[0].Stream, stores[1].Bucket, stores[2].Stream, stores[3].Bucket
	durable := stores[0].Consumers[0].Config
	for _, row := range []struct {
		field     string
		got, want any
	}{
		{"ENVOY_CI_REVISIONS subjects", revisions.Subjects, []string{"envoy.ci.revisions.>"}},
		{"ENVOY_CI_REVISIONS retention", revisions.Retention, nats.InterestPolicy},
		{"ENVOY_CI_REVISIONS storage", revisions.Storage, nats.FileStorage},
		{"ENVOY_CI_REVISIONS replicas", revisions.Replicas, 3},
		{"ENVOY_CI_REVISIONS discard", revisions.Discard, nats.DiscardNew},
		{"ENVOY_CI_REVISIONS age", revisions.MaxAge, time.Duration(0)},
		{"ENVOY_CI_REVISIONS duplicate window", revisions.Duplicates, 2 * time.Minute},
		{"ENVOY_CI_REVISIONS byte limit", revisions.MaxBytes, int64(revisionsMaxBytes)},
		{"ENVOY_CI_REVISIONS metadata", revisions.Metadata, map[string]string{"envoy.topology.version": "1", "envoy.topology.inputs": inputsOfNone()}},
		{"dispatch-ci-revisions durable", durable.Durable, "dispatch-ci-revisions"},
		{"dispatch-ci-revisions deliver subject (a pull consumer)", durable.DeliverSubject, ""},
		{"dispatch-ci-revisions ack policy", durable.AckPolicy, nats.AckExplicitPolicy},
		{"dispatch-ci-revisions filter subject", durable.FilterSubject, "envoy.ci.revisions.>"},
		{"dispatch-ci-revisions ack wait", durable.AckWait, 2 * time.Minute},
		{"dispatch-ci-revisions redelivery limit (none)", durable.MaxDeliver <= 0, true},
		{"dispatch-ci-revisions replicas", durable.Replicas, 3},
		{"dispatch-ci-revisions memory storage", durable.MemoryStorage, false},
		{"envoy_listener bucket", listener.Bucket, "envoy_listener"},
		{"envoy_listener history", listener.History, uint8(1)},
		{"envoy_listener age", listener.TTL, 20 * time.Minute},
		{"envoy_listener storage", listener.Storage, nats.FileStorage},
		{"envoy_listener replicas", listener.Replicas, 3},
		{"ENVOY_MEASURE subjects", measure.Subjects, []string{"envoy-measure.>"}},
		{"ENVOY_MEASURE retention", measure.Retention, nats.LimitsPolicy},
		{"ENVOY_MEASURE storage", measure.Storage, nats.FileStorage},
		{"ENVOY_MEASURE replicas", measure.Replicas, 3},
		{"ENVOY_MEASURE byte limit", measure.MaxBytes, int64(1 << 20)},
		{"legion_tasks bucket", tasks.Bucket, legiontasks.Bucket},
		{"legion_tasks history", tasks.History, uint8(1)},
		{"legion_tasks storage", tasks.Storage, nats.FileStorage},
		{"legion_tasks replicas", tasks.Replicas, 3},
		{"legion_tasks byte limit (none)", tasks.MaxBytes, int64(0)},
	} {
		if !reflect.DeepEqual(row.got, row.want) {
			t.Errorf("%s = %v, want %v", row.field, row.got, row.want)
		}
	}

	notifications := bus.NotificationTopicPrefix + ">"
	for _, subject := range append(slices.Clone(revisions.Subjects), durable.FilterSubject) {
		if bus.SubjectsOverlap(subject, notifications) {
			t.Errorf("revisions subject %s overlaps %s, the notification stream's", subject, notifications)
		}
	}
}

// measuredReading is one reading of topology/testdata/revisions-measured.json.
type measuredReading struct {
	Name            string `json:"name"`
	TakenByLimit    bool   `json:"takenByLimit"`
	Query           string `json:"query"`
	EvaluatedAtUnix int64  `json:"evaluatedAtUnix"`
	EvaluatedAt     string `json:"evaluatedAt"`
	Value           string `json:"value"`
}

// measuredReadings are the fixture's readings by name.
func measuredReadings(t *testing.T) map[string]measuredReading {
	t.Helper()
	raw, err := os.ReadFile("testdata/revisions-measured.json")
	if err != nil {
		t.Fatalf("read the fixture: %v", err)
	}
	var fixture struct {
		Readings []measuredReading `json:"readings"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("decode the fixture: %v", err)
	}
	readings := map[string]measuredReading{}
	for _, reading := range fixture.Readings {
		readings[reading.Name] = reading
	}
	for _, name := range []string{"size", "rate", "meanRate", "meanSize"} {
		if _, ok := readings[name]; !ok {
			t.Fatalf("the fixture holds no reading %q", name)
		}
	}
	return readings
}

// exact is value, a decimal as Prometheus writes it, as an exact rational number.
func exact(t *testing.T, value string) *big.Rat {
	t.Helper()
	rat, ok := new(big.Rat).SetString(value)
	if !ok {
		t.Fatalf("the fixture's value %q is no decimal number", value)
	}
	return rat
}

// limitOf is R2's byte limit for rate and size: ⌈3,600 × 10 × rate × size ÷ 0.7⌉ bytes, rounded up
// to a whole MiB, computed exactly.
func limitOf(rate, size *big.Rat) int64 {
	mib := new(big.Rat).Mul(rate, size)
	mib.Mul(mib, big.NewRat(3600*10*10, 7))
	mib.Quo(mib, big.NewRat(1<<20, 1))
	whole := new(big.Int).Quo(mib.Num(), mib.Denom())
	if new(big.Int).Mul(whole, mib.Denom()).Cmp(mib.Num()) != 0 {
		whole.Add(whole, big.NewInt(1))
	}
	return whole.Int64() << 20
}

// The revisions stream's byte limit is R2's, computed from the fixture's size and rate with every
// digit; one sized at half the fixture's rate is another value, so the comparison tells them apart.
func TestTheRevisionsLimitHoldsTenTimesTheMeasuredRate(t *testing.T) {
	t.Parallel()
	readings := measuredReadings(t)
	rate, size := exact(t, readings["rate"].Value), exact(t, readings["size"].Value)
	declared := revisionsRow(t).Stream.MaxBytes
	if want := limitOf(rate, size); declared != want {
		t.Fatalf("ENVOY_CI_REVISIONS declares a byte limit of %d bytes, want ⌈3,600 × 10 × %s × %s ÷ 0.7⌉ rounded up to a MiB, %d bytes (%d MiB)", declared, readings["rate"].Value, readings["size"].Value, want, want>>20)
	}
	halfRate := new(big.Rat).Quo(rate, big.NewRat(2, 1))
	if half := limitOf(halfRate, size); half == declared {
		t.Fatalf("a limit sized at half the fixture's rate is %d bytes, the declared one too: the comparison cannot tell them apart", half)
	}
}

// The revisions row states the size, the rate, ten times and the 1-hour budget its limit takes:
// the size and the rate are the fixture's, each with its query and evaluation time, and the
// multiplier, budget and fill are R2's, with their source.
func TestTheRevisionsRowNamesEachInputWithItsSource(t *testing.T) {
	t.Parallel()
	readings := measuredReadings(t)
	limit := revisionsRow(t).Limit
	if limit == nil {
		t.Fatal("ENVOY_CI_REVISIONS states no input of its byte limit")
	}
	for name, stated := range map[string]topology.Reading{"size": limit.Size, "rate": limit.Rate} {
		fixture := readings[name]
		if !fixture.TakenByLimit {
			t.Errorf("the fixture's %s reading is not marked as one the limit takes", name)
		}
		evaluated, err := time.Parse(time.RFC3339, fixture.EvaluatedAt)
		if err != nil || evaluated.Unix() != fixture.EvaluatedAtUnix {
			t.Fatalf("the fixture's %s reading was evaluated at %s and Unix %d, which disagree (%v)", name, fixture.EvaluatedAt, fixture.EvaluatedAtUnix, err)
		}
		if stated.Value != fixture.Value || stated.Query != fixture.Query || !stated.EvaluatedAt.Equal(evaluated) {
			t.Errorf("the row states its %s as %q by %q at %s, want the fixture's %q by %q at %s", name, stated.Value, stated.Query, stated.EvaluatedAt.Format(time.RFC3339), fixture.Value, fixture.Query, fixture.EvaluatedAt)
		}
	}
	for _, name := range []string{"meanRate", "meanSize"} {
		if readings[name].TakenByLimit {
			t.Errorf("the fixture marks its %s reading as one the limit takes; the limit takes the size and the rate alone", name)
		}
	}
	if limit.Multiplier != 10 || limit.Budget != time.Hour || limit.Fill != 0.7 {
		t.Errorf("the row states %d times the rate for %s filling %v of the limit, want R2's 10 times for 1h0m0s filling 0.7", limit.Multiplier, limit.Budget, limit.Fill)
	}
	if limit.Source == "" {
		t.Error("the row names no source of its multiplier, budget and fill")
	}
}

// markerRows are the names of the rows of stores whose stream configuration sets
// subject_delete_marker_ttl: a stream row's own, and a bucket row's as nats.go renders its stream
// (Config).
func markerRows(stores []topology.Store) []string {
	var names []string
	for _, store := range stores {
		if store.Config().SubjectDeleteMarkerTTL != 0 {
			names = append(names, store.Name())
		}
	}
	return names
}

// No row of the table sets subject_delete_marker_ttl, through which nats-server stores a delete
// marker with no client: every stream row leaves it unset, and so does every bucket row's rendered
// stream. The fault control sets it on one row of a copy of the table, and the check names that row.
func TestEveryDeclaredRowLeavesSubjectDeleteMarkerTTLUnset(t *testing.T) {
	t.Parallel()
	stores := topology.Declared()
	if marked := markerRows(stores); len(marked) > 0 {
		t.Fatalf("the rows %v set subject_delete_marker_ttl, which no row may set", marked)
	}
	var streams, buckets int
	for _, store := range stores {
		if store.Bucket != nil {
			buckets++
		} else {
			streams++
		}
	}
	if streams == 0 || buckets == 0 {
		t.Fatalf("the table holds %d stream rows and %d bucket rows, so the check read no row of one kind", streams, buckets)
	}

	faulted := topology.Declared()
	marked := *faulted[0].Stream
	marked.SubjectDeleteMarkerTTL = time.Minute
	faulted[0].Stream = &marked
	if got, want := markerRows(faulted), []string{faulted[0].Name()}; !slices.Equal(got, want) {
		t.Fatalf("fault control: with subject_delete_marker_ttl set on %s the check names %v, want %v", faulted[0].Name(), got, want)
	}
}

// historyRows are the names of the bucket rows of stores whose history, as nats.go renders the
// bucket's stream (Config: the history, 1 when unset, as the per-subject limit), is above 1.
func historyRows(stores []topology.Store) []string {
	var names []string
	for _, store := range stores {
		if store.Bucket != nil && store.Config().MaxMsgsPerSubject > 1 {
			names = append(names, store.Name())
		}
	}
	return names
}

// Every bucket row keeps one record per key: its history is 1, so a repeated put of the hold's
// barrier key ($KV.<bucket>.hold.barrier) replaces the stored record, and the barrier reserve a
// lowering keeps room for counts one record per key. A row with a history above 1 needs a reserve
// reviewed for it from the barrier's actual resend behaviour, so this fails naming it. The fault
// control sets a history of 2 on one bucket row of a copy of the table, and the check names that
// row.
func TestEveryDeclaredBucketKeepsOneRecordPerKey(t *testing.T) {
	t.Parallel()
	stores := topology.Declared()
	if kept := historyRows(stores); len(kept) > 0 {
		t.Fatalf("the bucket rows %v keep more than one record per key, which needs a barrier reserve reviewed for them", kept)
	}
	bucket := -1
	for i, store := range stores {
		if store.Bucket == nil {
			continue
		}
		if got := store.Config().MaxMsgsPerSubject; got != 1 {
			t.Errorf("the bucket row %s renders a per-subject limit of %d, want 1", store.Name(), got)
		}
		bucket = i
	}
	if bucket < 0 {
		t.Fatal("the table holds no bucket row, so the check read nothing")
	}

	faulted := topology.Declared()
	kept := *faulted[bucket].Bucket
	kept.History = 2
	faulted[bucket].Bucket = &kept
	if got, want := historyRows(faulted), []string{faulted[bucket].Name()}; !slices.Equal(got, want) {
		t.Fatalf("fault control: with history 2 on %s the check names %v, want %v", faulted[bucket].Name(), got, want)
	}
}
