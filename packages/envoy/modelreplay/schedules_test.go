package modelreplay

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestAScheduleRunHoldsEveryRunOfTheModel(t *testing.T) {
	const modules = `"modules": [{"declarations": [
		{"name": "start", "qualifier": "action", "expr": {}},
		{"name": "prefix", "qualifier": "run", "expr": {"kind": "name", "name": "start"}},
		{"name": "refuses", "qualifier": "run", "expr": {"kind": "lambda", "expr": {"kind": "name", "name": "schedule"}}},
		{"name": "firstTest", "qualifier": "run", "expr": {"kind": "app", "opcode": "then", "args": [{"kind": "name", "name": "prefix"}]}},
		{"name": "secondTest", "qualifier": "run", "expr": {"kind": "app", "opcode": "refuses", "args": [{"kind": "name", "name": "prefix"}]}}
	]}]`
	for _, row := range []struct {
		name, report string
		traced       []string
		want         string
	}{
		{"every selected schedule left its trace", `{"passed": ["firstTest", "secondTest"], ` + modules + `}`, []string{"firstTest", "secondTest"}, ""},
		{"a schedule that the prefix leaves out needs no trace", `{"passed": ["firstTest"], ` + modules + `}`, []string{"firstTest"}, ""},
		{"a schedule without its trace", `{"passed": ["firstTest", "secondTest"], ` + modules + `}`, []string{"firstTest"}, "secondTest left no trace"},
		{"a schedule that Quint ignored", `{"passed": ["firstTest"], "ignored": ["secondTest"], ` + modules + `}`, []string{"firstTest"}, "secondTest did not pass"},
		{"a schedule that lost its Test", `{"passed": ["firstTest"], ` + strings.Replace(modules, "secondTest", "second", 1) + `}`, []string{"firstTest"}, "the run second is no part of a schedule"},
	} {
		t.Run(row.name, func(t *testing.T) {
			var report scheduleReport
			if err := json.Unmarshal([]byte(row.report), &report); err != nil {
				t.Fatal(err)
			}
			var traces []Trace
			for _, name := range row.traced {
				traces = append(traces, Trace{Name: name})
			}
			err := report.check(traces)
			if row.want == "" && err != nil || row.want != "" && (err == nil || !strings.Contains(err.Error(), row.want)) {
				t.Fatalf("the check answers %v, want %q", err, row.want)
			}
		})
	}
}

func TestOnlyAScheduleEndsInARefusedStep(t *testing.T) {
	const state, refused = `{"#meta": {"index": 0}, "x": "a"}`, `{"#meta": {"index": 1}}`
	const sampled = `{"#meta": {"index": 0}, "x": "a", "mbt::actionTaken": "init", "mbt::nondetPicks": {}}`
	trace := func(states ...string) *strings.Reader {
		return strings.NewReader(`{"vars": ["x"], "states": [` + strings.Join(states, ",") + `]}`)
	}
	got, err := ReadScheduleITF(trace(state, refused))
	if err != nil || !got.Refused || len(got.States) != 1 || got.States[0].Action != "" || got.States[0].NondetPicks != nil {
		t.Fatalf("a schedule that ends in a refused step reads as %+v, %v", got, err)
	}
	if got, err := ReadScheduleITF(trace(state)); err != nil || got.Refused {
		t.Fatalf("a schedule that ends in a state reads as %+v, %v", got, err)
	}
	for name, read := range map[string]func() (Trace, error){
		"a schedule with a state missing inside":  func() (Trace, error) { return ReadScheduleITF(trace(state, refused, state)) },
		"a schedule with no state":                func() (Trace, error) { return ReadScheduleITF(trace(refused)) },
		"a sampled run that ends without a state": func() (Trace, error) { return ReadITF(trace(sampled, refused)) },
		"a sampled run that names no action":      func() (Trace, error) { return ReadITF(trace(state)) },
	} {
		if got, err := read(); err == nil {
			t.Errorf("%s reads as %+v", name, got)
		}
	}
}
