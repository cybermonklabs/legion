package main

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

// The judge's exit status is read from the gated measures alone: 1 naming each that fails, else 2
// naming each that is unmeasured, else 0.
func TestReportExitFollowsTheGatedMeasures(t *testing.T) {
	gated := func(id string, state measureState) measure { return measure{ID: id, Gated: true, State: state} }
	diagnostic := func(id string, state measureState) measure { return measure{ID: id, State: state} }
	for _, tc := range []struct {
		name     string
		measures []measure
		code     int
		named    []string
	}{
		{"every gated measure passes", []measure{gated("a", measurePass), gated("b", measurePass)}, 0, nil},
		{"a diagnostic that fails decides nothing", []measure{gated("a", measurePass), diagnostic("d", measureFail)}, 0, nil},
		{"a diagnostic unmeasured decides nothing", []measure{gated("a", measurePass), diagnostic("d", measureUnmeasured)}, 0, nil},
		{"one gated fail", []measure{gated("a", measurePass), gated("b", measureFail)}, 1, []string{"b"}},
		{"each fail named, in order", []measure{gated("b", measureFail), gated("a", measurePass), gated("c", measureFail)}, 1, []string{"b", "c"}},
		{"a fail outranks an unmeasured", []measure{gated("u", measureUnmeasured), gated("f", measureFail)}, 1, []string{"f"}},
		{"unmeasured and no fail", []measure{gated("a", measurePass), gated("u", measureUnmeasured), diagnostic("d", measureFail)}, 2, []string{"u"}},
		{"a gated measure in no state is unmeasured", []measure{gated("a", measurePass), gated("s", "")}, 2, []string{"s"}},
	} {
		code, named := reportExit(tc.measures)
		if code != tc.code || !slices.Equal(named, tc.named) {
			t.Errorf("%s: reportExit = %d %v, want %d %v", tc.name, code, named, tc.code, tc.named)
		}
	}
}

// A measure is written with its state's own word and an unmeasured value as null, so a sibling's
// check reads the report's states as K5 names them.
func TestAMeasureWritesItsStateAndANullValue(t *testing.T) {
	limit := 0.3
	b, err := json.Marshal(measure{ID: "family.issue-read.read.p95", Unit: unitSeconds, Limit: &limit, Comparison: compareAtMost,
		Gated: true, State: measureUnmeasured, Reason: "no request in the window"})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"value":null`, `"state":"unmeasured"`, `"comparison":"\u003c="`, `"gated":true`, `"limit":0.3`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("measure JSON %s lacks %s", b, want)
		}
	}
}
