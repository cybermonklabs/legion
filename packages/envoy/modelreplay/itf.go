// Package modelreplay compares Go code with Informal Trace Format (ITF) traces from Quint.
package modelreplay

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"slices"
	"strings"
	"testing"
)

// Value is a decoded ITF expression: a bool, string, *big.Int, List, Tuple, Set, Map,
// Record or Variant. Containers keep their element values in the same decoded form.
type Value = any

type (
	List    []Value
	Tuple   []Value
	Set     []Value // Wire order is retained, but has no semantic meaning.
	Map     []Entry // A key can itself be a container, so this is not a Go map.
	Entry   struct{ Key, Value Value }
	Record  map[string]Value
	Variant struct {
		Tag   string
		Value Value
	}
)

type State struct {
	Index       int
	Action      string
	NondetPicks Record
	Vars        Record
}

type Trace struct {
	// Name is the file's basename when the trace comes from QuintRunner.Run.
	Name   string
	Vars   []string
	States []State
}

const (
	actionKey = "mbt::actionTaken"
	picksKey  = "mbt::nondetPicks"
)

// ReadITF reads one Quint MBT trace. State indices and MBT fields must be present.
func ReadITF(r io.Reader) (Trace, error) {
	dec := json.NewDecoder(r)
	dec.UseNumber()
	var wire struct {
		Vars   []string         `json:"vars"`
		States []map[string]any `json:"states"`
	}
	if err := dec.Decode(&wire); err != nil {
		if errors.Is(err, io.EOF) {
			return Trace{}, errors.New("empty ITF input")
		}
		return Trace{}, fmt.Errorf("read ITF trace: %w", err)
	}
	if err := dec.Decode(new(json.RawMessage)); err != io.EOF {
		if err == nil {
			return Trace{}, errors.New("read ITF trace: extra JSON value after trace")
		}
		return Trace{}, fmt.Errorf("read ITF trace after first value: %w", err)
	}
	if len(wire.States) == 0 {
		return Trace{}, errors.New("ITF trace has no states")
	}
	if wire.Vars == nil {
		return Trace{}, errors.New("ITF trace has no vars array")
	}
	trace := Trace{States: make([]State, 0, len(wire.States))}
	for _, name := range wire.Vars {
		// Quint 0.35.0's Rust backend can list each MBT field twice.
		if name != actionKey && name != picksKey && !slices.Contains(trace.Vars, name) {
			trace.Vars = append(trace.Vars, name)
		}
	}
	for i, raw := range wire.States {
		s, err := readState(raw, trace.Vars)
		if err != nil {
			return Trace{}, fmt.Errorf("ITF states[%d]: %w", i, err)
		}
		trace.States = append(trace.States, s)
	}
	return trace, nil
}

func readState(raw map[string]any, vars []string) (State, error) {
	meta, _ := raw["#meta"].(map[string]any)
	number, _ := meta["index"].(json.Number)
	index, err := number.Int64()
	if err != nil || index < 0 || int64(int(index)) != index {
		return State{}, errors.New("expected a nonnegative integer #meta.index")
	}
	action, _ := raw[actionKey].(string)
	if action == "" {
		return State{}, fmt.Errorf("expected a nonempty %s string", actionKey)
	}
	picks, ok := raw[picksKey].(map[string]any)
	if !ok {
		return State{}, fmt.Errorf("expected a %s record", picksKey)
	}
	decodedPicks, err := decodeRecord(picks)
	if err != nil {
		return State{}, fmt.Errorf("%s: %w", picksKey, err)
	}
	values := make(Record, len(vars))
	for _, name := range vars {
		value, ok := raw[name]
		if !ok {
			return State{}, fmt.Errorf("missing variable %q", name)
		}
		decoded, err := decodeValue(value)
		if err != nil {
			return State{}, fmt.Errorf("variable %q: %w", name, err)
		}
		values[name] = decoded
	}
	return State{Index: int(index), Action: action, NondetPicks: decodedPicks, Vars: values}, nil
}

func decodeValue(raw any) (Value, error) {
	switch value := raw.(type) {
	case bool, string:
		return value, nil
	case []any:
		list, err := decodeElements(value)
		return List(list), err
	case map[string]any:
		tag, isTag := value["tag"].(string)
		item, hasValue := value["value"]
		if len(value) == 2 && isTag && hasValue {
			// ITF uses this same shape for a record with exactly these two fields.
			decoded, err := decodeValue(item)
			return Variant{Tag: tag, Value: decoded}, err
		}
		for key, item := range value {
			if strings.HasPrefix(key, "#") {
				if len(value) != 1 {
					return nil, fmt.Errorf("ITF tag %q must be the only field", key)
				}
				return decodeTagged(key, item)
			}
		}
		return decodeRecord(value)
	default:
		return nil, fmt.Errorf("invalid ITF expression %v", value)
	}
}

