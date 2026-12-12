package listenertest_test

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/metrics"
)

func apiEvidence(t *testing.T) string {
	t.Helper()
	registry := metrics.New()
	process := metrics.NewProcessIdentity()
	metrics.RegisterProcessLifetime(registry, process)
	bank := bus.NewJetStreamAPIBank(process)
	bank.Register(registry)
	bank.SDKAttempt("$JS.API.STREAM.INFO.example")
	return string(registry.Text(listenertest.APIMetricNames...))
}

func TestAPICutsRejectMissingInvalidAndIncoherentEvidence(t *testing.T) {
	t.Parallel()
	body := apiEvidence(t)
	if _, err := listenertest.ReadAPICut(body); err != nil {
		t.Fatalf("native bank cut rejected: %v", err)
	}
	mutateLine := func(match string, replacement func(string) string) string {
		var result strings.Builder
		for line := range strings.Lines(body) {
			if strings.HasPrefix(line, match) {
				line = replacement(line)
			}
			result.WriteString(line)
			result.WriteByte('\n')
		}
		return result.String()
	}
	for name, invalid := range map[string]string{
		"missing balance":            mutateLine(`envoy_jetstream_api_unresolved_balance{family="STREAM.INFO"}`, func(string) string { return "" }),
		"negative balance":           mutateLine(`envoy_jetstream_api_unresolved_balance{family="STREAM.INFO"}`, func(line string) string { name, _, _ := strings.Cut(line, " "); return name + " -1" }),
		"incoherent balance":         mutateLine(`envoy_jetstream_api_unresolved_balance{family="STREAM.INFO"}`, func(line string) string { name, _, _ := strings.Cut(line, " "); return name + " 0" }),
		"invalid marker":             mutateLine("envoy_jetstream_api_cut_valid ", func(string) string { return "envoy_jetstream_api_cut_valid 0" }),
		"missing marker":             mutateLine("envoy_jetstream_api_cut_valid ", func(string) string { return "" }),
		"not a number":               mutateLine("envoy_jetstream_api_cut_timestamp_seconds ", func(string) string { return "envoy_jetstream_api_cut_timestamp_seconds NaN" }),
		"infinite start":             mutateLine("envoy_jetstream_api_lifetime_start_seconds ", func(string) string { return "envoy_jetstream_api_lifetime_start_seconds +Inf" }),
		"before start":               mutateLine("envoy_jetstream_api_cut_timestamp_seconds ", func(string) string { return "envoy_jetstream_api_cut_timestamp_seconds 1" }),
		"missing lifetime part":      mutateLine(`envoy_jetstream_api_lifetime_id{part="2"}`, func(string) string { return "" }),
		"out of range lifetime part": mutateLine(`envoy_jetstream_api_lifetime_id{part="2"}`, func(line string) string { name, _, _ := strings.Cut(line, " "); return name + " 4294967296" }),
		"counter overflow":           mutateLine(`envoy_jetstream_api_attempts_total{`, func(line string) string { name, _, _ := strings.Cut(line, " "); return name + " 18446744073709551616" }),
		"fractional count":           mutateLine(`envoy_jetstream_api_attempts_total{`, func(line string) string { name, _, _ := strings.Cut(line, " "); return name + " 1.5" }),
		"duplicate marker":           body + "\nenvoy_jetstream_api_cut_valid 1\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := listenertest.ReadAPICut(invalid); err == nil {
				t.Fatalf("accepted %s endpoint", name)
			}
		})
	}
}

func TestAPIIntervalsRejectMissingCutsChangedLifetimesAndDecreasedSubcounts(t *testing.T) {
	t.Parallel()
	closing := listenertest.MustAPICut(t, apiEvidence(t))
	opening := listenertest.APIAtStart(closing)
	if _, err := listenertest.APIInterval(opening, closing); err != nil {
		t.Fatal(err)
	}
	if _, err := listenertest.APIInterval(opening, listenertest.APICut{}); err == nil {
		t.Fatal("missing closing endpoint reported complete")
	}
	other := closing
	other.Lifetime[0]++
	if _, err := listenertest.APIInterval(opening, other); err == nil {
		t.Fatal("different lifetimes joined")
	}
	opening.Events["R STREAM.INFO sdk none none"] = 1
	if _, err := listenertest.APIInterval(opening, closing); err == nil {
		t.Fatal("decreased answer-code subcount reported complete")
	}
}
