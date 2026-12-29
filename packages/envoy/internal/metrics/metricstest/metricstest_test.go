package metricstest_test

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics/metricstest"
)

// An inventory accepts bounded labels and explicitly opted-in whole labels, and refuses missing,
// duplicate or unbounded selected metrics. Maximum gauges must match their histograms' label
// schemas as sets, not declaration order. All checks use metrics registered on real registries.
func TestTheInventoryRejectsMissingOrUnboundedSeries(t *testing.T) {
	t.Parallel()
	r := metrics.New()
	paths := metrics.Label{Name: "path", Values: []string{"direct", "role"}}
	r.NewFixedHistogramWithMax("envoy_test_receipt_seconds", "Seconds from a send to its receipt", []float64{1}, nil, paths)
	r.NewFixedCounter("envoy_test_fixed_total", "A counter with no labels")
	whole := []string{"plugin", "plugin_version", "event", "hook"}
	r.NewCounter("envoy_test_hooks_total", "Hooks the test counts").Inc(
		[2]string{"plugin", "pi-envoy"}, [2]string{"plugin_version", "1.0.0"},
		[2]string{"event", "tool_result"}, [2]string{"hook", "before"})
	r.NewCounter("envoy_test_registrations_total", "Registrations the test counts").Inc([2]string{"plugin", "pi-envoy"})
	r.NewCounter("envoy_test_sessions_total", "Sessions the test counts").Inc([2]string{"session", "s-1"})
	r.NewCounter("envoy_test_uncounted_total", "A counter the test never counts")
	r.NewFixedCounter("envoy_test_twice_total", "A counter the test registers twice")
	r.NewFixedCounter("envoy_test_twice_total", "A counter the test registers twice")
	r.NewFixedHistogram("envoy_test_unwatched_seconds", "A histogram with no maximum gauge", []float64{1}, paths)
	r.NewFixedHistogram("envoy_test_body_bytes", "A histogram whose maximum is a counter", []float64{1}, paths)
	r.NewFixedCounter("envoy_test_body_bytes_max", "A counter named as a maximum gauge", paths)
	r.NewFixedHistogram("envoy_test_stored_bytes", "A histogram whose maximum has another list", []float64{1},
		metrics.Label{Name: "family", Values: []string{"session"}})
	r.NewFixedGauge("envoy_test_stored_bytes_max", "A maximum gauge over another list",
		metrics.Label{Name: "family", Values: []string{"role"}})
	r.NewFixedHistogramWithMax("envoy_test_twice_seconds", "A histogram registered twice", []float64{1}, nil)
	r.NewFixedHistogramWithMax("envoy_test_twice_seconds", "A histogram registered twice", []float64{1}, nil)
	r.NewFixedHistogram("envoy_test_twice_max_seconds", "A histogram with two maximum gauges", []float64{1})
	r.NewFixedGauge("envoy_test_twice_max_seconds_max", "A maximum gauge registered twice")
	r.NewFixedGauge("envoy_test_twice_max_seconds_max", "A maximum gauge registered twice")
	r.NewHistogram("envoy_test_not_fixed_seconds", "A dynamic histogram with no samples", []float64{1})
	r.NewGauge("envoy_test_not_fixed_seconds_max", "A fixed maximum gauge with no labels")
	r.NewHistogram("envoy_test_dynamic_seconds", "A histogram with dynamic labels", []float64{1}).Observe(1,
		[2]string{"plugin", "pi-envoy"}, [2]string{"event", "tool_result"})
	r.NewGaugeSetFunc("envoy_test_dynamic_seconds_max", "A maximum gauge with the same dynamic labels",
		func() []metrics.GaugeSample {
			return []metrics.GaugeSample{{
				Labels: [][2]string{{"event", "tool_result"}, {"plugin", "pi-envoy"}},
				Value:  1,
			}}
		})

	if err := metricstest.CheckLabels(r,
		metricstest.Row{Name: "envoy_test_receipt_seconds"},
		metricstest.Row{Name: "envoy_test_receipt_seconds_max"},
		metricstest.Row{Name: "envoy_test_registrations_total", Whole: []string{"plugin"}},
		metricstest.Row{Name: "envoy_test_hooks_total", Whole: whole},
		metricstest.Row{Name: "envoy_test_fixed_total"},
	); err != nil {
		t.Errorf("the label inventory of series that keep its rule fails:\n%v", err)
	}
	if err := metricstest.CheckMaxGauges(r, "envoy_test_receipt_seconds", "envoy_test_dynamic_seconds"); err != nil {
		t.Errorf("the maximum inventory of a histogram beside its maximum gauge fails:\n%v", err)
	}

	for _, tc := range []struct {
		name string
		err  error
	}{
		{"a series the registry does not serve",
			metricstest.CheckLabels(r, metricstest.Row{Name: "envoy_test_absent_total"})},
		{"a series the registry serves twice",
			metricstest.CheckLabels(r, metricstest.Row{Name: "envoy_test_twice_total"})},
		{"a series the inventory selects twice",
			metricstest.CheckLabels(r, metricstest.Row{Name: "envoy_test_receipt_seconds"}, metricstest.Row{Name: "envoy_test_receipt_seconds"})},
		{"a label with no list that its row does not keep whole",
			metricstest.CheckLabels(r, metricstest.Row{Name: "envoy_test_sessions_total", Whole: []string{"plugin"}})},
		{"a forbidden whole label carried by a real sample",
			metricstest.CheckLabels(r, metricstest.Row{Name: "envoy_test_sessions_total", Whole: []string{"session"}})},
		{"an unknown whole label",
			metricstest.CheckLabels(r, metricstest.Row{Name: "envoy_test_registrations_total", Whole: []string{"plugin", "unknown"}})},
		{"a whole label of a series with no sample",
			metricstest.CheckLabels(r, metricstest.Row{Name: "envoy_test_uncounted_total", Whole: []string{"plugin"}})},
		{"a series that is not fixed whose row keeps no label whole",
			metricstest.CheckLabels(r, metricstest.Row{Name: "envoy_test_uncounted_total"})},
		{"a histogram the registry does not serve",
			metricstest.CheckMaxGauges(r, "envoy_test_absent_seconds")},
		{"a histogram the registry serves twice",
			metricstest.CheckMaxGauges(r, "envoy_test_twice_seconds")},
		{"a histogram the inventory selects twice",
			metricstest.CheckMaxGauges(r, "envoy_test_receipt_seconds", "envoy_test_receipt_seconds")},
		{"a histogram with no maximum gauge",
			metricstest.CheckMaxGauges(r, "envoy_test_unwatched_seconds")},
		{"a histogram whose maximum is no gauge",
			metricstest.CheckMaxGauges(r, "envoy_test_body_bytes")},
		{"a histogram whose maximum gauge is registered twice",
			metricstest.CheckMaxGauges(r, "envoy_test_twice_max_seconds")},
		{"a histogram whose maximum gauge has another list",
			metricstest.CheckMaxGauges(r, "envoy_test_stored_bytes")},
		{"a dynamic histogram with a fixed maximum gauge",
			metricstest.CheckMaxGauges(r, "envoy_test_not_fixed_seconds")},
		{"a maximum inventory's series that is no histogram",
			metricstest.CheckMaxGauges(r, "envoy_test_registrations_total")},
	} {
		if tc.err == nil {
			t.Errorf("%s: the inventory accepted invalid series", tc.name)
		}
	}

	for i, name := range whole {
		optedIn := append([]string{}, whole[:i]...)
		optedIn = append(optedIn, whole[i+1:]...)
		if err := metricstest.CheckLabels(r, metricstest.Row{Name: "envoy_test_hooks_total", Whole: optedIn}); err == nil {
			t.Errorf("the inventory accepted whole label %q without its row's opt-in", name)
		}
	}

	for _, tc := range []struct {
		name      string
		histogram []metrics.Label
		maximum   []metrics.Label
		accept    bool
	}{
		{
			name: "equal schemas in different label and value order",
			histogram: []metrics.Label{
				paths,
				{Name: "family", Values: []string{"session", "role"}},
			},
			maximum: []metrics.Label{
				{Name: "family", Values: []string{metrics.Other, "role", "session"}},
				{Name: "path", Values: []string{"role", metrics.Other, "direct"}},
			},
			accept: true,
		},
		{
			name:      "a maximum missing a label",
			histogram: []metrics.Label{paths},
		},
		{
			name:      "a maximum with an extra label",
			histogram: []metrics.Label{paths},
			maximum:   []metrics.Label{paths, {Name: "family", Values: []string{"session"}}},
		},
		{
			name:      "a maximum with another label name",
			histogram: []metrics.Label{paths},
			maximum:   []metrics.Label{{Name: "family", Values: []string{"direct", "role"}}},
		},
		{
			name:      "a maximum missing a value",
			histogram: []metrics.Label{paths},
			maximum:   []metrics.Label{{Name: "path", Values: []string{"direct"}}},
		},
		{
			name:      "a maximum with an extra value",
			histogram: []metrics.Label{paths},
			maximum:   []metrics.Label{{Name: "path", Values: []string{"direct", "role", "broadcast"}}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := metrics.New()
			r.NewFixedHistogram("envoy_test_schema_seconds", "A histogram whose label schema is checked", []float64{1}, tc.histogram...)
			r.NewFixedGauge("envoy_test_schema_seconds_max", "Its maximum gauge", tc.maximum...)
			err := metricstest.CheckMaxGauges(r, "envoy_test_schema_seconds")
			if (err == nil) != tc.accept {
				t.Errorf("the maximum inventory returned %v; want acceptance %t", err, tc.accept)
			}
		})
	}
}
