//go:build unix

package wirerecord_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testnats/wirerecord"
)

var natstailStep = []wirerecord.StepSelection{{Name: "step 16 natstail", Programs: []string{"natstail"}}}

// The fixtures are the B1 run's whole natstail transcript and every envoy-store publication whose
// PubAck names ENVOY_NOTIFICATIONS, with its PubAck, copied from run
// 20261213T074726Z-7c8dae165d8a-b974.
func streamBytesCaptures(t *testing.T) (base, head wirerecord.Capture) {
	t.Helper()
	read := func(side string) wirerecord.Capture {
		data, err := os.ReadFile(filepath.Join("testdata", "capture-20261213-b1", "stream-bytes."+side+".raw.json"))
		if err != nil {
			t.Fatal(err)
		}
		var capture wirerecord.Capture
		if err := json.Unmarshal(data, &capture); err != nil {
			t.Fatal(err)
		}
		return capture
	}
	return read("base"), read("head")
}

func operationAt(t *testing.T, capture wirerecord.Capture, program string, match func(wirerecord.Operation) bool) *wirerecord.Operation {
	t.Helper()
	for i := range capture.Programs[program] {
		if match(capture.Programs[program][i]) {
			return &capture.Programs[program][i]
		}
	}
	t.Fatalf("%s holds no matching operation", program)
	return nil
}

func streamInfoAnswer(operation wirerecord.Operation) bool {
	return operation.Direction == "server" && strings.Contains(operation.Payload, "stream_info_response")
}

func publicationOf(subject string) func(wirerecord.Operation) bool {
	return func(operation wirerecord.Operation) bool {
		return operation.Direction == "client" && operation.Subject == subject
	}
}

func TestStreamBytesReconcileOnlyTheProjectCreatedClockPaths(t *testing.T) {
	t.Parallel()
	base, head := streamBytesCaptures(t)
	for _, side := range []struct {
		name    string
		capture wirerecord.Capture
		bytes   uint64
		clock   string
	}{{"base", base, 9281, "2026-12-13T07:53:02.869424Z"}, {"head", head, 9279, "2026-12-13T07:55:15.08039Z"}} {
		reconciled := wirerecord.ReconcileStreamBytes(side.capture)
		if len(reconciled) != 1 || reconciled[0].Refused != "" || reconciled[0].ReportedBytes != side.bytes || len(reconciled[0].Sequences) != 13 {
			t.Fatalf("%s did not reconcile its natstail STREAM.INFO total: %+v", side.name, reconciled)
		}
		for _, sequence := range reconciled[0].Sequences {
			wantClocks := 0
			if sequence.Seq == 11 {
				wantClocks = 2
			}
			if len(sequence.ClockValues) != wantClocks || wantClocks == 2 && (sequence.ClockValues[0] != side.clock || sequence.ClockValues[1] != side.clock) {
				t.Fatalf("%s sequence %d used clock values %q", side.name, sequence.Seq, sequence.ClockValues)
			}
		}
		if reconciled[0].Canonical != 9281-2*27+2*7 {
			t.Fatalf("%s canonical total %d", side.name, reconciled[0].Canonical)
		}
	}
	if differences := storedFixtureDifferences(base, head); len(differences) != 0 {
		t.Fatalf("the real clock-only stream-byte difference compared as %v", differences)
	}
}

// storedFixtureDifferences drops only the kept-expiry invariants: this extracted fixture deliberately
// holds envoy-dispatch's acknowledged publications and none of its timer reads or cursor evidence.
func storedFixtureDifferences(base, head wirerecord.Capture) []wirerecord.Difference {
	var differences []wirerecord.Difference
	for _, difference := range wirerecord.CompareSteps(base, head, natstailStep, wirerecord.Deltas{}) {
		if difference.Where != "envoy-dispatch (kept-expiry reads)" {
			differences = append(differences, difference)
		}
	}
	return differences
}

