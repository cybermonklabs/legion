//go:build natslive

package fanouttest_test

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/service"
	"github.com/sjawhar/envoy/internal/fanout/turnon"
	"github.com/sjawhar/envoy/internal/metrics"
)

// instances are the samples' instances, by value, sorted by instance.
func instances(samples []turnon.Sample) map[string]float64 {
	got := map[string]float64{}
	for _, s := range samples {
		got[s.Labels["instance"]] = s.Value
	}
	return got
}

// ScrapeTarget answers the selectors the turn-on read sends from each kind of target: fan-out's
// /metrics handler, a role stand-in's registry and a listener's /metrics over HTTP, and a planted
// listener target at 0 and one with no such series each as planted.
func TestScrapeTargetAnswersTheSelectors(t *testing.T) {
	t.Parallel()
	const release = "hub-a"
	fanout := metrics.New()
	fanout.NewGauge(service.MarksOnObjectSeries, "the marks-on object").Set(1)
	fanout.NewGaugeSetFunc(service.EndsLagSeries, "the lag on ends", func() []metrics.GaugeSample {
		return []metrics.GaugeSample{{Labels: [][2]string{{"partition", "0"}}, Value: 0}, {Labels: [][2]string{{"partition", "1"}}, Value: 7}}
	})
	roles := metrics.New()
	roles.NewGauge(turnon.RolesReadySeries, "ready").Set(1)
	roles.NewGauge(turnon.RolesLegacySeries, "legacy roles")
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("# TYPE " + turnon.ListenerPrivateSeries + " gauge\n" + turnon.ListenerPrivateSeries + " 1\n"))
	}))
	t.Cleanup(listener.Close)
	gone := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(gone.Close)
	scrape := fanouttest.NewScrapeTarget(fanouttest.ScrapeTargetOptions{
		Release: release,
		Fanout:  []http.Handler{fanout.Handler()},
		Roles:   []http.Handler{roles.Handler()},
		Listeners: []fanouttest.ListenerTarget{
			{URL: listener.URL + "/metrics"},
			{Planted: fanouttest.ListenerAtZero},
			{Planted: fanouttest.ListenerWithoutSeries},
			{URL: gone.URL + "/metrics"},
		},
	})
	selectLabels := func(name, job string) map[string]float64 {
		t.Helper()
		samples, err := scrape.Select(t.Context(), turnon.Selector{Name: name, Labels: map[string]string{"job": job}})
		if err != nil {
			t.Fatalf("Select %s of %s: %v", name, job, err)
		}
		for _, s := range samples {
			if s.Labels["job"] != job || s.Labels["__name__"] != name {
				t.Errorf("Select %s of %s answered %v", name, job, s.Labels)
			}
		}
		return instances(samples)
	}
	fanoutJob, rolesJob, listenerJob := turnon.FanoutJob(release), turnon.RolesJob(release), turnon.ListenerJobs(release)[0]
	for _, row := range []struct {
		name, job string
		want      map[string]float64
	}{
		{"up", fanoutJob, map[string]float64{fanoutJob + "-0:8090": 1}},
		{service.MarksOnObjectSeries, fanoutJob, map[string]float64{fanoutJob + "-0:8090": 1}},
		{"up", rolesJob, map[string]float64{rolesJob + "-0:9090": 1}},
		{turnon.RolesReadySeries, rolesJob, map[string]float64{rolesJob + "-0:9090": 1}},
		{turnon.RolesLegacySeries, rolesJob, map[string]float64{rolesJob + "-0:9090": 0}},
		{"up", listenerJob, map[string]float64{listenerJob + "-0:9020": 1, listenerJob + "-1:9020": 1, listenerJob + "-2:9020": 1, listenerJob + "-3:9020": 0}},
		{turnon.ListenerPrivateSeries, listenerJob, map[string]float64{listenerJob + "-0:9020": 1, listenerJob + "-1:9020": 0}},
	} {
		if got := selectLabels(row.name, row.job); !reflect.DeepEqual(got, row.want) {
			t.Errorf("%s of %s = %v, want %v", row.name, row.job, got, row.want)
		}
	}
	lag, err := scrape.Select(t.Context(), turnon.Selector{Name: service.EndsLagSeries, Labels: map[string]string{"job": fanoutJob, "partition": "1"}})
	if err != nil || len(lag) != 1 || lag[0].Value != 7 {
		t.Errorf("the lag of partition 1 = %+v, %v; want one sample at 7", lag, err)
	}
	legacy, err := scrape.Select(t.Context(), turnon.Selector{Name: turnon.RolesLegacySeries})
	if err != nil || len(legacy) != 1 || legacy[0].Labels["job"] != rolesJob {
		t.Errorf("the legacy roles with no job = %+v, %v; want the role stand-in's", legacy, err)
	}
}

// PolicyStore holds, from the rules file, one enabled policy with an enabled channel for each
// policy the turn-on read requires, and a test's change or removal of one.
func TestPolicyStoreHoldsTheRules(t *testing.T) {
	t.Parallel()
	store := fanouttest.NewPolicyStore(t, filepath.Join("..", "..", "..", "alerts", "delivery.rules.yaml"))
	for _, name := range turnon.PolicyNames() {
		policies, err := store.Policies(t.Context(), name)
		if err != nil || len(policies) != 1 || !policies[0].Enabled || policies[0].DisplayName != name || len(policies[0].Channels) != 1 || !policies[0].Channels[0].Enabled {
			t.Errorf("Policies(%s) = %+v, %v; want one enabled policy with one enabled channel", name, policies, err)
		}
	}
	if policies, _ := store.Policies(t.Context(), "envoy_registration_refused"); len(policies) != 0 {
		t.Errorf("a rule the owner marks does not answer has the policies %+v", policies)
	}
	store.Change("envoy_marks_guard_failing", func(p *turnon.Policy) { p.Enabled = false })
	store.Remove("envoy_marks_fanout_lag")
	if policies, _ := store.Policies(t.Context(), "envoy_marks_guard_failing"); len(policies) != 1 || policies[0].Enabled {
		t.Errorf("the changed policy is %+v, want disabled", policies)
	}
	if policies, _ := store.Policies(t.Context(), "envoy_marks_fanout_lag"); len(policies) != 0 {
		t.Errorf("the removed policy is %+v, want none", policies)
	}
	if !slices.Contains(turnon.PolicyNames(), turnon.FanoutTargetDownPolicy) {
		t.Errorf("the read requires no %s", turnon.FanoutTargetDownPolicy)
	}
}
