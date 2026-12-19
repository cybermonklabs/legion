package topology_test

import (
	"bytes"
	"context"
	"encoding/json"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/topology"
)

// subjectMatches reports whether the NATS filter subject filter, whose tokens may be * (one token)
// or a last > (one token or more), takes subject.
func subjectMatches(filter, subject string) bool {
	want, got := strings.Split(filter, "."), strings.Split(subject, ".")
	for i, token := range want {
		switch {
		case token == ">":
			return i == len(want)-1 && len(got) > i
		case i >= len(got):
			return false
		case token != "*" && token != got[i]:
			return false
		}
	}
	return len(got) == len(want)
}

// The CI events row declares Dispatch's durable dispatch-ci as the CI-lane intake binds it: a pull
// consumer with explicit acknowledgement, a 2-minute acknowledgement wait, no redelivery limit and
// 1,000 messages unacknowledged at most (a batch of 100 and the 500 held messages fit), whose fixed
// filters take each kind Dispatch's CI record reads, the repair subject among them, of any
// repository, and no other kind of the lane.
func TestTheCIEventsRowDeclaresDispatchsDurable(t *testing.T) {
	t.Parallel()
	row := rowNamed(t, topology.CIEventsStream)
	var durable *nats.ConsumerConfig
	for i := range row.Consumers {
		if row.Consumers[i].Config.Durable == topology.DispatchCIDurable {
			durable = &row.Consumers[i].Config
		}
	}
	if durable == nil {
		t.Fatalf("the %s row declares no durable %s", topology.CIEventsStream, topology.DispatchCIDurable)
	}
	if durable.DeliverSubject != "" || durable.AckPolicy != nats.AckExplicitPolicy || durable.AckWait != 2*time.Minute ||
		durable.MaxDeliver != -1 || durable.MaxAckPending != 1_000 || durable.Replicas != 0 {
		t.Fatalf("%s is %+v, want a pull consumer, explicit acknowledgement, AckWait 2m, MaxDeliver -1, MaxAckPending 1000 and the stream's replicas", topology.DispatchCIDurable, *durable)
	}
	const batch, held = 100, 500
	if durable.MaxAckPending < batch+held {
		t.Fatalf("%s holds %d messages unacknowledged at most, want room for a batch of %d and %d held", topology.DispatchCIDurable, durable.MaxAckPending, batch, held)
	}
	taken := func(subject string) bool {
		return slices.ContainsFunc(durable.FilterSubjects, func(filter string) bool { return subjectMatches(filter, subject) })
	}
	for _, kind := range []string{contracts.GithubCheckRun, "check_suite", contracts.GithubStatusKind, contracts.GithubWorkflowRun, contracts.GithubWorkflowJob, contracts.GithubCIRepair} {
		for _, repo := range [][2]string{{"octo-org", "octo-repo"}, {"acme", "site.io"}} {
			if subject := contracts.GithubCISubject(repo[0], repo[1], kind); !taken(subject) {
				t.Errorf("%s's filters %v do not take %s", topology.DispatchCIDurable, durable.FilterSubjects, subject)
			}
		}
	}
	for _, kind := range []string{"cancel_cause", "hook_deliveries", "ci_route"} {
		if subject := contracts.GithubCISubject("octo-org", "octo-repo", kind); taken(subject) {
			t.Errorf("%s's filters %v take %s, a kind Dispatch's CI record does not read", topology.DispatchCIDurable, durable.FilterSubjects, subject)
		}
	}
	if len(durable.FilterSubjects) != 6 || durable.FilterSubject != "" {
		t.Errorf("%s filters on %q and %v, want exactly six filter subjects", topology.DispatchCIDurable, durable.FilterSubject, durable.FilterSubjects)
	}
}

// The stream stores a check_run delivery of GitHub's largest documented example (created), compact
// as GitHub sends a body, in the envelope the webhook route publishes (contracts.GithubCIEnvelope,
// through bus.Client.PublishCI), in at most 110% of the row's check_run size: the row's limit is
// raised for check_run only where its stored size passes that size by more than 10% (plan D20).
func TestACheckRunTakesItsSizeOnTheStream(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	client, err := bus.ConnectOwningStream([]string{url}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect the bus: %v", err)
	}
	t.Cleanup(client.Close)
	config := rowNamed(t, topology.CIEventsStream).Stream
	config.Replicas, config.MaxBytes = 1, 1<<20
	if _, err := client.JS().AddStream(config, testnats.MaxWait(t)); err != nil {
		t.Fatalf("make %s: %v", topology.CIEventsStream, err)
	}
	raw, err := os.ReadFile(filepath.Join("..", "scripts", "fixtures", "github", "recorded", "check_run-created.json"))
	if err != nil {
		t.Fatal(err)
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, raw); err != nil {
		t.Fatal(err)
	}
	body := map[string]any{}
	if err := json.Unmarshal(compact.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	// The route's ids are 32 lowercase hex digits each (id.New), and its delivery GitHub's GUID.
	item := contracts.GithubCIEnvelope(contracts.GithubEnvelopeInput{
		Event: contracts.GithubCheckRun, Delivery: "a1b2c3d4-e5f6-11ef-8a9b-0c1d2e3f4a5b", Body: body,
		EventID: "9f2c4e1a7b3d4f60a1c2e3f405162738", TraceID: "4bf92f3577b34da6a3ce929d0e0e4736",
	}, compact.Bytes())
	ctx, cancel := context.WithTimeout(testnats.Context(t), 30*time.Second)
	defer cancel()
	if _, err := client.PublishCI(ctx, item); err != nil {
		t.Fatalf("publish the check run: %v", err)
	}
	info, err := client.JS().StreamInfo(topology.CIEventsStream, testnats.MaxWait(t))
	if err != nil || info.State.Msgs != 1 {
		t.Fatalf("the stream holds %+v (%v), want the one check run", info.State, err)
	}
	var size *big.Rat
	for _, load := range rowNamed(t, topology.CIEventsStream).Limit.Loads {
		if load.Kind == contracts.GithubCheckRun {
			size, _ = new(big.Rat).SetString(load.Size.Value)
		}
	}
	if size == nil {
		t.Fatalf("the %s row sizes no check_run load", topology.CIEventsStream)
	}
	stored := new(big.Rat).SetUint64(info.State.Bytes)
	t.Logf("a check_run of GitHub's documented created example takes %d bytes on the stream; the row's check_run size is %s", info.State.Bytes, size.RatString())
	if bound := new(big.Rat).Mul(size, big.NewRat(11, 10)); stored.Cmp(bound) > 0 {
		t.Fatalf("a check_run takes %d bytes on the stream, more than 10%% past the row's check_run size %s: raise the row's size to it (plan D20)", info.State.Bytes, size.RatString())
	}
}
