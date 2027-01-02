//go:build testhooks

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/cancel"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The merge-group cancel's count is its open events and the events the stopped delivery intake
// would open from the merge_group deliveries its consumer holds past its effective ack floor
// (delivery.MergeGroupCancelEvents, cancel.Reopened): started again on the same stream and
// database, the server's own intake leaves exactly that many events open. Among those deliveries:
// two of one key, one in its repository's other case, one whose earlier event failed (the intake
// opens it again), one whose earlier event was cancelled (it does not), one issued with its
// handed-off event (it does not) and two of one key of which only the later was issued after its
// handed-off event (it opens that one again), each for both workflows of the repository's entries;
// and, opening none, one of a repository no entry names, one whose
// subject names another repository than its payload, one of an action and one of a ref the cancel
// does not act on. A delivery the intake acknowledged before it stopped is an open event, not a
// held one. Without the intake's consumer the count is unmeasured, naming it; with no entry it is
// the open events alone.
func TestTheMergeGroupCancelCountsWhatTheStoppedIntakeOpens(t *testing.T) {
	t.Parallel()
	c := openBackgroundCopy(t)
	ctx := context.Background()
	conn := openBackgroundConn(t, c)
	cancels, err := parseMergeGroupCancels("acme/app/ci.yaml,acme/app/merge.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if held, err := heldMergeGroupEvents(ctx, conn, c.js, cancels); err != nil || !strings.Contains(held.unmeasured, "no consumer "+bus.DispatchDeliveryDurable) {
		t.Fatalf("with no delivery intake consumer the held count is %+v, %v, want it unmeasured naming %s", held, err, bus.DispatchDeliveryDurable)
	}
	queue := cancel.QueueRefPrefix + "main/pr-1-" + strings.Repeat("a", 40)
	var last uint64
	publishIssued := func(issued time.Time, subjectOwner, subjectRepo, repo, key, action, ref string) {
		t.Helper()
		payload, err := json.Marshal(map[string]any{"kind": "merge_group", "repo": repo, "action": action, "head_ref": ref,
			"head_sha": strings.Repeat("b", 40), "base_ref": "refs/heads/main", "base_sha": strings.Repeat("c", 40)})
		if err != nil {
			t.Fatal(err)
		}
		subject := contracts.GithubSubject(subjectOwner, subjectRepo, "merge_group")
		data, err := json.Marshal(contracts.Envelope{EventID: "event-" + key + "-" + time.Now().Format(time.RFC3339Nano), Source: "github", SourceEventID: "guid-" + key,
			DedupeKey: "github." + key, Topic: subject, IssuedAt: issued.UnixMilli(), Payload: string(payload)})
		if err != nil {
			t.Fatal(err)
		}
		ack, err := c.js.Publish(subject, data)
		if err != nil {
			t.Fatal(err)
		}
		last = ack.Sequence
	}
	publish := func(subjectOwner, subjectRepo, repo, key, action, ref string) {
		t.Helper()
		publishIssued(time.Now(), subjectOwner, subjectRepo, repo, key, action, ref)
	}
	intakes := startableDeliveryIntakes(t, c, cancels)

	stop := intakes()
	awaitDeliveryIntakeIdle(t, c, 0)
	publish("acme", "app", "acme/app", "taken", "checks_requested", queue)
	awaitDeliveryIntakeIdle(t, c, last)
	stop()
	decided := time.Now().Add(-time.Minute).Truncate(time.Millisecond)
	for key, outcome := range map[string]cancel.Outcome{"failed": cancel.OutcomeFailed, "cancelled": cancel.OutcomeCancelled,
		"handed-off": cancel.OutcomeHandedOff, "handed-off-again": cancel.OutcomeHandedOff} {
		if _, err := cancel.RecordEvent(ctx, c.database.Pool, cancel.Delivery{Key: "github." + key, GUID: "guid-" + key, Repo: "acme/app", Workflow: "ci.yaml",
			Action: cancel.ChecksRequested, HeadRef: queue, HeadSHA: strings.Repeat("b", 40), IssuedAt: decided}, time.Now()); err != nil {
			t.Fatal(err)
		}
		c.exec(t, `update merge_group_cancel_events set decided_at = now(), outcome = $2 where delivery_key = $1`, "github."+key, string(outcome))
	}
	publish("acme", "app", "acme/app", "one", "checks_requested", queue)
	publish("acme", "app", "acme/app", "one", "checks_requested", queue)
	publish("Acme", "App", "Acme/App", "two", "destroyed", queue)
	publish("acme", "app", "acme/app", "failed", "checks_requested", queue)
	publish("acme", "app", "acme/app", "cancelled", "checks_requested", queue)
	publishIssued(decided, "acme", "app", "acme/app", "handed-off", "checks_requested", queue)
	publishIssued(decided, "acme", "app", "acme/app", "handed-off-again", "checks_requested", queue)
	publish("acme", "app", "acme/app", "handed-off-again", "checks_requested", queue)
	publish("other", "repo", "other/repo", "elsewhere", "checks_requested", queue)
	publish("other", "repo", "acme/app", "crossed", "checks_requested", queue)
	publish("acme", "app", "acme/app", "unacted", "opened", queue)
	publish("acme", "app", "acme/app", "branch", "checks_requested", "refs/heads/main")

	held, err := heldMergeGroupEvents(ctx, conn, c.js, cancels)
	if err != nil || held.unmeasured != "" || held.owed != 12 {
		t.Errorf("the merge-group cancel's count with the intake stopped is %+v, %v, want 12: the 2 open events of the delivery it took, "+
			"2 each of one, two, failed and handed-off-again, and 1 each of cancelled and handed-off it holds", held, err)
	}
	if !strings.Contains(held.where, "of the 12 merge_group deliveries") {
		t.Errorf("the held count says %q, want it to name the 12 deliveries held past the effective ack floor", held.where)
	}
	stop = intakes()
	awaitDeliveryIntakeIdle(t, c, last)
	stop()
	var open int64
	if err := c.database.Pool.QueryRow(ctx, mergeGroupCancelOpen).Scan(&open); err != nil {
		t.Fatal(err)
	}
	if open != held.owed {
		t.Errorf("once the server's intake took the deliveries it held, %d events are open, and the count with it stopped was %d: the count reads the intake's rule", open, held.owed)
	}
	if held, err := heldMergeGroupEvents(ctx, conn, c.js, nil); err != nil || held.owed != open || held.unmeasured != "" {
		t.Errorf("with no cancel entry the count is %+v, %v, want the %d open events alone", held, err, open)
	}
}

