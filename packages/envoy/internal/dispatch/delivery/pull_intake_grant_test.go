//go:build testhooks

package delivery

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
	"github.com/cybermonklabs/legion/packages/envoy/natslayout"
	"github.com/cybermonklabs/legion/packages/envoy/testnatsstream"
)

func TestPullIntakeWaitsForItsGrantWhileTheCIRecordWatchRuns(t *testing.T) {
	t.Parallel()
	seed, public := testnats.User(t)
	grant := natsgrant.Dispatch("example-worker", natslayout.StoreAccountWords())
	user := testnats.GrantedUser{Public: public, Grant: testnats.Grant{
		Publish:   testnats.GrantRules{Allow: grant.Publish, Deny: grant.PublishDeny},
		Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
	}}
	old := user
	old.Grant.Publish.Allow = slices.DeleteFunc(slices.Clone(grant.Publish), func(subject string) bool {
		return strings.Contains(subject, "."+bus.DispatchPullRequestDurable)
	})
	server := testnats.StartGranted(t, old)
	publisher, err := envoybustest.ConnectOwningStream([]string{server.AdminURL})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(publisher.Close)
	r := newRecordWatchRig(t, server.AdminURL)
	r.openBucket()
	logs := captureIntakeLogs(t)
	tuning := tuningFor(t)
	attempts := make(chan struct{}, 2)
	reportAttempt := func(d *heldDurable) {
		if d.name == bus.DispatchPullRequestDurable {
			select {
			case attempts <- struct{}{}:
			default:
			}
		}
	}
	tuning.attempted.Store(&reportAttempt)
	ctx, cancel := context.WithCancel(t.Context())
	stop, err := startIntakes(ctx, tuning, IntakeDeps{
		Connect: func(name string) (*envoybustest.Client, error) {
			return envoybustest.Connect([]string{server.URL()}, envoybustest.WithName(name),
				envoybustest.WithEnvironment(testnats.SeedOnly(seed)), bus.WithLogger(tuning.log))
		},
		Pool: r.pool, Leases: deliveryTestIntakeLeases(t, r.pool), Broker: events.NewBroker(), Attributor: NewAttributor(),
	})
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); stop() })

	r.awaitAttaches(1)
	testwait.Receive(t, "the first pull intake attempt under the old grant", attempts)
	testwait.Receive(t, "the second pull intake attempt under the old grant", attempts)
	js := publisher.JS()
	if _, err := js.ConsumerInfo(testnatsstream.NotificationsStream, bus.DispatchPullRequestDurable); !errors.Is(err, natsgo.ErrConsumerNotFound) {
		t.Fatalf("pull request durable with the old grant = %v, want no consumer", err)
	}
	warned := 0
	for _, record := range logs() {
		if record["msg"] == "dispatch delivery: the pull request intake is waiting for the NATS grant" && record["level"] == "WARN" {
			warned++
		}
		if record["msg"] == "envoy nats async error" && record["name"] == pullIntakeConnectionName {
			t.Errorf("the NATS client repeated the grant refusal at operator level: %v", record)
		}
	}
	if warned != 1 {
		t.Errorf("after two attempts under the old grant, got %d operator warnings, want one: %v", warned, logs())
	}

	publishPullRequestEnvelope(t, publisher, "acme", "tools", 91, map[string]string{
		"kind": "pr", "repo": marksRepo, "number": "91", "action": "opened", "state": "open",
		"head_sha": watchH1, "head_ref": "topic", "base_ref": "main", "head_repo": marksRepo,
	})
	server.Regrant(t, user)
	testwait.Until(t, "the running pull request intake to store the event after the grant arrives", func() (string, bool) {
		var head string
		err := r.pool.QueryRow(r.ctx, `select head_sha from pull_request_heads where repo = $1 and number = 91`, marksRepo).Scan(&head)
		return fmt.Sprintf("stored head = %q, error = %v", head, err), err == nil && head == watchH1
	})
}
