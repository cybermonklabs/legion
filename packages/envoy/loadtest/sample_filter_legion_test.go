package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestLegionSampleFilterKeepsErrorClassificationWithoutErrorProse(t *testing.T) {
	t.Parallel()
	for name, input := range map[string]struct {
		ok, reason string
		failed     bool
	}{
		"daemon read": {"false", "Get https://daemon.example.invalid:8766/private: dial tcp 192.0.2.55:8766: connection refused", true},
		"record read": {"false", "record: write https://daemon.example.invalid:8766/private: 192.0.2.55:8766 refused", false},
		"success":     {"true", "", false},
	} {
		t.Run(name, func(t *testing.T) {
			fields := []lineField{
				{Key: "time", Value: "2026-11-30T10:00:00Z"},
				{Key: "msg", Value: "legion intake: whole read"},
				{Key: "project", Value: "LGA"},
				{Key: "ok", Value: input.ok},
				{Key: "stateSeq", Value: "5"},
				{Key: "stateId", Value: "s0"},
				{Key: "bytes", Value: "1000"},
				{Key: "duration", Value: "150ms"},
				{Key: "error", Value: input.reason},
			}
			sample := stubSample{Day: "2026-11-30", Source: "a test", Lines: mustRaw(t, renderLineFields(fields))}
			out, err := filterStandInSample("legion", sampleFilterInput(t, sample))
			if err != nil {
				t.Fatal(err)
			}
			var text string
			if err := json.Unmarshal(out.Lines[0], &text); err != nil {
				t.Fatal(err)
			}
			for _, private := range []string{"daemon.example.invalid", "192.0.2.55", "/private", "connection refused"} {
				if strings.Contains(text, private) {
					t.Errorf("filtered sample retains private error prose %q: %s", private, text)
				}
			}
			got, err := stubLegionLine(out, 0)
			if err != nil {
				t.Fatal(err)
			}
			if got.answer.failed != input.failed || got.ok != (input.ok == "true") || got.project != "LGA" || got.seq != 5 || got.stateID != "s0" || got.answer.size != 1000 || got.answer.took != 150*time.Millisecond {
				t.Errorf("filtered read %+v, want unchanged classification, state and timing", got)
			}
			again, err := filterStandInSample("legion", sampleFilterInput(t, out))
			if err != nil || string(again.Lines[0]) != string(out.Lines[0]) {
				t.Errorf("filtering the sanitized sample again changes it: %s (%v)", again.Lines, err)
			}
		})
	}
}
