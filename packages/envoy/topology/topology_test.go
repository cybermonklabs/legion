package topology_test

import (
	"bytes"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/topology"
)

func TestTheBrokerDeliversCIUpdatesOnlyToTheirOwnLane(t *testing.T) {
	t.Parallel()
	_, uri := testnats.StartConfig(t,
		fmt.Sprintf("jetstream { max_file_store: %d }", testnats.LargeFileStoreLimit), nil, true)
	owner, err := bus.ConnectOwningStream([]string{uri}, bus.WithEnvironment(func(string) (string, bool) { return "", false }))
	if err != nil {
		t.Fatalf("start the notification stream: %v", err)
	}
	t.Cleanup(owner.Close)
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	ctx := testnats.Context(t)
	js, err := conn.JetStream(nats.Context(ctx))
	if err != nil {
		t.Fatal(err)
	}
	dispatch := bus.DispatchCIDurableConfig()
	if _, err := js.AddConsumer(bus.Stream, &dispatch); err != nil {
		t.Fatalf("create %s: %v", dispatch.Durable, err)
	}
	for _, lane := range []struct{ stream, durable, filter, subject string }{
		{bus.Stream, dispatch.Durable, "", "notifications.github.example.legion.ci.receipt"},
		{"ENVOY_CI_EVENTS", "clickhouse-ci", "notifications.ci.>", "notifications.ci.example.legion.workflow_job"},
		{"ENVOY_CI_COPIES", "dispatch-ci", "envoy.ci.copies.>", "envoy.ci.copies.example.legion.workflow_job.completed"},
		{"ENVOY_CI_RECEIPTS", "dispatch-ci-receipts", "envoy.ci.receipts.>", "envoy.ci.receipts.example.legion.workflow_job.completed"},
	} {
		t.Run(lane.durable, func(t *testing.T) {
			if lane.stream != bus.Stream {
				row := rowNamed(t, lane.stream)
				if row.Stream == nil {
					t.Fatalf("%s is not a stream", lane.stream)
				}
				config := *row.Stream
				config.MaxBytes = 1 << 20
				config.Replicas = 1
				if _, err := js.AddStream(&config); err != nil {
					t.Fatalf("create %s alongside notifications: %v", lane.stream, err)
				}
				for _, consumer := range row.Consumers {
					config := consumer.Config
					config.Replicas = 1
					if _, err := js.AddConsumer(lane.stream, &config); err != nil {
						t.Fatalf("create %s: %v", config.Durable, err)
					}
				}
			}
			sub, err := js.PullSubscribe(lane.filter, lane.durable, nats.Bind(lane.stream, lane.durable))
			if err != nil {
				t.Fatal(err)
			}
			defer sub.Unsubscribe()
			payload := []byte(lane.durable)
			ack, err := js.Publish(lane.subject, payload, nats.ExpectStream(lane.stream))
			if err != nil || ack.Stream != lane.stream {
				t.Fatalf("publish %s: ack %v, error %v; want stream %s", lane.subject, ack, err, lane.stream)
			}
			got, err := sub.Fetch(1, nats.Context(ctx))
			if err != nil {
				t.Fatalf("receive on %s: %v", lane.durable, err)
			}
			if len(got) != 1 || got[0].Subject != lane.subject || !bytes.Equal(got[0].Data, payload) {
				t.Fatalf("%s received %v, want one message on %s containing %q", lane.durable, got, lane.subject, payload)
			}
		})
	}
}

func TestDedicatedCICopiesRefuseAnInteriorDelete(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	const stream = "ENVOY_CI_COPIES"
	cfg := rowNamed(t, stream).Config()
	cfg.Replicas, cfg.MaxBytes = 1, 1<<20
	if _, err := js.AddStream(&cfg); err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		ack, err := js.Publish("envoy.ci.copies.acme.widgets.workflow_job.completed", []byte{byte(i)})
		if err != nil || ack.Sequence != uint64(i+1) {
			t.Fatalf("publish %d: %v, %v", i, ack, err)
		}
	}
	if err := js.DeleteMsg(stream, 2); err == nil {
		t.Fatal("JetStream deleted an interior sequence from the copy stream")
	}
	if got, err := js.GetMsg(stream, 2); err != nil || got.Sequence != 2 || !bytes.Equal(got.Data, []byte{1}) {
		t.Fatalf("refused delete did not preserve sequence 2: %v, %v", got, err)
	}
}

