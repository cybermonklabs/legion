package main

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"strings"
	"testing"
)

type outboxProducerFixture struct {
	Name              string       `json:"name"`
	EventIDs          []int64      `json:"event_ids"`
	Log               string       `json:"log"`
	WantState         measureState `json:"want_state"`
	WantSeconds       *float64     `json:"want_seconds"`
	WantRawSeconds    *float64     `json:"want_raw_seconds"`
	WantAtMost        bool         `json:"want_at_most"`
	WantNoSend        int          `json:"want_no_send"`
	Reason            string       `json:"reason"`
	ClockUncertaintyS float64      `json:"clock_uncertainty_s"`
}

func decodeOutboxProducerFixtures(r io.Reader) ([]outboxProducerFixture, error) {
	var rows []map[string]json.RawMessage
	decoder := json.NewDecoder(r)
	if err := decoder.Decode(&rows); err != nil {
		return nil, fmt.Errorf("decode producer fixture: %w", err)
	}
	var trailing json.RawMessage
	if err := decoder.Decode(&trailing); err != io.EOF {
		return nil, fmt.Errorf("producer fixture has trailing JSON: %v", err)
	}
	if len(rows) == 0 {
		return nil, fmt.Errorf("producer fixture must be a nonempty JSON case array")
	}
	cases := make([]outboxProducerFixture, len(rows))
	for i, row := range rows {
		tc := &cases[i]
		for _, field := range []struct {
			name               string
			into               any
			required, nullable bool
		}{
			{"name", &tc.Name, true, false},
			{"event_ids", &tc.EventIDs, true, false},
			{"log", &tc.Log, true, false},
			{"want_state", &tc.WantState, true, false},
			{"want_seconds", &tc.WantSeconds, true, true},
			{"want_at_most", &tc.WantAtMost, true, false},
			{"want_no_send", &tc.WantNoSend, true, false},
			{"want_raw_seconds", &tc.WantRawSeconds, false, true},
			{"reason", &tc.Reason, false, false},
			{"clock_uncertainty_s", &tc.ClockUncertaintyS, false, false},
		} {
			raw, present := row[field.name]
			if !present {
				if field.required {
					return nil, fmt.Errorf("producer fixture case %d: missing required field %q", i+1, field.name)
				}
				continue
			}
			if !field.nullable && strings.TrimSpace(string(raw)) == "null" {
				return nil, fmt.Errorf("producer fixture case %d: field %q cannot be null", i+1, field.name)
			}
			if err := json.Unmarshal(raw, field.into); err != nil {
				return nil, fmt.Errorf("producer fixture case %d field %q: %w", i+1, field.name, err)
			}
			delete(row, field.name)
		}
		for name := range row {
			return nil, fmt.Errorf("producer fixture case %d: unknown field %q", i+1, name)
		}
		if err := tc.validate(); err != nil {
			return nil, fmt.Errorf("producer fixture case %d: %w", i+1, err)
		}
	}
	return cases, nil
}

func (tc outboxProducerFixture) validate() error {
	if strings.TrimSpace(tc.Name) == "" {
		return fmt.Errorf("fixture requires a nonempty name")
	}
	if strings.TrimSpace(tc.Log) == "" {
		return fmt.Errorf("fixture requires a nonempty log")
	}
	if len(tc.EventIDs) == 0 {
		return fmt.Errorf("fixture event_ids must be nonempty, positive and strictly increasing")
	}
	for i, id := range tc.EventIDs {
		if id <= 0 || (i > 0 && id <= tc.EventIDs[i-1]) {
			return fmt.Errorf("fixture event_ids must be nonempty, positive and strictly increasing")
		}
	}
	if tc.WantState != measurePass && tc.WantState != measureFail && tc.WantState != measureUnmeasured {
		return fmt.Errorf("fixture want_state must be pass, fail or unmeasured")
	}
	if (tc.WantState == measureUnmeasured) != (tc.WantSeconds == nil) {
		return fmt.Errorf("fixture want_seconds must be null exactly when unmeasured")
	}
	for _, value := range []*float64{tc.WantSeconds, tc.WantRawSeconds, &tc.ClockUncertaintyS} {
		if value != nil && (*value < 0 || math.IsNaN(*value) || math.IsInf(*value, 0)) {
			return fmt.Errorf("fixture times and clock uncertainty must be finite and nonnegative")
		}
	}
	if tc.WantNoSend < 0 {
		return fmt.Errorf("fixture want_no_send must be nonnegative")
	}
	return nil
}

