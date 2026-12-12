// Package modelreplay compares Go code with Informal Trace Format (ITF) traces from Quint.
package modelreplay

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"slices"
	"strconv"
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

// ReadITF reads one Quint MBT trace. State indices and MBT fields must be present. A trace whose
// JSON names one object member twice, whose vars list a variable twice (Quint 0.35.0's two MBT
// names excepted), or whose state holds a member that is neither a listed variable, an MBT field
// nor #meta is refused: decoding it into maps would drop the other copy or the member unread.
func ReadITF(r io.Reader) (Trace, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return Trace{}, fmt.Errorf("read ITF trace: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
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
	if err := duplicateMember(data); err != nil {
		return Trace{}, fmt.Errorf("read ITF trace: %w", err)
	}
	if len(wire.States) == 0 {
		return Trace{}, errors.New("ITF trace has no states")
	}
	if wire.Vars == nil {
		return Trace{}, errors.New("ITF trace has no vars array")
	}
	trace := Trace{States: make([]State, 0, len(wire.States))}
	for _, name := range wire.Vars {
		switch {
		case name == actionKey || name == picksKey:
			// Quint 0.35.0's Rust backend can list each MBT field twice.
		case slices.Contains(trace.Vars, name):
			return Trace{}, fmt.Errorf("ITF vars lists %q twice", name)
		default:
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

// duplicateMember reports the first object of data, one whole JSON value the caller decoded
// already, that names a member twice. Names compare as decoded, so an escape and the character it
// spells are one name. A Go map keeps only the last of two such members, so this reads the bytes.
func duplicateMember(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	// The first decode keeps numbers as text; so must this one, or a number beyond float64 that the
	// first decode took would fail here.
	dec.UseNumber()
	type step struct {
		member string
		index  int // -1 where the step is a member
	}
	var path []step
	// seen holds the names of the open object at each depth, reused across its siblings.
	var seen []map[string]struct{}
	where := func() string {
		var b strings.Builder
		b.WriteString("$")
		for _, s := range path {
			if s.index < 0 {
				b.WriteString("[" + strconv.Quote(s.member) + "]")
			} else {
				b.WriteString("[" + strconv.Itoa(s.index) + "]")
			}
		}
		return b.String()
	}
	var value func(depth int) error
	value = func(depth int) error {
		token, err := dec.Token()
		if err != nil {
			return err
		}
		switch token {
		case json.Delim('{'):
			for len(seen) <= depth {
				seen = append(seen, make(map[string]struct{}))
			}
			names := seen[depth]
			clear(names)
			for dec.More() {
				token, err := dec.Token()
				if err != nil {
					return err
				}
				name, _ := token.(string)
				if _, ok := names[name]; ok {
					return fmt.Errorf("the object at %s names the member %q twice", where(), name)
				}
				names[name] = struct{}{}
				path = append(path, step{member: name, index: -1})
				if err := value(depth + 1); err != nil {
					return err
				}
				path = path[:len(path)-1]
			}
		case json.Delim('['):
			for i := 0; dec.More(); i++ {
				path = append(path, step{index: i})
				if err := value(depth + 1); err != nil {
					return err
				}
				path = path[:len(path)-1]
			}
		default:
			return nil
		}
		_, err = dec.Token()
		return err
	}
	return value(0)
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
	var unlisted []string
	for name := range raw {
		if name != "#meta" && name != actionKey && name != picksKey && !slices.Contains(vars, name) {
			unlisted = append(unlisted, name)
		}
	}
	if len(unlisted) > 0 {
		slices.Sort(unlisted)
		return State{}, fmt.Errorf("member %q is no listed variable", unlisted[0])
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

// Replay calls step in trace order and stops at the first error.
func Replay(t testing.TB, trace Trace, step func(State) error) {
	t.Helper()
	if len(trace.States) == 0 {
		t.Fatal("model replay unavailable: ITF trace has no states")
	}
	for _, state := range trace.States {
		if err := step(state); err != nil {
			t.Fatalf("state %d (%s): %v", state.Index, state.Action, err)
		}
	}
}