func startableDeliveryIntakes(t *testing.T, c backgroundCopy, cancels []cancel.Entry) func() (stop func()) {
	t.Helper()
	github := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(github.Close)
	_, pem := githubtest.Key(t)
	app, err := githubapp.New(&auth.AppConfig{ID: 4242, ClientID: "Iv1.background", PEM: pem}, github.URL)
	if err != nil {
		t.Fatal(err)
	}
	callers, err := c.database.Pool.Leases()
	if err != nil {
		t.Fatal(err)
	}
	leases, err := delivery.ReserveIntakeLeases(callers)
	if err != nil {
		t.Fatal(err)
	}
	return func() func() {
		t.Helper()
		ctx, cancel := context.WithCancel(context.Background())
		stop, err := delivery.StartIntakes(ctx, delivery.IntakeDeps{
			Connect: func(name string) (*bus.Client, error) {
				return bus.Connect([]string{c.natsURL}, bus.WithName(name))
			},
			Pool: c.database.Pool, Leases: leases, GitHub: app, Broker: events.NewBroker(), Attributor: delivery.NewAttributor(), Cancels: cancels,
		}, delivery.WithShortTestHolds(true))
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		return func() {
			cancel()
			stop()
		}
	}
}

// awaitDeliveryIntakeIdle waits until the intake's consumer is bound, holds nothing pending or
// unacknowledged, and has acknowledged every message through stream sequence through. The ack floor
// is what shows a message just published was taken: NATS tells a consumer of a stored message
// after the publish is acknowledged, so until then its pending count can still read zero.
func awaitDeliveryIntakeIdle(t *testing.T, c backgroundCopy, through uint64) {
	t.Helper()
	testwait.UntilPolling(t, testwait.Poll, "the delivery intake to take every message it holds", func() (*natsgo.ConsumerInfo, bool) {
		info, err := c.js.ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
		return info, err == nil && info.PushBound && info.NumPending == 0 && info.NumAckPending == 0 && info.AckFloor.Stream >= through
	})
}

// The cancel entries are read as Dispatch reads DISPATCH_MERGE_GROUP_CANCELS (cancel.ParseEntries):
// owner/name/workflow file entries split by commas, the repository without case, each entry once; an
// entry of another form, a repository GitHub could not name, and a workflow that is no workflow
// file's name are refused, naming the flag and what it refuses.
func TestTheMergeGroupCancelsAreReadAsDispatchReadsThem(t *testing.T) {
	t.Parallel()
	got, err := parseMergeGroupCancels(" Acme/App/ci.yaml, acme/app/ci.yaml ,other/x/merge.yml")
	if want := []cancel.Entry{{Repo: "acme/app", Workflow: "ci.yaml"}, {Repo: "other/x", Workflow: "merge.yml"}}; err != nil || !slices.Equal(got, want) {
		t.Errorf("the entries read %+v, %v, want %+v", got, err, want)
	}
	if got, err := parseMergeGroupCancels(""); err != nil || got != nil {
		t.Errorf("no entries read %+v, %v, want none", got, err)
	}
	for bad, refused := range map[string]string{
		"acme/app":                 `entry "acme/app"`,
		"acme/app/ci.yaml,":        `entry ""`,
		"acme//ci.yaml":            `repository "acme/"`,
		"acme/-app/ci.yaml":        `repository "acme/-app"`,
		"acme/app/.github/ci.yaml": `workflow ".github/ci.yaml"`,
		"acme/app/ci.json":         `workflow "ci.json"`,
	} {
		if _, err := parseMergeGroupCancels(bad); err == nil || !strings.HasPrefix(err.Error(), "-merge-group-cancels: ") || !strings.Contains(err.Error(), refused) {
			t.Errorf("the entries %q read with %v, want a refusal of -merge-group-cancels naming %s", bad, err, refused)
		}
	}
}
