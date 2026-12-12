package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/bazelci/bep"
)

func nativeMarkerRecords(t *testing.T, data []byte) []nativeFailureRecord {
	t.Helper()
	var records []nativeFailureRecord
	for _, line := range bytes.Split(bytes.TrimSuffix(data, []byte("\n")), []byte("\n")) {
		if len(line) == 0 {
			continue
		}
		var record nativeFailureRecord
		if err := json.Unmarshal(line, &record); err != nil {
			t.Fatalf("invalid one-line marker record %q: %v", line, err)
		}
		records = append(records, record)
	}
	return records
}

func TestNativeFailureMarkersMatchPrefixVerdicts(t *testing.T) {
	t.Parallel()
	type markerCase struct {
		name, label, firstKind, reason string
		data                           []byte
		requested                      []string
	}
	// Expected failures are stated independently for the captured invocations. The
	// first failing event is their first TestResult, not a call to the live predicates.
	var cases []markerCase
	for _, shape := range []string{"action-cache-hit", "audit", "cold", "disk-hit", "expanded", "failure", "flaky", "remote-hit", "sharded", "timeout"} {
		tc := markerCase{name: "captured " + shape, data: nativeFixture(t, shape)}
		switch shape {
		case "failure":
			tc.label, tc.firstKind, tc.reason = "//:fail_test", "testResult", "reports FAILED"
		case "flaky":
			tc.label, tc.firstKind, tc.reason = "//:flaky_test", "testResult", "attempt 1 reports FAILED"
		case "timeout":
			tc.label, tc.firstKind, tc.reason = "//:timeout_test", "testResult", "reports TIMEOUT"
		}
		cases = append(cases, tc)
	}
	cold := nativeFixture(t, "cold")
	const label = "//:pass_test"
	result := func(status string, exit int, payload, aborted bool) []byte {
		return alterNative(t, cold, func(e map[string]any) bool {
			if id := nativeID(e, "testResult"); id != nil && id["label"] == label {
				p := e["testResult"].(map[string]any)
				p["status"] = status
				p["executionInfo"].(map[string]any)["exitCode"] = exit
				if !payload {
					delete(e, "testResult")
				}
				if aborted {
					e["aborted"] = map[string]any{"reason": "USER_INTERRUPTED", "description": "FAILED TIMEOUT exit 1"}
				}
			}
			return true
		})
	}
	for _, status := range []string{"FAILED", "TIMEOUT", "FLAKY", "FAILED_TO_BUILD"} {
		cases = append(cases, markerCase{name: "native enum " + status, data: result(status, 0, true, false), label: label, firstKind: "testResult", reason: "reports " + status})
	}
	cases = append(cases,
		markerCase{name: "unknown is not failure", data: result("NEW_STATUS", 0, true, false)},
		markerCase{name: "unknown with executed failure", data: result("NEW_STATUS", 143, true, false), label: label, firstKind: "testResult", reason: "check action exited 143"},
		markerCase{name: "missing result payload", data: result("FAILED", 1, false, false)},
		markerCase{name: "aborted result with misleading failed payload", data: result("FAILED", 1, true, true)},
		markerCase{name: "unrequested captured failure", data: nativeFixture(t, "failure"), requested: []string{"//:missing"}},
	)
	for _, kind := range []string{"targetCompleted", "testSummary"} {
		for _, mode := range []string{"failed", "missing", "aborted", "unknown"} {
			if kind == "targetCompleted" && mode == "unknown" {
				continue
			}
			tc := markerCase{name: kind + " " + mode}
			if mode == "failed" {
				tc.label, tc.firstKind = label, kind
				if kind == "targetCompleted" {
					tc.reason = "failed target build"
				} else {
					tc.reason = "reports FAILED"
				}
			}
			tc.data = alterNative(t, cold, func(e map[string]any) bool {
				if id := nativeID(e, kind); id != nil && id["label"] == label {
					payload := "completed"
					if kind == "testSummary" {
						payload = "testSummary"
						e[payload].(map[string]any)["overallStatus"] = "FAILED"
					} else {
						e[payload] = map[string]any{}
					}
					switch mode {
					case "missing":
						delete(e, payload)
					case "aborted":
						e["aborted"] = map[string]any{"reason": "ANALYSIS_FAILURE"}
					case "unknown":
						e[payload].(map[string]any)["overallStatus"] = "NEW_STATUS"
					}
				}
				return true
			})
			cases = append(cases, tc)
		}
	}
	cases = append(cases, markerCase{name: "nonzero invocation alone", data: alterNative(t, cold, func(e map[string]any) bool {
		if nativeID(e, "buildFinished") != nil {
			e["finished"].(map[string]any)["exitCode"] = map[string]any{"code": 1, "name": "BUILD_FAILURE"}
		}
		return true
	})})
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			lines := bytes.SplitAfter(bytes.TrimSuffix(tc.data, []byte("\n")), []byte("\n"))
			requested := tc.requested
			first := -1
			var identity nativeFailureIdentity
			for i, line := range lines {
				var e map[string]any
				if err := json.Unmarshal(line, &e); err != nil {
					t.Fatal(err)
				}
				if tc.requested == nil {
					if id := nativeID(e, "targetConfigured"); id != nil {
						requested = append(requested, id["label"].(string))
					}
				}
				if tc.firstKind != "" && first < 0 {
					if id := nativeID(e, tc.firstKind); id != nil && id["label"] == tc.label {
						first = i
						identity = nativeFailureIdentity{tc.label, id["configuration"].(map[string]any)["id"].(string)}
					}
				}
			}
			if tc.firstKind != "" && first < 0 {
				t.Fatal("expected fixture event is absent")
			}
			var marker bytes.Buffer
			observer := newNativeFailureObserver(context.Background(), requested, &marker)
			checkPrefix := func(s *bep.Stream) {
				end := s.Events
				wantFailure := first >= 0 && end > first
				report := nativeVerdicts(s, nil, requested, "test")
				records := nativeMarkerRecords(t, marker.Bytes())
				wantCount := 0
				if wantFailure {
					wantCount = 1
				}
				if (report.Outcome == nativeFail) != wantFailure || len(records) != wantCount {
					t.Fatalf("prefix %d: outcome %s, records %+v; independently expected failure %v", end, report.Outcome, records, wantFailure)
				}
				if wantFailure && (records[0].nativeFailureIdentity != identity || records[0].Event != first || !strings.Contains(strings.Join(records[0].Reasons, "\n"), tc.reason)) {
					t.Fatalf("prefix %d: first failure %+v; want %+v at %d with %q", end, records[0], identity, first, tc.reason)
				}
			}
			checkPrefix(&bep.Stream{})
			stream, err := bep.ReadPrefixObserved(bytes.NewReader(bytes.Join(lines, nil)), func(s *bep.Stream) error {
				if err := observer.observe(s); err != nil {
					return err
				}
				checkPrefix(s)
				return nil
			})
			if err != nil {
				t.Fatalf("prefix %d: %v", stream.Events, err)
			}
			if stream.Events != len(lines) {
				t.Fatalf("checked %d event prefixes, want %d", stream.Events, len(lines))
			}
		})
	}
	t.Run("distinct configurations and safely encoded identities", func(t *testing.T) {
		t.Parallel()
		label := "//:quoted\"\n\x1b\u2028"
		configs := []string{"first\nconfiguration", "second\"configuration"}
		captured := nativeFixture(t, "failure")
		stream, err := bep.Read(bytes.NewReader(captured))
		if err != nil {
			t.Fatal(err)
		}
		line := bytes.Split(captured, []byte("\n"))[stream.TestResults[0].Event]
		var event map[string]any
		if err := json.Unmarshal(line, &event); err != nil {
			t.Fatal(err)
		}
		var data bytes.Buffer
		for _, config := range configs {
			id := nativeID(event, "testResult")
			id["label"], id["configuration"] = label, map[string]any{"id": config}
			if err := json.NewEncoder(&data).Encode(event); err != nil {
				t.Fatal(err)
			}
		}
		// A passing retry in the first configuration cannot clear its first failure
		// or add another marker for the same target/configuration.
		id := nativeID(event, "testResult")
		id["configuration"], id["attempt"] = map[string]any{"id": configs[0]}, 2
		payload := event["testResult"].(map[string]any)
		payload["status"] = "PASSED"
		payload["executionInfo"].(map[string]any)["exitCode"] = 0
		if err := json.NewEncoder(&data).Encode(event); err != nil {
			t.Fatal(err)
		}
		lines := bytes.SplitAfter(bytes.TrimSuffix(data.Bytes(), []byte("\n")), []byte("\n"))
		for end := 0; end <= len(lines); end++ {
			var marker bytes.Buffer
			o := newNativeFailureObserver(context.Background(), []string{label}, &marker)
			s, err := bep.ReadPrefixObserved(bytes.NewReader(bytes.Join(lines[:end], nil)), o.observe)
			if err != nil {
				t.Fatal(err)
			}
			records := nativeMarkerRecords(t, marker.Bytes())
			if len(records) != min(end, 2) || bytes.Count(marker.Bytes(), []byte("\n")) != len(records) || bytes.ContainsRune(marker.Bytes(), '\x1b') {
				t.Fatalf("prefix %d: unsafe or duplicate records %q", end, marker.Bytes())
			}
			for i, record := range records {
				if record.Label != label || record.Configuration != configs[i] || record.Event != i {
					t.Fatalf("prefix %d: identity lost: %+v", end, record)
				}
			}
			report := nativeVerdicts(s, nil, []string{label}, "test")
			if (report.Outcome == nativeFail) != (end > 0) {
				t.Fatalf("prefix %d: batch outcome %s", end, report.Outcome)
			}
		}
	})
}

