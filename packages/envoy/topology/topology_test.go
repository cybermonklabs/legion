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

// The table holds exactly five stores and one durable in declaration order, with the declared
// settings, each row naming its owner and the source of its settings; the revisions subjects
// lie outside the notification stream's, and the CI events stream's subjects are the CI lane's,
// which the notification stream does not capture.
func TestTheTableDeclaresExactlyTheFiveStoresAndOneDurable(t *testing.T) {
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
	if want := []string{"ENVOY_CI_REVISIONS", "KV_envoy_listener", "ENVOY_MEASURE", "KV_legion_tasks", "ENVOY_CI_EVENTS"}; !slices.Equal(names, want) {
		t.Fatalf("Declared() names %v, want exactly %v", names, want)
	}
	if want := []string{"ENVOY_CI_REVISIONS/dispatch-ci-revisions"}; !slices.Equal(consumers, want) {
		t.Fatalf("Declared() declares the consumers %v, want exactly %v", consumers, want)
	}

	revisions, listener, measure, tasks, ciEvents := stores[0].Stream, stores[1].Bucket, stores[2].Stream, stores[3].Bucket, stores[4].Stream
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
		{"ENVOY_CI_EVENTS subjects", ciEvents.Subjects, []string{"notifications.ci.>"}},
		{"ENVOY_CI_EVENTS retention", ciEvents.Retention, nats.LimitsPolicy},
		{"ENVOY_CI_EVENTS storage", ciEvents.Storage, nats.FileStorage},
		{"ENVOY_CI_EVENTS replicas", ciEvents.Replicas, 3},
		{"ENVOY_CI_EVENTS discard", ciEvents.Discard, nats.DiscardOld},
		{"ENVOY_CI_EVENTS age", ciEvents.MaxAge, 72 * time.Hour},
		{"ENVOY_CI_EVENTS duplicate window", ciEvents.Duplicates, 2 * time.Minute},
		{"ENVOY_CI_EVENTS byte limit", ciEvents.MaxBytes, int64(ciEventsMaxBytes)},
		{"ENVOY_CI_EVENTS metadata (none)", ciEvents.Metadata, map[string]string(nil)},
		{"ENVOY_CI_EVENTS consumers (none)", len(stores[4].Consumers), 0},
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
	if bus.StreamCaptures("notifications.ci.example-org.example-repo.workflow_job") {
		t.Errorf("the notification stream captures a CI-lane subject, which ENVOY_CI_EVENTS alone should")
	}
}

// measuredReading is one reading of a file of topology/testdata.
type measuredReading struct {
	Name            string `json:"name"`
	TakenByLimit    bool   `json:"takenByLimit"`
	Source          string `json:"source"`
	Query           string `json:"query"`
	EvaluatedAtUnix int64  `json:"evaluatedAtUnix"`
	EvaluatedAt     string `json:"evaluatedAt"`
	Value           string `json:"value"`
}

// measuredReadings are the readings of topology/testdata/revisions-measured.json by name.
func measuredReadings(t *testing.T) map[string]measuredReading {
	t.Helper()
	return readingsOf(t, "testdata/revisions-measured.json", "size", "rate", "meanRate", "meanSize")
}

