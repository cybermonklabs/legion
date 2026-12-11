//go:build unix

package processor_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/handover"
	"github.com/sjawhar/envoy/internal/intake/hooks"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/intake/processor"
	"github.com/sjawhar/envoy/internal/intake/proctest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// sendFrom sends d to the receiver as a delivery of hook's, an App's webhook, with its hook
// headers, and answers the status.
func sendFrom(t *testing.T, to *intaketest.Receiver, d githubDelivery, hook hooks.Hook) int {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	request := intaketest.GitHubRequest(t, to.URL(t, delivery.GitHub), d.event, d.id, d.body, proctest.GitHubHeaders(hook))
	return intaketest.Send(t, request.WithContext(ctx))
}

// A delivery from a hook not on the hook list is logged at ERROR and counted by its hook (R12),
// and processed as any other: the rig's processors list the first example App alone, and the
// second App's delivery, stored by the receiver under its X-GitHub-Hook-ID, publishes its
// envelopes, writes one UnlistedHookLine naming its hook and its sender's id, and counts once in
// envoy_intake_unlisted_hook_deliveries_total under its hook. The control is a delivery from the
// listed App, which neither writes the line nor counts.
func TestADeliveryFromAnUnlistedHookIsLoggedAndCounted(t *testing.T) {
	t.Parallel()
	rig := stateRig(t)
	receiver := rig.StartReceiver(t, intaketest.ReceiverSetup{})
	running := rig.StartProcessor(t, proctest.ProcessorSetup{})
	listedHook, unlistedHook := proctest.FirstApp.Hook, proctest.SecondApp.Hook
	require.Equal(t, hooks.List{listedHook}, proctest.HookList(), "the rig's hook list is not the first App alone")
	listed := twoEnvelopes(t, "a1d2c3e4-0000-4000-8000-000000000b01")
	unlisted := twoEnvelopes(t, "a1d2c3e4-0000-4000-8000-000000000b02")
	requireStored(t, sendFrom(t, receiver, listed, listedHook), "the delivery from the listed hook")
	requireStored(t, sendFrom(t, receiver, unlisted, unlistedHook), "the delivery from the unlisted hook")
	awaitPublished(t, rig, append(listed.publicationIDs(t), unlisted.publicationIDs(t)...))
	awaitAcknowledged(t, rig)

	require.Equal(t, int64(1), intaketest.Count(running.Metrics, processor.UnlistedHookMetric, map[string]string{"hook": unlistedHook.ID}),
		"the delivery from the unlisted hook was not counted under its hook")
	require.Equal(t, int64(1), intaketest.Count(running.Metrics, processor.UnlistedHookMetric, nil), "a delivery from the listed hook was counted")
	lines := intaketest.LinesOf(t, rig.Logs, processor.UnlistedHookLine)
	require.Len(t, lines, 1, "one %q line:\n%s", processor.UnlistedHookLine, rig.Logs.String())
	require.Equal(t, "ERROR", lines[0]["level"], "the line is not at ERROR: %v", lines[0])
	require.Equal(t, unlistedHook.ID, lines[0]["hook"], "the line does not name the unlisted hook: %v", lines[0])
	require.Equal(t, unlisted.id, lines[0]["delivery"], "the line does not name the delivery: %v", lines[0])
}

