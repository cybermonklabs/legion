//go:build unix

package wirerecord_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testnats/wirerecord"
)

const (
	expiryAPI         = "$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS"
	expiryRequest     = `{"seq":1,"next_by_subj":"notifications.envoy.kept.expired.\u003e"}`
	emptyExpiryAnswer = `{"type":"io.nats.jetstream.api.v1.stream_msg_get_response","error":{"code":404,"err_code":10037,"description":"no message found"}}`
)

func expiryCapture(program, payload string, count int) wirerecord.Capture {
	var operations []wirerecord.Operation
	for i := range count {
		inbox, sid := fmt.Sprintf("_INBOX.Read%d", i), fmt.Sprint(i+1)
		operations = append(operations,
			wirerecord.Operation{Connection: 1, Direction: "client", Verb: "SUB", Subject: inbox, SID: sid},
			wirerecord.Operation{Connection: 1, Direction: "client", Verb: "PUB", Subject: expiryAPI, Reply: inbox, Payload: payload},
			wirerecord.Operation{Connection: 1, Direction: "server", Verb: "MSG", Subject: inbox, SID: sid, Payload: emptyExpiryAnswer},
			wirerecord.Operation{Connection: 1, Direction: "client", Verb: "UNSUB", SID: sid},
		)
	}
	return wirerecord.Capture{Programs: map[string][]wirerecord.Operation{program: operations}, KeptExpiryCursor: cursorObservation(count)}
}

func cursorObservation(reads int) *wirerecord.CursorObservation {
	before := wirerecord.CursorStatistics{Available: true, TrackCounts: true}
	created := before
	created.Exists, created.Relation, created.SeqScan = true, 1, 1
	creation := &wirerecord.CursorCreation{RunID: "unit-proof", Commit: strings.Repeat("a", 40), Migration: "create table outbox_kept_expiry_cursor (id boolean primary key)", Before: before, After: created}
	after := created
	after.SeqScan += int64(reads)
	return &wirerecord.CursorObservation{RunID: creation.RunID, Commit: creation.Commit, Before: before, After: after, Creation: creation, CreationApplied: 1}
}

func TestCompareStepsAllowsOnlyExactEmptyExpiryReadHousekeeping(t *testing.T) {
	t.Parallel()
	base, head := expiryCapture("envoy-dispatch", expiryRequest, 2), expiryCapture("envoy-dispatch", expiryRequest, 3)
	if differences := wirerecord.CompareSteps(base, head, nil, wirerecord.Deltas{}); len(differences) != 0 {
		t.Fatalf("identical empty expiry reads on different timer schedules differ: %v", differences)
	}
	rows := wirerecord.Excluded(head, nil)["envoy-dispatch"]
	if len(rows) != 12 {
		t.Fatalf("three reads must keep their SUB, request, answer and UNSUB as 12 excluded rows, got %+v", rows)
	}
	for want, row := range rows {
		if row.Index != want || !strings.Contains(row.Reason, "kept-expiry") || row.RunCount != 3 {
			t.Fatalf("an excluded expiry operation lost its exact index, reason or run count: %+v", row)
		}
	}
}

func TestCompareStepsRejectsAChangedExpiryRequestForm(t *testing.T) {
	t.Parallel()
	base := expiryCapture("envoy-dispatch", expiryRequest, 2)
	for _, changed := range []string{
		`{"seq":2,"next_by_subj":"notifications.envoy.kept.expired.\u003e"}`,
		`{ "seq":1,"next_by_subj":"notifications.envoy.kept.expired.\u003e"}`,
		`{"seq":1,"next_by_subj":"notifications.envoy.kept.expired.\u003e","batch":2}`,
	} {
		head := expiryCapture("envoy-dispatch", changed, 2)
		if differences := wirerecord.CompareSteps(base, head, nil, wirerecord.Deltas{}); !hasDifference(differences, "envoy-dispatch (kept-expiry reads)", "request bytes") {
			t.Errorf("a byte-changed expiry read compared as %v", differences)
		}
	}
}

func TestExpiryReadClassificationIsPerCaptureAndRejectsMixedRequestBytes(t *testing.T) {
	t.Parallel()
	capture := expiryCapture("envoy-dispatch", expiryRequest, 2)
	capture.Programs["envoy-dispatch"][5].Payload = strings.Replace(expiryRequest, `"seq":1`, `"seq":2`, 1)
	for _, row := range wirerecord.Excluded(capture, nil)["envoy-dispatch"] {
		if strings.Contains(row.Reason, "kept-expiry") {
			t.Fatalf("mixed request bytes were classified as expiry housekeeping: %+v", row)
		}
	}
	if differences := wirerecord.CompareSteps(capture, capture, nil, wirerecord.Deltas{}); !hasDifference(differences, "envoy-dispatch (kept-expiry reads)", "request bytes") {
		t.Fatalf("even identical captures must not accept mixed expiry request bytes: %v", differences)
	}
}

