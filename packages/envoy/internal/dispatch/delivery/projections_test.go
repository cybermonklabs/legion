package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/cirecord"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cievents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/testnatsstream"
)

type projectionSample struct{ event, projection string }

func projectionSeries(t *testing.T, registry *metrics.Registry) (counts, sums map[projectionSample]float64) {
	t.Helper()
	counts, sums = map[projectionSample]float64{}, map[projectionSample]float64{}
	for line := range strings.SplitSeq(string(registry.Text(WebhookProjectionMetric)), "\n") {
		for suffix, into := range map[string]map[projectionSample]float64{"_count{": counts, "_sum{": sums} {
			rest, found := strings.CutPrefix(line, WebhookProjectionMetric+suffix)
			if !found {
				continue
			}
			var sample projectionSample
			labels, value, _ := strings.Cut(rest, "} ")
			for label := range strings.SplitSeq(labels, ",") {
				name, quoted, _ := strings.Cut(label, "=")
				unquoted, err := strconv.Unquote(quoted)
				if err != nil {
					t.Fatalf("the sample %q: %v", line, err)
				}
				switch name {
				case "event":
					sample.event = unquoted
				case "projection":
					sample.projection = unquoted
				default:
					t.Fatalf("the sample %q carries the label %q, want event and projection alone", line, name)
				}
			}
			parsed, err := strconv.ParseFloat(value, 64)
			if err != nil {
				t.Fatalf("the sample %q: %v", line, err)
			}
			into[sample] = parsed
		}
	}
	return counts, sums
}

func encodedEnvelope(t *testing.T, payload map[string]string) *contracts.Envelope {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("encode the envelope: %v", err)
	}
	return &contracts.Envelope{Payload: string(raw)}
}

// A webhook that stores a pull request's head row, and a settlement that marks its issues' check
// states owed, each add one sample, from the stream's store of the webhook to the commit. A copy
// older than the stored head writes no row and adds none, and neither does a message whose store
// time the intake does not know. A settlement handed back because its merged head's CI runs were
// not kept marks again on its redelivery, and adds one sample in all.
func TestAHeadAndACheckStatesWriteAreTimed(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/pulls/7/commits", func(w http.ResponseWriter, _ *http.Request) { mustEncode(t, w, []any{}) })
	registry := metrics.New()
	intake := newIntake(tuningFor(t), nil, pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(), nil, NewAttributor())
	timer := NewProjectionTimer(registry)
	head := func(sha, updatedAt string) map[string]string {
		return map[string]string{
			"kind": "pr", "action": "synchronize", "repo": "acme/widgets", "number": "7", "author": "octocat", "state": "open", "head_sha": sha,
			"base_ref": "main", "head_ref": "feature-7", "head_repo": "acme/widgets", "draft": "false", "updated_at": updatedAt,
		}
	}
	const age = 2 * time.Second
	for _, row := range []struct {
		name    string
		unknown bool
		payload map[string]string
		want    map[projectionSample]float64
	}{
		{"a head", false, head("d7", "2026-12-01T09:00:00Z"), map[projectionSample]float64{{"pr", projectionHead}: 1}},
		{"an older copy of it", false, head("d6", "2026-12-01T08:00:00Z"), map[projectionSample]float64{}},
		{"a head whose store time is unknown", true, head("d8", "2026-12-01T10:00:00Z"), map[projectionSample]float64{}},
		{"a settlement", false, map[string]string{"kind": "checks", "repo": "acme/widgets", "number": "7", "sha": "d8"},
			map[projectionSample]float64{{"checks", projectionCheckStatesOwed}: 1}},
	} {
		counts, sums := projectionSeries(t, registry)
		hook := timedWebhook{timer: timer, stored: time.Now().Add(-age)}
		if row.unknown {
			hook.stored = time.Time{}
		}
		if _, err := intake.route(withWebhook(ctx, hook), &settings, encodedEnvelope(t, row.payload)); err != nil {
			t.Fatalf("%s: route = %v", row.name, err)
		}
		after, summed := projectionSeries(t, registry)
		added := map[projectionSample]float64{}
		for sample, count := range after {
			if count != counts[sample] {
				added[sample] = count - counts[sample]
			}
			if took := summed[sample] - sums[sample]; added[sample] != 0 && took < age.Seconds() {
				t.Errorf("%s: %+v is observed at %v s, want at least %s, its age at the write", row.name, sample, took, age)
			}
		}
		if !maps.Equal(added, row.want) {
			t.Fatalf("%s added the samples %v, want %v", row.name, added, row.want)
		}
	}

	if _, err := pool.Exec(ctx, "update pull_request_heads set state = 'merged' where repo = 'acme/widgets' and number = 7"); err != nil {
		t.Fatalf("merge the pull request: %v", err)
	}
	held := windowLegacyRead(func() (cirecord.State, bool, error) { return cirecord.State{}, true, nil })
	refused := errors.New("the test refuses the first read")
	intake.mergedHeadRecords = &failingFirstRecords{first: noHeadRecord{refused}, then: held, atFirst: func() {}}
	settled := encodedEnvelope(t, map[string]string{"kind": "checks", "repo": "acme/widgets", "number": "7", "sha": "d8"})
	marked := projectionSample{"checks", projectionCheckStatesOwed}
	before, _ := projectionSeries(t, registry)
	if _, err := intake.route(withWebhook(ctx, timedWebhook{timer: timer, stored: time.Now().Add(-age)}), &settings, settled); !errors.Is(joined(err), refused) {
		t.Fatalf("a settlement whose merged head's record is not read: route = %v, want %v", err, refused)
	}
	if counts, _ := projectionSeries(t, registry); counts[marked] != before[marked] {
		t.Fatalf("a settlement handed back added %v samples, want none until its redelivery", counts[marked]-before[marked])
	}
	if _, err := intake.route(withWebhook(ctx, timedWebhook{timer: timer, stored: time.Now().Add(-age)}), &settings, settled); err != nil {
		t.Fatalf("the settlement's redelivery: route = %v", err)
	}
	if counts, _ := projectionSeries(t, registry); counts[marked] != before[marked]+1 {
		t.Fatalf("a settlement handed back once added %v samples, want one", counts[marked]-before[marked])
	}
}