// The processor refuses to start on a hook list it cannot sweep (R12): a repository's hook or an
// organization's, for which no sweep is built at this head, beside the configured App, and a second
// App, each refused naming the entry, both before the processor opens a store and with its stores
// provisioned. The control is the rig's processor, on the first example App alone.
func TestTheProcessorStartsOnlyOnAHookListItCanSweep(t *testing.T) {
	t.Parallel()
	client, err := bus.Connect([]string{testnats.URL(t)})
	require.NoError(t, err)
	t.Cleanup(client.Close)
	first := proctest.FirstApp.Hook
	for name, refused := range map[string]hooks.Hook{
		"a repository's hook":    {Kind: hooks.Repository, Owner: "example-org/example-repo", ID: "600000001", Profile: "intake-example-repository-hook"},
		"an organization's hook": {Kind: hooks.Organization, Owner: "example-org", ID: "700000001", Profile: "intake-example-organization-hook"},
		"a second App":           proctest.SecondApp.Hook,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			publisher := publisherFunc(func(context.Context, contracts.Envelope, func(string, bool, bool)) error { return nil })
			_, err := processor.New(processor.Config{Bus: client, Publisher: publisher, Hooks: hooks.List{first, refused}})
			require.Error(t, err, "the processor started on a list with %s", name)
			require.Contains(t, err.Error(), refused.Owner, "the refusal does not name the entry")
			require.Contains(t, err.Error(), refused.ID, "the refusal does not name the entry's webhook id")
		})
		t.Run(name+" with provisioned stores", func(t *testing.T) {
			t.Parallel()
			rig := stateRig(t)
			client, err := bus.Connect([]string{rig.URL})
			require.NoError(t, err)
			t.Cleanup(client.Close)
			publisher := publisherFunc(func(context.Context, contracts.Envelope, func(string, bool, bool)) error { return nil })
			_, err = processor.New(processor.Config{Bus: client, Publisher: publisher, Hooks: hooks.List{first, refused}})
			require.Error(t, err, "the processor started on a list with %s", name)
			require.Contains(t, err.Error(), refused.Owner, "the refusal does not name the entry")
			require.Contains(t, err.Error(), refused.ID, "the refusal does not name the entry's webhook id")
		})
	}
	t.Run("control: the first App alone", func(t *testing.T) {
		t.Parallel()
		stateRig(t).NewProcessor(t, proctest.ProcessorSetup{})
	})
}

// handOverPoll is how often the hand-over reads the stopped marker again while the processor's
// loops wait (internal/intake/handover's Await).
const handOverPoll = 5 * time.Second

// appDeliveries is a fake GitHub of the configured App's webhook deliveries: one failed delivery,
// and each redelivery request answered 202; it records each request.
type appDeliveries struct {
	server *httptest.Server
	mu     sync.Mutex
	calls  []appDeliveryCall
}

// appDeliveryCall records the hand-over read at an actual request, including a failed read rather
// than treating it as an absent record.
type appDeliveryCall struct {
	Request     string
	At          time.Time
	Taken       bool
	RecordError error
}

// sweepGUID and sweepDeliveryID are appDeliveries' failed delivery.
const (
	sweepGUID       = "a1d2c3e4-0000-4000-8000-000000000c01"
	sweepDeliveryID = "8100001"
)

func newAppDeliveries(t *testing.T, state natsgo.KeyValue, now func() time.Time, failedAt time.Time) *appDeliveries {
	t.Helper()
	fake := &appDeliveries{}
	page, err := json.Marshal([]map[string]any{{
		"id": 8100001, "guid": sweepGUID, "delivered_at": failedAt.UTC().Format(time.RFC3339), "redelivery": false,
		"status": "Invalid HTTP Response: 503", "status_code": 503, "event": "workflow_run", "action": "completed", "repository_id": 456,
	}})
	require.NoError(t, err)
	fake.server = githubtest.Serve(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		call := appDeliveryCall{Request: r.Method + " " + r.URL.Path, At: now()}
		_, call.RecordError = state.Get(handover.RecordKey)
		call.Taken = call.RecordError == nil
		fake.mu.Lock()
		fake.calls = append(fake.calls, call)
		fake.mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/app/hook/deliveries":
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			_, _ = w.Write(page)
		case r.Method == http.MethodPost && r.URL.Path == "/app/hook/deliveries/"+sweepDeliveryID+"/attempts":
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte("{}"))
		default:
			githubtest.Unexpected(t, w, r)
		}
	}})
	return fake
}

// Calls is each request the fake received, with its time and its hand-over record read.
func (f *appDeliveries) Calls() []appDeliveryCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

func requireHandoverAtRequests(t *testing.T, calls []appDeliveryCall) {
	t.Helper()
	for _, call := range calls {
		if !errors.Is(call.RecordError, natsgo.ErrKeyNotFound) {
			require.NoError(t, call.RecordError, "read %s at %s at %s", handover.RecordKey, call.Request, call.At)
		}
		require.True(t, call.Taken, "%s at %s reached GitHub with no %s: %v", call.Request, call.At, handover.RecordKey, call.RecordError)
	}
}