// readingsOf are the readings of the fixture at path by name, which must hold each of names.
func readingsOf(t *testing.T, path string, names ...string) map[string]measuredReading {
	t.Helper()
	raw, err := os.ReadFile(path)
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
	for _, name := range names {
		if _, ok := readings[name]; !ok {
			t.Fatalf("%s holds no reading %q", path, name)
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

// limitOf is the byte limit for rate and size that budget seconds at multiplier times rate fill
// 70% of: ⌈budget × multiplier × rate × size ÷ 0.7⌉ bytes, rounded up to a whole MiB, computed
// exactly.
func limitOf(budget, multiplier int64, rate, size *big.Rat) int64 {
	mib := new(big.Rat).Mul(rate, size)
	mib.Mul(mib, big.NewRat(budget*multiplier*10, 7))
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
	if want := limitOf(3600, 10, rate, size); declared != want {
		t.Fatalf("ENVOY_CI_REVISIONS declares a byte limit of %d bytes, want ⌈3,600 × 10 × %s × %s ÷ 0.7⌉ rounded up to a MiB, %d bytes (%d MiB)", declared, readings["rate"].Value, readings["size"].Value, want, want>>20)
	}
	halfRate := new(big.Rat).Quo(rate, big.NewRat(2, 1))
	if half := limitOf(3600, 10, halfRate, size); half == declared {
		t.Fatalf("a limit sized at half the fixture's rate is %d bytes, the declared one too: the comparison cannot tell them apart", half)
	}
}

// statesTheFixture fails t unless limit's size and rate are the fixture's readings of those
// names, each with its source, its query and its evaluation time, and the fixture marks both as
// readings the limit takes.
func statesTheFixture(t *testing.T, readings map[string]measuredReading, limit *topology.ByteLimit) {
	t.Helper()
	for name, stated := range map[string]topology.Reading{"size": limit.Size, "rate": limit.Rate} {
		fixture := readings[name]
		if !fixture.TakenByLimit {
			t.Errorf("the fixture's %s reading is not marked as one the limit takes", name)
		}
		evaluated, err := time.Parse(time.RFC3339, fixture.EvaluatedAt)
		if err != nil || evaluated.Unix() != fixture.EvaluatedAtUnix {
			t.Fatalf("the fixture's %s reading was evaluated at %s and Unix %d, which disagree (%v)", name, fixture.EvaluatedAt, fixture.EvaluatedAtUnix, err)
		}
		if stated.Value != fixture.Value || stated.Source != fixture.Source || stated.Query != fixture.Query || !stated.EvaluatedAt.Equal(evaluated) {
			t.Errorf("the row states its %s as %q from %q by %q at %s, want the fixture's %q from %q by %q at %s", name, stated.Value, stated.Source, stated.Query, stated.EvaluatedAt.Format(time.RFC3339), fixture.Value, fixture.Source, fixture.Query, fixture.EvaluatedAt)
		}
		if !slices.Contains([]string{topology.FromPrometheus, topology.FromBigQuery, topology.FromLogs, topology.FromModel}, stated.Source) {
			t.Errorf("the row's %s reading names the source %q, which is none of the sources a reading is read from", name, stated.Source)
		}
	}
	if limit.Source == "" {
		t.Error("the row names no source of its multiplier, budget and fill")
	}
}

// The revisions row states the size, the rate, ten times and the 1-hour budget its limit takes:
// the size and the rate are the fixture's, each with its source, query and evaluation time, and
// the multiplier, budget and fill are R2's, with their source.
func TestTheRevisionsRowNamesEachInputWithItsSource(t *testing.T) {
	t.Parallel()
	readings := measuredReadings(t)
	limit := revisionsRow(t).Limit
	if limit == nil {
		t.Fatal("ENVOY_CI_REVISIONS states no input of its byte limit")
	}
	statesTheFixture(t, readings, limit)
	for _, name := range []string{"meanRate", "meanSize"} {
		if readings[name].TakenByLimit {
			t.Errorf("the fixture marks its %s reading as one the limit takes; the limit takes the size and the rate alone", name)
		}
	}
	if limit.Multiplier != 10 || limit.Budget != time.Hour || limit.Fill != 0.7 {
		t.Errorf("the row states %d times the rate for %s filling %v of the limit, want R2's 10 times for 1h0m0s filling 0.7", limit.Multiplier, limit.Budget, limit.Fill)
	}
}

// ciEventsMaxBytes is ENVOY_CI_EVENTS's byte limit at the fixture's readings: ⌈259,200 × 1 × r × s
// ÷ 0.7⌉, rounded up to 101,265 MiB.
const ciEventsMaxBytes = 106_184_048_640

// ciEventsReadings are the readings of topology/testdata/ci-events-readings.json by name.
func ciEventsReadings(t *testing.T) map[string]measuredReading {
	t.Helper()
	return readingsOf(t, "testdata/ci-events-readings.json", "size", "rate")
}

// The CI events stream's byte limit holds 72 hours, its age, of the busiest hour's workflow_job deliveries
// at 70%, computed from the fixture's size and rate with every digit; one sized at half the rate
// is another value, so the comparison tells them apart.
func TestTheCIEventsLimitHoldsItsAgeOfTheBusiestHour(t *testing.T) {
	t.Parallel()
	readings := ciEventsReadings(t)
	rate, size := exact(t, readings["rate"].Value), exact(t, readings["size"].Value)
	row := rowNamed(t, "ENVOY_CI_EVENTS")
	declared := row.Stream.MaxBytes
	if want := limitOf(int64(row.Stream.MaxAge/time.Second), 1, rate, size); declared != want {
		t.Fatalf("ENVOY_CI_EVENTS declares a byte limit of %d bytes, want ⌈%d × %s × %s ÷ 0.7⌉ rounded up to a MiB, %d bytes (%d MiB)", declared, int64(row.Stream.MaxAge/time.Second), readings["rate"].Value, readings["size"].Value, want, want>>20)
	}
	if half := limitOf(259_200, 1, new(big.Rat).Quo(rate, big.NewRat(2, 1)), size); half == declared {
		t.Fatalf("a limit sized at half the fixture's rate is %d bytes, the declared one too: the comparison cannot tell them apart", half)
	}
}

// The CI events row states the size, the rate, one times and the 72-hour budget its limit takes:
// the size and the rate are the fixture's, each with its source, query and evaluation time, and
// the budget is the stream's age.
func TestTheCIEventsRowNamesEachInputWithItsSource(t *testing.T) {
	t.Parallel()
	row := rowNamed(t, "ENVOY_CI_EVENTS")
	if row.Limit == nil {
		t.Fatal("ENVOY_CI_EVENTS states no input of its byte limit")
	}
	statesTheFixture(t, ciEventsReadings(t), row.Limit)
	if row.Limit.Multiplier != 1 || row.Limit.Budget != row.Stream.MaxAge || row.Limit.Fill != 0.7 {
		t.Errorf("the row states %d times the rate for %s filling %v of the limit, want 1 time for the stream's age, %s, filling 0.7", row.Limit.Multiplier, row.Limit.Budget, row.Limit.Fill, row.Stream.MaxAge)
	}
}