func TestSharedRunProducerLogsThroughReader(t *testing.T) {
	t.Parallel()
	line := func(fields string) string {
		return fmt.Sprintf("time=2026-12-01T12:04:03.100Z level=INFO msg=%q instance=publisher started=2026-12-01T12:04:02.900Z %s\n", outboxSentBatchMessage, fields)
	}
	base := "sent=3 published=3 first_id=101 last_id=110 timed_ids=101,103,110 max_commit_to_ack_ms=800 max_commit_to_ack_id=103 commit_to_ack_sent_stamped=3"
	beforeCommit := "sent=4 published=4 first_id=101 last_id=104 timed_ids=101,103-104 unstamped_ids=102 commit_to_ack_before_commit_ids=102 commit_to_ack_before_commit_gap_ms=425.5 max_commit_to_ack_ms=350 max_commit_to_ack_id=103 commit_to_ack_sent_stamped=3 commit_to_ack_unstamped=1"
	cases := []outboxProducerFixture{
		{Name: "sparse gap", EventIDs: []int64{101, 103}, Log: line(base), WantState: measurePass, WantSeconds: new(0.8)},
		{Name: "foreign maximum at most", EventIDs: []int64{101, 103}, Log: line(strings.Replace(base, "max_commit_to_ack_id=103", "max_commit_to_ack_id=110", 1)), WantState: measurePass, WantSeconds: new(0.8), WantAtMost: true},
		{Name: "foreign slow maximum", EventIDs: []int64{101, 103}, Log: line(strings.NewReplacer("max_commit_to_ack_id=103", "max_commit_to_ack_id=110", "max_commit_to_ack_ms=800", "max_commit_to_ack_ms=1001").Replace(base)), WantState: measureUnmeasured, Reason: "exceeds 1 s"},
		{Name: "foreign maximum crosses after correction", EventIDs: []int64{101, 103}, Log: line(strings.Replace(base, "max_commit_to_ack_id=103", "max_commit_to_ack_id=110", 1)), WantState: measureUnmeasured, ClockUncertaintyS: 0.201, WantAtMost: true, Reason: "clock uncertainty exceeds 1 s"},
		{Name: "own slow maximum", EventIDs: []int64{101, 103}, Log: line(strings.Replace(base, "max_commit_to_ack_ms=800", "max_commit_to_ack_ms=1001", 1)), WantState: measureFail, WantSeconds: new(1.001)},
		{Name: "other owner unstamped", EventIDs: []int64{101, 103}, Log: line(strings.Replace(base, "timed_ids=101,103,110", "timed_ids=101,103 unstamped_ids=110", 1)), WantState: measurePass, WantSeconds: new(0.8)},
		{Name: "measured unstamped", EventIDs: []int64{101, 110}, Log: line(strings.Replace(base, "timed_ids=101,103,110", "timed_ids=101,103 unstamped_ids=110", 1)), WantState: measureUnmeasured, Reason: "event 110 is unstamped"},
		{Name: "no message", EventIDs: []int64{101, 110}, Log: line(strings.Replace(base, "timed_ids=101,103,110", "timed_ids=101,103 no_send_ids=110", 1)), WantState: measurePass, WantSeconds: new(0.8), WantAtMost: true, WantNoSend: 1},
		{Name: "dropped answer observation", EventIDs: []int64{101, 110}, Log: line(strings.Replace(base, "timed_ids=101,103,110", "timed_ids=101,103 unacked_ids=110", 1)), WantState: measureUnmeasured, Reason: "event 110 is unacked"},
		{Name: "absent ID", EventIDs: []int64{101, 104}, Log: line(base), WantState: measureUnmeasured, Reason: "event 104 is absent"},
		{Name: "range", EventIDs: []int64{101, 102, 103}, Log: line(strings.NewReplacer("timed_ids=101,103,110", "timed_ids=101-103", "last_id=110", "last_id=103").Replace(base)), WantState: measurePass, WantSeconds: new(0.8)},
		{Name: "overlap", EventIDs: []int64{101, 103}, Log: line(strings.Replace(base, "timed_ids=101,103,110", "timed_ids=101,103,110 unstamped_ids=103", 1)), WantState: measureUnmeasured, Reason: "overlaps"},
		{Name: "bad range", EventIDs: []int64{101, 103}, Log: line(strings.Replace(base, "timed_ids=101,103,110", "timed_ids=103-101", 1)), WantState: measureUnmeasured, Reason: "invalid compact"},
		{Name: "wrong total", EventIDs: []int64{101, 103}, Log: line(strings.Replace(base, "published=3", "published=4", 1)), WantState: measureUnmeasured, Reason: "sum to published"},
		{Name: "before commit excludes former slowest", EventIDs: []int64{101, 102, 103, 104}, Log: line(beforeCommit), WantState: measureUnmeasured, Reason: "event 102 is unstamped"},
		{Name: "before commit timed subset", EventIDs: []int64{101, 103, 104}, Log: line(beforeCommit), WantState: measurePass, WantRawSeconds: new(0.35), WantSeconds: new(0.7755)},
		{Name: "larger independent clock bound", EventIDs: []int64{101, 103, 104}, Log: line(beforeCommit), WantState: measurePass, WantRawSeconds: new(0.35), WantSeconds: new(0.85), ClockUncertaintyS: 0.5},
		{Name: "all no message", EventIDs: []int64{101, 102, 103, 104}, Log: line("published=4 first_id=101 last_id=104 no_send_ids=101-104"), WantState: measureUnmeasured, WantNoSend: 4, Reason: "no positive timed ACK population"},
		{Name: "refused answer", EventIDs: []int64{101}, Log: line("published=1 first_id=101 last_id=101 unacked_ids=101"), WantState: measureUnmeasured, Reason: "event 101 is unacked"},
		{Name: "already sent without observed answer", EventIDs: []int64{101}, Log: line("published=1 first_id=101 last_id=101 unacked_ids=101"), WantState: measureUnmeasured, Reason: "event 101 is unacked"},
		{Name: "unknown required answer", EventIDs: []int64{101}, Log: line("published=1 first_id=101 last_id=101 unacked_ids=101"), WantState: measureUnmeasured, Reason: "event 101 is unacked"},
		{Name: "before commit missing gap", EventIDs: []int64{101, 103}, Log: line(strings.Replace(base, "timed_ids=101,103,110", "timed_ids=101,103 unstamped_ids=110 commit_to_ack_before_commit_ids=110", 1)), WantState: measureUnmeasured, Reason: "before_commit_gap_ms"},
		{Name: "before commit nonfinite gap", EventIDs: []int64{101, 103}, Log: line(strings.Replace(base, "timed_ids=101,103,110", "timed_ids=101,103 unstamped_ids=110 commit_to_ack_before_commit_ids=110 commit_to_ack_before_commit_gap_ms=NaN", 1)), WantState: measureUnmeasured, Reason: "before_commit_gap_ms"},
		{Name: "before commit negative gap", EventIDs: []int64{101, 103, 104}, Log: line(strings.Replace(beforeCommit, "gap_ms=425.5", "gap_ms=-1", 1)), WantState: measureUnmeasured, Reason: "before_commit_gap_ms"},
		{Name: "before commit infinite gap", EventIDs: []int64{101, 103, 104}, Log: line(strings.Replace(beforeCommit, "gap_ms=425.5", "gap_ms=+Inf", 1)), WantState: measureUnmeasured, Reason: "before_commit_gap_ms"},
		{Name: "before commit orphan gap", EventIDs: []int64{101, 103}, Log: line(base + " commit_to_ack_before_commit_gap_ms=425.5"), WantState: measureUnmeasured, Reason: "before_commit_ids"},
		{Name: "before commit outside unstamped set", EventIDs: []int64{101, 103, 104}, Log: line(strings.Replace(beforeCommit, "before_commit_ids=102", "before_commit_ids=101", 1)), WantState: measureUnmeasured, Reason: "not a subset"},
		{Name: "failed then retried", EventIDs: []int64{101, 103}, Log: line("sent=3 published=0 first_id=101 last_id=110") + line(base), WantState: measurePass, WantSeconds: new(0.8)},
		{Name: "duplicate", EventIDs: []int64{101, 103}, Log: line(base) + line(base), WantState: measurePass, WantSeconds: new(0.8)},
	}
	if path, set := os.LookupEnv("LOADTEST_OUTBOX_PROOF_FIXTURE"); set {
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		external, err := decodeOutboxProducerFixtures(strings.NewReader(string(body)))
		if err != nil {
			t.Fatal(err)
		}
		cases = append(cases, external...)
	}
	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			if err := tc.validate(); err != nil {
				t.Fatal(err)
			}
			var batches []outboxSentBatch
			for text := range strings.SplitSeq(tc.Log, "\n") {
				if text == "" {
					continue
				}
				fields, err := parseLineFields(text)
				if err != nil {
					t.Fatal(err)
				}
				if b, ok := outboxSentBatchOf(fields); ok {
					batches = append(batches, b)
				}
			}
			if len(batches) == 0 {
				t.Fatal("fixture contains no sent-batch lines")
			}
			r := attributionPassesRecord{Passes: []attributionPass{{Events: len(tc.EventIDs), EventIDs: tc.EventIDs}}}
			r.withSentBatches(batches)
			r = publicAttribution(r)
			raw := attributionAckLine(r, r.largest())
			if tc.WantRawSeconds != nil && (raw.Value == nil || math.Abs(*raw.Value-*tc.WantRawSeconds) > 1e-9) {
				t.Fatalf("raw producer maximum = %+v, want %g s", raw, *tc.WantRawSeconds)
			}
			in := boundaryClockFixture()
			in.SharedProof, in.AttributionPasses = true, &r
			in.PGClock.Start.OffsetMs, in.PGClock.End.OffsetMs = new(tc.ClockUncertaintyS*1000), new(tc.ClockUncertaintyS*1000)
			m := outboxClockMeasures(in, []measure{raw})[0]
			if m.State != tc.WantState || (m.Value == nil) != (tc.WantSeconds == nil) || (tc.WantSeconds != nil && math.Abs(*m.Value-*tc.WantSeconds) > 1e-9) {
				t.Fatalf("producer log judgment = %+v, want %s with seconds %v", m, tc.WantState, tc.WantSeconds)
			}
			if tc.Reason != "" && !strings.Contains(m.Reason, tc.Reason) {
				t.Fatalf("reason %q does not contain %q", m.Reason, tc.Reason)
			}
			if r.Passes[0].AckAtMost != tc.WantAtMost || r.Passes[0].AckNoSend != tc.WantNoSend {
				t.Fatalf("producer population = %+v", r.Passes[0])
			}
		})
	}
}