// The processor sweeps its hook once the hand-over lets it (R11, R12): a processor given the
// configured App's transport reads the hand-over at its start and, with no stopped marker in
// envoy_webhook_redelivery, calls GitHub not at all and writes no taken-over record while it waits.
// Once Dispatch's marker is there, its next read takes the loops over, and its sweep lists the
// App's deliveries and asks for the failed one again, writing the delivery's record through the
// processor's marked handle, so the hand-over's reader counts it as the processor's own.
func TestTheProcessorSweepsItsHookOnceTheHandOverLetsIt(t *testing.T) {
	t.Parallel()
	rig := stateRig(t)
	start := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	clock := clocktest.New(start)
	state, err := rig.JS.KeyValue(bus.IntakeStateBucket)
	require.NoError(t, err)
	github := newAppDeliveries(t, state, clock.Now, start.Add(-time.Minute))
	rig.StartProcessor(t, proctest.ProcessorSetup{Clock: clock, GitHub: github.server.Client().Transport, GitHubAPI: github.server.URL})
	// No reconcile is configured: the sweep and the change reader are the two
	// hand-over waiters. One poll timer alone could belong only to the reader.
	beforeMarker := testwait.Until(t, "the sweep and reader to wait for the hand-over, or a premature sweep request", func() ([]appDeliveryCall, bool) {
		calls := github.Calls()
		waiting := 0
		for _, at := range clock.Armed() {
			if at.Equal(start.Add(handOverPoll)) {
				waiting++
			}
		}
		return calls, len(calls) > 0 || waiting >= 2
	})
	requireHandoverAtRequests(t, beforeMarker)
	require.Empty(t, github.Calls(), "the processor swept before the hand-over")
	_, err = state.Get(handover.RecordKey)
	require.ErrorIs(t, err, natsgo.ErrKeyNotFound, "the processor wrote the taken-over record with no marker")

	redelivery, err := rig.JS.KeyValue(bus.WebhookRedeliveryBucket)
	require.NoError(t, err)
	_, err = redelivery.Put(handover.MarkerKey, []byte(`{"replica":"dispatch-example","at":"2026-12-10T09:00:01Z"}`))
	require.NoError(t, err)
	clock.Advance(handOverPoll)
	listed := testwait.Until(t, "the sweep's listing request", func() ([]appDeliveryCall, bool) {
		calls := github.Calls()
		return calls, slices.ContainsFunc(calls, func(call appDeliveryCall) bool { return call.Request == "GET /app/hook/deliveries" })
	})
	requireHandoverAtRequests(t, listed)
	// Both the summary tick and the sweep's first redelivery wait for the
	// next second: the listing GET spends the sweep's first request slot.
	redeliverAt := clock.Now().Add(time.Second)
	post := "POST /app/hook/deliveries/" + sweepDeliveryID + "/attempts"
	pacing := testwait.Until(t, "the summary tick and the first redelivery to arm, or a premature POST", func() ([]appDeliveryCall, bool) {
		calls := github.Calls()
		if slices.ContainsFunc(calls, func(call appDeliveryCall) bool { return call.Request == post }) {
			return calls, true
		}
		waiting := 0
		for _, at := range clock.Armed() {
			if at.Equal(redeliverAt) {
				waiting++
			}
		}
		return calls, waiting >= 2
	})
	requireHandoverAtRequests(t, pacing)
	for _, call := range pacing {
		require.NotEqual(t, post, call.Request, "premature POST at %s before the pacing wait ended at %s", call.At, redeliverAt)
	}
	clock.Advance(time.Second)
	redelivered := testwait.Until(t, "the sweep's redelivery request", func() ([]appDeliveryCall, bool) {
		calls := github.Calls()
		return calls, slices.ContainsFunc(calls, func(call appDeliveryCall) bool { return call.Request == post })
	})
	requireHandoverAtRequests(t, redelivered)
	for _, call := range redelivered {
		if call.Request == post {
			require.False(t, call.At.Before(redeliverAt), "premature POST at %s before the pacing wait ended at %s", call.At, redeliverAt)
		}
	}
	_, err = state.Get(handover.RecordKey)
	require.NoError(t, err, "the processor swept with no taken-over record")
	written := testwait.Until(t, "the delivery's record", func() (*natsgo.RawStreamMsg, bool) {
		msg, err := rig.JS.GetLastMsg("KV_"+bus.WebhookRedeliveryBucket, "$KV."+bus.WebhookRedeliveryBucket+".guid."+sweepGUID)
		return msg, err == nil && strings.Contains(string(msg.Data), `"attempts":1`)
	})
	require.Equal(t, bus.IntakeProcessorMark.String(), written.Header.Get(bus.WriterHeader), "the record was not written through the processor's marked handle")
}
