package delivery

import (
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The real durable takes both the bare subject and a subject with trailing tokens for every
// ordinary GitHub kind, and of the named-only kinds only Event Streams' merge_conflict, which the
// merge window reads (consumer generation 4). Raw CI copies and Event Streams messages are stored
// first, so a filter that takes any other of them hands it over before the ordinary webhook or
// settlement events.
func TestTheDeliveryDurableHearsEveryGitHubKindButTheNamedOnlyKinds(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	natsClient := intakeTestClient(t)
	stop := runIntake(t, newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), newFakeGitHub(t).newTestClient(), events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor()))
	awaitBoundDurable(t, natsClient)
	deployed := deliveryConsumerInfo(t, natsClient).Config
	// The intake handles nothing of what this stores: what the durable's filters take is the claim.
	stop()

	js, err := jetstream.New(natsClient.Conn, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("open the jetstream API: %v", err)
	}
	for _, kind := range []string{"workflow_job.completed", "workflow_run.requested", "check_run.created", "check_suite.completed", "status.success", "merge_group.checks_requested", "pull_request.enqueued"} {
		event, token, _ := strings.Cut(kind, ".")
		publishSubject(t, js, contracts.GithubCICopySubject("acme", "widgets", event, token))
	}
	for _, kind := range []string{"stream.7.merge_conflict", "stream.7.read", "stream.7.unwatched"} {
		publishSubject(t, js, contracts.GithubSubject("acme", "widgets", kind))
	}
	wanted := []string{contracts.GithubSubject("acme", "widgets", "stream.7.merge_conflict")}
	for _, kind := range contracts.GithubTopicKinds {
		if kind == contracts.GithubCIKind || kind == contracts.GithubEventStreamsKind {
			continue
		}
		wanted = append(wanted, contracts.GithubSubject("acme", "widgets", kind), contracts.GithubSubject("acme", "widgets", kind+".7"))
	}
	for _, subject := range wanted[1:] {
		publishSubject(t, js, subject)
	}

	probe, err := js.CreateConsumer(t.Context(), bus.Stream, jetstream.ConsumerConfig{
		Durable:        "probe-delivery-filters",
		FilterSubject:  deployed.FilterSubject,
		FilterSubjects: deployed.FilterSubjects,
		AckPolicy:      jetstream.AckNonePolicy,
		DeliverPolicy:  jetstream.DeliverAllPolicy,
	})
	if err != nil {
		t.Fatalf("create a consumer of the durable's filters %q %q: %v", deployed.FilterSubject, deployed.FilterSubjects, err)
	}
	t.Cleanup(func() { deleteProbeConsumer(t, natsClient, "probe-delivery-filters") })
	batch, err := probe.Fetch(len(wanted), jetstream.FetchContext(testwait.Context(t)))
	if err != nil {
		t.Fatalf("fetch through the durable's filters: %v", err)
	}
	var heard []string
	for msg := range batch.Messages() {
		heard = append(heard, msg.Subject())
	}
	if !slices.Equal(heard, wanted) {
		t.Fatalf("the durable's filters %q %q take %q, want merge_conflict and every kind but raw CI copies and Event Streams, in order: %q",
			deployed.FilterSubject, deployed.FilterSubjects, heard, wanted)
	}
	info, err := probe.Info(t.Context())
	if err != nil {
		t.Fatalf("read the probe consumer: %v", err)
	}
	if info.NumPending != 0 {
		t.Fatalf("the durable's filters leave %d messages pending past the kinds it takes, want none", info.NumPending)
	}
}

// publishSubject stores a message of an empty envelope on subject, so a consumer's filter alone
// decides whether it is handed over. The publish waits for the stream's answer as long as the test's
// other waits do (testwait.Context).
func publishSubject(t *testing.T, js jetstream.JetStream, subject string) {
	t.Helper()
	if _, err := js.Publish(testwait.Context(t), subject, []byte(`{}`)); err != nil {
		t.Fatalf("publish %s: %v", subject, err)
	}
}