func TestCompareStepsRequiresAnEmptyExpiryReadInEachRun(t *testing.T) {
	t.Parallel()
	present := expiryCapture("envoy-dispatch", expiryRequest, 1)
	absent := expiryCapture("envoy-dispatch", expiryRequest, 0)
	for _, pair := range [][2]wirerecord.Capture{{present, absent}, {absent, present}} {
		if differences := wirerecord.CompareSteps(pair[0], pair[1], nil, wirerecord.Deltas{}); !hasDifference(differences, "envoy-dispatch (kept-expiry reads)", "at least one") {
			t.Fatalf("a missing expiry read compared as %v", differences)
		}
	}
}

func TestAnExpiryReadReturningAMessageStaysStrict(t *testing.T) {
	t.Parallel()
	base := expiryCapture("envoy-dispatch", expiryRequest, 1)
	head := expiryCapture("envoy-dispatch", expiryRequest, 1)
	head.Programs["envoy-dispatch"][2].Payload = `{"type":"io.nats.jetstream.api.v1.stream_msg_get_response","message":{"subject":"notifications.envoy.kept.expired.wire","seq":1,"data":"eA=="}}`
	for _, row := range wirerecord.Excluded(head, nil)["envoy-dispatch"] {
		if strings.Contains(row.Reason, "kept-expiry") {
			t.Fatalf("a read returning a message was classified as housekeeping: %+v", row)
		}
	}
	if differences := wirerecord.CompareSteps(base, head, nil, wirerecord.Deltas{}); len(differences) == 0 {
		t.Fatal("a returned expiry message compared equal to no message")
	}
}

func TestOnlyDispatchsUniquelyAnsweredEmptyExpiryReadIsHousekeeping(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, program string
		change        func([]wirerecord.Operation)
	}{
		{"other program", "envoy-listener", func([]wirerecord.Operation) {}},
		{"answer on another connection", "envoy-dispatch", func(ops []wirerecord.Operation) { ops[2].Connection = 2 }},
		{"answer to another inbox", "envoy-dispatch", func(ops []wirerecord.Operation) { ops[2].Subject = "_INBOX.Other" }},
		{"another error", "envoy-dispatch", func(ops []wirerecord.Operation) {
			ops[2].Payload = `{"type":"io.nats.jetstream.api.v1.stream_msg_get_response","error":{"code":503,"err_code":10008}}`
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			capture := expiryCapture(row.program, expiryRequest, 1)
			row.change(capture.Programs[row.program])
			for _, exclusion := range wirerecord.Excluded(capture, nil)[row.program] {
				if strings.Contains(exclusion.Reason, "kept-expiry") {
					t.Fatalf("%s was classified as housekeeping: %+v", row.name, exclusion)
				}
			}
		})
	}
}

func TestCompareStepsChecksExpiryReadsAgainstCursorScans(t *testing.T) {
	t.Parallel()
	base, head := expiryCapture("envoy-dispatch", expiryRequest, 4), expiryCapture("envoy-dispatch", expiryRequest, 6)
	base.KeptExpiryCursor, head.KeptExpiryCursor = cursorObservation(2), cursorObservation(3)
	if differences := wirerecord.CompareSteps(base, head, nil, wirerecord.Deltas{}); !hasDifference(differences, "envoy-dispatch (kept-expiry reads)", "cursor scans") {
		t.Fatalf("a second stream read in each SQL-scanned pass compared as %v", differences)
	}
}

func TestCompareStepsRefusesUnprovenCursorStatistics(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		change func(*wirerecord.CursorObservation)
	}{
		{"written cursor", func(o *wirerecord.CursorObservation) { o.After.Inserted++ }},
		{"reset counters", func(o *wirerecord.CursorObservation) { o.After.SeqScan = 0 }},
		{"unavailable statistics", func(o *wirerecord.CursorObservation) { o.Before.Available = false }},
		{"another active backend", func(o *wirerecord.CursorObservation) { o.After.OtherBackends = 1 }},
		{"contribution applied to an existing table", func(o *wirerecord.CursorObservation) { o.Before.Exists = true; o.Before.Relation = o.After.Relation }},
		{"missing creation contribution", func(o *wirerecord.CursorObservation) { o.CreationApplied = 0 }},
		{"creation measured two scans", func(o *wirerecord.CursorObservation) { o.Creation.After.SeqScan = 2 }},
		{"creation wrote a tuple", func(o *wirerecord.CursorObservation) { o.Creation.After.Inserted = 1 }},
		{"contribution from another Job", func(o *wirerecord.CursorObservation) { o.Creation.RunID = "not-this-job" }},
		{"different migration statements", func(o *wirerecord.CursorObservation) {
			o.Creation.Migration += "; alter table outbox_kept_expiry_cursor add column extra text"
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			base, head := expiryCapture("envoy-dispatch", expiryRequest, 1), expiryCapture("envoy-dispatch", expiryRequest, 1)
			row.change(head.KeptExpiryCursor)
			if differences := wirerecord.CompareSteps(base, head, nil, wirerecord.Deltas{}); len(differences) == 0 {
				t.Fatalf("%s compared equal", row.name)
			}
		})
	}
}