type noHeadRecord struct{ err error }

func (r noHeadRecord) Head(context.Context, string, string, string, string) (cirecord.State, bool, error) {
	return cirecord.State{}, false, r.err
}

func TestAWebhookFromTheStreamIsTimedFromItsStore(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	seedProjectRepository(t, ctx, pool, deliveryProject, "Delivery", deliveryRepo)
	fake := newFakeGitHub(t)
	beforeCommit := make(chan time.Time, 1)
	var noteRead sync.Once
	fake.handle("GET /repos/acme/widgets/pulls/7/commits", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") == "2" {
			mustEncode(t, w, []any{})
			return
		}
		noteRead.Do(func() { beforeCommit <- time.Now() })
		mustEncode(t, w, []any{
			map[string]any{"commit": map[string]any{"message": "feat: a widget", "author": map[string]any{"date": "2024-01-01T00:00:00Z"}}},
		})
	})
	registry := metrics.New()
	broker := events.NewBroker()
	natsClient := intakeTestClient(t)
	natsURL := testnats.URL(t)
	runCtx, cancel := context.WithCancel(ctx)
	stop, err := startIntakes(runCtx, tuningFor(t), IntakeDeps{
		Connect: func(name string) (*envoybustest.Client, error) {
			return envoybustest.Connect([]string{natsURL}, envoybustest.WithName(name))
		},
		Pool:        pool,
		Leases:      deliveryTestIntakeLeases(t, pool),
		GitHub:      fake.newTestClient(),
		Broker:      broker,
		Attributor:  NewAttributor(),
		Projections: NewProjectionTimer(registry),
	})
	if err != nil {
		cancel()
		t.Fatalf("start the intakes: %v", err)
	}
	t.Cleanup(func() {
		cancel()
		testwait.Returns(t, "the intakes' stop to return once ctx ended", stop)
	})
	awaitBoundDurable(t, natsClient)

	sequence := publishPullRequestEnvelope(t, natsClient, "acme", "widgets", 7, map[string]string{
		"kind": "pr", "action": "opened", "repo": "acme/widgets", "number": "7", "author": "octocat", "head_sha": "d7",
		"base_ref": "main", "head_ref": "feature-7", "head_repo": "acme/widgets", "draft": "false",
	})
	awaitAcknowledged(t, natsClient)
	after := time.Now()
	before := testwait.Receive(t, "the commit-message read before the head commit", beforeCommit)
	stored, err := natsClient.JS().GetMsg(testnatsstream.NotificationsStream, sequence)
	if err != nil {
		t.Fatalf("read the stream's record of the webhook at sequence %d: %v", sequence, err)
	}
	head := projectionSample{"pr", projectionHead}
	minimum, maximum := max(before.Sub(stored.Time), 0).Seconds(), max(after.Sub(stored.Time), 0).Seconds()
	if counts, sums := projectionSeries(t, registry); !maps.Equal(counts, map[projectionSample]float64{head: 1}) ||
		sums[head] < minimum || sums[head] > maximum {
		t.Fatalf("the webhook stored at %s added samples %v summing %v s, want one %+v sample between %v and %v s",
			stored.Time.Format(time.RFC3339Nano), counts, sums, head, minimum, maximum)
	}
}

