package envoyload

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
)

// floorRows compares the floor counting's two committed totals, served by each listener of
// listeners as its samples, against the harness's counts from ev.
func floorRows(t *testing.T, ev FloorEvidence, listeners map[string]map[string]float64) map[string]SeriesRow {
	t.Helper()
	counts, err := FloorPassed(ev)
	if err != nil {
		t.Fatal(err)
	}
	var served []ServedSample
	for instance, samples := range listeners {
		for key, v := range samples {
			series, labelText, _ := strings.Cut(key, "|")
			labels := map[string]string{}
			for pair := range strings.SplitSeq(labelText, ",") {
				name, value, _ := strings.Cut(pair, "=")
				labels[name] = value
			}
			served = append(served, ServedSample{Program: cmdListener, InstanceID: instance, Series: series, Type: "counter", Labels: labels, Value: v, Baseline: f64(0)})
		}
	}
	rows, err := CompareSeries(served, nil, FloorValues(counts))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]SeriesRow{}
	for _, r := range rows {
		out[seriesName(r.Series, r.Labels)] = r
	}
	return out
}

// The messages a floor passed are the stored messages matching each stand-in durable's filter
// between two reads of its floor, summed by its durable label; a message the harness's own purge
// removed counts as uncounted with reason unread, never as passed; and each committed total takes
// its largest value across the listeners, never their sum. A durable its program counts by its
// acknowledgements, a session's or the census's consumer, a missing read and a floor that moved
// back are refused.
func TestTheFloorPassedCountMatchesTheStoredMessagesBetweenTwoReads(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 12, 8, 0, 0, 0, time.UTC)
	read := func(at time.Duration, floor uint64) *FloorRead { return &FloorRead{At: t0.Add(at), AckFloor: floor} }
	msg := func(seq uint64, subject string) StoredMessage { return StoredMessage{StreamSeq: seq, Subject: subject} }
	stored := []StoredMessage{
		msg(1, "notifications.dispatch.p1.issue.a"), msg(2, "notifications.dispatch.p1.issue.b"), msg(3, "notifications.github.p1.push"),
		msg(4, "notifications.dispatch.p1.issue.c"), msg(6, "notifications.dispatch.p1.issue.e"), msg(7, "notifications.github.p1.pr"),
		msg(8, "notifications.dispatch.p1.issue.f"), msg(9, "notifications.dispatch.p1.issue.g"),
	}
	purged := []StoredMessage{msg(5, "notifications.dispatch.p1.issue.d")}
	ev := FloorEvidence{Stored: stored, Purged: purged, Windows: []FloorWindow{
		{Durable: "legion-go-alpha-dispatch", Filters: []string{"notifications.dispatch.>"}, Before: read(0, 2), After: read(time.Minute, 8)},
		{Durable: "legion-go-beta-dispatch", Filters: []string{"notifications.dispatch.>"}, Before: read(0, 0), After: read(time.Minute, 1)},
		{Durable: "ossv-find-builder", Filters: []string{"notifications.github.>"}, Before: read(0, 0), After: read(time.Minute, 9)},
	}}
	counts, err := FloorPassed(ev)
	if err != nil {
		t.Fatal(err)
	}
	// alpha passes 4, 6 and 8 and the purged 5 between floors 2 and 8; beta passes 1.
	if counts.Passed["legion-go-dispatch"] != 4 || counts.Unread["legion-go-dispatch"] != 1 || counts.Passed["ossv-find-builder"] != 2 || counts.Unread["ossv-find-builder"] != 0 {
		t.Fatalf("the floor counts read %+v", counts)
	}

	passed := "envoy_service_durable_floor_passed_messages_total|durable=legion-go-dispatch"
	unread := "envoy_service_durable_uncounted_total|durable=legion-go-dispatch,reason=unread"
	ossv := "envoy_service_durable_floor_passed_messages_total|durable=ossv-find-builder"
	rows := floorRows(t, ev, map[string]map[string]float64{
		"m0a": {passed: 4, unread: 1, ossv: 2},
		"m1a": {passed: 4, unread: 1, ossv: 2},
		"m2a": {passed: 3, unread: 0, ossv: 2},
	})
	for _, key := range []string{passed, unread, ossv} {
		series, labels, _ := strings.Cut(key, "|")
		name := series + "{" + strings.NewReplacer("=", `="`, ",", `",`).Replace(labels) + `"}`
		if r := rows[name]; r.Verdict != RowPass || r.Class != ClassCommittedMaximum {
			t.Errorf("%s reads %s %s (%s)", name, r.Class, r.Verdict, deref(r.Reason))
		}
	}
	if r := rows[`envoy_service_durable_floor_passed_messages_total{durable="legion-go-dispatch"}`]; r.ProgramValue == nil || *r.ProgramValue != 4 {
		t.Errorf("the floor-passed total compares %v, want the largest listener value 4, never the sum 11", deref64(r.ProgramValue))
	}
	if r := rows[`envoy_service_durable_uncounted_total{durable="legion-go-dispatch",reason="unread"}`]; r.ProgramValue == nil || *r.ProgramValue != 1 {
		t.Errorf("uncounted compares %v, want its largest listener value 1, never the sum 2", deref64(r.ProgramValue))
	}
	for _, reason := range []string{"bound", "recreated", "other"} {
		if r, ok := rows[`envoy_service_durable_uncounted_total{durable="legion-go-dispatch",reason="`+reason+`"}`]; !ok || r.Verdict != RowNotServed || *r.HarnessValue != 0 {
			t.Errorf("uncounted of reason %s, which no listener served, reads %+v", reason, r)
		}
	}

	purgeAsPassed := floorRows(t, ev, map[string]map[string]float64{"m0a": {passed: 5, unread: 0, ossv: 2}})
	if r := purgeAsPassed[`envoy_service_durable_floor_passed_messages_total{durable="legion-go-dispatch"}`]; r.Verdict != RowFail {
		t.Errorf("a purged message counted as passed reads %s", r.Verdict)
	}
	if r := purgeAsPassed[`envoy_service_durable_uncounted_total{durable="legion-go-dispatch",reason="unread"}`]; r.Verdict != RowFail {
		t.Errorf("a purged message not counted as unread reads %s", r.Verdict)
	}

	for _, row := range []struct {
		name   string
		window FloorWindow
	}{
		{"a durable Dispatch counts by its acknowledgements", FloorWindow{Durable: bus.DispatchDeliveryDurable, Before: read(0, 0), After: read(time.Minute, 4)}},
		{"a listener's machine durable", FloorWindow{Durable: bus.ListenerDurable("machine-0"), Before: read(0, 0), After: read(time.Minute, 4)}},
		{"a session's consumer", FloorWindow{Durable: "s-session-a", Before: read(0, 0), After: read(time.Minute, 4)}},
		{"the census's durable", FloorWindow{Durable: bus.CensusDurable, Before: read(0, 0), After: read(time.Minute, 4)}},
		{"no second read", FloorWindow{Durable: "legion-go-alpha-wake", Before: read(0, 0)}},
		{"a floor that moved back", FloorWindow{Durable: "legion-go-alpha-wake", Before: read(0, 6), After: read(time.Minute, 2)}},
	} {
		if _, err := FloorPassed(FloorEvidence{Stored: stored, Windows: []FloorWindow{row.window}}); err == nil {
			t.Errorf("%s is counted as a floor's advance", row.name)
		}
	}
}