func TestSharedRunProducerFixtureRejectsMalformedJSON(t *testing.T) {
	t.Parallel()
	valid := `[{"name":"timed","event_ids":[101,103,104],"log":"producer line","want_state":"pass","want_seconds":0,"want_at_most":false,"want_no_send":0}]`
	for _, tc := range []struct {
		name, body, reason string
	}{
		{name: "empty document", reason: "decode producer fixture"},
		{name: "empty array", body: `[]`, reason: "nonempty"},
		{name: "null array", body: `null`, reason: "nonempty"},
		{name: "object root", body: `{}`, reason: "decode producer fixture"},
		{name: "null case", body: `[null]`, reason: "required field"},
		{name: "unknown key", body: strings.Replace(valid, `"name":`, `"extra":true,"name":`, 1), reason: `unknown field "extra"`},
		{name: "misspelled key", body: strings.Replace(valid, `"want_at_most":`, `"want_at_mots":`, 1), reason: `"want_at_most"`},
		{name: "case variant key", body: strings.Replace(valid, `"name":`, `"Name":`, 1), reason: `"name"`},
		{name: "trailing array", body: valid + `[]`, reason: "trailing JSON"},
		{name: "trailing null", body: valid + `null`, reason: "trailing JSON"},
		{name: "trailing junk", body: valid + `junk`, reason: "trailing JSON"},
		{name: "blank name", body: strings.Replace(valid, `"timed"`, `" "`, 1), reason: "nonempty name"},
		{name: "blank log", body: strings.Replace(valid, `"producer line"`, `" \n\t"`, 1), reason: "nonempty log"},
		{name: "empty IDs", body: strings.Replace(valid, `[101,103,104]`, `[]`, 1), reason: "event_ids"},
		{name: "zero ID", body: strings.Replace(valid, `[101,103,104]`, `[0]`, 1), reason: "event_ids"},
		{name: "negative ID", body: strings.Replace(valid, `[101,103,104]`, `[-1]`, 1), reason: "event_ids"},
		{name: "duplicate ID", body: strings.Replace(valid, `[101,103,104]`, `[101,101]`, 1), reason: "event_ids"},
		{name: "descending IDs", body: strings.Replace(valid, `[101,103,104]`, `[103,101]`, 1), reason: "event_ids"},
		{name: "fractional ID", body: strings.Replace(valid, `[101,103,104]`, `[1.5]`, 1), reason: "event_ids"},
		{name: "overflowing ID", body: strings.Replace(valid, `[101,103,104]`, `[9223372036854775808]`, 1), reason: "event_ids"},
		{name: "unknown state", body: strings.Replace(valid, `"pass"`, `"passed"`, 1), reason: "want_state"},
		{name: "measured null time", body: strings.Replace(valid, `"want_seconds":0`, `"want_seconds":null`, 1), reason: "null exactly when unmeasured"},
		{name: "unmeasured numeric time", body: strings.Replace(valid, `"pass"`, `"unmeasured"`, 1), reason: "null exactly when unmeasured"},
		{name: "negative time", body: strings.Replace(valid, `"want_seconds":0`, `"want_seconds":-1`, 1), reason: "finite and nonnegative"},
		{name: "overflowing time", body: strings.Replace(valid, `"want_seconds":0`, `"want_seconds":1e999`, 1), reason: "want_seconds"},
		{name: "NaN time", body: strings.Replace(valid, `"want_seconds":0`, `"want_seconds":NaN`, 1), reason: "decode producer fixture"},
		{name: "string time", body: strings.Replace(valid, `"want_seconds":0`, `"want_seconds":"0"`, 1), reason: "want_seconds"},
		{name: "negative raw time", body: strings.Replace(valid, `"want_seconds":0`, `"want_seconds":0,"want_raw_seconds":-1`, 1), reason: "finite and nonnegative"},
		{name: "infinite raw time", body: strings.Replace(valid, `"want_seconds":0`, `"want_seconds":0,"want_raw_seconds":1e999`, 1), reason: "want_raw_seconds"},
		{name: "negative clock bound", body: strings.Replace(valid, `"want_seconds":0`, `"want_seconds":0,"clock_uncertainty_s":-1`, 1), reason: "finite and nonnegative"},
		{name: "infinite clock bound", body: strings.Replace(valid, `"want_seconds":0`, `"want_seconds":0,"clock_uncertainty_s":1e999`, 1), reason: "clock_uncertainty_s"},
		{name: "null clock bound", body: strings.Replace(valid, `"want_seconds":0`, `"want_seconds":0,"clock_uncertainty_s":null`, 1), reason: "cannot be null"},
		{name: "null reason", body: strings.Replace(valid, `"want_seconds":0`, `"want_seconds":0,"reason":null`, 1), reason: "cannot be null"},
		{name: "negative no-send count", body: strings.Replace(valid, `"want_no_send":0`, `"want_no_send":-1`, 1), reason: "want_no_send"},
		{name: "fractional no-send count", body: strings.Replace(valid, `"want_no_send":0`, `"want_no_send":0.5`, 1), reason: "want_no_send"},
		{name: "numeric boolean", body: strings.Replace(valid, `"want_at_most":false`, `"want_at_most":0`, 1), reason: "want_at_most"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := decodeOutboxProducerFixtures(strings.NewReader(tc.body)); err == nil || !strings.Contains(err.Error(), tc.reason) {
				t.Fatalf("fixture error = %v; want refusal containing %q", err, tc.reason)
			}
		})
	}
	var rows []map[string]json.RawMessage
	if err := json.Unmarshal([]byte(valid), &rows); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"name", "event_ids", "log", "want_state", "want_seconds", "want_at_most", "want_no_send"} {
		t.Run("missing "+field, func(t *testing.T) {
			kept := rows[0][field]
			delete(rows[0], field)
			body, err := json.Marshal(rows)
			rows[0][field] = kept
			if err != nil {
				t.Fatal(err)
			}
			if _, err := decodeOutboxProducerFixtures(strings.NewReader(string(body))); err == nil || !strings.Contains(err.Error(), `required field "`+field+`"`) {
				t.Fatalf("fixture error = %v; want missing required field %q", err, field)
			}
		})
		if field != "want_seconds" {
			t.Run("null "+field, func(t *testing.T) {
				kept := rows[0][field]
				rows[0][field] = json.RawMessage(`null`)
				body, err := json.Marshal(rows)
				rows[0][field] = kept
				if err != nil {
					t.Fatal(err)
				}
				if _, err := decodeOutboxProducerFixtures(strings.NewReader(string(body))); err == nil || !strings.Contains(err.Error(), "cannot be null") {
					t.Fatalf("fixture error = %v; want null %q refused", err, field)
				}
			})
		}
	}
}

