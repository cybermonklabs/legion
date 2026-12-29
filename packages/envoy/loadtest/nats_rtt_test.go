package main

import (
	"strings"
	"testing"
	"time"
)

func TestSharedRunRTTRejectsTheHTTPPath(t *testing.T) {
	t.Parallel()
	good := natsRTTRecord{Path: "dispatch-to-nats", Source: "dispatch-pod", Target: "nats://nats.test.svc:4222", Proxy: "127.0.0.1:14222", ProductionSource: "production PING/PONG reading", ProductionRTTMS: 10, AddedRTTMS: 9,
		DispatchTargets: "nats://nats.test.svc:4222", DispatchProxy: "127.0.0.1:14222", ShaperListen: "127.0.0.1:14222", ActiveConnections: 1, ExpectedAddedRTTMS: 9, DirectSamplesMS: []float64{1, 1, 1}, At: winStart, SamplesMS: []float64{10, 10, 10}, RouteChecked: true, Connections: 2}
	for _, c := range []struct {
		name   string
		change func(*natsRTTRecord)
		want   measureState
	}{
		{name: "direct route", want: measurePass},
		{name: "listener HTTP", change: func(r *natsRTTRecord) { r.Path = "dispatch-to-listener" }, want: measureUnmeasured},
		{name: "no production reading", change: func(r *natsRTTRecord) { r.ProductionSource = "" }, want: measureUnmeasured},
		{name: "route not read back", change: func(r *natsRTTRecord) { r.RouteChecked = false }, want: measureUnmeasured},
		{name: "no connection through proxy", change: func(r *natsRTTRecord) { r.Connections = 0 }, want: measureUnmeasured},
		{name: "wrong source context", change: func(r *natsRTTRecord) { r.Source = "runner" }, want: measureUnmeasured},
		{name: "missing samples", change: func(r *natsRTTRecord) { r.SamplesMS = nil }, want: measureUnmeasured},
		{name: "wrong latency", change: func(r *natsRTTRecord) { r.SamplesMS = []float64{1, 1, 1} }, want: measureFail},
		{name: "no time", change: func(r *natsRTTRecord) { r.At = time.Time{} }, want: measureUnmeasured},
		{name: "only an old probe connection", change: func(r *natsRTTRecord) { r.ActiveConnections = 0 }, want: measureUnmeasured},
		{name: "shaper listens elsewhere", change: func(r *natsRTTRecord) { r.ShaperListen = "127.0.0.1:19999" }, want: measureUnmeasured},
		{name: "no direct baseline", change: func(r *natsRTTRecord) { r.DirectSamplesMS = nil }, want: measureUnmeasured},
		{name: "wrong added delay", change: func(r *natsRTTRecord) { r.AddedRTTMS = 0 }, want: measureFail},
		{name: "no observed added delay", change: func(r *natsRTTRecord) { r.DirectSamplesMS = []float64{10, 10, 10} }, want: measureFail},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := good
			if c.change != nil {
				c.change(&r)
			}
			m := natsRTTMeasure(&r)
			if m.State != c.want || m.Gated {
				t.Errorf("RTT = %+v, want reported %s", m, c.want)
			}
			if c.want == measureUnmeasured && m.Value != nil {
				t.Errorf("unmeasured RTT has value %v", m.Value)
			}
		})
	}
}

func TestSharedRunRTTRefusesInvalidEndpointBeforeDial(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		{"-target", "http://listener:9020", "-out", "/unused"},
		{"-target", "nats://nats:4222", "-samples", "0", "-out", "/unused"},
		{"-target", "nats://user:password@nats:4222", "-out", "/unused"},
	} {
		if err := runNATSRTT(args); err == nil {
			t.Errorf("nats-rtt %v accepted invalid input", args)
		}
	}
}

func TestSharedRunRTTRequiresEveryPodAtBothEdges(t *testing.T) {
	t.Parallel()
	readings := []natsRTTRecord{{Pod: "dispatch-1", Phase: "before"}, {Pod: "dispatch-2", Phase: "after"}}
	for _, m := range natsRTTMeasures(readings) {
		if m.State != measureUnmeasured || m.Value != nil {
			t.Errorf("missing pod/phase qualified RTT: %+v", m)
		}
	}
}

func TestSharedRunRTTRejectsAFallingShaperCounter(t *testing.T) {
	t.Parallel()
	var records []natsRTTRecord
	for i, phase := range []string{"before", "load", "after"} {
		records = append(records, natsRTTRecord{Path: "dispatch-to-nats", Source: "dispatch-pod", Pod: "dispatch-1", Phase: phase,
			Target: "nats://nats.test.svc:4222", Proxy: "127.0.0.1:14222", ProductionSource: "PING/PONG reading", ProductionRTTMS: 10, AddedRTTMS: 9,
			DispatchTargets: "nats://nats.test.svc:4222", DispatchProxy: "127.0.0.1:14222", ShaperListen: "127.0.0.1:14222", ActiveConnections: 1,
			ExpectedAddedRTTMS: 9, DirectSamplesMS: []float64{1}, At: winStart.Add(time.Duration(i) * time.Second), SamplesMS: []float64{10}, RouteChecked: true, Connections: 10 + i})
	}
	for _, m := range natsRTTMeasures(records) {
		if m.State != measurePass || m.Value == nil {
			t.Fatalf("complete point samples were refused before the counter fell: %+v", m)
		}
	}
	records[1].Connections = 9
	for _, m := range natsRTTMeasures(records) {
		if m.State != measureUnmeasured || m.Value != nil || !strings.Contains(m.Reason, "shaper connection counter fell") {
			t.Fatalf("falling shaper counter qualified or failed at another check: %+v", m)
		}
	}
}