// Each consumer of the stream is the durable its name gives: a session's consumer with its session,
// the census's own, a listener's machine durable under the label listener with its machine (a
// fresh name of it too), the daemon's and the OSS Verify Job's under their labels, and a name with
// no durable none; the ack floor position of a label is the lowest floor of its durables.
func TestEachConsumerIsTheDurableItsNameGives(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		want Durable
	}{
		{"s-session-a", Durable{Name: "s-session-a", Kind: DurableSession, SessionID: "session-a"}},
		{"session~ABC", Durable{Name: "session~ABC", Kind: DurableSession}},
		{bus.CensusDurable, Durable{Name: bus.CensusDurable, Kind: DurableCensus}},
		{"listener-machine-0", Durable{Name: "listener-machine-0", Kind: DurableBinding, MachineID: "machine-0", Label: "listener"}},
		{"listener-machine-0~XYZ", Durable{Name: "listener-machine-0~XYZ", Kind: DurableBinding, MachineID: "machine-0", Label: "listener"}},
		{"legion-go-alpha-wake", Durable{Name: "legion-go-alpha-wake", Kind: DurableServiceDurable, Label: "legion-go-wake"}},
		{"ossv-find-builder", Durable{Name: "ossv-find-builder", Kind: DurableServiceDurable, Label: "ossv-find-builder"}},
		{"delivery-events", Durable{Name: "delivery-events", Kind: DurableServiceDurable, Label: "delivery-events"}},
		{"p-pending-read", Durable{Name: "p-pending-read", Kind: DurableNone}},
		{"", Durable{Kind: DurableNone}},
	} {
		if got := ClassifyDurable(row.name); got != row.want {
			t.Errorf("%q is %+v, want %+v", row.name, got, row.want)
		}
	}
	positions, err := AckFloorPositions([]ConsumerInfoRead{
		{Consumer: "legion-go-alpha-wake", AckFloor: 40}, {Consumer: "legion-go-beta-wake", AckFloor: 12}, {Consumer: "ossv-find-builder", AckFloor: 7},
	})
	if err != nil || positions["legion-go-wake"] != 12 || positions["ossv-find-builder"] != 7 {
		t.Errorf("the floor positions read %v (%v)", positions, err)
	}
	if _, err := AckFloorPositions([]ConsumerInfoRead{{Consumer: "s-session-a", AckFloor: 3}}); err == nil {
		t.Error("a session's consumer has a service durable's floor position")
	}
}
