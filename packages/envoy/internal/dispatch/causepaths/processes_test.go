package causepaths

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/longtx"
)

// podEvent is a Cloud Logging entry of a Kubernetes core/v1 event about pod.
func podEvent(pod, reason string, at time.Time) map[string]any {
	return map[string]any{
		"logName":   "projects/example-project/logs/events",
		"timestamp": rfc(at.Add(time.Second)),
		"resource":  map[string]any{"type": "k8s_pod", "labels": map[string]any{"pod_name": pod, "namespace_name": "dispatch"}},
		"jsonPayload": map[string]any{
			"kind": "Event", "apiVersion": "v1", "reason": reason, "message": reason + " container envoy-dispatch",
			"involvedObject": map[string]any{"kind": "Pod", "name": pod, "namespace": "dispatch"},
			"lastTimestamp":  rfc(at), "firstTimestamp": rfc(at), "type": "Normal",
		},
	}
}

func eventsOf(t *testing.T, entries ...map[string]any) []Event {
	t.Helper()
	data, err := json.Marshal(entries)
	if err != nil {
		t.Fatal(err)
	}
	events, err := ReadEvents(strings.NewReader(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	return events
}

// The processes of a span are every pod that wrote a line in it, every pod a rollout event names
// in it, and every pod the rollout events say was running at its start, of the prefix's pods; a
// pod that stopped before the span and wrote nothing in it is not one. Each says whether it writes
// the transaction log: an observer lifecycle record within 5 s of the span.
func TestEnumerateNamesEveryProcessThatServedOrStoppedFromRolloutAndLifecycleEvidence(t *testing.T) {
	t.Parallel()
	from, to := hourStart, hourStart.Add(time.Hour)
	events := eventsOf(t,
		podEvent("dispatch-a", "Started", from.Add(-time.Hour)),
		podEvent("dispatch-quiet", "Started", from.Add(-time.Hour)),
		podEvent("dispatch-stopping", "Started", from.Add(-time.Hour)),
		podEvent("dispatch-stopping", "Killing", from.Add(10*time.Minute)),
		podEvent("dispatch-gone", "Started", from.Add(-3*time.Hour)),
		podEvent("dispatch-gone", "Killing", from.Add(-2*time.Hour)),
		podEvent("dispatch-new", "Started", from.Add(30*time.Minute)),
		podEvent("worker-x", "Started", from.Add(-time.Hour)),
		podEvent("dispatch-later", "Started", to.Add(time.Minute)),
	)
	var a, newer, unlogged, worker, gone logText
	a.observed("pa", from.Add(-time.Minute), to)
	a.request(from.Add(time.Minute))
	newer.observed("pn", from.Add(30*time.Minute), to)
	unlogged.request(from.Add(5 * time.Minute))
	worker.request(from.Add(5 * time.Minute))
	gone.line(from.Add(-2*time.Hour), "INFO", RequestMessage)
	got, err := Enumerate(from, to, "dispatch-", events, []longtx.Log{a.local("dispatch-a"), newer.local("dispatch-new"), unlogged.local("dispatch-unlogged"), worker.local("worker-x"), gone.local("dispatch-gone")})
	if err != nil {
		t.Fatal(err)
	}
	type summary struct {
		logger, running bool
		lines, events   int
	}
	want := map[string]summary{
		"dispatch-a":        {logger: true, running: true, lines: 1},
		"dispatch-new":      {logger: true, lines: 1, events: 1},
		"dispatch-quiet":    {running: true},
		"dispatch-stopping": {running: true, events: 1},
		"dispatch-unlogged": {lines: 1},
	}
	if len(got.Processes) != len(want) {
		t.Errorf("the span's processes are %v, want %d", got.Sources(), len(want))
	}
	for _, process := range got.Processes {
		w, ok := want[process.Source]
		if !ok {
			t.Errorf("%s is listed: %v", process.Source, process.Evidence)
			continue
		}
		if process.Logger != w.logger || process.Running != w.running || len(process.Events) != w.events || len(process.Evidence) == 0 {
			t.Errorf("%s reads %+v, want %+v with its evidence", process.Source, process, w)
		}
		if w.lines > 0 && process.Lines < w.lines {
			t.Errorf("%s wrote %d lines in the span, want at least %d", process.Source, process.Lines, w.lines)
		}
	}
	if got.Logger {
		t.Error("the enumeration says every process writes the transaction log, but dispatch-quiet, dispatch-stopping and dispatch-unlogged do not")
	}
	if empty, err := Enumerate(from, to, "nothing-", events, nil); err != nil || empty.Logger || len(empty.Processes) != 0 {
		t.Errorf("a prefix no pod has lists %+v (%v), want nothing, and no logger", empty, err)
	}
}

// Both of Kubernetes' event shapes are read, core/v1's (involvedObject, lastTimestamp) and
// events.k8s.io's (regarding, eventTime, note), and a ReplicaSet's event of the pod it created or
// deleted; an entry of another kind, of no pod, or with no jsonPayload is skipped.
func TestReadEventsReadsPodAndReplicaSetEventsOfBothEventAPIs(t *testing.T) {
	t.Parallel()
	at := hourStart.Add(time.Minute)
	entries := []map[string]any{
		podEvent("dispatch-a", "Killing", at),
		{"timestamp": rfc(at), "jsonPayload": map[string]any{"reason": "Started", "regarding": map[string]any{"kind": "Pod", "name": "dispatch-b"}, "eventTime": rfc(at.Add(time.Second)), "note": "Started container"}},
		{"timestamp": rfc(at), "jsonPayload": map[string]any{"reason": "SuccessfulCreate", "message": "Created pod: dispatch-c", "involvedObject": map[string]any{"kind": "ReplicaSet", "name": "dispatch-7f"}}},
		{"timestamp": rfc(at), "jsonPayload": map[string]any{"reason": "ScalingReplicaSet", "message": "Scaled up", "involvedObject": map[string]any{"kind": "Deployment", "name": "dispatch"}}},
		{"timestamp": rfc(at), "textPayload": "no event"},
		{"timestamp": rfc(at), "jsonPayload": map[string]any{"reason": "Started", "involvedObject": "no object"}},
	}
	events := eventsOf(t, entries...)
	want := []Event{
		{Time: at, Pod: "dispatch-a", Reason: "Killing", Message: "Killing container envoy-dispatch", Kind: "Pod"},
		{Time: at.Add(time.Second), Pod: "dispatch-b", Reason: "Started", Message: "Started container", Kind: "Pod"},
		{Time: at, Pod: "dispatch-c", Reason: "SuccessfulCreate", Message: "Created pod: dispatch-c", Kind: "ReplicaSet"},
	}
	if len(events) != len(want) {
		t.Fatalf("the export reads %+v, want %+v", events, want)
	}
	for i := range want {
		if !events[i].Time.Equal(want[i].Time) || events[i].Pod != want[i].Pod || events[i].Reason != want[i].Reason || events[i].Message != want[i].Message || events[i].Kind != want[i].Kind {
			t.Errorf("event %d reads %+v, want %+v", i, events[i], want[i])
		}
	}
	lines := `{"timestamp":"` + rfc(at) + `","jsonPayload":{"reason":"Started","involvedObject":{"kind":"Pod","name":"dispatch-d"},"lastTimestamp":"` + rfc(at) + `"}}` + "\n"
	if read, err := ReadEvents(strings.NewReader(lines)); err != nil || len(read) != 1 || read[0].Pod != "dispatch-d" {
		t.Errorf("entries one per line read %+v (%v), want dispatch-d's event", read, err)
	}
	for _, invalid := range []string{`[{"timestamp":`, `[]not-json`, `[{"timestamp":"` + rfc(at) + `"}]{"timestamp":"` + rfc(at) + `"}`} {
		if _, err := ReadEvents(strings.NewReader(invalid)); err == nil {
			t.Errorf("an export that is not valid JSON reads: %s", invalid)
		}
	}
}
