package goingtools

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"io"
	"maps"
	"slices"
	"strconv"
)

// Arguments holds the arguments of one tool call, or the members of one object in them. Each value
// is JSON in one spelling: no space between tokens, the members of an object in the order of their
// names, the last value of a repeated member, and each number as the call writes it.
type Arguments map[string]json.RawMessage

// DecodeArguments reads one JSON object.
func DecodeArguments(raw []byte) (Arguments, error) {
	value, err := decodeArgument(raw)
	if err != nil {
		return nil, err
	}
	if value.object == nil {
		return nil, errors.New("the arguments are not a JSON object")
	}
	args := make(Arguments, len(value.object))
	for name, member := range value.object {
		args[name] = member.appendTo(nil)
	}
	return args, nil
}

// CanonicalArgument gives one JSON value the spelling that a value of Arguments has.
func CanonicalArgument(raw json.RawMessage) (json.RawMessage, error) {
	value, err := decodeArgument(raw)
	if err != nil {
		return nil, err
	}
	return value.appendTo(nil), nil
}

// NumbersFitFloat64 reports whether each number in raw is in the range of a float64. It reads each
// value of a repeated member.
func NumbersFitFloat64(raw []byte) bool {
	decoder := argumentDecoder(raw)
	for {
		token, err := decoder.ReadToken()
		if err != nil {
			return err == io.EOF
		}
		if token.Kind() == jsontext.KindNumber {
			if _, err := strconv.ParseFloat(token.String(), 64); err != nil {
				return false
			}
		}
	}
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
	return appendObject(nil, args, func(out []byte, value json.RawMessage) []byte { return append(out, value...) })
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
	return appendArray(nil, items, func(out []byte, item json.RawMessage) []byte { return append(out, item...) })
}

type argumentJSON struct {
	scalar json.RawMessage
	object map[string]argumentJSON
	array  []argumentJSON
}

func argumentDecoder(raw []byte) *jsontext.Decoder {
	return jsontext.NewDecoder(bytes.NewBuffer(raw), jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
}

func decodeArgument(raw []byte) (argumentJSON, error) {
	decoder := argumentDecoder(raw)
	value, err := readArgumentJSON(decoder)
	if err != nil {
		return argumentJSON{}, err
	}
	if _, err := decoder.ReadToken(); err != io.EOF {
		return argumentJSON{}, errors.New("the JSON holds more than one value")
	}
	return value, nil
}

func readArgumentJSON(decoder *jsontext.Decoder) (argumentJSON, error) {
	token, err := decoder.ReadToken()
	if err != nil {
		return argumentJSON{}, err
	}
	var value argumentJSON
	switch token.Kind() {
	case jsontext.KindBeginObject:
		value.object = make(map[string]argumentJSON)
		for decoder.PeekKind() != jsontext.KindEndObject {
			name, err := decoder.ReadToken()
			if err != nil {
				return value, err
			}
			key := name.String()
			member, err := readArgumentJSON(decoder)
			if err != nil {
				return value, err
			}
			value.object[key] = member
		}
		_, err = decoder.ReadToken()
	case jsontext.KindBeginArray:
		value.array = []argumentJSON{}
		for decoder.PeekKind() != jsontext.KindEndArray {
			item, err := readArgumentJSON(decoder)
			if err != nil {
				return value, err
			}
			value.array = append(value.array, item)
		}
		_, err = decoder.ReadToken()
	case jsontext.KindString:
		value.scalar = ArgumentString(token.String())
	default:
		value.scalar = json.RawMessage(token.String())
	}
	return value, err
}

func (value argumentJSON) appendTo(out []byte) []byte {
	appendMember := func(out []byte, member argumentJSON) []byte { return member.appendTo(out) }
	switch {
	case value.object != nil:
		return appendObject(out, value.object, appendMember)
	case value.array != nil:
		return appendArray(out, value.array, appendMember)
	default:
		return append(out, value.scalar...)
	}
}

func appendObject[V any](out []byte, members map[string]V, appendValue func([]byte, V) []byte) []byte {
	out = append(out, '{')
	for index, name := range slices.Sorted(maps.Keys(members)) {
		if index != 0 {
			out = append(out, ',')
		}
		out = append(out, ArgumentString(name)...)
		out = append(out, ':')
		out = appendValue(out, members[name])
	}
	return append(out, '}')
}

func appendArray[V any](out []byte, items []V, appendValue func([]byte, V) []byte) []byte {
	out = append(out, '[')
	for index, item := range items {
		if index != 0 {
			out = append(out, ',')
		}
		out = appendValue(out, item)
	}
	return append(out, ']')
}