func TestSharedRunProducerFixturePreservesExplicitZeroAndOptionalFields(t *testing.T) {
	t.Parallel()
	body := `[
		{"name":"zero","event_ids":[101],"log":"producer line","want_state":"pass","want_seconds":0,"want_at_most":false,"want_no_send":0},
		{"name":"optional","event_ids":[101,103,104],"log":"producer line","want_state":"fail","want_seconds":1.2755,"want_raw_seconds":0.35,"want_at_most":true,"want_no_send":1,"reason":"clock bound","clock_uncertainty_s":0.9255},
		{"name":"no send","event_ids":[101],"log":"producer line","want_state":"unmeasured","want_seconds":null,"want_raw_seconds":null,"want_at_most":false,"want_no_send":1}
	]` + "\n\t "
	cases, err := decodeOutboxProducerFixtures(strings.NewReader(body))
	if err != nil || len(cases) != 3 {
		t.Fatalf("valid explicit fixtures = %+v, %v; want three cases", cases, err)
	}
	zero, optional, noSend := cases[0], cases[1], cases[2]
	if zero.WantSeconds == nil || *zero.WantSeconds != 0 || zero.WantAtMost || zero.WantNoSend != 0 || zero.WantRawSeconds != nil || zero.Reason != "" || zero.ClockUncertaintyS != 0 {
		t.Fatalf("explicit zero/false or optional defaults changed: %+v", zero)
	}
	if optional.WantState != measureFail || optional.WantSeconds == nil || *optional.WantSeconds != 1.2755 || optional.WantRawSeconds == nil || *optional.WantRawSeconds != 0.35 ||
		!optional.WantAtMost || optional.WantNoSend != 1 || optional.Reason != "clock bound" || optional.ClockUncertaintyS != 0.9255 {
		t.Fatalf("optional expectations changed: %+v", optional)
	}
	if noSend.WantState != measureUnmeasured || noSend.WantSeconds != nil || noSend.WantRawSeconds != nil || noSend.WantNoSend != 1 {
		t.Fatalf("all-no-send absent time changed: %+v", noSend)
	}
}