// A copy leaves its stream before the receipt that records it, so a copy lost unread is still
// proved from its receipt, and the receipt stream keeps each receipt for the whole receipt TTL.
func TestTheReceiptTTLOutlivesCopiesAndFitsTheReceiptStream(t *testing.T) {
	t.Parallel()
	copies := rowNamed(t, topology.CICopiesStream).Config().MaxAge
	receipts := rowNamed(t, topology.CIReceiptsStream).Config().MaxAge
	if copies >= contracts.GitHubCIReceiptTTL {
		t.Errorf("%s MaxAge %s is not shorter than contracts.GitHubCIReceiptTTL %s",
			topology.CICopiesStream, copies, contracts.GitHubCIReceiptTTL)
	}
	if contracts.GitHubCIReceiptTTL > receipts {
		t.Errorf("contracts.GitHubCIReceiptTTL %s is longer than %s MaxAge %s",
			contracts.GitHubCIReceiptTTL, topology.CIReceiptsStream, receipts)
	}
}

func rowNamed(t *testing.T, name string) topology.Store {
	t.Helper()
	for _, store := range topology.Declared() {
		if store.Name() == name {
			return store
		}
	}
	t.Fatalf("the topology has no store %s", name)
	return topology.Store{}
}

const hostedCIDurable = "dispatch-hosted-ci"

func hostedCIConsumers(table []topology.Store) []topology.Consumer {
	var found []topology.Consumer
	for _, store := range table {
		for _, consumer := range store.Consumers {
			if consumer.Config.Durable == hostedCIDurable {
				found = append(found, consumer)
			}
		}
	}
	return found
}

func hostedCIConsumer(t *testing.T, repositories ...string) topology.Consumer {
	t.Helper()
	table := topology.DeclaredFor(repositories)
	found := hostedCIConsumers(table)
	if len(found) != 1 {
		t.Fatalf("DeclaredFor(%q) declares %d consumers named %s, want one", repositories, len(found), hostedCIDurable)
	}
	for _, store := range table {
		if store.Name() == topology.CICopiesStream {
			names := topology.ProvisionedDurables(store)
			if !slices.Equal(names, []string{"dispatch-ci", hostedCIDurable}) {
				t.Fatalf("DeclaredFor(%q) declares %q on %s, want dispatch-ci then %s", repositories, names, topology.CICopiesStream, hostedCIDurable)
			}
		}
	}
	return found[0]
}

// The table a deployment applies holds Dispatch's hosted CI durable on the CI copy stream, with
// the workflow run and job copies of the repositories it names alone, each once, sorted, with a
// wildcard for the delivery's action token alone, from the messages stored after it is made: the
// stream holds up to 12 hours of whole GitHub bodies, which a new durable must not read again. Its
// owner and source name decision v2.
func TestTheHostedCIDurableIsDeclaredForTheNamedRepositoriesAlone(t *testing.T) {
	t.Parallel()
	consumer := hostedCIConsumer(t, "example-org/example-repo", "example-org/other.repo", "example-org/example-repo")
	want := nats.ConsumerConfig{
		Durable:       hostedCIDurable,
		AckPolicy:     nats.AckExplicitPolicy,
		DeliverPolicy: nats.DeliverNewPolicy,
		ReplayPolicy:  nats.ReplayInstantPolicy,
		MaxDeliver:    -1,
		MaxAckPending: 1000,
		AckWait:       60 * time.Second,
		FilterSubjects: []string{
			"envoy.ci.copies.example-org.example-repo.workflow_job.*",
			"envoy.ci.copies.example-org.example-repo.workflow_run.*",
			"envoy.ci.copies.example-org.other_repo.workflow_job.*",
			"envoy.ci.copies.example-org.other_repo.workflow_run.*",
		},
	}
	if !reflect.DeepEqual(consumer.Config, want) {
		t.Errorf("%s is declared\n%+v\nwant\n%+v", hostedCIDurable, consumer.Config, want)
	}
	const source = "dispatch://INFRA-3663/artifact/store-route-decision-v2-20261230-md, Route and limits item 1; the exact filter of each deployment, POLL's decision B-exact"
	if consumer.Owner != "dispatch://INFRA-3663" || consumer.Source != source {
		t.Errorf("%s has owner %q and source %q, want dispatch://INFRA-3663 and %q", hostedCIDurable, consumer.Owner, consumer.Source, source)
	}
	if got := topology.HostedCIFilterSubjects([]string{"example-*/example->", "example-org/example-repo"}); !slices.Equal(got, []string{
		"envoy.ci.copies.example-_.example-_.workflow_job.*",
		"envoy.ci.copies.example-_.example-_.workflow_run.*",
		"envoy.ci.copies.example-org.example-repo.workflow_job.*",
		"envoy.ci.copies.example-org.example-repo.workflow_run.*",
	}) {
		t.Errorf("HostedCIFilterSubjects of a wildcard name = %q, want its segments sanitized", got)
	}
}