// The CI intake adds one sample for a batch that marks check states owed, once its transaction
// commits. A second copy of the webhook marks nothing, and a repair's answer and a replay stand for
// a message stored before, so none of them adds one.
func TestTheCIIntakeTimesTheCheckStatesItMarks(t *testing.T) {
	t.Parallel()
	r := newCIRig(t, cievents.Default(), ciRigOptions{})
	ctx := t.Context()
	window := []string{"Octo-Org/Octo-Repo"}
	head := strings.Repeat("a", 40)
	seedWindowLanePull(t, ctx, r.pool, window, "Octo-Org/Octo-Repo", 7, head, "build")
	registry := metrics.New()
	cieventstest.ActivateLongAgo(t, r.pool)
	release, reached := r.blockCommits(fmt.Errorf("the test refuses the first CI transaction"))
	defer release()
	startWindowIntake(r, CIWindow{Repos: window, Projections: NewProjectionTimer(registry)})
	envelope := windowLaneEnvelope(t, windowLaneRun{repo: "octo-org/octo-repo", sha: head, name: "build", id: 803, app: 15368,
		status: "completed", conclusion: "failure"}, "delivery-803")
	seq := r.publish(envelope)
	stored := time.Now()
	testwait.Until(t, "the CI transaction waiting at its commit", func() (int64, bool) {
		return reached(), reached() > 0
	})
	if counts, _ := projectionSeries(t, registry); len(counts) != 0 {
		t.Fatalf("the uncommitted CI transaction added samples %v, want none", counts)
	}
	held := time.Since(stored)
	release()
	r.awaitAckFloor(seq)
	timed := projectionSample{ciProjectionEvent, projectionCheckStatesOwed}
	want := map[projectionSample]float64{timed: 1}
	requireSamples := func(after string) {
		t.Helper()
		if counts, _ := projectionSeries(t, registry); !maps.Equal(counts, want) {
			t.Fatalf("after %s the samples are %v, want %v", after, counts, want)
		}
	}
	requireSamples("the CI webhook's commit")
	if _, sums := projectionSeries(t, registry); sums[timed] < held.Seconds() {
		t.Errorf("the CI webhook is timed at %v s, want at least the %v s that its transaction waited", sums[timed], held.Seconds())
	}

	duplicate := ciMessage(t, envelope)
	duplicate.Header.Set("Nats-Msg-Id", "redelivery-803")
	ack, err := r.js.PublishMsg(duplicate)
	if err != nil {
		t.Fatalf("publish the duplicate CI delivery: %v", err)
	}
	r.awaitAckFloor(ack.Sequence)
	requireSamples("a second copy of the webhook")

	var body struct {
		Run json.RawMessage `json:"check_run"`
	}
	if err := json.Unmarshal([]byte(checkRunBodyAt(803, head, "success")), &body); err != nil {
		t.Fatal(err)
	}
	r.awaitRepairFloor(r.publish(contracts.GithubCIRepairEnvelope(contracts.RepairInput{
		Kind: contracts.GithubCheckRun, Repo: "octo-org/octo-repo", ObjectID: 803, Need: "1", HeadSHA: head,
		Reason: contracts.RepairOverdue, Boundary: r.consumer().AckFloor.Stream, BoundaryEpoch: r.streamEpoch(), ReadAt: time.Now(),
		Phase: contracts.RepairPhaseObject, Status: 200, Body: body.Run,
	})))
	requireSamples("a repair's answer")

	replayed := windowLaneEnvelope(t, windowLaneRun{repo: "octo-org/octo-repo", sha: head, name: "build", id: 804, app: 15368,
		status: "completed", conclusion: "failure"}, "delivery-804")
	r.awaitRepairFloor(r.publish(contracts.GithubCIRepairEnvelope(contracts.RepairInput{
		Kind: contracts.GithubCheckRun, Repo: "octo-org/octo-repo", Reason: contracts.RepairReplay, Delivery: replayed.SourceEventID,
		ReplayOf: &contracts.ReplayOf{PublishedAt: time.Now().Add(-time.Hour), StreamEpoch: r.streamEpoch(), StreamSeq: r.consumer().AckFloor.Stream + 1},
		Body:     json.RawMessage(replayed.Payload),
	})))
	testwait.Until(t, "the replayed run in the window's view", func() (bool, bool) {
		view, ok := windowViewRow(t, ctx, r.pool, window[0], 7, head)
		return ok, ok && len(view.Runs) == 1 && view.Runs[0].Conclusion == "failure"
	})
	requireSamples("a replay")
}
