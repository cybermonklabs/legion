package main

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/cancel"
	"github.com/sjawhar/envoy/internal/testnats"
)

// The merge-group cancel's held count is the events the stopped delivery intake would open from the
// merge_group deliveries its consumer holds past its ack floor: one for each cancel entry of a
// delivery's repository, its subject's case aside; a delivery published twice under one key counts
// once, and an event merge_group_cancel_events holds already counts for none. A delivery the intake
// acknowledged, one of a repository no entry names, and one of an action or a ref the cancel does not
// act on count for none. Without its consumer the count is unmeasured, naming it; with no entry it
// owes nothing.
func TestTheMergeGroupCancelCountsTheEventsTheStoppedIntakeHolds(t *testing.T) {
	t.Parallel()
	c := openBackgroundCopy(t)
	ctx := context.Background()
	conn := openBackgroundConn(t, c)
	cancels := []cancel.Entry{{Repo: "acme/app", Workflow: "ci.yaml"}, {Repo: "acme/app", Workflow: "merge.yaml"}}
	if held, err := heldMergeGroupEvents(ctx, conn, c.js, cancels); err != nil || !strings.Contains(held.unmeasured, "no consumer "+bus.DispatchDeliveryDurable) {
		t.Fatalf("with no delivery intake consumer the held count is %+v, %v, want it unmeasured naming %s", held, err, bus.DispatchDeliveryDurable)
	}
	if held, err := heldMergeGroupEvents(ctx, conn, c.js, nil); err != nil || held.owed != 0 || held.unmeasured != "" {
		t.Fatalf("with no cancel entry the held count is %+v, %v, want 0", held, err)
	}
	if _, err := c.js.AddConsumer(bus.Stream, &natsgo.ConsumerConfig{Durable: bus.DispatchDeliveryDurable, AckPolicy: natsgo.AckExplicitPolicy,
		FilterSubject: contracts.GithubTopicPrefix + ">"}); err != nil {
		t.Fatal(err)
	}
	queue := cancel.QueueRefPrefix + "main/pr-1-" + strings.Repeat("a", 40)
	publish := func(owner, repo, key, action, ref string) {
		t.Helper()
		payload, err := json.Marshal(map[string]any{"kind": "merge_group", "repo": owner + "/" + repo, "action": action, "head_ref": ref,
			"head_sha": strings.Repeat("b", 40), "base_ref": "refs/heads/main", "base_sha": strings.Repeat("c", 40)})
		if err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(contracts.Envelope{EventID: "event-" + key, Source: "github", SourceEventID: "guid-" + key, DedupeKey: "github." + key,
			Topic: contracts.GithubSubject(owner, repo, "merge_group"), IssuedAt: time.Now().UnixMilli(), Payload: string(payload)})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.js.Publish(contracts.GithubSubject(owner, repo, "merge_group"), data); err != nil {
			t.Fatal(err)
		}
	}
	publish("acme", "app", "taken", "checks_requested", queue)
	sub, err := c.js.PullSubscribe(contracts.GithubTopicPrefix+">", bus.DispatchDeliveryDurable, natsgo.Bind(bus.Stream, bus.DispatchDeliveryDurable))
	if err != nil {
		t.Fatal(err)
	}
	taken, err := sub.Fetch(1, natsgo.Context(testnats.Context(t)))
	if err != nil || len(taken) != 1 {
		t.Fatalf("fetch the delivery the intake takes: %d, %v", len(taken), err)
	}
	if err := taken[0].AckSync(); err != nil {
		t.Fatal(err)
	}
	publish("acme", "app", "one", "checks_requested", queue)
	publish("acme", "app", "one", "checks_requested", queue)
	publish("Acme", "App", "two", "destroyed", queue)
	publish("acme", "app", "recorded", "checks_requested", queue)
	publish("other", "repo", "elsewhere", "checks_requested", queue)
	publish("acme", "app", "unacted", "opened", queue)
	publish("acme", "app", "branch", "checks_requested", "refs/heads/main")
	if _, err := cancel.RecordEvent(ctx, c.database.Pool, cancel.Delivery{Key: "github.recorded", GUID: "guid-recorded", Repo: "acme/app", Workflow: "ci.yaml",
		Action: cancel.ChecksRequested, HeadRef: queue, HeadSHA: strings.Repeat("b", 40), IssuedAt: time.Now()}, time.Now()); err != nil {
		t.Fatal(err)
	}
	held, err := heldMergeGroupEvents(ctx, conn, c.js, cancels)
	if err != nil || held.unmeasured != "" || held.owed != 5 {
		t.Errorf("the held count is %+v, %v, want 5: two deliveries for each of two workflows, and the one recorded for ci.yaml alone for merge.yaml", held, err)
	}
	if !strings.Contains(held.where, "of the 7 merge_group deliveries") {
		t.Errorf("the held count says %q, want it to name the 7 deliveries held past the ack floor", held.where)
	}
	if _, loops := c.run(t, backgroundPhaseEnd, "1", "-merge-group-cancels", "Acme/App/ci.yaml,acme/app/merge.yaml"); loops["merge-group cancel"].Owed != 6 {
		t.Errorf("loadgen background given the copy's cancels counts the merge-group cancel %+v, want 6: the open event and the 5 the intake holds", loops["merge-group cancel"])
	}
	if _, loops := c.run(t, backgroundPhaseEnd, "1"); loops["merge-group cancel"].Owed != 1 {
		t.Errorf("loadgen background given no cancel counts the merge-group cancel %+v, want its 1 open event", loops["merge-group cancel"])
	}
}

// The cancel entries are read as Dispatch reads DISPATCH_MERGE_GROUP_CANCELS: owner/name/workflow
// file, split by commas, the repository without case, each entry once; an entry of another form is
// refused, naming it.
func TestTheMergeGroupCancelsAreReadAsDispatchReadsThem(t *testing.T) {
	t.Parallel()
	got, err := parseMergeGroupCancels(" Acme/App/ci.yaml, acme/app/ci.yaml ,other/x/merge.yml")
	if want := []cancel.Entry{{Repo: "acme/app", Workflow: "ci.yaml"}, {Repo: "other/x", Workflow: "merge.yml"}}; err != nil || !slices.Equal(got, want) {
		t.Errorf("the entries read %+v, %v, want %+v", got, err, want)
	}
	if got, err := parseMergeGroupCancels(""); err != nil || got != nil {
		t.Errorf("no entries read %+v, %v, want none", got, err)
	}
	for _, bad := range []string{"acme/app", "acme/app/ci.yaml,", "acme//ci.yaml", "acme/app/.github/ci.yaml"} {
		if _, err := parseMergeGroupCancels(bad); err == nil || !strings.Contains(err.Error(), "is not owner/name/workflow file") {
			t.Errorf("the entries %q read with %v, want a refusal naming the entry", bad, err)
		}
	}
}
