package goingtools

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"io"
	"strconv"
)

// Arguments holds the arguments of one tool call, or the members of one object in them. Each value
// is JSON in one spelling: no space between tokens, the members of an object in the order of their
// names, the last value of a repeated member, and each number as the call writes it.
type Arguments map[string]json.RawMessage

// DecodeArguments reads one JSON object.
func DecodeArguments(raw []byte) (Arguments, error) {
	value, err := CanonicalArgument(raw)
	if err != nil {
		return nil, err
	}
	args, isObject := ArgumentObject(value)
	if !isObject {
		return nil, errors.New("the arguments are not a JSON object")
	}
	return args, nil
}

// CanonicalArgument gives one JSON value the spelling that a value of Arguments has.
func CanonicalArgument(raw json.RawMessage) (json.RawMessage, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, errors.New("the JSON holds more than one value")
	}
	return json.Marshal(value)
}

// Text is the named argument where it is a string, and "" for each other value.
func (args Arguments) Text(name string) string {
	return ArgumentText(args[name])
}

// Number is the float64 nearest to the named argument where that is a number.
func (args Arguments) Number(name string) (float64, bool) {
	if ArgumentKind(args[name]) != jsontext.KindNumber {
		return 0, false
	}
	number, err := strconv.ParseFloat(string(args[name]), 64)
	return number, err == nil
}

// Given reports whether the call gives the named argument a value other than null.
func (args Arguments) Given(name string) bool {
	kind := ArgumentKind(args[name])
	return kind != jsontext.KindInvalid && kind != jsontext.KindNull
}

// Picks reports whether the call gives argument a value that guard takes. An absent argument and a
// null one pick no route, even where guard is nil.
func (args Arguments) Picks(argument string, guard Guard) bool {
	return args.Given(argument) && (guard == nil || guard.takes(args[argument]))
}

// Put sets the named argument to the JSON of value.
func (args Arguments) Put(name string, value any) error {
	raw, err := json.Marshal(value)
	if err == nil {
		args[name] = raw
	}
	return err
}

// JSON is the arguments as one JSON object.
func (args Arguments) JSON() json.RawMessage {
	if args == nil {
		return json.RawMessage("{}")
	}
	raw, _ := json.Marshal(args)
	return raw
}

// ArgumentKind is the kind of a value of Arguments, and jsontext.KindInvalid for an absent one.
func ArgumentKind(raw json.RawMessage) jsontext.Kind {
	return jsontext.Value(raw).Kind()
}

// ArgumentText is the text of a string, and "" for each other value.
func ArgumentText(raw json.RawMessage) string {
	var text string
	if ArgumentKind(raw) == jsontext.KindString {
		_ = json.Unmarshal(raw, &text)
	}
	return text
}

// ArgumentList is the items of an array.
func ArgumentList[T string | json.RawMessage](raw json.RawMessage) ([]T, bool) {
	if ArgumentKind(raw) != jsontext.KindBeginArray {
		return nil, false
	}
	var values []T
	err := json.Unmarshal(raw, &values)
	return values, err == nil
}

// ArgumentObject is the members of an object.
func ArgumentObject(raw json.RawMessage) (Arguments, bool) {
	if ArgumentKind(raw) != jsontext.KindBeginObject {
		return nil, false
	}
	var members Arguments
	err := json.Unmarshal(raw, &members)
	return members, err == nil
}

// ArgumentString is text as a value of Arguments.
func ArgumentString(text string) json.RawMessage {
	raw, _ := json.Marshal(text)
	return raw
}

// ArgumentArray is items as a value of Arguments.
func ArgumentArray(items ...json.RawMessage) json.RawMessage {
	raw, _ := json.Marshal(append([]json.RawMessage{}, items...))
	return raw
}
