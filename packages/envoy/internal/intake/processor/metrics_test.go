//go:build unix

package processor_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/intake/github"
	"github.com/sjawhar/envoy/internal/intake/handover"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/intake/processor"
	"github.com/sjawhar/envoy/internal/intake/proctest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

// specMetrics is each metric of the processor's rows of the spec's "Names a reader needs", with
// its labels, as the spec spells them.
var specMetrics = map[string][]string{
	"envoy_intake_processed_total":                {"route", "outcome"},
	"envoy_intake_held_deliveries":                {"route", "reason"},
	"envoy_intake_held_retry_lag_seconds":         {"route"},
	"envoy_intake_late_copies_total":              {"hook"},
	"envoy_intake_unlisted_hook_deliveries_total": {"hook"},
	"envoy_intake_grant_refusals_total":           {"entry"},
	"envoy_intake_store_full_refusals_total":      {"store"},
	"envoy_intake_ci_gaps_total":                  {"hook", "reason"},
	"envoy_intake_ci_published_total":             {"kind"},
	"envoy_intake_ci_pending_copies":              nil,
	"envoy_intake_github_calls_total":             {"call", "answer"},
	"envoy_intake_github_grant_refusals_total":    {"reason"},
	"envoy_intake_handover_conflicts_total":       {"bucket"},
	"envoy_intake_handover_blind_starts_total":    nil,
}

// listenerMetrics are the metrics the processor keeps under the listener's names, with their
// labels: the summary loop's gauge of the records a head-gated listener left unsettled.
var listenerMetrics = map[string][]string{
	"envoy_ci_legacy_records_held": nil,
}

