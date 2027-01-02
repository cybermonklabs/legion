package main

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestTheRouteCountsKeepTheirReaders(t *testing.T) {
	t.Parallel()
	const name = "browser GET /api/v1/asks/{ask_id}"
	const legacy = `{
		"requests": {
			"target_per_s": 2,
			"latency_ms": {"n": 3, "p50": 5, "p99": 5},
			"routes": {"` + name + `": {
				"count": 3, "failures": 2, "transport_errors": 1,
				"latency_ms": {"n": 3, "p50": 5, "p99": 5}, "status": {"0": 1, "200": 1, "503": 1}
			}}
		}
	}`
	var old summary
	if err := json.Unmarshal([]byte(legacy), &old); err != nil {
		t.Fatal(err)
	}
	counts := summarizeRequests([]reqRec{
		{route: name, status: 200, latency: 5 * time.Millisecond},
		{route: name, status: 503, latency: 8 * time.Millisecond},
		{route: name, transport: true, latency: 4 * time.Millisecond},
	}, requestSendSnapshot{count: 3}, 1, map[string]routeSchedule{name: {scheduled: 4, dropped: 1}}, 2, 2)
	b, err := json.Marshal(summary{Requests: counts})
	if err != nil {
		t.Fatal(err)
	}
	var current summary
	if err := json.Unmarshal(b, &current); err != nil {
		t.Fatal(err)
	}
	got := current.Requests.Routes[name]
	if got.Scheduled != 4 || got.DroppedInflightCap != 1 || got.Answered != 2 || got.TransportErrors != 1 {
		t.Fatalf("route counters: %+v", got)
	}
	table := func(s summary) string {
		var md markdown
		routesTable(&md, []stepData{{name: "one", sum: s}}, tableDefinitions[slices.IndexFunc(tableDefinitions, func(d tableDefinition) bool { return d.columns[0].header == routeHeader })])
		return md.String()
	}
	if got, want := table(current), table(old); got != want || !strings.Contains(got, "5 / 5 (2/3)") {
		t.Errorf("current table:\n%s\nlegacy table:\n%s", got, want)
	}
	clause := func(s summary) stepClause {
		return (&stepCheck{step: &curveStep{sum: s}}).routeLatencyClause()
	}
	if got, want := clause(current), clause(old); got != want {
		t.Errorf("current read-latency clause: %+v, legacy: %+v", got, want)
	}
	t.Run("a failed request counts once", func(t *testing.T) {
		for _, r := range []reqRec{{status: 503}, {status: 429}, {transport: true}, {status: 503, transport: true}} {
			r.route = name
			if got := summarizeRequests([]reqRec{r}, requestSendSnapshot{}, 0, nil, 0, 1).Routes[name].Failures; got != 1 {
				t.Errorf("status %d, transport error %t: %d failures, want 1", r.status, r.transport, got)
			}
		}
	})
	t.Run("plain and trees reconcile by server route", func(t *testing.T) {
		v := newVerdictWitness(t)
		v.mixLine(askMixName, 4320, false)
		v.mixLine(name, 4320, true)
		v.request(askMixName, askPattern, 200, 20, false, true)
		v.request(name, askPattern, 200, 40, false, true)
		if code, report := v.run("judged"); code != 0 || !strings.Contains(report, "`"+askPattern+"` | 2 | 20 | 40 | 40") {
			t.Fatalf("exit %d, want one passing row with two samples:\n%s", code, report)
		}
	})
}
