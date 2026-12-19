package topology_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math/big"
	"os"
	"reflect"
	"slices"
	"strconv"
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

// The table holds exactly five stores and three durables in declaration order, with the declared
// settings, each row naming its owner and the source of its settings; the revisions subjects
// lie outside the notification stream's, and the CI events stream's subjects are the CI lane's,
// which the notification stream does not capture. Dispatch's revisions durable is named by the
// hub's consumer-name mode, and the CI events stream's two durables, ClickHouse's and Dispatch's,
// under their declared names in every mode; Dispatch's reads exactly its six CI kinds.
func TestTheTableDeclaresExactlyTheFiveStoresAndThreeDurables(t *testing.T) {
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
	if want := []string{"ENVOY_CI_REVISIONS/dispatch-ci-revisions", "ENVOY_CI_EVENTS/clickhouse-ci", "ENVOY_CI_EVENTS/dispatch-ci"}; !slices.Equal(consumers, want) {
		t.Fatalf("Declared() declares the consumers %v, want exactly %v", consumers, want)
	}

	revisions, listener, measure, tasks, ciEvents := stores[0].Stream, stores[1].Bucket, stores[2].Stream, stores[3].Bucket, stores[4].Stream
	durable := stores[0].Consumers[0].Config
	if len(stores[4].Consumers) != 2 {
		t.Fatalf("ENVOY_CI_EVENTS declares %d consumers, want two, %s and dispatch-ci", len(stores[4].Consumers), topology.ClickHouseCIDurable)
	}
	clickhouse, dispatch := stores[4].Consumers[0].Config, stores[4].Consumers[1].Config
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
		{"dispatch-ci-revisions named by the consumer-name mode", stores[0].Consumers[0].FreshlyNamed, true},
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
		{"clickhouse-ci durable", clickhouse.Durable, "clickhouse-ci"},
		{"clickhouse-ci durable name (topology.ClickHouseCIDurable)", topology.ClickHouseCIDurable, "clickhouse-ci"},
		{"clickhouse-ci deliver subject (a pull consumer)", clickhouse.DeliverSubject, ""},
		{"clickhouse-ci ack policy", clickhouse.AckPolicy, nats.AckExplicitPolicy},
		{"clickhouse-ci deliver policy", clickhouse.DeliverPolicy, nats.DeliverAllPolicy},
		{"clickhouse-ci replay policy", clickhouse.ReplayPolicy, nats.ReplayInstantPolicy},
		{"clickhouse-ci redelivery limit (none)", clickhouse.MaxDeliver, -1},
		{"clickhouse-ci deliveries unacknowledged at most", clickhouse.MaxAckPending, 10_000},
		{"clickhouse-ci ack wait", clickhouse.AckWait, 60 * time.Second},
		{"clickhouse-ci filter subject", clickhouse.FilterSubject, "notifications.ci.>"},
		{"clickhouse-ci replicas (none of its own, so its stream's)", clickhouse.Replicas, 0},
		{"clickhouse-ci memory storage", clickhouse.MemoryStorage, false},
		{"clickhouse-ci named by the consumer-name mode", stores[4].Consumers[0].FreshlyNamed, false},
		{"dispatch-ci durable", dispatch.Durable, "dispatch-ci"},
		{"dispatch-ci deliver subject (a pull consumer)", dispatch.DeliverSubject, ""},
		{"dispatch-ci ack policy", dispatch.AckPolicy, nats.AckExplicitPolicy},
		{"dispatch-ci deliver policy", dispatch.DeliverPolicy, nats.DeliverAllPolicy},
		{"dispatch-ci replay policy", dispatch.ReplayPolicy, nats.ReplayInstantPolicy},
		{"dispatch-ci redelivery limit (none)", dispatch.MaxDeliver, -1},
		{"dispatch-ci deliveries unacknowledged at most", dispatch.MaxAckPending, 1_000},
		{"dispatch-ci ack wait", dispatch.AckWait, 2 * time.Minute},
		{"dispatch-ci filter subject (none: it has six)", dispatch.FilterSubject, ""},
		{"dispatch-ci filter subjects", dispatch.FilterSubjects, []string{
			"notifications.ci.*.*.check_run", "notifications.ci.*.*.check_suite", "notifications.ci.*.*.status",
			"notifications.ci.*.*.workflow_run", "notifications.ci.*.*.workflow_job", "notifications.ci.*.*.repair",
		}},
		{"dispatch-ci replicas (none of its own, so its stream's)", dispatch.Replicas, 0},
		{"dispatch-ci memory storage", dispatch.MemoryStorage, false},
		{"dispatch-ci named by the consumer-name mode", stores[4].Consumers[1].FreshlyNamed, false},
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
	return readingsOf(t, "testdata/revisions-measured.json", "revision.size", "revision.rate", "revision.meanRate", "revision.meanSize")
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

// load is one kind's rate and size, each a fixture's reading with every digit.
type load struct{ rate, size *big.Rat }

// loadOf is the load of kind the fixture's readings state: <kind>.rate and <kind>.size.
func loadOf(t *testing.T, readings map[string]measuredReading, kind string) load {
	t.Helper()
	return load{rate: exact(t, readings[kind+".rate"].Value), size: exact(t, readings[kind+".size"].Value)}
}

// limitOf is the byte limit that budget seconds at multiplier times the rate of each of loads,
// each message of its load's size, fill 70% of: ⌈budget × multiplier × Σ(rate × size) ÷ 0.7⌉
// bytes, rounded up to a whole MiB, computed exactly.
func limitOf(budget, multiplier int64, loads ...load) int64 {
	mib := new(big.Rat)
	for _, l := range loads {
		mib.Add(mib, new(big.Rat).Mul(l.rate, l.size))
	}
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
	revision := loadOf(t, readings, "revision")
	declared := revisionsRow(t).Stream.MaxBytes
	if want := limitOf(3600, 10, revision); declared != want {
		t.Fatalf("ENVOY_CI_REVISIONS declares a byte limit of %d bytes, want ⌈3,600 × 10 × %s × %s ÷ 0.7⌉ rounded up to a MiB, %d bytes (%d MiB)", declared, readings["revision.rate"].Value, readings["revision.size"].Value, want, want>>20)
	}
	halfRate := load{rate: new(big.Rat).Quo(revision.rate, big.NewRat(2, 1)), size: revision.size}
	if half := limitOf(3600, 10, halfRate); half == declared {
		t.Fatalf("a limit sized at half the fixture's rate is %d bytes, the declared one too: the comparison cannot tell them apart", half)
	}
}

// evaluatedAt is the time the fixture's reading was evaluated at, or fails t where its two
// spellings of that time disagree.
func evaluatedAt(t *testing.T, reading measuredReading) time.Time {
	t.Helper()
	evaluated, err := time.Parse(time.RFC3339, reading.EvaluatedAt)
	if err != nil || evaluated.Unix() != reading.EvaluatedAtUnix {
		t.Fatalf("the fixture's %s reading was evaluated at %s and Unix %d, which disagree (%v)", reading.Name, reading.EvaluatedAt, reading.EvaluatedAtUnix, err)
	}
	return evaluated
}

// statesTheFixture fails t unless limit's loads are exactly kinds, in that order, and each load's
// size and rate are the fixture's readings <kind>.size and <kind>.rate, each with its source, its
// query and its evaluation time, and the fixture marks each as a reading the limit takes.
func statesTheFixture(t *testing.T, readings map[string]measuredReading, limit *topology.ByteLimit, kinds ...string) {
	t.Helper()
	var stated []string
	for _, l := range limit.Loads {
		stated = append(stated, l.Kind)
	}
	if !slices.Equal(stated, kinds) {
		t.Fatalf("the row's limit takes the loads %v, want exactly %v", stated, kinds)
	}
	for _, l := range limit.Loads {
		for name, stated := range map[string]topology.Reading{l.Kind + ".size": l.Size, l.Kind + ".rate": l.Rate} {
			fixture := readings[name]
			if !fixture.TakenByLimit {
				t.Errorf("the fixture's %s reading is not marked as one the limit takes", name)
			}
			evaluated := evaluatedAt(t, fixture)
			if stated.Value != fixture.Value || stated.Source != fixture.Source || stated.Query != fixture.Query || !stated.EvaluatedAt.Equal(evaluated) {
				t.Errorf("the row states its %s as %q from %q by %q at %s, want the fixture's %q from %q by %q at %s", name, stated.Value, stated.Source, stated.Query, stated.EvaluatedAt.Format(time.RFC3339), fixture.Value, fixture.Source, fixture.Query, fixture.EvaluatedAt)
			}
			if !slices.Contains([]string{topology.FromPrometheus, topology.FromBigQuery, topology.FromLogs, topology.FromModel}, stated.Source) {
				t.Errorf("the row's %s reading names the source %q, which is none of the sources a reading is read from", name, stated.Source)
			}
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
	statesTheFixture(t, readings, limit, "revision")
	for _, name := range []string{"revision.meanRate", "revision.meanSize"} {
		if readings[name].TakenByLimit {
			t.Errorf("the fixture marks its %s reading as one the limit takes; the limit takes the size and the rate alone", name)
		}
	}
	if limit.Multiplier != 10 || limit.Budget != time.Hour || limit.Fill != 0.7 {
		t.Errorf("the row states %d times the rate for %s filling %v of the limit, want R2's 10 times for 1h0m0s filling 0.7", limit.Multiplier, limit.Budget, limit.Fill)
	}
}

// ciEventsMaxBytes is ENVOY_CI_EVENTS's byte limit at the fixture's readings: ⌈259,200 × 1 ×
// Σ(rateₖ × sizeₖ) ÷ 0.7⌉ of the twelve kinds the lane will carry, rounded up to 366,586 MiB.
const ciEventsMaxBytes = 384_393_281_536

// ciKinds are the kinds ENVOY_CI_EVENTS is sized for, in the order its limit states them: the five
// GitHub delivery kinds, then the seven kinds Dispatch and the listener's ci-route route write.
var ciKinds = []string{
	"workflow_job", "workflow_run", "check_run", "check_suite", "status",
	"repair", "hook_deliveries", "cancel_cause", "repository_rules", "workflow_timeouts", "pull_request_files", "ci_route",
}

// ciEventsReadings are the readings of topology/testdata/ci-events-readings.json by name: each
// kind's busiest hour's deliveries, its rate and its size, and the two run sizes measured beside
// workflow_run.size.
func ciEventsReadings(t *testing.T) map[string]measuredReading {
	t.Helper()
	names := []string{"workflow_run.exampleSize", "workflow_run.pushRunSize"}
	for _, kind := range ciKinds {
		names = append(names, kind+".busiestHourDeliveries", kind+".rate", kind+".size")
	}
	return readingsOf(t, "testdata/ci-events-readings.json", names...)
}

// The CI events stream's byte limit holds 72 hours, its age, of each kind's messages at that
// kind's busiest hour's rate and size, summed over the twelve kinds the lane will carry, at 70%,
// computed from the fixture's readings with every digit, and the row's limit states exactly those
// twelve loads in order. Two other sizings give other values, so the comparison tells them apart:
// #10262's two loads, workflow_job at 27.014722222222222 a second and workflow_run at
// 3.099715531705423, of 10,615 and 24,963 bytes, give that release's 134,836,387,840 bytes; and
// the twelve less check_run give 206,768,701,440.
func TestTheCIEventsLimitHoldsItsAgeOfEachKindAtTheBusiestHour(t *testing.T) {
	t.Parallel()
	readings := ciEventsReadings(t)
	row := rowNamed(t, "ENVOY_CI_EVENTS")
	var loads, withoutCheckRuns []load
	for _, kind := range ciKinds {
		l := loadOf(t, readings, kind)
		loads = append(loads, l)
		if kind != "check_run" {
			withoutCheckRuns = append(withoutCheckRuns, l)
		}
	}
	declared, age := row.Stream.MaxBytes, int64(row.Stream.MaxAge/time.Second)
	if want := limitOf(age, 1, loads...); declared != want || declared != ciEventsMaxBytes {
		t.Fatalf("ENVOY_CI_EVENTS declares a byte limit of %d bytes, want ⌈%d × Σ(rate × size) ÷ 0.7⌉ of the fixture's twelve loads rounded up to a MiB, %d bytes (%d MiB), the test's %d", declared, age, want, want>>20, int64(ciEventsMaxBytes))
	}
	if row.Limit == nil {
		t.Fatal("ENVOY_CI_EVENTS states no input of its byte limit")
	}
	var stated []string
	for _, l := range row.Limit.Loads {
		stated = append(stated, l.Kind)
	}
	if !slices.Equal(stated, ciKinds) {
		t.Fatalf("ENVOY_CI_EVENTS's limit takes the loads %v, want exactly %v", stated, ciKinds)
	}
	released := []load{
		{rate: exact(t, "27.014722222222222"), size: big.NewRat(10_615, 1)},
		{rate: exact(t, "3.099715531705423"), size: big.NewRat(24_963, 1)},
	}
	for _, control := range []struct {
		name        string
		limit, want int64
	}{
		{"#10262's two loads", limitOf(259_200, 1, released...), 134_836_387_840},
		{"the twelve kinds less check_run", limitOf(259_200, 1, withoutCheckRuns...), 206_768_701_440},
	} {
		if control.limit != control.want {
			t.Errorf("a limit sized for %s is %d bytes, want %d", control.name, control.limit, control.want)
		}
		if control.limit == declared {
			t.Fatalf("a limit sized for %s is %d bytes, the declared one too: the comparison cannot tell them apart", control.name, control.limit)
		}
	}
}

// The CI events row states its twelve loads, one times and the 72-hour budget: each load's size
// and rate are the fixture's, each with its source, query and evaluation time, and the budget is
// the stream's age. Each kind's rate is its busiest hour's deliveries ÷ 3,600, written as Go writes
// the float with every digit it needs; the busiest hours are read from GitHub's job records for
// workflow_job, from the webhook listener's log for the four kinds GitHub delivers to it, and
// modelled for the seven kinds no deliverer writes yet; the three sizes no delivery has measured
// yet, check_run's, check_suite's and status's, are models. The readings of #10262 that computed
// the run rate are gone, and the run sizes measured beside the size stay, marked as readings the
// limit does not take.
func TestTheCIEventsRowNamesEachInputWithItsSource(t *testing.T) {
	t.Parallel()
	readings := ciEventsReadings(t)
	row := rowNamed(t, "ENVOY_CI_EVENTS")
	if row.Limit == nil {
		t.Fatal("ENVOY_CI_EVENTS states no input of its byte limit")
	}
	statesTheFixture(t, readings, row.Limit, ciKinds...)
	sources := map[string]string{
		"workflow_job": topology.FromBigQuery, "workflow_run": topology.FromLogs, "check_run": topology.FromLogs,
		"check_suite": topology.FromLogs, "status": topology.FromLogs,
	}
	for _, kind := range ciKinds {
		busiest := readings[kind+".busiestHourDeliveries"]
		if busiest.TakenByLimit {
			t.Errorf("the fixture marks its %s reading as one the limit takes; the limit takes each load's size and rate alone", busiest.Name)
		}
		evaluatedAt(t, busiest)
		source, read := sources[kind]
		if !read {
			source = topology.FromModel
		}
		if busiest.Source != source || readings[kind+".rate"].Source != source || busiest.Query == "" {
			t.Errorf("the fixture's %s and %s.rate readings name the sources %q and %q and the query %q, want %q and a query", busiest.Name, kind, busiest.Source, readings[kind+".rate"].Source, busiest.Query, source)
		}
		deliveries, err := strconv.ParseFloat(busiest.Value, 64)
		if err != nil {
			t.Fatalf("the fixture's %s reading %q is no number: %v", busiest.Name, busiest.Value, err)
		}
		if got, want := readings[kind+".rate"].Value, strconv.FormatFloat(deliveries/3600, 'f', -1, 64); got != want {
			t.Errorf("the fixture's %s.rate is %s, want %s.busiestHourDeliveries ÷ 3,600 = %s", kind, got, kind, want)
		}
	}
	for _, kind := range []string{"check_run", "check_suite", "status"} {
		if source := readings[kind+".size"].Source; source != topology.FromModel {
			t.Errorf("the fixture's %s.size names the source %q, want %q: no delivery of the kind is on the lane yet", kind, source, topology.FromModel)
		}
	}
	for _, name := range []string{"workflow_run.exampleSize", "workflow_run.pushRunSize"} {
		reading := readings[name]
		if reading.TakenByLimit {
			t.Errorf("the fixture marks its %s reading as one the limit takes; the limit takes each load's size and rate alone", name)
		}
		evaluatedAt(t, reading)
		if reading.Source != topology.FromModel || reading.Query == "" {
			t.Errorf("the fixture's %s reading names the source %q and the query %q, want %q and its query", name, reading.Source, reading.Query, topology.FromModel)
		}
	}
	for _, name := range []string{"workflow_run.attempts", "workflow_run.logDeliveries", "workflow_run.logAttempts"} {
		if _, held := readings[name]; held {
			t.Errorf("the fixture holds the reading %s, which no longer computes a rate", name)
		}
	}
	if row.Limit.Multiplier != 1 || row.Limit.Budget != row.Stream.MaxAge || row.Limit.Fill != 0.7 {
		t.Errorf("the row states %d times the rate for %s filling %v of the limit, want 1 time for the stream's age, %s, filling 0.7", row.Limit.Multiplier, row.Limit.Budget, row.Limit.Fill, row.Stream.MaxAge)
	}
}