// Where a deployment names no repository, or none that is owner/name, the table holds no hosted
// CI durable, so no durable of the whole stream is ever made; the provisioner's names still hold
// it, so its grant and listing reach it.
func TestNoTableWithoutARepositoryHoldsTheHostedCIDurable(t *testing.T) {
	t.Parallel()
	for _, repositories := range [][]string{nil, {}, {"example-org"}, {"/example-repo"}, {"example-org/"}, {"example-org/example-repo/extra"}} {
		if found := hostedCIConsumers(topology.DeclaredFor(repositories)); len(found) != 0 {
			t.Errorf("DeclaredFor(%q) declares %d %s, want none", repositories, len(found), hostedCIDurable)
		}
		if _, ok := topology.HostedCIConsumer(repositories); ok {
			t.Errorf("HostedCIConsumer(%q) is true, want false", repositories)
		}
	}
	if found := hostedCIConsumers(topology.Declared()); len(found) != 0 {
		t.Errorf("Declared() declares %d %s, want none", len(found), hostedCIDurable)
	}
	if names := topology.ProvisionedDurables(rowNamed(t, topology.CICopiesStream)); !slices.Equal(names, []string{"dispatch-ci", hostedCIDurable}) {
		t.Errorf("ProvisionedDurables of %s = %q, want dispatch-ci and %s", topology.CICopiesStream, names, hostedCIDurable)
	}
	if names := topology.ProvisionedDurables(rowNamed(t, topology.CIEventsStream)); slices.Contains(names, hostedCIDurable) {
		t.Errorf("ProvisionedDurables of %s = %q, want no %s: the hosted durable reads no CI lane", topology.CIEventsStream, names, hostedCIDurable)
	}
	if names := topology.ProvisionedDurables(rowNamed(t, topology.MeasureStream)); slices.Contains(names, hostedCIDurable) {
		t.Errorf("ProvisionedDurables of %s = %q, want no %s", topology.MeasureStream, names, hostedCIDurable)
	}
}

