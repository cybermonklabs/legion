package goingplan

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	"io"
	"maps"
	"slices"
	"strconv"
)

type arguments map[string]json.RawMessage

func (args arguments) text(name string) string {
	return argumentText(args[name])
}

func argumentKind(raw json.RawMessage) jsontext.Kind {
	return jsontext.Value(raw).Kind()
}

func argumentText(raw json.RawMessage) string {
	var text string
	if argumentKind(raw) == jsontext.KindString {
		_ = json.Unmarshal(raw, &text)
	}
	return text
}

func argumentList[T string | json.RawMessage](raw json.RawMessage) ([]T, bool) {
	if argumentKind(raw) != jsontext.KindBeginArray {
		return nil, false
	}
	var values []T
	err := json.Unmarshal(raw, &values)
	return values, err == nil
}

func argumentString(text string) json.RawMessage {
	raw, _ := json.Marshal(text)
	return raw
}

func argumentInteger(number int64) json.RawMessage {
	return strconv.AppendInt(nil, number, 10)
}

func (args arguments) put(name string, value any) error {
	raw, err := json.Marshal(value)
	if err == nil {
		args[name] = raw
	}
	return err
}

func (args arguments) rewriteIssueRefs(tool string, rename func(int) (string, error)) error {
	rewrite := func(value json.RawMessage) (json.RawMessage, error) {
		index, symbolic := issueRef(argumentText(value))
		if !symbolic {
			return value, nil
		}
		reference, err := rename(index)
		return argumentString(reference), err
	}
	for _, name := range issueRefArguments(tool) {
		value, given := args[name]
		if !given {
			continue
		}
		var err error
		if items, list := argumentList[json.RawMessage](value); list {
			for i, item := range items {
				if items[i], err = rewrite(item); err != nil {
					return err
				}
			}
			err = args.put(name, items)
		} else {
			args[name], err = rewrite(value)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (args arguments) matches(name string, value any) bool {
	if len(args[name]) == 0 {
		return value == nil
	}
	raw, err := json.Marshal(value)
	return err == nil && bytes.Equal(args[name], raw)
}

type argumentJSON struct {
	scalar json.RawMessage
	object map[string]argumentJSON
	array  []argumentJSON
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
		value.scalar = argumentString(token.String())
	default:
		value.scalar = json.RawMessage(token.String())
	}
	return value, err
}

func (value argumentJSON) appendTo(out []byte) []byte {
	switch {
	case value.object != nil:
		out = append(out, '{')
		for index, key := range slices.Sorted(maps.Keys(value.object)) {
			if index != 0 {
				out = append(out, ',')
			}
			out = append(out, argumentString(key)...)
			out = append(out, ':')
			out = value.object[key].appendTo(out)
		}
		return append(out, '}')
	case value.array != nil:
		out = append(out, '[')
		for index, item := range value.array {
			if index != 0 {
				out = append(out, ',')
			}
			out = item.appendTo(out)
		}
		return append(out, ']')
	default:
		return append(out, value.scalar...)
	}
}

func decodeArguments(raw json.RawMessage) (arguments, error) {
	decoder := jsontext.NewDecoder(bytes.NewBuffer(raw), jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
	value, err := readArgumentJSON(decoder)
	if err != nil || value.object == nil {
		return nil, refusal("arguments must be one JSON object")
	}
	if _, err := decoder.ReadToken(); err != io.EOF {
		return nil, refusal("arguments must be one JSON object")
	}
	args := make(arguments, len(value.object))
	for name, member := range value.object {
		args[name] = member.appendTo(nil)
	}
	return args, nil
}
