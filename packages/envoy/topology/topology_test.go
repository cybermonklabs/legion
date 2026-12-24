package topology_test

import (
	"encoding/json"
	"fmt"
	"math/big"
	"os"
	"reflect"
	"slices"
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	"strconv"
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
=======
	"strings"
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/topology"
)

// mib is one MiB in bytes.
const mib = 1 << 20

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

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// The table must name every intended store, no extras, with one kind and a source for each row.
func TestTheTableDeclaresExactlyTheSevenStoresAndFourDurables(t *testing.T) {
	t.Parallel()
	stores := topology.Declared()
	var names, consumers []string
	for i, store := range stores {
		kinds := 0
		for _, present := range []bool{store.Stream != nil, store.Bucket != nil, store.Object != nil} {
			if present {
				kinds++
			}
		}
		if kinds != 1 {
			t.Fatalf("row %d sets %d store kinds, want one", i, kinds)
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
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
=======
// kinds is how many of Stream, Bucket and ObjectStore store sets.
func kinds(store topology.Store) int {
	n := 0
	for _, set := range []bool{store.Stream != nil, store.Bucket != nil, store.ObjectStore != nil} {
		if set {
			n++
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
		}
	}
	return n
}

// unstated names each setting a row of stores leaves unstated: each row is exactly one of a
// stream, a bucket and an object store; names its owner, source, writer and write rule; states
// the settings of its kind (a stream's name, subjects, discard new and duplicate window; a
// bucket's or object store's name and history); a byte limit and 3 file copies; and renders the
// table's version and inputs digest, and on the notification stream its generation. Each declared
// consumer names its durable, owner, source, filter, explicit acknowledgement, wait and 3 copies.
func unstated(stores []topology.Store, digest string) []string {
	var found []string
	add := func(name, setting string) { found = append(found, name+": "+setting) }
	for _, store := range stores {
		if kinds(store) != 1 {
			found = append(found, "a row sets other than exactly one of a stream, a bucket and an object store")
			continue
		}
		name := store.Name()
		for setting, value := range map[string]string{"owner": store.Owner, "source": store.Source, "writer": store.Writer, "write rule": store.WriteRule} {
			if value == "" {
				add(name, setting)
			}
		}
		switch {
		case store.Stream != nil:
			if len(store.Stream.Subjects) == 0 {
				add(name, "subjects")
			}
			if store.Stream.Duplicates <= 0 {
				add(name, "duplicate window")
			}
		case store.Bucket != nil:
			if store.Bucket.History != 1 {
				add(name, "history 1")
			}
		}
		config := store.Config()
		if config.MaxBytes <= 0 {
			add(name, "byte limit")
		}
		if config.Storage != nats.FileStorage || config.Replicas != 3 {
			add(name, "3 file copies")
		}
		if config.Discard != nats.DiscardNew {
			add(name, "discard new")
		}
		if config.Metadata[topology.VersionMetadataKey] != topology.Version {
			add(name, "version stamp")
		}
		if config.Metadata[topology.InputsMetadataKey] != digest {
			add(name, "inputs stamp")
		}
		if name == topology.Stream && config.Metadata[topology.StreamGenerationMetadataKey] != topology.StreamGeneration {
			add(name, "generation stamp")
		}
		for _, consumer := range store.Consumers {
			c := consumer.Config
			if c.Durable == "" || consumer.Owner == "" || consumer.Source == "" || c.FilterSubject == "" ||
				c.AckPolicy != nats.AckExplicitPolicy || c.AckWait <= 0 || c.Replicas != 3 || c.MemoryStorage {
				add(name, "consumer "+c.Durable)
			}
		}
	}
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	if want := []string{"ENVOY_CI_REVISIONS", "KV_envoy_listener", "ENVOY_MEASURE", "KV_legion_tasks", "ENVOY_CI_EVENTS", "ENVOY_INTAKE_DELIVERIES", "OBJ_envoy_intake_bodies"}; !slices.Equal(names, want) {
		t.Fatalf("Declared() names %v, want exactly %v", names, want)
	}
	if want := []string{"ENVOY_CI_REVISIONS/dispatch-ci-revisions", "ENVOY_CI_EVENTS/clickhouse-ci", "ENVOY_INTAKE_DELIVERIES/envoy-intake-github", "ENVOY_INTAKE_DELIVERIES/envoy-intake-slack"}; !slices.Equal(consumers, want) {
		t.Fatalf("Declared() declares the consumers %v, want exactly %v", consumers, want)
	}
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	if want := []string{"ENVOY_CI_REVISIONS", "KV_envoy_listener", "ENVOY_MEASURE", "KV_legion_tasks"}; !slices.Equal(names, want) {
		t.Fatalf("Declared() names %v, want exactly %v", names, want)
	}
	if want := []string{"ENVOY_CI_REVISIONS/dispatch-ci-revisions"}; !slices.Equal(consumers, want) {
		t.Fatalf("Declared() declares the consumers %v, want exactly %v", consumers, want)
	}
=======
	return found
}
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	revisions, listener, measure, tasks, ciEvents := stores[0].Stream, stores[1].Bucket, stores[2].Stream, stores[3].Bucket, stores[4].Stream
	durable := stores[0].Consumers[0].Config
	if len(stores[4].Consumers) != 1 {
		t.Fatalf("ENVOY_CI_EVENTS declares %d consumers, want one, %s", len(stores[4].Consumers), topology.ClickHouseCIDurable)
	}
	clickhouse := stores[4].Consumers[0].Config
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
	} {
		if !reflect.DeepEqual(row.got, row.want) {
			t.Errorf("%s = %v, want %v", row.field, row.got, row.want)
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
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
=======
// Every row states every setting, each consumer too; the fault control blanks one row's write
// rule and one row's byte limit, and the check names both.
func TestEveryRowStatesEverySetting(t *testing.T) {
	t.Parallel()
	digest := topology.InputsDigest(topology.DefaultInputs())
	if found := unstated(topology.Declared(), digest); len(found) > 0 {
		t.Fatalf("the rows leave settings unstated: %v", found)
	}
	if got := topology.StreamGeneration; got != "100"+topology.Version {
		t.Errorf("the stream generation is %s, want 1000 plus version %s", got, topology.Version)
	}
	faulted := topology.Declared()
	faulted[1].WriteRule = ""
	bucket := *faulted[1].Bucket
	bucket.MaxBytes = 0
	faulted[1].Bucket = &bucket
	if got := unstated(faulted, digest); len(got) != 2 {
		t.Fatalf("fault control: with no write rule and no byte limit on %s the check names %v", faulted[1].Name(), got)
	}
}

// bucketRow is a bucket row's owner, TTL, byte limit and backup as the owners' specs state them.
type bucketRow struct {
	owner    string
	ttl      time.Duration
	maxBytes int64
	backedUp bool
}

// Every bucket row names its owner, writer, write rule, TTL, delete-marker TTL (none) and byte
// limit, each the value its owner's spec states, and each TTL the one the bucket's program opens
// it with.
func TestEveryBucketRowNamesItsOwnerWriterRuleTTLsAndLimit(t *testing.T) {
	t.Parallel()
	week, month := 7*24*time.Hour, 30*24*time.Hour
	want := map[string]bucketRow{
		"envoy_dpop_proofs":        {"INFRA-7052", ciphertoken.SpentProofRetention, 22 * mib, false},
		"legion_agents":            {"INFRA-7052", 0, 64 * mib, false},
		"legion_tasks":             {"INFRA-7052", 0, 64 * mib, false},
		"envoy_interests":          {"INFRA-7053", 0, 64 * mib, true},
		"envoy_sessions":           {"INFRA-7053", bus.SessionBucketMaxAge, 32 * mib, true},
		"envoy_known_sessions":     {"INFRA-7053", bus.KnownSessionBucketMaxAge, 417 * mib, true},
		"envoy_roles":              {"INFRA-7051", 0, 85 * mib, true},
		"envoy_ci_state":           {"INFRA-7056", bus.CIStateBucketMaxAge, 16_231 * mib, true},
		"envoy_ci_evidence":        {"INFRA-8376", 192 * time.Hour, 141_912 * mib, true},
		"envoy_webhook_redelivery": {"INFRA-7056", bus.WebhookRedeliveryRetention, 82 * mib, true},
		"envoy_intake_held":        {"INFRA-7056", 0, 2_500 * mib, false},
		"envoy_intake_state":       {"INFRA-7056", 0, 64 * mib, false},
		"envoy_listener":           {"INFRA-557", 20 * time.Minute, 64 * mib, false},
		"envoy_last_seen":          {"INFRA-557", 4*time.Hour + 15*time.Minute, 64 * mib, false},
		"envoy_session_consumers":  {"INFRA-4015", 0, 64 * mib, true},
		"envoy_private_projects":   {"INFRA-3862", 0, 361 * mib, false},
	}
	if week != bus.CIStateBucketMaxAge || month != bus.KnownSessionBucketMaxAge {
		t.Fatalf("internal/bus's bucket ages moved: %s and %s", bus.CIStateBucketMaxAge, bus.KnownSessionBucketMaxAge)
	}
	seen := map[string]bool{}
	for _, store := range topology.Declared() {
		if store.Bucket == nil {
			continue
		}
		name := store.Bucket.Bucket
		seen[name] = true
		row, ok := want[name]
		if !ok {
			t.Errorf("the bucket row %s is no bucket this test knows", name)
			continue
		}
		got := bucketRow{store.Owner, store.Bucket.TTL, store.Bucket.MaxBytes, store.BackedUp}
		if got != row {
			t.Errorf("the bucket row %s states %+v, want %+v", name, got, row)
		}
		if store.Writer == "" || store.WriteRule == "" {
			t.Errorf("the bucket row %s names writer %q and write rule %q, want both", name, store.Writer, store.WriteRule)
		}
		config := store.Config()
		if config.MaxAge != store.Bucket.TTL || config.SubjectDeleteMarkerTTL != 0 || config.MaxBytes != row.maxBytes {
			t.Errorf("the bucket row %s renders age %s, delete-marker TTL %s and byte limit %d", name, config.MaxAge, config.SubjectDeleteMarkerTTL, config.MaxBytes)
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
		}
	}
	for name := range want {
		if !seen[name] {
			t.Errorf("the table holds no bucket row %s", name)
		}
	}
	sessions := rowNamed(t, "KV_"+topology.SessionBucket)
	if sessions.Bucket.TTL != topology.DefaultInputs().SessionMaxAge {
		t.Errorf("the session bucket's age is %s, want the default input's", sessions.Bucket.TTL)
	}
	for _, store := range topology.DeclaredFor(topology.Inputs{SessionMaxAge: 3 * time.Hour}) {
		if store.Name() == "KV_"+topology.SessionBucket && store.Bucket.TTL != 3*time.Hour {
			t.Errorf("an input of 3h gives the session bucket an age of %s", store.Bucket.TTL)
		}
	}
}

// Every store keeps three copies on file storage, as its row states it and as it renders.
func TestEveryStoreKeepsThreeFileCopies(t *testing.T) {
	t.Parallel()
	for _, store := range topology.Declared() {
		if config := store.Config(); config.Storage != nats.FileStorage || config.Replicas != 3 {
			t.Errorf("%s keeps %d copies on %s storage, want 3 on file", store.Name(), config.Replicas, config.Storage)
		}
		for _, consumer := range store.Consumers {
			if consumer.Config.Replicas != 3 || consumer.Config.MemoryStorage {
				t.Errorf("consumer %s of %s keeps %d copies (memory %t), want 3 on file", consumer.Config.Durable, store.Name(), consumer.Config.Replicas, consumer.Config.MemoryStorage)
			}
		}
	}
}

// The copies every store takes are an input of the apply, which the inputs digest carries: the
// table declared at one copy renders every store and each declared consumer at one copy, with a
// digest of its own on every store and every other setting the table's own, while the table at its
// own three copies, named or unset, keeps the digest version 2's pinned rendering holds, so a hub
// applied before the count entered the digest reads current. The control is another count, two
// copies, whose digest is neither.
func TestTheCopiesAreAnInputTheDigestCarries(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("testdata/version-" + topology.Version + ".json")
	if err != nil {
		t.Fatalf("version %s has no pinned rendering: %v", topology.Version, err)
	}
	var pinned struct {
		Inputs string `json:"inputs"`
	}
	if err := json.Unmarshal(raw, &pinned); err != nil {
		t.Fatalf("decode the pinned rendering: %v", err)
	}
	for _, inputs := range []topology.Inputs{{}, {Replicas: topology.Replicas}, {SessionMaxAge: 2 * time.Hour}, topology.DefaultInputs()} {
		if got := topology.InputsDigest(inputs); got != pinned.Inputs {
			t.Errorf("the inputs %+v digest to %s, want the pinned digest of the table's own copies, %s", inputs, got, pinned.Inputs)
		}
	}
	single := topology.InputsDigest(topology.Inputs{Replicas: 1})
	if single == pinned.Inputs {
		t.Fatalf("the table at one copy digests to %s, the table's own copies' digest: a store made at one copy would read current on a clustered hub", single)
	}
	if two := topology.InputsDigest(topology.Inputs{Replicas: 2}); two == single || two == pinned.Inputs {
		t.Fatalf("control: the table at two copies digests to %s, one of the digests at one copy (%s) and at three (%s)", two, single, pinned.Inputs)
	}
	table := topology.Declared()
	rows := topology.DeclaredFor(topology.Inputs{Replicas: 1})
	if len(rows) != len(table) {
		t.Fatalf("the table at one copy holds %d rows, want the table's %d", len(rows), len(table))
	}
	for i, row := range rows {
		config := row.Config()
		want := table[i].Config()
		want.Replicas = 1
		want.Metadata[topology.InputsMetadataKey] = single
		if !reflect.DeepEqual(config, want) {
			t.Errorf("%s at one copy renders %+v, want the table's own row at one copy with the digest %s: %+v", row.Name(), config, single, want)
		}
		for _, consumer := range row.Consumers {
			if consumer.Config.Replicas != 1 {
				t.Errorf("consumer %s of %s at one copy keeps %d copies, want 1", consumer.Config.Durable, row.Name(), consumer.Config.Replicas)
			}
		}
	}
}

// Every stream, bucket and object store has a byte limit.
func TestEveryStoreHasAByteLimit(t *testing.T) {
	t.Parallel()
	for _, store := range topology.Declared() {
		if limit := store.Config().MaxBytes; limit <= 0 {
			t.Errorf("%s has no byte limit (%d)", store.Name(), limit)
		}
	}
}

// intakeQueues are the two queue streams INFRA-8421 gives a message-count limit.
var intakeQueues = []string{topology.IntakeDeliveriesStream, topology.IntakeCIPendingStream}

// Every store refuses a new message when full rather than drop a stored one, and only intake's
// two queue streams have a count limit, 1,600,000 messages each.
func TestEveryStoreDiscardsNewAndOnlyIntakesQueueStreamsHaveACountLimit(t *testing.T) {
	t.Parallel()
	for _, store := range topology.Declared() {
		config := store.Config()
		if config.Discard != nats.DiscardNew {
			t.Errorf("%s discards %s, want new", store.Name(), config.Discard)
		}
		want := int64(0)
		if slices.Contains(intakeQueues, store.Name()) {
			want = 1_600_000
		}
		if got := max(config.MaxMsgs, 0); got != want {
			t.Errorf("%s has a count limit of %d, want %d", store.Name(), got, want)
		}
	}
}

// interestStreams are the three streams the table declares with interest retention.
var interestStreams = []string{topology.CIRevisionsStream, topology.IntakeDeliveriesStream, topology.IntakeCIPendingStream}

// workQueueStreams are the streams the table declares with work-queue retention. None are declared.
var workQueueStreams = []string{}

// retentionFaults names each row whose retention differs from its declared list: interest for
// interestStreams, work-queue for workQueues, limits for every other row. A work-queue row declares
// exactly one durable; its owner chooses its age.
func retentionFaults(stores []topology.Store, workQueues []string) []string {
	var found []string
	for _, store := range stores {
		want := nats.LimitsPolicy
		if slices.Contains(interestStreams, store.Name()) {
			want = nats.InterestPolicy
		} else if slices.Contains(workQueues, store.Name()) {
			want = nats.WorkQueuePolicy
		}
		if got := store.Config().Retention; got != want {
			found = append(found, fmt.Sprintf("%s has %s retention, want %s", store.Name(), got, want))
		}
		if want == nats.WorkQueuePolicy {
			if len(store.Consumers) != 1 {
				found = append(found, fmt.Sprintf("%s declares %d consumers, want exactly one durable", store.Name(), len(store.Consumers)))
			} else if store.Consumers[0].Config.Durable == "" {
				found = append(found, store.Name()+" declares no durable name")
			}
		}
	}
	return found
}

// The table's retention follows its declared lists. Test profiles exercise a listed work-queue
// row, an unlisted one, a listed limits row and a work-queue row with zero or two consumers.
func TestOnlyTheDeclaredInterestStreamsHaveInterestRetention(t *testing.T) {
	t.Parallel()
	if found := retentionFaults(topology.Declared(), workQueueStreams); len(found) > 0 {
		t.Fatalf("the rows break the retention rule: %v", found)
	}
	row := topology.Store{
		Stream:    &nats.StreamConfig{Name: "WORK_QUEUE_PROFILE", Retention: nats.WorkQueuePolicy, MaxAge: time.Hour},
		Consumers: []topology.Consumer{{Config: nats.ConsumerConfig{Durable: "work-queue-profile"}}},
	}
	listed := append(slices.Clone(workQueueStreams), row.Name())
	for _, control := range []struct {
		name      string
		retention nats.RetentionPolicy
		list      []string
		consumers []topology.Consumer
		wantFault bool
	}{
		{"listed work queue", nats.WorkQueuePolicy, listed, row.Consumers, false},
		{"unlisted work queue", nats.WorkQueuePolicy, workQueueStreams, row.Consumers, true},
		{"listed limits", nats.LimitsPolicy, listed, row.Consumers, true},
		{"no consumer", nats.WorkQueuePolicy, listed, nil, true},
		{"two consumers", nats.WorkQueuePolicy, listed, []topology.Consumer{
			row.Consumers[0], {Config: nats.ConsumerConfig{Durable: "second"}},
		}, true},
		{"unnamed consumer", nats.WorkQueuePolicy, listed, []topology.Consumer{{}}, true},
	} {
		t.Run(control.name, func(t *testing.T) {
			profile := row
			stream := *row.Stream
			stream.Retention = control.retention
			profile.Stream, profile.Consumers = &stream, control.consumers
			found := retentionFaults([]topology.Store{profile}, control.list)
			if !control.wantFault && len(found) != 0 {
				t.Fatalf("the valid work-queue profile failed: %v", found)
			}
			if control.wantFault && (len(found) != 1 || !strings.Contains(found[0], row.Name())) {
				t.Fatalf("fault control: the rule names %v, want only %s", found, row.Name())
			}
		})
	}
}

// ageFaults names each row of stores whose age breaks R3's rule: an interest stream with an age
// limit (its budget is a capacity, and a message leaves only when its durable acknowledges it), an
// interest stream that declares no consumer (an interest stream with none keeps nothing), and an
// ENVOY_NOTIFICATIONS whose age is other than 72 hours (decision 13).
func ageFaults(stores []topology.Store) []string {
	var found []string
	for _, store := range stores {
		config := store.Config()
		switch {
		case slices.Contains(interestStreams, store.Name()):
			if config.MaxAge != 0 {
				found = append(found, fmt.Sprintf("%s has an age limit of %s, want none", store.Name(), config.MaxAge))
			}
			if len(store.Consumers) == 0 {
				found = append(found, store.Name()+" declares no consumer, so it would keep nothing")
			}
		case store.Name() == topology.Stream && config.MaxAge != 72*time.Hour:
			found = append(found, fmt.Sprintf("%s keeps messages for %s, want 72h", store.Name(), config.MaxAge))
		}
	}
	return found
}

// The interest streams have no age limit, so their budget is a capacity, and each declares a
// consumer, since an interest stream with none keeps nothing; ENVOY_NOTIFICATIONS keeps every
// message 72 hours. The controls give an interest stream an age and the notification stream
// another age, and the check names each.
func TestTheInterestStreamsHaveNoAgeLimit(t *testing.T) {
	t.Parallel()
	for _, name := range append(slices.Clone(interestStreams), topology.Stream) {
		rowNamed(t, name)
	}
	if found := ageFaults(topology.Declared()); len(found) > 0 {
		t.Fatalf("the rows break the age rule: %v", found)
	}
	for _, control := range []struct {
		name string
		age  time.Duration
	}{
		{topology.CIRevisionsStream, time.Hour},
		{topology.Stream, 24 * time.Hour},
	} {
		faulted := topology.Declared()
		for i, store := range faulted {
			if store.Name() != control.name {
				continue
			}
			stream := *store.Stream
			stream.MaxAge = control.age
			faulted[i].Stream = &stream
		}
		if found := ageFaults(faulted); len(found) != 1 || !strings.Contains(found[0], control.name) {
			t.Errorf("fault control: with an age of %s on %s the check names %v, want that row alone", control.age, control.name, found)
		}
	}
}

// notificationsAll is every notification subject.
const notificationsAll = bus.NotificationTopicPrefix + ">"

// notificationStreamFaults names each stream of stores other than ENVOY_NOTIFICATIONS that holds
// a subject under notifications., but ENVOY_CI_EVENTS holding exactly notifications.ci.> and
// ENVOY_MAILBOXES holding exactly notifications.envoy.mailbox.>.
func notificationStreamFaults(stores []topology.Store) []string {
	exceptions := map[string]string{"ENVOY_CI_EVENTS": "notifications.ci.>", "ENVOY_MAILBOXES": "notifications.envoy.mailbox.>"}
	var found []string
	for _, store := range stores {
		config := store.Config()
		if config.Name == topology.Stream {
			continue
		}
		under := slices.ContainsFunc(config.Subjects, func(subject string) bool { return topology.SubjectsOverlap(subject, notificationsAll) })
		if want, excepted := exceptions[config.Name]; excepted {
			if !slices.Equal(config.Subjects, []string{want}) {
				found = append(found, config.Name)
			}
			continue
		}
		if under {
			found = append(found, config.Name)
		}
	}
	return found
}

// The table holds one notification stream: only ENVOY_NOTIFICATIONS holds subjects under
// notifications., with the exceptions ENVOY_CI_EVENTS on exactly notifications.ci.>, a row of the
// table, and ENVOY_MAILBOXES on exactly notifications.envoy.mailbox.>. ENVOY_NOTIFICATIONS carries
// exactly the subjects internal/bus's stream carries. The controls add the mailbox exception, which
// passes, then give the table's ENVOY_CI_EVENTS a second subject and add a third stream under
// notifications., each of which fails.
func TestTheTopologyHoldsOneNotificationStream(t *testing.T) {
	t.Parallel()
	stores := topology.Declared()
	if found := notificationStreamFaults(stores); len(found) > 0 {
		t.Fatalf("the streams %v hold subjects under notifications.", found)
	}
	subjects := rowNamed(t, topology.Stream).Stream.Subjects
	if got, want := subjects, bus.StreamCarriedSubjects(); !slices.Equal(got, want) {
		t.Fatalf("ENVOY_NOTIFICATIONS carries %v, internal/bus %v", got, want)
	}
	const privateWake = "private.*.notifications.legion.*.wake"
	privateCount := 0
	for _, subject := range subjects {
		if strings.HasPrefix(subject, "private.") {
			privateCount++
			if subject != privateWake {
				t.Errorf("ENVOY_NOTIFICATIONS carries private pattern %q, want only %q", subject, privateWake)
			}
		}
	}
	if privateCount != 1 {
		t.Errorf("ENVOY_NOTIFICATIONS carries %d private patterns, want exactly one", privateCount)
	}
	// Native store records are retained without widening the stream to the mailbox namespace.
	captures := func(patterns []string, topic string) bool {
		return slices.ContainsFunc(patterns, func(pattern string) bool { return bus.SubjectContains(pattern, topic) })
	}
	for _, topic := range []string{
		"notifications.envoy.fanout.owner.0",
		"notifications.envoy.context.ses_a.ctx_a",
		"notifications.envoy.authority.repository.acme.widgets",
		"notifications.envoy.authority.pass",
		"notifications.envoy.deadletter.ses_a.ctx_a",
		"notifications.envoy.writer.role-service.0",
		"notifications.envoy.retire.ses_a",
		"notifications.envoy.agentinput.cut",
		"notifications.legion.infra.input.v1.ses_a.message",
		"private.INFRA.notifications.legion.infra.wake",
		"private.Acme-2.notifications.legion.acme2.wake",
	} {
		count := 0
		for _, subject := range subjects {
			if bus.SubjectContains(subject, topic) {
				count++
			}
		}
		if count != 1 {
			t.Errorf("ENVOY_NOTIFICATIONS captures %s with %d subjects, want exactly one", topic, count)
		}
	}
	for _, topic := range []string{
		"notifications.envoy.mailbox.ses_a.ctx_a",
		"notifications.envoy.agentinput.cut.extra",
		"notifications.envoy.agentinput.cutaway",
		"notifications.envoy.retire",
		"notifications.envoy.retire.ses_a.extra",
		"notifications.role.INFRA.reviewer",
		"private.INFRA.notifications.role.INFRA.reviewer",
		"private.INFRA.notifications.agent.ses_a",
		"private.INFRA.notifications.legion.infra.state",
		"private.INFRA.notifications.legion.infra.controller",
		"private.INFRA.notifications.legion.wake",
		"private.INFRA.notifications.legion.infra.wake.extra",
		"private.IN.FRA.notifications.legion.infra.wake",
		"private.INFRA.notifications.legion.in.fra.wake",
	} {
		if captures(subjects, topic) {
			t.Errorf("ENVOY_NOTIFICATIONS captures %s, want it excluded", topic)
		}
	}
	if !captures(append(slices.Clone(subjects), "notifications.envoy.>"), "notifications.envoy.mailbox.ses_a.ctx_a") {
		t.Fatal("fault control: a broad envoy wildcard does not capture a mailbox subject")
	}
	stream := func(name string, subjects ...string) topology.Store {
		return topology.Store{Stream: &nats.StreamConfig{Name: name, Subjects: subjects}}
	}
	excepted := append(slices.Clone(stores), stream("ENVOY_MAILBOXES", "notifications.envoy.mailbox.>"))
	if found := notificationStreamFaults(excepted); len(found) > 0 {
		t.Fatalf("control: the mailbox exception is named %v", found)
	}
	widened := topology.Declared()
	ci := rowIndex(t, widened, topology.CIEventsStream)
	config := *widened[ci].Stream
	config.Subjects = append(slices.Clone(config.Subjects), "notifications.ci2.>")
	widened[ci].Stream = &config
	if got := notificationStreamFaults(widened); !slices.Equal(got, []string{topology.CIEventsStream}) {
		t.Fatalf("control: a second subject on ENVOY_CI_EVENTS is named %v", got)
	}
	if got := notificationStreamFaults(append(slices.Clone(stores), stream("ENVOY_THIRD", "notifications.third.>"))); !slices.Equal(got, []string{"ENVOY_THIRD"}) {
		t.Fatalf("control: a third stream under notifications. is named %v", got)
	}
}

// overlaps are the pairs of stores whose rendered subjects overlap (topology.SubjectsOverlap).
func overlaps(stores []topology.Store) []string {
	var found []string
	for i, a := range stores {
		for _, b := range stores[i+1:] {
			for _, x := range a.Config().Subjects {
				for _, y := range b.Config().Subjects {
					if topology.SubjectsOverlap(x, y) {
						found = append(found, a.Name()+" "+x+" overlaps "+b.Name()+" "+y)
					}
				}
			}
		}
	}
	return found
}

// No two declared stores' subjects overlap, a bucket's and an object store's rendered subjects
// among them, and ENVOY_CI_EVENTS' notifications.ci.> is no other stream's. The controls add a
// stream on one revision subject, which overlaps the revisions stream's, and give
// ENVOY_NOTIFICATIONS notifications.ci.>, which overlaps the CI events stream's, each named; and
// SubjectsOverlap reads NATS's wildcards.
func TestTheDeclaredStreamsOverlapNoSubject(t *testing.T) {
	t.Parallel()
	stores := topology.Declared()
	if found := overlaps(stores); len(found) > 0 {
		t.Fatalf("declared subjects overlap: %v", found)
	}
	extra := topology.Store{Stream: &nats.StreamConfig{Name: "ENVOY_EXTRA", Subjects: []string{"envoy.ci.revisions.x"}}}
	if found := overlaps(append(stores, extra)); len(found) != 1 {
		t.Fatalf("control: a stream on envoy.ci.revisions.x is found overlapping %v", found)
	}
	ci := topology.CIEventsSubjectPrefix + ">"
	widened := topology.Declared()
	i := rowIndex(t, widened, topology.Stream)
	config := *widened[i].Stream
	config.Subjects = append(slices.Clone(config.Subjects), ci)
	widened[i].Stream = &config
	if found, want := overlaps(widened), []string{topology.Stream + " " + ci + " overlaps " + topology.CIEventsStream + " " + ci}; !slices.Equal(found, want) {
		t.Fatalf("control: ENVOY_NOTIFICATIONS on %s is found overlapping %v, want %v", ci, found, want)
	}
	for _, row := range []struct {
		a, b string
		want bool
	}{
		{"a.b", "a.b", true}, {"a.*", "a.b", true}, {"a.>", "a.b.c", true}, {"a.>", "a", false},
		{"a.*", "a.b.c", false}, {"*.b", "a.*", true}, {"a.b", "a.c", false}, {">", "x", true},
		{"$KV.b.>", "$KV.c.>", false}, {"a.*.c", "a.>", true}, {"a.b", "a.b.c", false},
	} {
		if got := topology.SubjectsOverlap(row.a, row.b); got != row.want || topology.SubjectsOverlap(row.b, row.a) != row.want {
			t.Errorf("SubjectsOverlap(%q, %q) = %t, want %t both ways", row.a, row.b, got, row.want)
		}
	}
}

// The notification stream keeps its duplicate window equal to its age, 72 hours: a publish sent
// again within the stream's age is the same message, however late it is sent again.
func TestTheNotificationStreamKeepsItsDuplicateWindowEqualToItsAge(t *testing.T) {
	t.Parallel()
	row := rowNamed(t, topology.Stream)
	config := row.Config()
	if config.Duplicates != config.MaxAge || config.MaxAge != 72*time.Hour {
		t.Fatalf("ENVOY_NOTIFICATIONS keeps a duplicate window of %s and an age of %s, want both 72h", config.Duplicates, config.MaxAge)
	}
}

// ciEventsFaults names each setting of row, the CI events stream's, that is not R11's: exactly
// the one subject notifications.ci.>, limits retention, an age of 72 hours equal to its duplicate
// window, discard new, a byte limit of its own, three copies on file storage, the backup's mark,
// and a stated population (topology.Population), whose ten-times messages are the ids its
// duplicate window holds.
func ciEventsFaults(row topology.Store) []string {
	if row.Stream == nil {
		return []string{"the row is no stream"}
	}
	config := row.Config()
	var found []string
	fault := func(format string, args ...any) { found = append(found, fmt.Sprintf(format, args...)) }
	if want := []string{topology.CIEventsSubjectPrefix + ">"}; !slices.Equal(config.Subjects, want) {
		fault("subjects %v, want %v", config.Subjects, want)
	}
	if config.Retention != nats.LimitsPolicy {
		fault("%s retention, want limits", config.Retention)
	}
	if config.MaxAge != 72*time.Hour {
		fault("an age of %s, want 72h", config.MaxAge)
	}
	if config.Duplicates != config.MaxAge {
		fault("a duplicate window of %s, want its age, %s", config.Duplicates, config.MaxAge)
	}
	if config.Discard != nats.DiscardNew {
		fault("discard %s, want new", config.Discard)
	}
	if config.MaxBytes <= 0 {
		fault("no byte limit of its own (%d)", config.MaxBytes)
	}
	if config.Replicas != 3 || config.Storage != nats.FileStorage {
		fault("%d copies on %s storage, want 3 on file", config.Replicas, config.Storage)
	}
	if !row.BackedUp {
		fault("not marked for backup")
	}
	if row.Sizing == nil || row.Sizing.Population == nil {
		fault("states no population")
	}
	return found
}

// The CI events stream's row holds R11's settings (ciEventsFaults): exactly the one subject
// notifications.ci.>, limits retention, a 72-hour age equal to its duplicate window, discard new,
// a byte limit of its own, three copies on file storage and the backup's mark, so the backup takes
// it. The control is a copy of the row whose duplicate window is 2 minutes, nats-server's default,
// which the check names alone.
func TestTheCIEventsRowHoldsItsSettings(t *testing.T) {
	t.Parallel()
	row := rowNamed(t, topology.CIEventsStream)
	if found := ciEventsFaults(row); len(found) > 0 {
		t.Fatalf("ENVOY_CI_EVENTS' row breaks R11: %v", found)
	}
	short := *row.Stream
	short.Duplicates = 2 * time.Minute
	row.Stream = &short
	if got := ciEventsFaults(row); len(got) != 1 || !strings.Contains(got[0], "a duplicate window of 2m0s") {
		t.Fatalf("control: a duplicate window of 2 minutes is named %v, want that fault alone", got)
	}
}

// pinnedStore is one store of a pinned rendering: its stream's configuration as the table renders
// it, whether it takes atomic batch publishes, which that configuration cannot hold, its
// consumers' and whether the backup takes it.
type pinnedStore struct {
	Name        string                `json:"name"`
	BackedUp    bool                  `json:"backed_up,omitempty"`
	Config      nats.StreamConfig     `json:"config"`
	AllowAtomic bool                  `json:"allow_atomic,omitempty"`
	Consumers   []nats.ConsumerConfig `json:"consumers,omitempty"`
}

// pinnedRendering is the rendering of the table at one version and inputs digest.
type pinnedRendering struct {
	Version string        `json:"version"`
	Inputs  string        `json:"inputs"`
	Stores  []pinnedStore `json:"stores"`
}

// render is stores' rendering, as JSON reads it back.
func render(t *testing.T, stores []topology.Store, inputs topology.Inputs) pinnedRendering {
	t.Helper()
	rendering := pinnedRendering{Version: topology.Version, Inputs: topology.InputsDigest(inputs)}
	for _, store := range stores {
		pinned := pinnedStore{Name: store.Name(), BackedUp: store.BackedUp, Config: store.Config(), AllowAtomic: store.AllowAtomic}
		for _, consumer := range store.Consumers {
			pinned.Consumers = append(pinned.Consumers, consumer.Config)
		}
		rendering.Stores = append(rendering.Stores, pinned)
	}
	raw, err := json.Marshal(rendering)
	if err != nil {
		t.Fatalf("render the table: %v", err)
	}
	var read pinnedRendering
	if err := json.Unmarshal(raw, &read); err != nil {
		t.Fatalf("read the rendering back: %v", err)
	}
	return read
}

// The table renders exactly its version's pinned rendering, testdata/version-<Version>.json, so a
// change of a row without a new version fails. The controls: a byte limit changed on one row, one
// row taking atomic batch publishes, and another session age at the same version, each render other
// than the pin.
func TestTheTopologyEqualsItsVersionsPinnedRendering(t *testing.T) {
	t.Parallel()
	file, err := os.Open("testdata/version-" + topology.Version + ".json")
	if err != nil {
		t.Fatalf("version %s has no pinned rendering: %v", topology.Version, err)
	}
	defer file.Close()
	decoder := json.NewDecoder(file)
	decoder.DisallowUnknownFields()
	var pinned pinnedRendering
	if err := decoder.Decode(&pinned); err != nil {
		t.Fatalf("decode the pinned rendering: %v", err)
	}
	got := render(t, topology.Declared(), topology.DefaultInputs())
	if !reflect.DeepEqual(got, pinned) {
		gotJSON, _ := json.MarshalIndent(got, "", "  ")
		t.Fatalf("the table renders other than version %s's pin; a change of a row takes a new version and pin. It renders:\n%s", topology.Version, gotJSON)
	}
	changed := topology.Declared()
	stream := *changed[0].Stream
	stream.MaxBytes++
	changed[0].Stream = &stream
	if reflect.DeepEqual(render(t, changed, topology.DefaultInputs()), pinned) {
		t.Fatal("control: a changed byte limit renders as the pin")
	}
	atomic := topology.Declared()
	atomic[0].AllowAtomic = true
	if reflect.DeepEqual(render(t, atomic, topology.DefaultInputs()), pinned) {
		t.Fatal("control: a row taking atomic batch publishes renders as the pin")
	}
	longer := topology.Inputs{SessionMaxAge: 3 * time.Hour}
	if reflect.DeepEqual(render(t, topology.DeclaredFor(longer), longer), pinned) {
		t.Fatal("control: another session age renders as the pin")
	}
	for _, store := range topology.DeclaredFor(longer) {
		if store.Config().Metadata[topology.InputsMetadataKey] == pinned.Inputs {
			t.Errorf("%s keeps the default inputs' digest at another session age", store.Name())
		}
	}
	if topology.InputsDigest(topology.Inputs{}) != topology.InputsDigest(topology.DefaultInputs()) {
		t.Error("unset inputs digest other than the defaults")
	}
	if !strings.HasPrefix(pinned.Inputs, "sha256:") {
		t.Errorf("the inputs digest %q is no sha256 digest", pinned.Inputs)
	}
}

// measuredFixture is testdata/measured-2026-12-10.json: Managed Prometheus's answers, each with
// its query and evaluation time.
type measuredFixture struct {
	Readings []struct {
		Name            string       `json:"name"`
		Query           string       `json:"query"`
		EvaluatedAtUnix int64        `json:"evaluatedAtUnix"`
		EvaluatedAt     string       `json:"evaluatedAt"`
		Response        promResponse `json:"response"`
	} `json:"readings"`
}

// promResponse is a Prometheus instant query's answer.
type promResponse struct {
	Status string `json:"status"`
	Data   struct {
		Result []struct {
			Metric struct {
				StreamName string `json:"stream_name"`
			} `json:"metric"`
			Value [2]any `json:"value"`
		} `json:"result"`
	} `json:"data"`
}

// values are the answer's values by stream name, failing t on an answer evaluated at another time
// than at.
func (r promResponse) values(t *testing.T, at int64) map[string]string {
	t.Helper()
	if r.Status != "success" {
		t.Fatalf("the answer's status is %q", r.Status)
	}
	values := map[string]string{}
	for _, result := range r.Data.Result {
		when, ok := result.Value[0].(float64)
		value, isText := result.Value[1].(string)
		if !ok || !isText || int64(when) != at {
			t.Fatalf("the answer for %s is %v, want a value evaluated at %d", result.Metric.StreamName, result.Value, at)
		}
		values[result.Metric.StreamName] = value
	}
	return values
}

// measured are the fixture's readings by name, each the values by stream name, with the time of
// the byte reading.
func measured(t *testing.T) (map[string]map[string]string, time.Time) {
	t.Helper()
	raw, err := os.ReadFile("testdata/measured-2026-12-10.json")
	if err != nil {
		t.Fatalf("read the fixture: %v", err)
	}
	var fixture measuredFixture
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("decode the fixture: %v", err)
	}
	readings := map[string]map[string]string{}
	var bytesAt time.Time
	for _, reading := range fixture.Readings {
		evaluated, err := time.Parse(time.RFC3339, reading.EvaluatedAt)
		if err != nil || evaluated.Unix() != reading.EvaluatedAtUnix || reading.Query == "" {
			t.Fatalf("the fixture's %s reading names time %s and Unix %d (%v) and query %q", reading.Name, reading.EvaluatedAt, reading.EvaluatedAtUnix, err, reading.Query)
		}
		readings[reading.Name] = reading.Response.values(t, reading.EvaluatedAtUnix)
		if reading.Name == "bytes" {
			bytesAt = evaluated
		}
	}
	for _, name := range []string{"bytes", "windowStartBytes", "subjects"} {
		if len(readings[name]) == 0 {
			t.Fatalf("the fixture holds no reading %q", name)
		}
	}
	return readings, bytesAt
}

// measuredFaults names each row of stores whose measured size is not the fixture's: every store
// production held for the whole 7 days (windowStartBytes) has a row stating its bytes, its subject
// count and the byte reading's time, and no other row states one.
func measuredFaults(stores []topology.Store, readings map[string]map[string]string, at time.Time) []string {
	var found []string
	for _, store := range stores {
		name := store.Name()
		_, held := readings["windowStartBytes"][name]
		switch {
		case !held && store.Measured != nil:
			found = append(found, name+" states a size production did not hold for 7 days")
		case held && store.Measured == nil:
			found = append(found, name+" states no measured size")
		case held:
			m := store.Measured
			if readings["bytes"][name] != uintText(m.Bytes) || readings["subjects"][name] != uintText(m.Subjects) || !m.EvaluatedAt.Equal(at) {
				found = append(found, name+" states "+uintText(m.Bytes)+" B and "+uintText(m.Subjects)+" subjects, the fixture "+readings["bytes"][name]+" and "+readings["subjects"][name])
			}
		}
	}
	return found
}

// uintText is n in decimal.
func uintText(n uint64) string { return new(big.Int).SetUint64(n).String() }

// Each row of a store production has held for 7 days holds the fixture's 7-day byte maximum and
// subject count, and is backed by a row; the control changes one row's subject count, and the
// check names that row.
func TestEveryMeasuredRowHoldsItsSubjectCount(t *testing.T) {
	t.Parallel()
	readings, at := measured(t)
	stores := topology.Declared()
	if found := measuredFaults(stores, readings, at); len(found) > 0 {
		t.Fatalf("measured rows disagree with the fixture: %v", found)
	}
	for name := range readings["windowStartBytes"] {
		if !slices.ContainsFunc(stores, func(store topology.Store) bool { return store.Name() == name }) {
			t.Errorf("production held %s for 7 days, and the table has no row of it", name)
		}
	}
	faulted := topology.Declared()
	for i := range faulted {
		if faulted[i].Measured != nil {
			changed := *faulted[i].Measured
			changed.Subjects++
			faulted[i].Measured = &changed
			if got := measuredFaults(faulted, readings, at); len(got) != 1 {
				t.Fatalf("control: a changed subject count on %s is named %v", faulted[i].Name(), got)
			}
			break
		}
	}
}

// Every stream and bucket production holds has a row, but ENVOY_HOLD_BARRIER, which the held
// operator makes and removes inside a writer hold and which is no store of the table.
func TestEveryProductionStoreHasARow(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("testdata/production-stores.json")
	if err != nil {
		t.Fatalf("read the fixture: %v", err)
	}
	var fixture struct {
		Query           string       `json:"query"`
		EvaluatedAtUnix int64        `json:"evaluatedAtUnix"`
		Response        promResponse `json:"response"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("decode the fixture: %v", err)
	}
	production := fixture.Response.values(t, fixture.EvaluatedAtUnix)
	if len(production) == 0 || fixture.Query == "" {
		t.Fatal("the fixture names no production store")
	}
	declared := map[string]bool{}
	for _, store := range topology.Declared() {
		declared[store.Name()] = true
	}
	for name := range production {
		if name != "ENVOY_HOLD_BARRIER" && !declared[name] {
			t.Errorf("production holds %s, and the table has no row of it", name)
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

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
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
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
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
=======
// limitOf is R2's byte limit for rate and size: ⌈3,600 × 10 × rate × size ÷ 0.7⌉ bytes, rounded up
// to a whole MiB, computed exactly.
func limitOf(rate, size *big.Rat) int64 {
	bytes := new(big.Rat).Mul(rate, size)
	return limitOver(bytes.Mul(bytes, big.NewRat(3600*10, 1)))
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
}

// The revisions stream's byte limit is R2's, computed from the fixture's size and rate with every
// digit; one sized at half the fixture's rate is another value, so the comparison tells them apart.
// Once production has held the stream for 7 days, its row keeps its rate input, and its limit is
// the larger of ⌈10 × its 7-day maximum ÷ 0.7⌉ and ⌈its rate input ÷ 0.7⌉ (limitFaults): at a
// stand-in maximum of 1 GB the rate input is the larger, so the declared limit holds, and the
// control, which drops the rate term and takes ten times the maximum alone, fails; at a stand-in
// maximum of 5 GB ten times it is the larger, and the declared limit fails.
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
	held := map[string]bool{topology.CIRevisionsStream: true}
	for _, row := range []struct {
		name    string
		maximum int64
		sized   bool
		holds   bool
	}{
		{"a 1 GB maximum with its rate input", 1_000_000_000, true, true},
		{"a 1 GB maximum without its rate term (control)", 1_000_000_000, false, false},
		{"a 5 GB maximum with its rate input", 5_000_000_000, true, false},
	} {
		store := revisionsRow(t)
		if !row.sized {
			store.Sizing = nil
		}
		got := limitFaults([]topology.Store{store}, map[string]*big.Rat{topology.CIRevisionsStream: big.NewRat(row.maximum, 1)}, held)
		if holds := len(got) == 0; holds != row.holds {
			t.Errorf("in the measured class at %s, the declared limit holds: %t (%q), want %t", row.name, holds, got, row.holds)
		}
	}
}

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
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
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// The revisions row states the size, the rate, ten times and the 1-hour budget its limit takes:
// the size and the rate are the fixture's, each with its query and evaluation time, and the
// multiplier, budget and fill are R2's, with their source.
=======
// The revisions row states the size, the rate and the 1-hour budget its limit takes: the size and
// the rate are the fixture's, each with its query, its evaluation time and a source; the rate is
// today's, which the limit takes ten times; and the budget is R2's 3,600 seconds, with its source.
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
func TestTheRevisionsRowNamesEachInputWithItsSource(t *testing.T) {
	t.Parallel()
	readings := measuredReadings(t)
	sizing := revisionsRow(t).Sizing
	if sizing == nil || len(sizing.Terms) != 1 || sizing.Terms[0].Rate == nil || sizing.Terms[0].Hold == nil {
		t.Fatal("ENVOY_CI_REVISIONS states no input of one term with a rate and a hold time")
	}
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	statesTheFixture(t, readings, limit, "revision")
	for _, name := range []string{"revision.meanRate", "revision.meanSize"} {
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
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
=======
	term := sizing.Terms[0]
	for name, stated := range map[string]topology.Number{"size": term.Size, "rate": term.Rate.Number} {
		fixture := readings[name]
		if !fixture.TakenByLimit {
			t.Errorf("the fixture's %s reading is not marked as one the limit takes", name)
		}
		evaluated, err := time.Parse(time.RFC3339, fixture.EvaluatedAt)
		if err != nil || evaluated.Unix() != fixture.EvaluatedAtUnix {
			t.Fatalf("the fixture's %s reading was evaluated at %s and Unix %d, which disagree (%v)", name, fixture.EvaluatedAt, fixture.EvaluatedAtUnix, err)
		}
		if stated.Value != fixture.Value || stated.Query != fixture.Query || !stated.EvaluatedAt.Equal(evaluated) || stated.Source == "" {
			t.Errorf("the row states its %s as %q by %q at %s from %q, want the fixture's %q by %q at %s, with a source", name, stated.Value, stated.Query, stated.EvaluatedAt.Format(time.RFC3339), stated.Source, fixture.Value, fixture.Query, fixture.EvaluatedAt)
		}
	}
	for _, name := range []string{"meanRate", "meanSize"} {
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
		if readings[name].TakenByLimit {
			t.Errorf("the fixture marks its %s reading as one the limit takes; the limit takes the size and the rate alone", name)
		}
	}
	if term.Rate.Basis != topology.Today || term.Hold.Value != "3600" || term.Hold.Source == "" {
		t.Errorf("the row states a rate of basis %q held %q seconds from %q, want today's rate, which the limit takes ten times, held R2's 1-hour budget, 3600 seconds, with its source", term.Rate.Basis, term.Hold.Value, term.Hold.Source)
	}
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
}

// ciEventsMaxBytes is ENVOY_CI_EVENTS's byte limit at the fixture's readings: ⌈259,200 × 1 ×
// (r₁ × s₁ + r₂ × s₂) ÷ 0.7⌉ of workflow_job and workflow_run, rounded up to 128,590 MiB.
const ciEventsMaxBytes = 134_836_387_840

// ciEventsReadings are the readings of topology/testdata/ci-events-readings.json by name.
func ciEventsReadings(t *testing.T) map[string]measuredReading {
	t.Helper()
	return readingsOf(t, "testdata/ci-events-readings.json",
		"workflow_job.size", "workflow_job.rate", "workflow_run.size", "workflow_run.rate", "workflow_run.exampleSize",
		"workflow_run.pushRunSize", "workflow_run.attempts", "workflow_run.logDeliveries", "workflow_run.logAttempts")
}

// The CI events stream's byte limit holds 72 hours, its age, of each kind's deliveries at that
// kind's busiest hour's rate and size, summed, at 70%, computed from the fixture's readings with
// every digit. Two other sizings give other values, so the comparison tells them apart: the jobs
// alone, 101,265 MiB, and the runs at half their rate, 114,927 MiB.
func TestTheCIEventsLimitHoldsItsAgeOfEachKindAtTheBusiestHour(t *testing.T) {
	t.Parallel()
	readings := ciEventsReadings(t)
	jobs, runs := loadOf(t, readings, "workflow_job"), loadOf(t, readings, "workflow_run")
	row := rowNamed(t, "ENVOY_CI_EVENTS")
	declared, age := row.Stream.MaxBytes, int64(row.Stream.MaxAge/time.Second)
	if want := limitOf(age, 1, jobs, runs); declared != want || declared != ciEventsMaxBytes {
		t.Fatalf("ENVOY_CI_EVENTS declares a byte limit of %d bytes, want ⌈%d × (%s × %s + %s × %s) ÷ 0.7⌉ rounded up to a MiB, %d bytes (%d MiB)", declared, age,
			readings["workflow_job.rate"].Value, readings["workflow_job.size"].Value, readings["workflow_run.rate"].Value, readings["workflow_run.size"].Value, want, want>>20)
	}
	halfRuns := load{rate: new(big.Rat).Quo(runs.rate, big.NewRat(2, 1)), size: runs.size}
	for _, control := range []struct {
		name        string
		limit, want int64
	}{
		{"the jobs alone", limitOf(259_200, 1, jobs), 106_184_048_640},
		{"the runs at half their rate", limitOf(259_200, 1, jobs, halfRuns), 114_927 << 20},
	} {
		if control.limit != control.want {
			t.Errorf("a limit sized for %s is %d bytes, want %d", control.name, control.limit, control.want)
		}
		if control.limit == declared {
			t.Fatalf("a limit sized for %s is %d bytes, the declared one too: the comparison cannot tell them apart", control.name, control.limit)
		}
	}
}

// The CI events row states its two loads, workflow_job then workflow_run, one times and the
// 72-hour budget: each load's size and rate are the fixture's, each with its source, query and
// evaluation time, and the budget is the stream's age. The run rate is the fixture's busiest-hour
// attempts times the deliveries per attempt the listener logged, and the readings that compute it
// or stand beside the size are marked as readings the limit does not take.
func TestTheCIEventsRowNamesEachInputWithItsSource(t *testing.T) {
	t.Parallel()
	readings := ciEventsReadings(t)
	row := rowNamed(t, "ENVOY_CI_EVENTS")
	if row.Limit == nil {
		t.Fatal("ENVOY_CI_EVENTS states no input of its byte limit")
	}
	statesTheFixture(t, readings, row.Limit, "workflow_job", "workflow_run")
	for _, name := range []string{"workflow_run.exampleSize", "workflow_run.pushRunSize", "workflow_run.attempts", "workflow_run.logDeliveries", "workflow_run.logAttempts"} {
		reading := readings[name]
		if reading.TakenByLimit {
			t.Errorf("the fixture marks its %s reading as one the limit takes; the limit takes each load's size and rate alone", name)
		}
		evaluatedAt(t, reading)
		if !slices.Contains([]string{topology.FromPrometheus, topology.FromBigQuery, topology.FromLogs, topology.FromModel}, reading.Source) || reading.Query == "" {
			t.Errorf("the fixture's %s reading names the source %q and the query %q, want one of the sources a reading is read from and its query", name, reading.Source, reading.Query)
		}
	}
	value := func(name string) float64 {
		v, err := strconv.ParseFloat(readings[name].Value, 64)
		if err != nil {
			t.Fatalf("the fixture's %s reading %q is no number: %v", name, readings[name].Value, err)
		}
		return v
	}
	rate := strconv.FormatFloat(value("workflow_run.attempts")*value("workflow_run.logDeliveries")/value("workflow_run.logAttempts")/3600, 'f', -1, 64)
	if got := readings["workflow_run.rate"].Value; got != rate {
		t.Errorf("the fixture's workflow_run.rate is %s, want attempts × logDeliveries ÷ logAttempts ÷ 3,600 = %s", got, rate)
	}
	if row.Limit.Multiplier != 1 || row.Limit.Budget != row.Stream.MaxAge || row.Limit.Fill != 0.7 {
		t.Errorf("the row states %d times the rate for %s filling %v of the limit, want 1 time for the stream's age, %s, filling 0.7", row.Limit.Multiplier, row.Limit.Budget, row.Limit.Fill, row.Stream.MaxAge)
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	if limit.Source == "" {
		t.Error("the row names no source of its multiplier, budget and fill")
=======
	if sizing.Source == "" {
		t.Error("the row names no source of its input's rule")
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

// copiedBucketFaults names a copied bucket whose row asks for settings CreateKeyValue cannot
// express. The copied-bucket operator creates those buckets through that API.
func copiedBucketFaults(stores []topology.Store) []string {
	var found []string
	for _, store := range stores {
		if store.Bucket == nil || !slices.Contains(bus.CopiedBuckets(), store.Bucket.Bucket) {
			continue
		}
		if store.AllowAtomic {
			found = append(found, store.Name()+" declares allow_atomic")
		}
		if store.NoRollup {
			found = append(found, store.Name()+" refuses allow_rollup_hdrs")
		}
	}
	return found
}

// No copied bucket declares atomic publishes or refuses roll-ups: its create cannot send either.
// Each setting on a copied test row fails alone; both on a non-copied test row are allowed.
func TestCopiedBucketsDeclareOnlySettingsTheirCreateCanSend(t *testing.T) {
	t.Parallel()
	if found := copiedBucketFaults(topology.Declared()); len(found) > 0 {
		t.Fatalf("copied buckets declare settings their create cannot send: %v", found)
	}
	copied := bus.CopiedBuckets()
	if len(copied) == 0 {
		t.Fatal("no copied bucket, so the controls would check nothing")
	}
	for _, control := range []struct {
		field string
		set   func(*topology.Store)
	}{
		{"allow_atomic", func(row *topology.Store) { row.AllowAtomic = true }},
		{"allow_rollup_hdrs", func(row *topology.Store) { row.NoRollup = true }},
	} {
		rows := topology.Declared()
		for i := range rows {
			if rows[i].Bucket != nil && rows[i].Bucket.Bucket == copied[0] {
				control.set(&rows[i])
			}
		}
		if found := copiedBucketFaults(rows); len(found) != 1 ||
			!strings.Contains(found[0], "KV_"+copied[0]) || !strings.Contains(found[0], control.field) {
			t.Errorf("fault control: %s names %v, want the copied bucket alone", control.field, found)
		}
	}
	profile := topology.Store{Bucket: &nats.KeyValueConfig{Bucket: "not_copied_profile"}, AllowAtomic: true, NoRollup: true}
	if found := copiedBucketFaults([]topology.Store{profile}); len(found) > 0 {
		t.Fatalf("a non-copied test profile failed: %v", found)
	}
}

// A bucket test profile allows roll-ups by default and refuses them when its row says NoRollup.
// Its rendered create carries that choice, with every other stream setting unchanged.
func TestABucketRowCanRefuseRollups(t *testing.T) {
	t.Parallel()
	row := topology.Store{Bucket: &nats.KeyValueConfig{Bucket: "no_rollup_profile", MaxBytes: mib}}
	plain := row.Config()
	if !plain.AllowRollup {
		t.Fatal("the default bucket refuses roll-ups")
	}
	row.NoRollup = true
	rendered := row.Config()
	if rendered.AllowRollup || row.CreateConfig().AllowRollup {
		t.Fatal("a no-rollup bucket renders with allow_rollup_hdrs")
	}
	plain.AllowRollup = false
	if !reflect.DeepEqual(plain, rendered) {
		t.Fatalf("NoRollup changes another bucket setting: got %+v, want %+v", rendered, plain)
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	}
}
