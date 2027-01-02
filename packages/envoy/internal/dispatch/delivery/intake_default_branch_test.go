package delivery

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
)

// natsFilterTakes reports whether the NATS subject filter takes subject, with * for one token and >
// for one or more at the end.
func natsFilterTakes(filter, subject string) bool {
	want, got := strings.Split(filter, "."), strings.Split(subject, ".")
	for i, token := range want {
		if token == ">" {
			return len(got) > i
		}
		if i >= len(got) || token != "*" && token != got[i] {
			return false
		}
	}
	return len(want) == len(got)
}

// The listener's envelope of a change of a default branch (contracts.GithubEnvelopes, GitHub's
// repository edited with changes.default_branch) goes on a subject the delivery durable's filter
// takes, intakeKey wants the NATS message and hands on its envelope, and the intake routes that
// envelope to applyRepositoryDefaultBranch, which records the clears and clears the row's names.
// A subject of a kind neither names is taken by neither, so both checks can fail.
func TestTheListenerToIntakePathAppliesTheDefaultBranchEnvelope(t *testing.T) {
	t.Parallel()
	items := contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{Event: "repository", Delivery: "default-branch-delivery",
		EventID: "default-branch-event", TraceID: "default-branch-trace", Body: defaultBranchEditBody()}, "@legion")
	subject := contracts.GithubSubject("acme", "widgets", contracts.GitHubRepositoryDefaultBranchKind)
	if len(items) != 1 || items[0].Topic != subject {
		t.Fatalf("the listener publishes %+v for a change of the default branch; want one envelope on %s", items, subject)
	}
	filters := deliveryConsumerConfig(tuningFor(t)).FilterSubjects
	takes := func(subject string) bool {
		return slices.ContainsFunc(filters, func(filter string) bool { return natsFilterTakes(filter, subject) })
	}
	if readiness := contracts.GithubSubject("acme", "widgets", contracts.GithubReadinessKind); !takes(readiness) {
		t.Fatalf("setup: the durable's filters %q take no message on %s, which main's take", filters, readiness)
	}
	if !takes(subject) {
		t.Fatalf("the durable's filters %q take no message on %s", filters, subject)
	}
	data, err := json.Marshal(items[0])
	if err != nil {
		t.Fatalf("setup: encode the envelope: %v", err)
	}
	key, envelope, wanted := intakeKey(&natsgo.Msg{Subject: subject, Data: data}, nil, nil)
	if !wanted || envelope == nil || key != "github_authority acme/widgets" {
		t.Fatalf("intakeKey(%s) = key %q, envelope handed on %t, wanted %t; want the key github_authority acme/widgets, its envelope, wanted",
			subject, key, envelope != nil, wanted)
	}
	other := contracts.GithubSubject("acme", "widgets", "repository_topics")
	if takes(other) {
		t.Fatalf("setup: the durable's filters %q take %s, a kind none of them names", filters, other)
	}
	if _, _, wanted := intakeKey(&natsgo.Msg{Subject: other, Data: data}, nil, nil); wanted {
		t.Fatalf("setup: intakeKey wants %s, a kind it names nowhere", other)
	}

	pool, ctx := deliveryTestPool(t)
	seedNamedRow(t, ctx, pool, "acme/widgets", 3130)
	in := &Intake{pool: pool, events: events.NewBroker(), attributor: NewAttributor(), heldDurable: heldDurable{tuning: tuningFor(t)}}
	if handled, failures := in.route(ctx, nil, envelope); handled || failures != nil {
		t.Fatalf("route the envelope intakeKey handed on: handled=%t failures=%v", handled, failures)
	}
	if clears, want := readFactClears(t, ctx, pool), []string{"id 3130", "name acme/widgets"}; !slices.Equal(clears, want) {
		t.Fatalf("after the intake routed the envelope repository_fact_clears holds %q; want %q", clears, want)
	}
	requireCleared(t, ctx, pool, "after the intake routed the envelope", "acme/widgets", true)
}
