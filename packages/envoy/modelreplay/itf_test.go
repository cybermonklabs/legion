package modelreplay

import (
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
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
	// withX is a one-state trace listing the variable x, whose state member x holds value.
	withX := func(value string) string {
		return `{"vars":["x"],"states":[` + strings.TrimSuffix(state, "}") + `,"x":` + value + `}]}`
	}
	// Controls: the base of every mutation below reads; so does a trace whose vars list both MBT
	// names twice and whose state names distinct members, one through an escape; and so does one
	// whose metadata holds a number beyond float64, which the reader keeps as text.
	for _, control := range []string{
		valid,
		`{"vars":["x","mbt::actionTaken","mbt::nondetPicks","mbt::actionTaken","mbt::nondetPicks"],"states":[` +
			strings.TrimSuffix(state, "}") + `,"x":{"a":true,"\u00e9":"text","e":false}}]}`,
		`{"#meta":{"t":1e400},"vars":[],"states":[{"#meta":{"index":0,"t":1e400},"mbt::actionTaken":"init","mbt::nondetPicks":{}}]}`,
	} {
		if _, err := ReadITF(strings.NewReader(control)); err != nil {
			t.Fatalf("the control %s is refused: %v", control, err)
		}
	}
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
		{"malformed map", withX(`{"#map":[["key"]]}`), "#map entry 0"},
		{"duplicate top-level member", `{"vars":[],"vars":[],"states":[` + state + `]}`, `the object at $ names the member "vars" twice`},
		{"duplicate state member", `{"vars":[],"states":[` + strings.TrimSuffix(state, "}") + `,"mbt::actionTaken":"step"}]}`,
			`the object at $["states"][0] names the member "mbt::actionTaken" twice`},
		{"duplicate metadata member", `{"vars":[],"states":[{"#meta":{"index":0,"index":1},"mbt::actionTaken":"init","mbt::nondetPicks":{}}]}`,
			`the object at $["states"][0]["#meta"] names the member "index" twice`},
		{"duplicate nested member", withX(`{"a":{"b":1,"b":2}}`), `the object at $["states"][0]["x"]["a"] names the member "b" twice`},
		{"duplicate member through an escape", withX(`{"a":1,"\u0061":2}`), `the object at $["states"][0]["x"] names the member "a" twice`},
		{"duplicate member inside an array", withX(`{"#set":[{"a":1},{"b":1,"b":2}]}`), `the object at $["states"][0]["x"]["#set"][1] names the member "b" twice`},
		{"repeated variable", `{"vars":["x","x"],"states":[` + strings.TrimSuffix(state, "}") + `,"x":1}]}`, `ITF vars lists "x" twice`},
		{"unlisted state member", `{"vars":["x"],"states":[` + strings.TrimSuffix(state, "}") + `,"x":1,"y":2}]}`, `member "y" is no listed variable`},
		{"unlisted MBT-like member", `{"vars":[],"states":[` + strings.TrimSuffix(state, "}") + `,"mbt::other":1}]}`, `member "mbt::other" is no listed variable`},
		{"unlisted metadata-like member", `{"vars":[],"states":[` + strings.TrimSuffix(state, "}") + `,"#other":1}]}`, `member "#other" is no listed variable`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			trace, err := ReadITF(strings.NewReader(tc.input))
			if err == nil || !strings.Contains(err.Error(), tc.want) || len(trace.States) != 0 {
				t.Fatalf("ReadITF gave %v, %v; want no trace and error containing %q", trace, err, tc.want)
			}
		})
	}
}

// Embed TB for its unexported method. Only Helper and Fatalf are used in this test.
type recordingTB struct {
	testing.TB
	message string
}

type replayFatal struct{}

func (*recordingTB) Helper() {}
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
}

// A trace a cache entry kept from before the reader refused its shape fails the caller with the
// reason, as a trace a run just wrote does, and stays where it is: the loader regenerates and
// deletes nothing. The trace is the test trace with one protocol variable listed twice.
func TestALoadedTraceTheReaderRefusesFailsTheCaller(t *testing.T) {
	t.Parallel()
	content, err := os.ReadFile("testdata/trace.itf.json")
	if err != nil {
		t.Fatal(err)
	}
	kept := strings.Replace(string(content), `"payload",`, `"payload", "payload",`, 1)
	if kept == string(content) {
		t.Fatal("the test trace no longer lists payload first")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "trace_0.itf.json")
	if err := os.WriteFile(path, []byte(kept), 0o644); err != nil {
		t.Fatal(err)
	}
	fake := &recordingTB{}
	func() {
		defer func() {
			if result := recover(); result != (replayFatal{}) {
				t.Fatalf("loadTraces did not stop with Fatalf: %v", result)
			}
		}()
		loadTraces(fake, "models/m/main.qnt", dir)
	}()
	if want := `model replay unavailable: trace_0.itf.json: ITF vars lists "payload" twice`; fake.message != want {
		t.Fatalf("Fatalf reported %q, want %q", fake.message, want)
	}
	if after, err := os.ReadFile(path); err != nil || string(after) != kept {
		t.Fatalf("the refused trace changed or went: %v", err)
	}
}