type nativeMarkerWriter func([]byte) (int, error)

func (w nativeMarkerWriter) Write(p []byte) (int, error) { return w(p) }

func TestNativeFollowReportsUnrecordedFailure(t *testing.T) {
	t.Parallel()
	data := nativeFixture(t, "failure")
	for _, short := range []bool{false, true} {
		for _, cancelDuringWrite := range []bool{false, true} {
			t.Run(fmt.Sprintf("short=%v/cancel=%v", short, cancelDuringWrite), func(t *testing.T) {
				t.Parallel()
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				writeErr := errors.New("synthetic marker write failure")
				calls := 0
				var identity nativeFailureIdentity
				sink := nativeMarkerWriter(func(p []byte) (int, error) {
					calls++
					records := nativeMarkerRecords(t, p)
					if len(records) != 1 || records[0].Label != "//:fail_test" || records[0].Configuration == "" {
						t.Fatalf("write is not one identified native failure: %q", p)
					}
					identity = records[0].nativeFailureIdentity
					if cancelDuringWrite {
						cancel()
					}
					if short {
						return len(p) / 2, nil
					}
					return 0, writeErr
				})
				var stdout, stderr bytes.Buffer
				err := readNativeFollow(ctx, bytes.NewReader(data), []string{"//:fail_test"}, "test", sink, &stdout, nil)
				var unrecorded *unrecordedFailureError
				cause := writeErr
				if short {
					cause = io.ErrShortWrite
				}
				if !errors.As(err, &unrecorded) || !errors.Is(err, cause) || unrecorded.Identity != identity {
					t.Fatalf("lost known failure or cause: %T %v", err, err)
				}
				status := commandStatus(err, &stderr)
				if calls != 1 || status != 3 || stdout.Len() != 0 || !strings.Contains(stderr.String(), identity.Label) || !strings.Contains(stderr.String(), identity.Configuration) || !strings.Contains(stderr.String(), cause.Error()) {
					t.Fatalf("writes %d, status %d, stdout %q, stderr %q", calls, status, stdout.String(), stderr.String())
				}
			})
		}
	}
	t.Run("close failure outranks cancellation after a recorded failure", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		closeErr := errors.New("synthetic marker close failure")
		var marker, stdout, stderr bytes.Buffer
		err := readNativeFollow(ctx, bytes.NewReader(data), []string{"//:fail_test"}, "test", &marker, &stdout, func() error {
			cancel()
			return closeErr
		})
		var unrecorded *unrecordedFailureError
		if !errors.As(err, &unrecorded) || !errors.Is(err, closeErr) || unrecorded.Identity.Label != "//:fail_test" {
			t.Fatalf("lost native failure on close: %v", err)
		}
		if status := commandStatus(err, &stderr); status != 3 || stdout.Len() != 0 || !strings.Contains(stderr.String(), closeErr.Error()) {
			t.Fatalf("close error: status %d, stdout %q, stderr %q", status, stdout.String(), stderr.String())
		}
	})
}