// The durable delivers the named repositories' run and job copies stored after it is made, in
// stream order, and nothing stored before it, of another kind, of another repository or with more
// than one token after the event.
func TestTheHostedCIDurableDeliversOnlyTheNamedRunsAndJobsStoredAfterItIsMade(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	stream := rowNamed(t, topology.CICopiesStream).Config()
	stream.Replicas, stream.MaxBytes = 1, 1<<20
	if _, err := js.AddStream(&stream); err != nil {
		t.Fatal(err)
	}
	publish := func(subject string) {
		t.Helper()
		if _, err := js.Publish(subject, []byte(subject), nats.ExpectStream(topology.CICopiesStream)); err != nil {
			t.Fatalf("publish %s: %v", subject, err)
		}
	}
	publish("envoy.ci.copies.example-org.example-repo.workflow_job.completed")
	config := hostedCIConsumer(t, "example-org/example-repo", "example-org/second-repo").Config
	config.Replicas = 1
	if _, err := js.AddConsumer(topology.CICopiesStream, &config); err != nil {
		t.Fatalf("make %s: %v", hostedCIDurable, err)
	}
	after := []string{
		"envoy.ci.copies.example-org.example-repo.check_run.completed",
		"envoy.ci.copies.example-org.example-repo.workflow_run.completed",
		"envoy.ci.copies.example-org.other-repo.workflow_run.completed",
		"envoy.ci.copies.other-org.example-repo.workflow_job.queued",
		"envoy.ci.copies.example-org.example-repo.workflow_run.completed.extra",
		"envoy.ci.copies.example-org.second-repo.workflow_job.queued",
	}
	for _, subject := range after {
		publish(subject)
	}
	sub, err := js.PullSubscribe("", hostedCIDurable, nats.Bind(topology.CICopiesStream, hostedCIDurable))
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Unsubscribe()
	var got []string
	for range 2 {
		msgs, err := sub.Fetch(1, nats.Context(testnats.Context(t)))
		if err != nil || len(msgs) != 1 {
			t.Fatalf("fetch from %s: %d messages, %v; want one", hostedCIDurable, len(msgs), err)
		}
		got = append(got, msgs[0].Subject)
		if err := msgs[0].AckSync(); err != nil {
			t.Fatalf("acknowledge %s: %v", msgs[0].Subject, err)
		}
	}
	if want := []string{after[1], after[5]}; !slices.Equal(got, want) {
		t.Fatalf("%s delivered %q, want %q", hostedCIDurable, got, want)
	}
	info, err := sub.ConsumerInfo()
	if err != nil || info.NumPending != 0 || info.NumAckPending != 0 {
		t.Fatalf("after two deliveries %s holds %+v (%v), want nothing pending", hostedCIDurable, info, err)
	}
}

// The presence row holds its owner's settings: the stream a bucket named envoy_presence of
// history 1, an age of one hour, file storage and 3 replicas has, as the table builds a bucket
// row's stream, but with rollup headers refused, which a bucket row always allows, and no subject
// delete marker. It is a stream-form row, so no bucket row can stand in for it.
func TestThePresenceRowHoldsItsOwnersSpec(t *testing.T) {
	t.Parallel()
	row := rowNamed(t, "KV_envoy_presence")
	if row.Stream == nil || row.Bucket != nil {
		t.Fatalf("the presence row sets a stream (%t) and a bucket (%t), want the stream form alone", row.Stream != nil, row.Bucket != nil)
	}
	want := topology.Store{Bucket: &nats.KeyValueConfig{
		Bucket: "envoy_presence", History: 1, TTL: time.Hour, Storage: nats.FileStorage, Replicas: 3,
	}}.Config()
	want.AllowRollup = false
	if !reflect.DeepEqual(*row.Stream, want) {
		t.Errorf("the presence row declares\n%+v\nwant the bucket's stream with rollup headers refused\n%+v", *row.Stream, want)
	}
}

func TestTheOwningCodeBucketsKeepTheirStorageAndHistory(t *testing.T) {
	t.Parallel()
	for _, want := range []nats.KeyValueConfig{
		{Bucket: "envoy_merge_state", Storage: nats.FileStorage, History: 1, Replicas: 3},
		{Bucket: "envoy_webhook_redelivery", Storage: nats.FileStorage, History: 1, Replicas: 3, TTL: 72 * time.Hour},
	} {
		t.Run(want.Bucket, func(t *testing.T) {
			row := rowNamed(t, "KV_"+want.Bucket)
			if row.Bucket == nil || row.Stream != nil || row.Object != nil {
				t.Fatal("the owning code's store must be a bucket row")
			}
			got := row.Bucket
			if got.Storage != want.Storage || got.History != want.History || got.Replicas != want.Replicas || got.TTL != want.TTL {
				t.Errorf("bucket settings = %+v; want storage %v, history %d, replicas %d, age %s",
					*got, want.Storage, want.History, want.Replicas, want.TTL)
			}
			cfg := row.Config()
			if cfg.Storage != nats.FileStorage || cfg.MaxMsgsPerSubject != 1 {
				t.Errorf("stream storage = %v, history = %d; want file storage and one value per key",
					cfg.Storage, cfg.MaxMsgsPerSubject)
			}
		})
	}
}