func decodeTagged(tag string, raw any) (Value, error) {
	switch tag {
	case "#bigint":
		if text, ok := raw.(string); ok && !strings.HasPrefix(text, "+") {
			if n, ok := new(big.Int).SetString(text, 10); ok {
				return n, nil
			}
		}
		return nil, errors.New("expected a decimal string in #bigint")
	case "#set", "#tup", "#map":
		items, ok := raw.([]any)
		if !ok {
			return nil, fmt.Errorf("expected an array in %s", tag)
		}
		if tag == "#map" {
			return decodeMap(items)
		}
		values, err := decodeElements(items)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", tag, err)
		}
		if tag == "#set" {
			return Set(values), nil
		}
		return Tuple(values), nil
	default:
		return nil, fmt.Errorf("cannot decode ITF tag %q", tag)
	}
}

func decodeMap(items []any) (Map, error) {
	out := make(Map, len(items))
	for i, item := range items {
		pair, ok := item.([]any)
		if !ok || len(pair) != 2 {
			return nil, fmt.Errorf("#map entry %d must be a [key, value] pair", i)
		}
		key, err := decodeValue(pair[0])
		if err != nil {
			return nil, fmt.Errorf("#map entry %d key: %w", i, err)
		}
		value, err := decodeValue(pair[1])
		if err != nil {
			return nil, fmt.Errorf("#map entry %d value: %w", i, err)
		}
		out[i] = Entry{Key: key, Value: value}
	}
	return out, nil
}

func decodeRecord(raw map[string]any) (Record, error) {
	out := make(Record, len(raw))
	for key, item := range raw {
		value, err := decodeValue(item)
		if err != nil {
			return nil, fmt.Errorf("field %q: %w", key, err)
		}
		out[key] = value
	}
	return out, nil
}

func decodeElements(raw []any) ([]Value, error) {
	out := make([]Value, len(raw))
	for i, item := range raw {
		value, err := decodeValue(item)
		if err != nil {
			return nil, fmt.Errorf("element %d: %w", i, err)
		}
		out[i] = value
	}
	return out, nil
}

// DisagreementPrefix starts the line Replay writes for each Disagreement of a step that fails.
const DisagreementPrefix = "model disagreement: "

// Disagreement is one difference of the code from the model, named by the comparison that found it: its kind and
// the facts that identify it, each a name and a value. A check of a planted code fault requires the disagreement
// that fault must cause, not any failure of the test, so the comparison names the facts of what it compared and
// found different, never the fault. Replay owns the names test, state, action and kind.
type Disagreement struct {
	Kind  string
	Facts map[string]string
	Err   error
}

func (d *Disagreement) Error() string { return d.Err.Error() }
func (d *Disagreement) Unwrap() error { return d.Err }

// Disagree is err as a Disagreement of kind, with facts given as names and values in turn.
func Disagree(err error, kind string, facts ...string) error {
	d := &Disagreement{Kind: kind, Facts: map[string]string{}, Err: err}
	for i := 0; i+1 < len(facts); i += 2 {
		d.Facts[facts[i]] = facts[i+1]
	}
	return d
}

// Disagreements is every Disagreement in err's tree, as errors.Join and %w keep them, in order.
func Disagreements(err error) []*Disagreement {
	var found []*Disagreement
	var walk func(error)
	walk = func(e error) {
		if e == nil {
			return
		}
		if d, ok := e.(*Disagreement); ok {
			found = append(found, d)
		}
		switch inner := e.(type) {
		case interface{ Unwrap() []error }:
			for _, each := range inner.Unwrap() {
				walk(each)
			}
		case interface{ Unwrap() error }:
			walk(inner.Unwrap())
		}
	}
	walk(err)
	return found
}

// Replay calls step in trace order and stops at the first error. Before it fails, it writes one line for each
// Disagreement in that error: DisagreementPrefix and a JSON object of the test's name, the state's index and
// action, the kind and the facts.
func Replay(t testing.TB, trace Trace, step func(State) error) {
	t.Helper()
	if len(trace.States) == 0 {
		t.Fatal("model replay unavailable: ITF trace has no states")
	}
	for _, state := range trace.States {
		if err := step(state); err != nil {
			for _, d := range Disagreements(err) {
				fields := map[string]string{"test": t.Name(), "state": fmt.Sprint(state.Index), "action": state.Action, "kind": d.Kind}
				for name, value := range d.Facts {
					if _, taken := fields[name]; !taken {
						fields[name] = value
					}
				}
				line, _ := json.Marshal(fields)
				t.Logf("%s%s", DisagreementPrefix, line)
			}
			t.Fatalf("state %d (%s): %v", state.Index, state.Action, err)
		}
	}
}