func TestNativeFollowCloseReportsFirstRecordedFailure(t *testing.T) {
	t.Parallel()
	var data, marker, stdout bytes.Buffer
	for _, configuration := range []string{"z-first", "a-second"} {
		event := map[string]any{
			"id": map[string]any{"targetCompleted": map[string]any{
				"label": "//:failed", "configuration": map[string]any{"id": configuration},
			}},
			"completed": map[string]any{},
		}
		if err := json.NewEncoder(&data).Encode(event); err != nil {
			t.Fatal(err)
		}
	}
	closeErr := errors.New("synthetic marker close failure")
	err := readNativeFollow(t.Context(), &data, []string{"//:failed"}, "test", &marker, &stdout, func() error { return closeErr })
	var unrecorded *unrecordedFailureError
	want := nativeFailureIdentity{"//:failed", "z-first"}
	if !errors.As(err, &unrecorded) || !errors.Is(err, closeErr) || unrecorded.Identity != want {
		t.Fatalf("close reports %v, want the first recorded identity %+v", err, want)
	}
	if records := nativeMarkerRecords(t, marker.Bytes()); len(records) != 2 || stdout.Len() != 0 {
		t.Fatalf("close left records %+v and stdout %q, want two records and no JSON", records, stdout.String())
	}
}

