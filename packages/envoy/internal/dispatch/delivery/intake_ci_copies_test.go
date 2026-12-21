package delivery

// The intake's durable hears no copy of a CI delivery the listener publishes on GitHub's lane.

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

// The durable a real intake creates and binds takes, on a real hub, a message of every kind of
// GitHub's lane it took before, each kind contracts.GithubTopicKinds names right after the
// repository and with more tokens after it, a pull request's pr.<n> among them, and of the
// subjects of the kinds a reader gets only by naming them only GitHub's Event Streams
// merge_conflict, stream.<n>.merge_conflict, which the merge window reads (consumer generation 4):
// none of the copies the listener publishes of a CI delivery under the ci kind,
// ci.<event>.<action>, and no other Event Streams event. Those are stored first, so a filter that
// took one would hand it over ahead of the kinds it takes.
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
	wanted := []string{
		contracts.GithubSubject("acme", "widgets", "stream.7.merge_conflict"),
		"notifications.github.acme.widgets.readiness",
	}
	for _, kind := range contracts.GithubTopicKinds {
		if contracts.GithubKindNamedOnly(kind) {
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
		t.Fatalf("the durable's filters %q %q take %q, want merge_conflict, readiness and every ordinary kind, in order: %q",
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