func TestStreamBytesReconciliationControls(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, want string
		change     func(*testing.T, *wirerecord.Capture)
	}{
		{"a residual of one byte with no clock change", "sum to 9279, not the reported 9280", func(t *testing.T, head *wirerecord.Capture) {
			answer := operationAt(t, *head, "natstail", streamInfoAnswer)
			answer.Payload = strings.Replace(answer.Payload, `"bytes":9279`, `"bytes":9280`, 1)
		}},
		{"a missing stored sequence", "retained sequence 5", func(t *testing.T, head *wirerecord.Capture) {
			publication := operationAt(t, *head, "envoy-listener", publicationOf("notifications.team.wire-capture"))
			publication.Subject = "notifications.team.not-acknowledged"
			for i, operation := range head.Programs["envoy-listener"] {
				if operation.Direction == "server" && strings.Contains(operation.Payload, `"seq":5`) {
					head.Programs["envoy-listener"] = append(head.Programs["envoy-listener"][:i], head.Programs["envoy-listener"][i+1:]...)
					return
				}
			}
			t.Fatal("no PubAck of sequence 5")
		}},
		{"a changed payload byte outside the clock paths", "differs beyond its approved clock values", func(t *testing.T, head *wirerecord.Capture) {
			publication := operationAt(t, *head, "envoy-dispatch", publicationOf("notifications.dispatch.project.WIRE.project.created"))
			publication.Payload = strings.Replace(publication.Payload, "project created", "project creatEd", 1)
		}},
		{"a non-approved time field changes length", "canonical size base", func(t *testing.T, head *wirerecord.Capture) {
			publication := operationAt(t, *head, "envoy-dispatch", publicationOf("notifications.dispatch.issue.WIRE-1.issue.created"))
			publication.Payload = strings.Replace(publication.Payload, `Z\",\"payload\"`, `0Z\",\"payload\"`, 1)
		}},
		{"two publications claim one sequence", "two copies of the sequence differ", func(t *testing.T, head *wirerecord.Capture) {
			listener := head.Programs["envoy-listener"]
			head.Programs["envoy-listener"] = append(listener, listener[len(listener)-2], listener[len(listener)-1])
			head.Programs["envoy-listener"][len(head.Programs["envoy-listener"])-2].Payload += " "
		}},
		{"a renamed run-local value whose length differs", "canonical size base", func(t *testing.T, head *wirerecord.Capture) {
			renameEverywhere(head, takeoverID(t, *head, 0), takeoverID(t, *head, 0)+"0")
		}},
		{"a renaming that maps one value to two", "no one-to-one renaming", func(t *testing.T, head *wirerecord.Capture) {
			second := takeoverPublications(*head)[1]
			head.Programs["envoy-listener"][second].Subject = strings.Replace(head.Programs["envoy-listener"][second].Subject,
				takeoverID(t, *head, 1), "0123456789abcdef0123456789abcdef", 1)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			base, head := streamBytesCaptures(t)
			row.change(t, &head)
			differences := storedFixtureDifferences(base, head)
			evidence := fmt.Sprint(differences, wirerecord.ReconcileStreamBytes(head))
			if len(differences) == 0 || !strings.Contains(evidence, row.want) {
				t.Fatalf("%s compared as %v; reconciliation %+v; want %q", row.name, differences, wirerecord.ReconcileStreamBytes(head), row.want)
			}
		})
	}
}

// takeoverPublications are the indexes of envoy-listener's take-over record publications: stored
// sequences 8 and 10, whose subjects carry the run's take-over id.
func takeoverPublications(capture wirerecord.Capture) []int {
	var indexes []int
	for i, operation := range capture.Programs["envoy-listener"] {
		if operation.Direction == "client" && strings.HasPrefix(operation.Subject, takeoverRecordPrefix) &&
			!strings.Contains(operation.Subject, "handover-") {
			indexes = append(indexes, i)
		}
	}
	return indexes
}

const takeoverRecordPrefix = "notifications.envoy.takeover.wire-reader.ses_wire_holder."

func takeoverID(t *testing.T, capture wirerecord.Capture, n int) string {
	t.Helper()
	indexes := takeoverPublications(capture)
	if len(indexes) != 2 {
		t.Fatalf("the fixture holds %d take-over record publications, want 2", len(indexes))
	}
	return strings.TrimPrefix(capture.Programs["envoy-listener"][indexes[n]].Subject, takeoverRecordPrefix)
}

// renameEverywhere replaces value with replacement in every operation of capture, a consistent
// renaming that keeps each relationship.
func renameEverywhere(capture *wirerecord.Capture, value, replacement string) {
	for _, operations := range capture.Programs {
		for i := range operations {
			operations[i].Subject = strings.ReplaceAll(operations[i].Subject, value, replacement)
			operations[i].Reply = strings.ReplaceAll(operations[i].Reply, value, replacement)
			operations[i].Payload = strings.ReplaceAll(operations[i].Payload, value, replacement)
		}
	}
}
