package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// The judge's exit status is read from the gated measures alone: 1 naming each that fails, else 2
// naming each that is unmeasured, else 0.
func TestReportExitFollowsTheGatedMeasures(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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

func TestFixturePreparationReportsTheRecordedChangedEventCount(t *testing.T) {
	t.Parallel()
	const checksum = "9b0349e48790a80eafe98e3698f999024579020d3cc54289f5d83af037fd6ca0"
	for _, count := range []int64{1, 7} {
		step := judgeInputFixture(t)
		record := map[string]any{"fixture_preparation": map[string]any{
			"ran": true, "seed_dump_sha256": checksum, "project": "LINUX", "person": "person-seed", "events_changed": count,
		}}
		writeJudgeStepJSON(t, step, replayPreparedFile, record)
		readAssembledInput(t, step)
		in, run, err := readJudgeInput(step)
		if err != nil {
			t.Fatal(err)
		}
		rep := judgeReport(in, run, runJudgeMeasures(in))
		if rep.FixturePreparation == nil || rep.FixturePreparation.EventsChanged == nil || *rep.FixturePreparation.EventsChanged != count {
			t.Fatalf("the report lost the recorded changed-event count %d: %+v", count, rep.FixturePreparation)
		}
		md := renderReportMarkdown(rep)
		want := "changed " + strconv.FormatInt(count, 10) + " project.created"
		if !strings.Contains(md, want) || !strings.Contains(md, checksum) || !strings.Contains(md, "LINUX") {
			t.Errorf("the fixture preparation section lost its measured count or source: %s", md)
		}
	}
	for _, raw := range []string{`{}`, `{"fixture_preparation":{}}`, `{"fixture_preparation":{"ran":true}}`, `{"broken":`} {
		step := t.TempDir()
		if err := os.WriteFile(filepath.Join(step, replayPreparedFile), []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
		preparation := readStepFixturePreparation(step)
		var b strings.Builder
		renderFixturePreparationMarkdown(&b, preparation)
		if strings.Contains(b.String(), "Fixture preparation ran: changed") {
			t.Errorf("unread or absent preparation evidence reports success: %s", b.String())
		}
	}
	var absent strings.Builder
	renderFixturePreparationMarkdown(&absent, readStepFixturePreparation(t.TempDir()))
	if !strings.Contains(absent.String(), "Unrecorded:") {
		t.Errorf("an absent preparation record is not unrecorded: %s", absent.String())
	}
}

func TestGraphQLPricingWindowIsReported(t *testing.T) {
	t.Parallel()
	const fingerprint = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	for _, tc := range []struct {
		name     string
		unpriced int
	}{{"fully priced window", 0}, {"unpriced in window", 1}} {
		t.Run(tc.name, func(t *testing.T) {
			step := judgeInputFixture(t)
			fake := githubFakeWindow{
				From: withSyntheticGraphQLPricing(t, budgetCounts(0, 100, 0, 0, 0, 0),
					`{"table_sha256":"`+syntheticPricingHash+`","priced":{"synthetic.z":4,"synthetic.a":7,"synthetic.before":9},"unpriced":{"`+fingerprint+`":7}}`),
				To: withSyntheticGraphQLPricing(t, budgetCounts(0, 5100, 0, 0, 0, 0),
					`{"table_sha256":"`+syntheticPricingHash+`","priced":{"synthetic.z":6,"synthetic.a":10,"synthetic.before":9},"unpriced":{"`+fingerprint+`":`+strconv.Itoa(7+tc.unpriced)+`}}`),
			}
			writeJudgeStepJSON(t, step, githubFakeFile, fake)
			assembled := readAssembledInput(t, step)
			assertPricing := func(name string, value any) {
				t.Helper()
				b, err := json.Marshal(value)
				if err != nil {
					t.Fatal(err)
				}
				var run struct {
					Pricing *struct {
						TableSHA256 string         `json:"table_sha256"`
						Priced      map[string]int `json:"priced"`
						Unpriced    map[string]int `json:"unpriced"`
					} `json:"graphql_pricing"`
				}
				if err := json.Unmarshal(b, &run); err != nil {
					t.Fatal(err)
				}
				if run.Pricing == nil {
					t.Fatalf("%s JSON has no window pricing record: %s", name, b)
				}
				if p := run.Pricing; p.TableSHA256 != syntheticPricingHash || len(p.Priced) != 2 || p.Priced["synthetic.a"] != 3 || p.Priced["synthetic.z"] != 2 || len(p.Unpriced) != tc.unpriced || p.Unpriced[fingerprint] != tc.unpriced {
					t.Errorf("%s pricing = %+v, want the table hash, priced window counts a:3 and z:2, and %d unpriced", name, p, tc.unpriced)
				}
			}
			assertPricing("assembled judge input", assembled.Run)
			in, run, err := readJudgeInput(step)
			if err != nil {
				t.Fatal(err)
			}
			rep := judgeReport(in, run, runJudgeMeasures(in))
			b, err := json.Marshal(rep)
			if err != nil {
				t.Fatal(err)
			}
			var wire struct {
				Run json.RawMessage `json:"run"`
			}
			if err := json.Unmarshal(b, &wire); err != nil {
				t.Fatal(err)
			}
			assertPricing("report", wire.Run)
			md := renderReportMarkdown(rep)
			for _, want := range []string{"GraphQL pricing", syntheticPricingHash, "synthetic.a", "synthetic.z"} {
				if !strings.Contains(md, want) {
					t.Errorf("REPORT.md lacks pricing identity %q:\n%s", want, md)
				}
			}
			if strings.Contains(md, "synthetic.before") || strings.Index(md, "synthetic.a") >= strings.Index(md, "synthetic.z") {
				t.Errorf("REPORT.md does not name only the window's priced kinds in sorted order:\n%s", md)
			}
		})
	}
}

func TestGraphQLPricingWithoutTableReportsUnpricedWindow(t *testing.T) {
	t.Parallel()
	step := judgeInputFixture(t)
	const fingerprint = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	fake := githubFakeWindow{
		From: withSyntheticGraphQLPricing(t, budgetCounts(0, 100, 0, 0, 0, 0),
			`{"table_sha256":"","priced":{},"unpriced":{"`+fingerprint+`":7}}`),
		To: withSyntheticGraphQLPricing(t, budgetCounts(0, 101, 0, 0, 0, 0),
			`{"table_sha256":"","priced":{},"unpriced":{"`+fingerprint+`":8}}`),
	}
	writeJudgeStepJSON(t, step, githubFakeFile, fake)
	readAssembledInput(t, step)
	in, run, err := readJudgeInput(step)
	if err != nil {
		t.Fatal(err)
	}
	rep := judgeReport(in, run, runJudgeMeasures(in))
	b, err := json.Marshal(rep)
	if err != nil {
		t.Fatal(err)
	}
	var wire struct {
		Run struct {
			Pricing *struct {
				TableSHA256 string         `json:"table_sha256"`
				Unpriced    map[string]int `json:"unpriced"`
			} `json:"graphql_pricing"`
		} `json:"run"`
	}
	if err := json.Unmarshal(b, &wire); err != nil {
		t.Fatal(err)
	}
	if p := wire.Run.Pricing; p == nil || p.TableSHA256 != "" || len(p.Unpriced) != 1 || p.Unpriced[fingerprint] != 1 {
		t.Fatalf("no-table report lost the unpriced window: %s", b)
	}
	md := renderReportMarkdown(rep)
	if !strings.Contains(md, "GraphQL pricing") || !strings.Contains(md, "Unrecorded") || !strings.Contains(md, fingerprint) {
		t.Errorf("no-table report does not show missing pricing and the unpriced fingerprint:\n%s", md)
	}
}
