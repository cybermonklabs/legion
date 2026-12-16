package budget

import (
	"slices"

	"github.com/prometheus/client_golang/prometheus"
)

type metrics struct {
	answers, upstream, merged, refusals, mints *prometheus.CounterVec
	used, limit, degraded                      *prometheus.GaugeVec
}

func newMetrics(reg prometheus.Registerer) *metrics {
	counter := []string{"installation", "resource", "reset_minute"}
	m := &metrics{
		answers: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "github_gateway_answers_total",
			Help: "Answers the gateway gave its callers, by where each came from.",
		}, []string{"installation", "route", "source", "caller_kind", "profile", "status_class"}),
		upstream: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "github_gateway_upstream_total",
			Help: "Requests the gateway made to GitHub, by the counter each moved and whether it was charged.",
		}, slices.Concat(counter, []string{"route", "caller_kind", "profile", "charged"})),
		merged: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "github_gateway_merged_total",
			Help: "Callers answered by another caller's identical request in flight.",
		}, []string{"route"}),
		refusals: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "github_gateway_refusals_total",
			Help: "Refusals the gateway made itself, by code.",
		}, []string{"code"}),
		mints: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "github_gateway_token_mints_total",
			Help: "Tokens the gateway minted, by kind.",
		}, []string{"kind"}),
		used: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "github_gateway_budget_used",
			Help: "Requests GitHub counted in a counter's live window, by the minute of the hour it resets.",
		}, counter),
		limit: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "github_gateway_budget_limit",
			Help: "The limit of a counter's live window, by the minute of the hour it resets.",
		}, counter),
		degraded: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "github_gateway_degraded",
			Help: "1 while a part the gateway relies on is unreachable.",
		}, []string{"part"}),
	}
	if reg != nil {
		reg.MustRegister(m.answers, m.upstream, m.merged, m.refusals, m.mints, m.used, m.limit, m.degraded)
	}
	return m
}