func TestSharedRunACKMaximumKeepsProvenOwnFailures(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name            string
		own, outside    float64
		uncertainty     float64
		want            measureState
		seconds         *float64
		atMost, reverse bool
	}{
		{name: "own slow dominates", own: 1200, outside: 5, want: measureFail, seconds: new(1.2)},
		{name: "outside slow dominates proven failure", own: 1200, outside: 1300, want: measureFail, seconds: new(1.3), atMost: true},
		{name: "outside slow alone is uncertain", own: 500, outside: 1300, want: measureUnmeasured},
		{name: "own wins equality", own: 800, outside: 800, want: measurePass, seconds: new(0.8)},
		{name: "slow equality fails", own: 1200, outside: 1200, want: measureFail, seconds: new(1.2)},
		{name: "outside plus clock is uncertain", own: 500, outside: 800, uncertainty: 0.3, want: measureUnmeasured, atMost: true},
		{name: "own plus clock proves failure", own: 800, outside: 900, uncertainty: 0.201, want: measureFail, seconds: new(1.101), atMost: true},
		{name: "own plus clock defeats unknown outside maximum", own: 800, outside: 1300, uncertainty: 0.201, want: measureFail, seconds: new(1.001)},
		{name: "own corrected equality is not failure", own: 750, outside: 900, uncertainty: 0.25, want: measureUnmeasured, atMost: true},
		{name: "reverse order preserves failure", own: 1200, outside: 5, want: measureFail, seconds: new(1.2), reverse: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lines := []string{
				fmt.Sprintf("time=2026-12-01T12:04:03.100Z level=INFO msg=%q instance=publisher started=2026-12-01T12:04:02.900Z sent=1 published=1 first_id=101 last_id=101 timed_ids=101 max_commit_to_ack_ms=%g max_commit_to_ack_id=101 commit_to_ack_sent_stamped=1", outboxSentBatchMessage, tc.own),
				fmt.Sprintf("time=2026-12-01T12:04:03.200Z level=INFO msg=%q instance=publisher started=2026-12-01T12:04:03.000Z sent=2 published=2 first_id=103 last_id=104 timed_ids=103-104 max_commit_to_ack_ms=%g max_commit_to_ack_id=104 commit_to_ack_sent_stamped=2", outboxSentBatchMessage, tc.outside),
			}
			if tc.reverse {
				lines[0], lines[1] = lines[1], lines[0]
			}
			var batches []outboxSentBatch
			for _, text := range lines {
				fields, err := parseLineFields(text)
				if err != nil {
					t.Fatal(err)
				}
				batch, ok := outboxSentBatchOf(fields)
				if !ok {
					t.Fatal("producer fixture did not parse as a sent batch")
				}
				batches = append(batches, batch)
			}
			r := attributionPassesRecord{Passes: []attributionPass{{Events: 2, EventIDs: []int64{101, 103}}}}
			r.withSentBatches(batches)
			body, err := json.Marshal(publicAttribution(r))
			if err != nil {
				t.Fatal(err)
			}
			r = attributionPassesRecord{}
			if err := json.Unmarshal(body, &r); err != nil {
				t.Fatal(err)
			}
			in := boundaryClockFixture()
			in.SharedProof, in.AttributionPasses = true, &r
			in.PGClock.Start.OffsetMs, in.PGClock.End.OffsetMs = new(tc.uncertainty*1000), new(tc.uncertainty*1000)
			got := outboxClockMeasures(in, []measure{attributionAckLine(r, r.largest())})[0]
			if got.State != tc.want || (got.Value == nil) != (tc.seconds == nil) ||
				(tc.seconds != nil && math.Abs(*got.Value-*tc.seconds) > 1e-9) || r.Passes[0].AckAtMost != tc.atMost {
				t.Fatalf("mixed maxima = %+v, at most %t; want %s, seconds %v, at most %t", got, r.Passes[0].AckAtMost, tc.want, tc.seconds, tc.atMost)
			}
		})
	}
}

