package topology_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math/big"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/legiontasks"
	"github.com/sjawhar/envoy/topology"
)

// revisionsMaxBytes is R2's byte limit at the fixture's readings: ⌈3,600 × 10 × r × s ÷ 0.7⌉,
// rounded up to 48,424 MiB.
const revisionsMaxBytes = 50_776_244_224

// ciEventsMaxBytes is the CI events stream's byte limit until the load proof sets it, 75,504 MiB
// (TestTheCIEventsLimitAwaitsTheLoadProofAndHoldsTodaysAge).
const ciEventsMaxBytes = 79_171_682_304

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

// The table holds exactly five stores and two durables in declaration order, with the declared
// settings, each row naming its owner and the source of its settings; the revisions subjects
// lie outside the notification stream's.
func TestTheTableDeclaresExactlyTheFiveStoresAndTwoDurables(t *testing.T) {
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
	if want := []string{"ENVOY_CI_REVISIONS/dispatch-ci-revisions", "ENVOY_CI_EVENTS/dispatch-ci-delivery"}; !slices.Equal(consumers, want) {
		t.Fatalf("Declared() declares the consumers %v, want exactly %v", consumers, want)
	}

	revisions, listener, measure, tasks, ciEvents := stores[0].Stream, stores[1].Bucket, stores[2].Stream, stores[3].Bucket, stores[4].Stream
	durable, ciDelivery := stores[0].Consumers[0], stores[4].Consumers[0]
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
		{"dispatch-ci-revisions durable", durable.Config.Durable, "dispatch-ci-revisions"},
		{"dispatch-ci-revisions deliver subject (a pull consumer)", durable.Config.DeliverSubject, ""},
		{"dispatch-ci-revisions ack policy", durable.Config.AckPolicy, nats.AckExplicitPolicy},
		{"dispatch-ci-revisions filter subject", durable.Config.FilterSubject, "envoy.ci.revisions.>"},
		{"dispatch-ci-revisions ack wait", durable.Config.AckWait, 2 * time.Minute},
		{"dispatch-ci-revisions redelivery limit (none)", durable.Config.MaxDeliver <= 0, true},
		{"dispatch-ci-revisions replicas", durable.Config.Replicas, 3},
		{"dispatch-ci-revisions memory storage", durable.Config.MemoryStorage, false},
		{"dispatch-ci-revisions fixed name (Dispatch makes it in the fresh mode)", durable.FixedName, false},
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
		{"ENVOY_CI_EVENTS discard", ciEvents.Discard, nats.DiscardNew},
		{"ENVOY_CI_EVENTS age", ciEvents.MaxAge, 72 * time.Hour},
		{"ENVOY_CI_EVENTS duplicate window", ciEvents.Duplicates, 2 * time.Minute},
		{"ENVOY_CI_EVENTS byte limit", ciEvents.MaxBytes, int64(ciEventsMaxBytes)},
		{"ENVOY_CI_EVENTS metadata", ciEvents.Metadata, map[string]string(nil)},
		{"ENVOY_CI_EVENTS identity key", stores[4].Identity, consumernames.StreamIdentityMetadataKey},
		{"dispatch-ci-delivery durable", ciDelivery.Config.Durable, "dispatch-ci-delivery"},
		{"dispatch-ci-delivery deliver subject (a pull consumer)", ciDelivery.Config.DeliverSubject, ""},
		{"dispatch-ci-delivery ack policy", ciDelivery.Config.AckPolicy, nats.AckExplicitPolicy},
		{"dispatch-ci-delivery filter subject (none but its list)", ciDelivery.Config.FilterSubject, ""},
		{"dispatch-ci-delivery filter subjects", ciDelivery.Config.FilterSubjects, []string{"notifications.ci.*.*.workflow_run", "notifications.ci.*.*.workflow_job"}},
		{"dispatch-ci-delivery deliver policy", ciDelivery.Config.DeliverPolicy, nats.DeliverAllPolicy},
		{"dispatch-ci-delivery ack wait", ciDelivery.Config.AckWait, 2 * time.Minute},
		{"dispatch-ci-delivery redelivery limit (none)", ciDelivery.Config.MaxDeliver <= 0, true},
		{"dispatch-ci-delivery deliveries awaiting acknowledgement", ciDelivery.Config.MaxAckPending, 1},
		{"dispatch-ci-delivery inactive threshold (none: it waits while no reader runs)", ciDelivery.Config.InactiveThreshold, time.Duration(0)},
		{"dispatch-ci-delivery replicas", ciDelivery.Config.Replicas, 3},
		{"dispatch-ci-delivery memory storage", ciDelivery.Config.MemoryStorage, false},
		{"dispatch-ci-delivery fixed name (its reader binds it and makes nothing)", ciDelivery.FixedName, true},
	} {
		if !reflect.DeepEqual(row.got, row.want) {
			t.Errorf("%s = %v, want %v", row.field, row.got, row.want)
		}
	}

	notifications := bus.NotificationTopicPrefix + ">"
	for _, subject := range append(slices.Clone(revisions.Subjects), durable.Config.FilterSubject) {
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

// The CI events stream's one subject is the CI lane's family, which the webhook route publishes
// on (contracts.CITopicPrefix), and no subject of the notification stream, nor of any other row,
// overlaps it: a full CI stream refuses CI events alone, and no session's consumer, which reads the
// notification stream, is handed one.
func TestTheCIEventsSubjectsAreTheCILaneAloneAndNoOtherStreams(t *testing.T) {
	t.Parallel()
	row := rowNamed(t, topology.CIEventsStream)
	if want := []string{contracts.CITopicPrefix + ">"}; !slices.Equal(row.Stream.Subjects, want) {
		t.Fatalf("ENVOY_CI_EVENTS captures %v, want exactly %v, the CI lane's family", row.Stream.Subjects, want)
	}
	if bus.CIEventsStream != row.Stream.Name {
		t.Fatalf("the bus publishes the CI lane to %s, the table declares %s", bus.CIEventsStream, row.Stream.Name)
	}
	others := slices.Clone(bus.StreamCarriedSubjects())
	for _, store := range topology.Declared() {
		if store.Name() != topology.CIEventsStream {
			others = append(others, store.Config().Subjects...)
		}
	}
	for _, other := range others {
		if bus.SubjectsOverlap(topology.CIEventsSubjects, other) {
			t.Errorf("%s overlaps %s, which another stream captures", topology.CIEventsSubjects, other)
		}
	}
	if !bus.SubjectsOverlap(topology.CIEventsSubjects, contracts.GithubCISubject("acme", "site.io", contracts.GithubWorkflowJob)) {
		t.Error("the stream does not capture the subject of a workflow_job of a dotted repository")
	}
}

// Dispatch's CI durable takes the workflow_run and workflow_job deliveries of every repository from
// the CI events stream, a dotted owner or repository among them, on the subjects the webhook
// listener names them by (contracts.GithubCISubject), and no check_run or other event. Each of its
// filters lies inside the stream's one subject, and the two overlap neither each other, which
// nats-server refuses, nor any other event's subject. The control is the stream's own subject,
// which captures every one of those subjects, the check_run's included.
func TestTheCIDeliveryDurableTakesWorkflowRunsAndJobsAlone(t *testing.T) {
	t.Parallel()
	row := rowNamed(t, topology.CIEventsStream)
	if len(row.Consumers) != 1 {
		t.Fatalf("the CI events row declares %d consumers, want Dispatch's one", len(row.Consumers))
	}
	filters := row.Consumers[0].Config.FilterSubjects
	takes := func(subject string) bool {
		return slices.ContainsFunc(filters, func(filter string) bool { return bus.SubjectContains(filter, subject) })
	}
	for _, repository := range [][2]string{{"acme", "widgets"}, {"acme", "site.io"}, {"Acme.Co", "x"}} {
		for kind, want := range map[string]bool{"workflow_run": true, contracts.GithubWorkflowJob: true, "check_run": false, "check_suite": false} {
			subject := contracts.GithubCISubject(repository[0], repository[1], kind)
			if !bus.SubjectContains(topology.CIEventsSubjects, subject) {
				t.Errorf("control: the stream's subject %s does not capture %s", topology.CIEventsSubjects, subject)
			}
			if got := takes(subject); got != want {
				t.Errorf("the durable's filters %v take %s: %t, want %t", filters, subject, got, want)
			}
		}
	}
	for i, filter := range filters {
		if !bus.SubjectContains(topology.CIEventsSubjects, filter) {
			t.Errorf("the filter %s lies outside the stream's subject %s", filter, topology.CIEventsSubjects)
		}
		for _, other := range filters[i+1:] {
			if bus.SubjectsOverlap(filter, other) {
				t.Errorf("the filters %s and %s overlap", filter, other)
			}
		}
	}
}

// modelledWorkflowJobBytes72h is the raw bytes of workflow_job deliveries per 72 hours at today's
// demand in INFRA-8514's census model, as dispatch://INFRA-7052/comment/6f32fb7a-38f8-4b67-b5c8-f10d91175e6e
// states it.
const modelledWorkflowJobBytes72h = 58_201_874_522

// storedPerRawByte is what the CI lane stores of the four recorded workflow_job examples, each
// compacted as GitHub sends a body: the encoded envelope with its subject and the two headers
// bus.PublishCI writes, over the bodies' own bytes. The ids are 32 hex digits, as id.New makes.
func storedPerRawByte(t *testing.T) *big.Rat {
	t.Helper()
	const delivery = "72d3162e-cc78-11e3-81ab-4c9367dc0958"
	var rawTotal, storedTotal int64
	for _, action := range []string{"queued", "waiting", "in_progress", "completed"} {
		indented, err := os.ReadFile(filepath.Join("..", "scripts", "fixtures", "github", "recorded", "workflow_job-"+action+".json"))
		if err != nil {
			t.Fatalf("read the recorded workflow_job %s: %v", action, err)
		}
		var raw bytes.Buffer
		if err := json.Compact(&raw, indented); err != nil {
			t.Fatalf("compact the recorded workflow_job %s: %v", action, err)
		}
		body := map[string]any{}
		if err := json.Unmarshal(raw.Bytes(), &body); err != nil {
			t.Fatalf("decode the recorded workflow_job %s: %v", action, err)
		}
		item := contracts.GithubCIEnvelope(contracts.GithubEnvelopeInput{Event: contracts.GithubWorkflowJob, Delivery: delivery, Body: body, EventID: strings.Repeat("e", 32), TraceID: strings.Repeat("t", 32)}, raw.Bytes())
		encoded, err := json.Marshal(item)
		if err != nil {
			t.Fatal(err)
		}
		headers := len(nats.MsgIdHdr+": "+item.DedupeKey) + len(nats.ExpectedStreamHdr+": "+topology.CIEventsStream)
		stored := len(encoded) + len(item.Topic) + headers
		t.Logf("%s: body %d B, stored %d B", action, raw.Len(), stored)
		rawTotal += int64(raw.Len())
		storedTotal += int64(stored)
	}
	t.Logf("the four: body %d B, stored %d B", rawTotal, storedTotal)
	return big.NewRat(storedTotal, rawTotal)
}

// The CI events stream's byte limit waits for the combined load proof (INFRA-3663's plan, "GitHub
// events and recovery", items 4 and 7), which sets it at ten times the measured stored bytes with
// 30% free, and the row names that proof as its source. Until then the limit must still hold
// today's modelled 72 hours of workflow_job as the CI lane stores them, so the stream does not
// refuse at today's rate within its age. The test logs the model's ten-times estimate per replica,
// the figure the proof's measurement replaces.
func TestTheCIEventsLimitAwaitsTheLoadProofAndHoldsTodaysAge(t *testing.T) {
	t.Parallel()
	store := rowNamed(t, topology.CIEventsStream)
	row := store.Stream
	if !strings.Contains(store.Source, `"GitHub events and recovery", items 4 and 7`) {
		t.Errorf("the row's source %q does not name the load proof that sets its byte limit", store.Source)
	}
	ratio := storedPerRawByte(t)
	stored := func(times int64) *big.Rat {
		bytes := new(big.Rat).SetInt64(modelledWorkflowJobBytes72h * times)
		bytes.Mul(bytes, big.NewRat(int64(row.MaxAge), int64(72*time.Hour)))
		return bytes.Mul(bytes, ratio)
	}
	if today := stored(1); today.Cmp(new(big.Rat).SetInt64(row.MaxBytes)) >= 0 {
		t.Errorf("at today's modelled rate the %s age stores %s bytes, not under the %d-byte limit", row.MaxAge, today.FloatString(0), row.MaxBytes)
	}
	tenfold := new(big.Rat).Quo(stored(10), big.NewRat(7, 10))
	t.Logf("the model's estimate at ten times over %s with 30%% free: %s bytes per replica; the load proof replaces it with measured bytes", row.MaxAge, tenfold.FloatString(0))
	if row.Duplicates >= row.MaxAge {
		t.Errorf("the duplicate window %s is not shorter than the age %s: each id of the window costs each server heap", row.Duplicates, row.MaxAge)
	}
}