// exposition is each metric registry serves on /metrics, with the label names of each of its
// series, each series' names sorted.
func exposition(t *testing.T, registry *metrics.Registry) map[string][][]string {
	t.Helper()
	answer := httptest.NewRecorder()
	registry.Handler().ServeHTTP(answer, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	series := map[string][][]string{}
	for line := range strings.Lines(answer.Body.String()) {
		line = strings.TrimSuffix(line, "\n")
		if name, ok := strings.CutPrefix(line, "# HELP "); ok {
			name, _, _ = strings.Cut(name, " ")
			if _, seen := series[name]; !seen {
				series[name] = nil
			}
			continue
		}
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name, rest, labelled := strings.Cut(line, "{")
		if !labelled {
			name, _, _ = strings.Cut(line, " ")
			series[name] = append(series[name], []string{})
			continue
		}
		var labels []string
		for rest != "" && rest[0] != '}' {
			key, value, ok := strings.Cut(rest, "=")
			require.True(t, ok, "a series of %s whose labels do not read: %s", name, line)
			quoted, err := strconv.QuotedPrefix(value)
			require.NoError(t, err, "a series of %s whose labels do not read: %s", name, line)
			labels = append(labels, key)
			rest = strings.TrimPrefix(value[len(quoted):], ",")
		}
		slices.Sort(labels)
		series[name] = append(series[name], labels)
	}
	return series
}

// refusingDelivery is a ProcessorSetup's publisher that refuses for good each envelope of the
// delivery of id, as NATS refuses a subject or a size for good, and publishes every other.
func refusingDelivery(id string) func(processor.Publisher) processor.Publisher {
	return func(under processor.Publisher) processor.Publisher {
		return publisherFunc(func(ctx context.Context, item contracts.Envelope, published func(string, bool, bool)) error {
			if strings.Contains(item.DedupeKey, id) {
				return fmt.Errorf("%w: the envelope's subject is one the grant refuses", bus.ErrRefused)
			}
			return under.PublishEachWithin(ctx, item, published)
		})
	}
}

// publisherFunc is a processor.Publisher of a function.
type publisherFunc func(ctx context.Context, item contracts.Envelope, published func(string, bool, bool)) error

func (f publisherFunc) PublishEachWithin(ctx context.Context, item contracts.Envelope, published func(string, bool, bool)) error {
	return f(ctx, item, published)
}

// The processor's metrics have the names and the labels the spec gives (Design, "Names a reader
// needs"): processors are made to count each labelled metric at least once, one taking every
// copy more than 72 hours after it was stored, processing a delivery of each route and one from a
// hook not on its hook list, publishing a CI-lane observation, counting a CI gap and holding a
// delivery whose envelope NATS refuses for good, another meeting a full held bucket, one sweeping
// the configured App's hook through a stand-in GitHub once the stopped marker hands the loops over,
// whose hand-over reader then counts a change of envoy_ci_state that no intake processor or
// Dispatch fallback marked, and one whose Cipher refuses its App entry's grant and whose covered
// list names an account its installations do not. Each metric the processors register under
// envoy_intake_ is a row of the spec, each of its series carries exactly the row's labels, and
// each row of the spec is registered. The processor's one metric under the listener's name keeps
// the listener's.
func TestEveryProcessorMetricHasTheNameAndLabelsTheSpecGives(t *testing.T) {
	t.Parallel()
	rig := stateRig(t)
	receiver := rig.StartReceiver(t, intaketest.ReceiverSetup{})
	heldID := "a1d2c3e4-0000-4000-8000-000000000a01"
	late := clocktest.New(time.Now().Add(processor.LateCopyAge + time.Hour))
	counting := rig.StartProcessor(t, proctest.ProcessorSetup{Clock: late, Publisher: refusingDelivery(heldID)})
	sendAndAwait(t, rig, receiver, ciDelivery(t, "a1d2c3e4-0000-4000-8000-000000000a02"))
	sendAndAwait(t, rig, receiver, refusedProjection(t, "a1d2c3e4-0000-4000-8000-000000000a03"))
	sendAndAwait(t, rig, receiver, twoEnvelopes(t, heldID))
	requireStored(t, sendFrom(t, receiver, twoEnvelopes(t, "a1d2c3e4-0000-4000-8000-000000000a05"), proctest.SecondApp.Hook), "the delivery from a hook not on the list")
	require.Equal(t, 200, sendSlack(t, receiver, slackBody(t, "Ev-every-metric"), time.Now()))
	awaitAcknowledged(t, rig)
	require.Len(t, rig.HeldKeys(t), 1, "the delivery refused for good was not held")

	// A full held bucket, on an account of a subtest's own.
	var full *metrics.Registry
	t.Run("a full held bucket", func(t *testing.T) {
		fullRig := stateRig(t, intaketest.HeldLimit(1<<10))
		running := fullRig.StartProcessor(t, proctest.ProcessorSetup{Publisher: refusedForGood})
		requireStored(t, send(t, fullRig.StartReceiver(t, intaketest.ReceiverSetup{}), twoEnvelopes(t, "a1d2c3e4-0000-4000-8000-000000000a04")), "the delivery the full held bucket refuses")
		testwait.Until(t, "a write the full held bucket refused counted", func() (int64, bool) {
			n := intaketest.Count(running.Metrics, processor.StoreFullMetric, map[string]string{"store": bus.IntakeHeldBucket})
			return n, n >= 1
		})
		full = running.Metrics
	})

	// The GitHub calls and the grants, on an account of a subtest's own.
	var calls, grants *metrics.Registry
	t.Run("GitHub calls and grants", func(t *testing.T) {
		githubRig := stateRig(t)
		redelivery, err := githubRig.JS.KeyValue(bus.WebhookRedeliveryBucket)
		require.NoError(t, err)
		_, err = redelivery.Put(handover.MarkerKey, []byte(`{"replica":"dispatch-example","at":"`+time.Now().UTC().Format(time.RFC3339)+`"}`))
		require.NoError(t, err)
		state, err := githubRig.JS.KeyValue(bus.IntakeStateBucket)
		require.NoError(t, err)
		fake := newAppDeliveries(t, state, time.Now, time.Now().Add(-time.Minute))
		sweeping := githubRig.StartProcessor(t, proctest.ProcessorSetup{Holder: "sweeping", GitHub: fake.server.Client().Transport, GitHubAPI: fake.server.URL})
		testwait.Until(t, "the sweep's GitHub call counted", func() (int64, bool) {
			n := intaketest.Count(sweeping.Metrics, github.CallsMetric, map[string]string{"call": github.CallSweep, "answer": "200"})
			return n, n >= 1
		})
		// The sweep runs, so the hand-over's record and the reader's first cursors are written:
		// a write of a replica outside intake mode, with no mark, is a conflict the reader counts.
		ciState, err := githubRig.JS.KeyValue(bus.CIStateBucket)
		require.NoError(t, err)
		_, err = ciState.Put("acme.widgets.pr7.abcdef", []byte(`{"checks":{}}`))
		require.NoError(t, err)
		testwait.Until(t, "the unmarked write counted under envoy_ci_state", func() (int64, bool) {
			n := intaketest.Count(sweeping.Metrics, handover.ConflictsMetric, map[string]string{"bucket": bus.CIStateBucket})
			return n, n >= 1
		})
		refusing := githubRig.StartProcessor(t, proctest.ProcessorSetup{
			Holder: "refused", Cipher: refusingCipher(t), Installations: map[string]string{"acme": "1"},
			ReadProfile: proctest.ExampleReadProfile, Covered: func(context.Context) ([]string, error) { return []string{"nobody/thing"}, nil },
		})
		testwait.Until(t, "the refused grant and the uncovered repository counted", func() (int64, bool) {
			refused := intaketest.Count(refusing.Metrics, github.GrantRefusalsMetric, map[string]string{"entry": proctest.FirstApp.Hook.Profile})
			missing := intaketest.Count(refusing.Metrics, github.ReadGrantRefusalsMetric, map[string]string{"reason": github.ReasonNoInstallation})
			return refused + missing, refused >= 1 && missing >= 1
		})
		calls, grants = sweeping.Metrics, refusing.Metrics
	})

	registered := exposition(t, counting.Metrics)
	for _, other := range []*metrics.Registry{full, calls, grants} {
		for name, series := range exposition(t, other) {
			registered[name] = append(registered[name], series...)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(registered)) {
		labels, spec := specMetrics[name]
		if !spec {
			labels, spec = listenerMetrics[name]
		}
		if !spec {
			t.Errorf("the processor registers %s, which is no metric of the spec's processor rows", name)
			continue
		}
		want := slices.Sorted(slices.Values(labels))
		if want == nil {
			want = []string{}
		}
		if len(labels) > 0 && len(registered[name]) == 0 {
			t.Errorf("%s counted nothing, so its labels were not read", name)
		}
		for _, series := range registered[name] {
			require.Equal(t, want, series, "a series of %s carries labels other than the spec's", name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(specMetrics)) {
		if _, ok := registered[name]; !ok {
			t.Errorf("the processor does not register %s, a metric of the spec's processor rows", name)
		}
	}
	for _, name := range []string{"envoy_intake_held_retry_lag_seconds", "envoy_intake_ci_published_total", "envoy_intake_ci_pending_copies", "envoy_intake_ci_gaps_total", "envoy_intake_store_full_refusals_total", "envoy_intake_held_deliveries", "envoy_intake_processed_total", "envoy_intake_late_copies_total", "envoy_intake_unlisted_hook_deliveries_total", github.CallsMetric, github.GrantRefusalsMetric, github.ReadGrantRefusalsMetric, handover.ConflictsMetric, handover.BlindStartsMetric} {
		require.Contains(t, registered, name)
	}
}

// refusingCipher is a route to a broker that refuses each grant request, as a broker whose store
// holds no secret of the entry asked for does (UNKNOWN_SECRET), and lists no live grant.
func refusingCipher(t *testing.T) *github.Cipher {
	t.Helper()
	broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/requests":
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"code":"UNKNOWN_SECRET","error":"no secret of that name"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/enrollments/self":
			_, _ = w.Write([]byte(`{"enrollment_id":"enr-metrics","kind":"pod","lease_expires_at":"2026-12-10T10:00:00Z","grants":[]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(broker.Close)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	return github.NewCipher(cipheraddr.New(broker.URL), &cipherclient.KeySigner{Key: key, EnrollmentID: "enr-metrics"}, "enr-metrics")
}