func TestSharedRunPublishedMembershipRejectsInvalidEvidence(t *testing.T) {
	t.Parallel()
	compact := `time=2026-12-01T12:04:03.100Z level=INFO msg="dispatch outbox: sent batch" instance=publisher started=2026-12-01T12:04:02.900Z sent=4 published=4 first_id=1 last_id=4 timed_ids=1,3-4 unstamped_ids=2 commit_to_ack_before_commit_ids=2 commit_to_ack_before_commit_gap_ms=425.5 max_commit_to_ack_ms=350 max_commit_to_ack_id=3 commit_to_ack_sent_stamped=3`
	oldBracket := `time=2026-12-29T13:31:07.044Z level=INFO msg="dispatch outbox: sent batch" instance=11f318bf-20ad-4c94-9d73-fe55e39298d0 sent=4 published=4 first_id=1 last_id=4 started=2026-12-29T13:31:07.025Z max_commit_to_ack_ms=350 max_commit_to_ack_id=3 commit_to_ack_sent_stamped=3 commit_to_ack_before_commit_ids=[2] commit_to_ack_before_commit_gap_ms=425.5 timed_ids=1,3-4 unstamped_ids=2`
	oldNoSend := `time=2026-12-29T13:31:06.775Z level=INFO msg="dispatch outbox: sent batch" instance=1c922216-a127-4cc6-a3b8-7b732480d4af sent=0 published=1 first_id=0 last_id=0 started=2026-12-29T13:31:06.762Z commit_to_ack_sent_stamped=0 no_send_ids=3`
	oldAllNoSend := `time=2026-12-29T13:31:06.896Z level=INFO msg="dispatch outbox: sent batch" instance=ce2f7943-5500-4b48-b1ac-61626efd73e8 sent=0 published=4 first_id=0 last_id=0 started=2026-12-29T13:31:06.884Z commit_to_ack_sent_stamped=0 no_send_ids=1-4`
	narrow := `time=2026-12-01T12:04:03.200Z level=INFO msg="dispatch outbox: sent batch" instance=publisher started=2026-12-01T12:04:03.000Z sent=2 published=2 first_id=2 last_id=3 timed_ids=2-3 max_commit_to_ack_ms=350 max_commit_to_ack_id=3 commit_to_ack_sent_stamped=2`
	parse := func(text string) outboxSentBatch {
		t.Helper()
		fields, err := parseLineFields(text)
		if err != nil {
			t.Fatal(err)
		}
		batch, ok := outboxSentBatchOf(fields)
		if !ok {
			t.Fatal("fixture did not parse as a sent batch")
		}
		return batch
	}
	for _, tc := range []struct {
		name, line, reason string
	}{
		{"old bracketed diagnostic", oldBracket, "invalid commit_to_ack_before_commit_ids"},
		{"old no-send zero bounds", oldNoSend, "first_id/last_id"},
		{"old all-no-send zero bounds", oldAllNoSend, "first_id/last_id"},
		{"zero gap", strings.Replace(compact, "gap_ms=425.5", "gap_ms=0", 1), "commit_to_ack_before_commit_gap_ms"},
		{"below threshold gap", strings.Replace(compact, "gap_ms=425.5", "gap_ms=9.999", 1), "commit_to_ack_before_commit_gap_ms"},
		{"exact threshold gap", strings.Replace(compact, "gap_ms=425.5", "gap_ms=10", 1), "commit_to_ack_before_commit_gap_ms"},
		{"missing gap", strings.Replace(compact, " commit_to_ack_before_commit_gap_ms=425.5", "", 1), "commit_to_ack_before_commit_gap_ms"},
		{"nonfinite gap", strings.Replace(compact, "gap_ms=425.5", "gap_ms=NaN", 1), "commit_to_ack_before_commit_gap_ms"},
		{"infinite gap", strings.Replace(compact, "gap_ms=425.5", "gap_ms=+Inf", 1), "commit_to_ack_before_commit_gap_ms"},
		{"negative gap", strings.Replace(compact, "gap_ms=425.5", "gap_ms=-1", 1), "commit_to_ack_before_commit_gap_ms"},
		{"orphan gap", strings.Replace(compact, " commit_to_ack_before_commit_ids=2", "", 1), "commit_to_ack_before_commit_ids"},
		{"diagnostic outside subset", strings.Replace(compact, "before_commit_ids=2", "before_commit_ids=1", 1), "not a subset"},
		{"duplicate diagnostic", strings.Replace(compact, "before_commit_ids=2", "before_commit_ids=2,2", 1), "invalid commit_to_ack_before_commit_ids"},
		{"descending diagnostic", strings.Replace(compact, "before_commit_ids=2", "before_commit_ids=2,1", 1), "invalid commit_to_ack_before_commit_ids"},
		{"bracketed partition", strings.Replace(compact, "timed_ids=1,3-4", "timed_ids=[1,3,4]", 1), "invalid compact ID ranges"},
		{"loose lower bound", strings.Replace(narrow, "first_id=2", "first_id=1", 1), "first_id/last_id"},
		{"loose upper bound", strings.Replace(narrow, "last_id=3", "last_id=4", 1), "first_id/last_id"},
		{"zero published populated sets", strings.Replace(compact, "published=4", "published=0", 1), "sum to published"},
		{"zero published empty sets nonzero bounds", `time=2026-12-01T12:04:03.300Z level=INFO msg="dispatch outbox: sent batch" sent=0 published=0 first_id=1 last_id=4 timed_ids=""`, "first_id/last_id"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			batch := parse(tc.line)
			if _, reason := batch.publishedMembership(); !strings.Contains(reason, tc.reason) {
				t.Fatalf("membership refusal = %q; want %q", reason, tc.reason)
			}
			r := attributionPassesRecord{Passes: []attributionPass{{Events: 3, EventIDs: []int64{1, 3, 4}}}}
			r.withSentBatches([]outboxSentBatch{batch, parse(compact)})
			r = publicAttribution(r)
			in := boundaryClockFixture()
			in.SharedProof, in.AttributionPasses = true, &r
			got := outboxClockMeasures(in, []measure{attributionAckLine(r, r.largest())})[0]
			if got.State != measureUnmeasured || got.Value != nil || !strings.Contains(got.Reason, tc.reason) {
				t.Fatalf("invalid evidence followed by valid coverage = %+v; want absent time and reason %q", got, tc.reason)
			}
		})
	}
}

