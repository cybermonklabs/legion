package modelreplay

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"reflect"
	"strings"
	"testing"
)

func TestReadITF(t *testing.T) {
	t.Parallel()
	trace, err := readTraceFile("testdata/trace.itf.json")
	if err != nil {
		t.Fatal(err)
	}
	want := Trace{
		Name: "trace.itf.json",
		Vars: []string{"payload"},
		States: []State{
			{Index: 0, Action: "init", NondetPicks: Record{"c": Variant{Tag: "None", Value: Tuple{}}}, Vars: Record{
				"payload": Record{
					"list": List{true, "text"},
					"set":  Set{new(big.Int).Lsh(big.NewInt(-1), 80)},
					"map":  Map{{Key: Tuple{"a", "b"}, Value: Variant{Tag: "Some", Value: Record{"name": "a"}}}},
				},
			}},
			{Index: 1, Action: "acquire", NondetPicks: Record{"c": Variant{Tag: "Some", Value: "a"}}, Vars: Record{"payload": Set{"a"}}},
			{Index: 2, Action: "release", NondetPicks: Record{"c": Variant{Tag: "Some", Value: "a"}}, Vars: Record{"payload": Set{}}},
		},
	}
	if !reflect.DeepEqual(trace, want) {
		t.Fatalf("trace:\n got %#v\nwant %#v", trace, want)
	}
}

func TestReadITFRefusesUnreadableTraces(t *testing.T) {
	t.Parallel()
	const state = `{"#meta":{"index":0},"mbt::actionTaken":"init","mbt::nondetPicks":{}}`
	const valid = `{"vars":[],"states":[` + state + `]}`
	for _, tc := range []struct{ name, input, want string }{
		{"empty", "", "empty ITF input"},
		{"whitespace only", " \n", "empty ITF input"},
		{"no states", `{"vars":[],"states":[]}`, "ITF trace has no states"},
		{"truncated", `{"vars":[],"states":[`, "unexpected EOF"},
		{"non JSON", `trace`, "read ITF trace"},
		{"second JSON value", valid + "{}", "extra JSON value"},
		{"trailing junk", valid + "!", "after first value"},
		{"missing index", `{"vars":[],"states":[{}]}`, "#meta.index"},
		{"missing variable", `{"vars":["x"],"states":[` + state + `]}`, `missing variable "x"`},
		{"malformed map", `{"vars":["x"],"states":[` + strings.TrimSuffix(state, "}") + `,"x":{"#map":[["key"]]}}]}`, "#map entry 0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			trace, err := ReadITF(strings.NewReader(tc.input))
			if err == nil || !strings.Contains(err.Error(), tc.want) || len(trace.States) != 0 {
				t.Fatalf("ReadITF gave %v, %v; want no trace and error containing %q", trace, err, tc.want)
			}
		})
	}
}

// Embed TB for its unexported method. Record the reporting methods Replay uses.
type recordingTB struct {
	testing.TB
	name    string
	logs    []string
	message string
}

type replayFatal struct{}

func (*recordingTB) Helper() {}

func (t *recordingTB) Name() string { return t.name }

func (t *recordingTB) Logf(format string, args ...any) {
	t.logs = append(t.logs, fmt.Sprintf(format, args...))
}
func (t *recordingTB) Fatalf(format string, args ...any) {
	t.message = fmt.Sprintf(format, args...)
	panic(replayFatal{}) // Stop the adapter as testing.TB.Fatalf would.
}

func TestReplayStopsAtFirstDifference(t *testing.T) {
	t.Parallel()
	trace, err := readTraceFile("testdata/trace.itf.json")
	if err != nil {
		t.Fatal(err)
	}
	fake := &recordingTB{}
	var seen []int
	func() {
		defer func() {
			if result := recover(); result != (replayFatal{}) {
				t.Fatalf("Replay did not stop with Fatalf: %v", result)
			}
		}()
		Replay(fake, trace, func(state State) error {
			seen = append(seen, state.Index)
			if state.Index == 0 {
				return nil
			}
			return errors.New("different holders")
		})
	}()
	if !reflect.DeepEqual(seen, []int{0, 1}) {
		t.Fatalf("visited states %v, want [0 1]", seen)
	}
	if want := "state 1 (acquire): different holders"; fake.message != want {
		t.Fatalf("Fatalf reported %q, want %q", fake.message, want)
	}
	if len(fake.logs) != 0 {
		t.Fatalf("an ordinary assertion became a model disagreement: %v", fake.logs)
	}
}

func TestReplayReportsOnlyComparedDisagreements(t *testing.T) {
	t.Parallel()
	trace, err := readTraceFile("testdata/trace.itf.json")
	if err != nil {
		t.Fatal(err)
	}
	refusal := Disagree(errors.New("the model refuses but the code approves"), "readiness",
		"pr", "2", "model", "barred", "code", "ready",
		"test", "another test", "state", "99", "action", "another action", "kind", "another kind")
	records := Disagree(errors.New("the recorded head differs"), "records", "pr", "2")
	for _, tc := range []struct {
		name  string
		err   error
		facts []map[string]string
	}{
		{"plain-assertion", errors.New("a coverage assertion failed"), nil},
		{"wrapped-comparison", fmt.Errorf("readiness: %w", refusal), []map[string]string{
			{"kind": "readiness", "pr": "2", "model": "barred", "code": "ready"},
		}},
		{"joined-comparisons", errors.Join(errors.New("an ordinary assertion"), refusal, fmt.Errorf("records: %w", records)), []map[string]string{
			{"kind": "readiness", "pr": "2", "model": "barred", "code": "ready"},
			{"kind": "records", "pr": "2"},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := &recordingTB{name: t.Name()}
			var seen []int
			func() {
				defer func() {
					if result := recover(); result != (replayFatal{}) {
						t.Fatalf("Replay did not stop with Fatalf: %v", result)
					}
				}()
				Replay(fake, trace, func(state State) error {
					seen = append(seen, state.Index)
					if state.Index == 0 {
						return nil
					}
					return tc.err
				})
			}()
			if !reflect.DeepEqual(seen, []int{0, 1}) {
				t.Fatalf("visited states %v, want [0 1]", seen)
			}
			if want := "state 1 (acquire): " + tc.err.Error(); fake.message != want {
				t.Fatalf("failure changed: got %q, want %q", fake.message, want)
			}
			if len(fake.logs) != len(tc.facts) {
				t.Fatalf("disagreement records %v, want %v", fake.logs, tc.facts)
			}
			for index, line := range fake.logs {
				encoded, ok := strings.CutPrefix(line, DisagreementPrefix)
				if !ok {
					t.Fatalf("unreadable disagreement record: %q", line)
				}
				var got map[string]string
				if err := json.Unmarshal([]byte(encoded), &got); err != nil {
					t.Fatal(err)
				}
				want := map[string]string{"test": t.Name(), "state": "1", "action": "acquire"}
				for name, value := range tc.facts[index] {
					want[name] = value
				}
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("disagreement record: got %v, want %v", got, want)
				}
			}
		})
	}
}