func TestNativeFollowBuildCommand(t *testing.T) {
	t.Parallel()
	for _, success := range []bool{true, false} {
		for _, command := range []string{"build", "test"} {
			t.Run(fmt.Sprintf("success=%v/command=%s", success, command), func(t *testing.T) {
				t.Parallel()
				data := nativeCompileOnlyStream(t, success)
				var marker, stdout bytes.Buffer
				sink := nativeMarkerWriter(func(p []byte) (int, error) {
					if stdout.Len() != 0 {
						t.Fatal("native failure marker followed the final report")
					}
					return marker.Write(p)
				})
				if err := readNativeFollow(t.Context(), bytes.NewReader(data), []string{"//:pass_test"}, command, sink, &stdout, nil); err != nil {
					t.Fatal(err)
				}
				var report nativeReport
				if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
					t.Fatal(err)
				}
				want := nativePass
				if !success {
					want = nativeFail
				} else if command == "test" {
					want = nativeIncomplete
				}
				if report.Outcome != want || report.Complete != (command == "build") {
					t.Fatalf("follow report %s; want %s, complete=%v", stdout.String(), want, command == "build")
				}
				records := nativeMarkerRecords(t, marker.Bytes())
				wantRecords := 0
				if !success {
					wantRecords = 1
				}
				if len(records) != wantRecords {
					t.Fatalf("marker records %+v; want %d", records, wantRecords)
				}
				if len(records) == 1 && (records[0].Label != "//:pass_test" || !strings.Contains(strings.Join(records[0].Reasons, "\n"), "failed target build")) {
					t.Fatalf("compile-only failure lost its native identity or reason: %+v", records[0])
				}
			})
		}
	}
}