func TestSharedRunPublishedMembershipKeepsValidEvidence(t *testing.T) {
	t.Parallel()
	compact := `time=2026-12-01T12:04:03.100Z level=INFO msg="dispatch outbox: sent batch" instance=publisher started=2026-12-01T12:04:02.900Z sent=4 published=4 first_id=1 last_id=4 timed_ids=1,3-4 unstamped_ids=2 commit_to_ack_before_commit_ids=2 commit_to_ack_before_commit_gap_ms=425.5 max_commit_to_ack_ms=350 max_commit_to_ack_id=3 commit_to_ack_sent_stamped=3`
	for _, tc := range []struct {
		name, line, reason string
		ids                []int64
		state              measureState
		raw, corrected     *float64
		noSend, unstamped  int
	}{
		{name: "compact timed subset", line: compact, ids: []int64{1, 3, 4}, state: measurePass, raw: new(0.35), corrected: new(0.7755)},
		{name: "before-commit selected event", line: compact, ids: []int64{1, 2, 3, 4}, state: measureUnmeasured, unstamped: 1, reason: "event 2 is unstamped"},
		{name: "gap just above threshold", line: strings.Replace(compact, "gap_ms=425.5", "gap_ms=10.001", 1), ids: []int64{1, 3, 4}, state: measurePass, raw: new(0.35), corrected: new(0.360001)},
		{name: "nonadjacent compact diagnostic", line: strings.NewReplacer("sent=4 ", "sent=7 ", "published=4", "published=7", "last_id=4", "last_id=7", "unstamped_ids=2 ", "unstamped_ids=2,5-7 ", "before_commit_ids=2 ", "before_commit_ids=2,5-7 ").Replace(compact), ids: []int64{1, 3, 4}, state: measurePass, raw: new(0.35), corrected: new(0.7755)},
		{name: "no-send on both sides", line: `time=2026-12-01T12:04:03.100Z level=INFO msg="dispatch outbox: sent batch" sent=2 published=4 first_id=1 last_id=4 timed_ids=2-3 no_send_ids=1,4 max_commit_to_ack_ms=350 max_commit_to_ack_id=3 commit_to_ack_sent_stamped=2`, ids: []int64{1, 2, 3, 4}, state: measurePass, raw: new(0.35), corrected: new(0.35), noSend: 2},
		{name: "unacked on both sides", line: `time=2026-12-01T12:04:03.100Z level=INFO msg="dispatch outbox: sent batch" sent=2 published=4 first_id=1 last_id=4 timed_ids=2-3 unacked_ids=1,4 max_commit_to_ack_ms=350 max_commit_to_ack_id=3 commit_to_ack_sent_stamped=2`, ids: []int64{1, 2, 3, 4}, state: measureUnmeasured, reason: "event 1 is unacked"},
		{name: "all no-send absent time", line: `time=2026-12-01T12:04:03.100Z level=INFO msg="dispatch outbox: sent batch" sent=0 published=4 first_id=1 last_id=4 no_send_ids=1-4`, ids: []int64{1, 2, 3, 4}, state: measureUnmeasured, noSend: 4, reason: "no positive timed ACK population"},
		{name: "empty unpublished batch before coverage", line: "time=2026-12-01T12:04:03.000Z level=INFO msg=\"dispatch outbox: sent batch\" sent=0 published=0 first_id=0 last_id=0 timed_ids=\"\"\n" + compact, ids: []int64{1, 3, 4}, state: measurePass, raw: new(0.35), corrected: new(0.7755)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var batches []outboxSentBatch
			for text := range strings.SplitSeq(tc.line, "\n") {
				fields, err := parseLineFields(text)
				if err != nil {
					t.Fatal(err)
				}
				batch, ok := outboxSentBatchOf(fields)
				if !ok {
					t.Fatal("fixture did not parse as a sent batch")
				}
				if _, reason := batch.publishedMembership(); reason != "" {
					t.Fatalf("valid compact membership was refused: %s", reason)
				}
				batches = append(batches, batch)
			}
			r := attributionPassesRecord{Passes: []attributionPass{{Events: len(tc.ids), EventIDs: tc.ids}}}
			r.withSentBatches(batches)
			r = publicAttribution(r)
			raw := attributionAckLine(r, r.largest())
			if tc.raw != nil && (raw.Value == nil || math.Abs(*raw.Value-*tc.raw) > 1e-9) {
				t.Fatalf("raw maximum = %+v; want %g", raw, *tc.raw)
			}
			in := boundaryClockFixture()
			in.SharedProof, in.AttributionPasses = true, &r
			got := outboxClockMeasures(in, []measure{raw})[0]
			pass := r.Passes[0]
			if got.State != tc.state || (got.Value == nil) != (tc.corrected == nil) ||
				(tc.corrected != nil && math.Abs(*got.Value-*tc.corrected) > 1e-9) || !strings.Contains(got.Reason, tc.reason) ||
				pass.AckNoSend != tc.noSend || pass.AckUnstamped != tc.unstamped {
				t.Fatalf("compact membership = %+v, no-send %d, unstamped %d; want %s, corrected %v, reason %q, no-send %d, unstamped %d", got, pass.AckNoSend, pass.AckUnstamped, tc.state, tc.corrected, tc.reason, tc.noSend, tc.unstamped)
			}
		})
	}
}
