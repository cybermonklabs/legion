// Package roleframe reads raw role frames without decoding ignored values.
package roleframe

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/contracts"
)

var utf8BOM = []byte("\xef\xbb\xbf")

// ErrUnreadable identifies a frame that cannot be read.
var ErrUnreadable = errors.New("the message cannot be read")

// Frame holds raw fields borrowed from its input and the canonical role key.
type Frame struct {
	Data                 []byte
	Topic, Mark, EventID json.RawMessage
	Role                 string
}

// Read reads a frame's exact top-level keys, taking the last repeated key.
// A role topic takes precedence over an explicit role mark.
// The role is read before any other field is judged. A frame refused for a later field or for
// how it ends is returned with the role that its complete fields name, or with none.
// A frame whose role cannot be read is returned empty.
func Read(data []byte) (Frame, error) {
	frame := Frame{Data: TrimBOM(data)}
	var original json.RawMessage
	err := EachTopLevelField(frame.Data, func(key, value []byte) {
		switch {
		case KeyNames(key, "topic"):
			frame.Topic = value
		case KeyNames(key, "role"):
			frame.Mark = value
		case KeyNames(key, "event_id"):
			frame.EventID = value
		case KeyNames(key, "original_copy"):
			original = value
		}
	})
	topic, topicErr := FieldText("topic", frame.Topic)
	mark, markErr := FieldText("role", frame.Mark)
	if role, ok := RoleOfTopic(topic); ok {
		frame.Role = role
	} else if mark != "" {
		claim, _ := contracts.RoleClaimOf(mark)
		frame.Role = claim.Key
	}
	if err != nil {
		return Frame{Role: frame.Role}, fmt.Errorf("%w: it is not a JSON object: %w", ErrUnreadable, err)
	}
	if frame.Role == "" {
		if err := errors.Join(topicErr, markErr); err != nil {
			return Frame{}, fmt.Errorf("%w: %w", ErrUnreadable, err)
		}
	}
	if original != nil {
		var coordinate contracts.EnvelopeOriginalCopy
		if err := json.Unmarshal(original, &coordinate); err != nil {
			return frame, fmt.Errorf("%w: original_copy: %w", ErrUnreadable, err)
		}
	}
	return frame, nil
}

// RoleOfTopic reads the canonical role key from a role-lane topic.
func RoleOfTopic(topic string) (string, bool) {
	token, ok := strings.CutPrefix(topic, contracts.RoleTopicPrefix)
	if !ok || token == "" {
		return "", false
	}
	claim, _ := contracts.RoleClaimOf(token)
	return claim.Key, claim.Key != ""
}

// TrimBOM removes one leading UTF-8 byte order mark without copying data.
func TrimBOM(data []byte) []byte {
	return bytes.TrimPrefix(data, utf8BOM)
}

// EachTopLevelField visits borrowed key tokens and values and refuses trailing text.
// It scans ignored values at any depth without validating their contents.
func EachTopLevelField(data []byte, visit func(key, value []byte)) error {
	end, err := TopLevelJSONFields(data, visit)
	if err != nil {
		return err
	}
	return endOfJSONDocument(data, end)
}

// TopLevelJSONFields visits borrowed key tokens and values through an object's end.
// It returns the offset after the object and does not examine trailing text.
// Ignored values are scanned at any depth without validating their contents.
func TopLevelJSONFields(data []byte, visit func(key, value []byte)) (int, error) {
	i := skipJSONSpace(data, 0)
	if i == len(data) || data[i] != '{' {
		return 0, errors.New("it does not start with {")
	}
	i = skipJSONSpace(data, i+1)
	if i < len(data) && data[i] == '}' {
		return i + 1, nil
	}
	for {
		if i == len(data) || data[i] != '"' {
			return 0, fmt.Errorf("the key at byte %d is not a string", i)
		}
		keyEnd, err := endOfJSONString(data, i)
		if err != nil {
			return 0, err
		}
		key := data[i:keyEnd]
		if !jsonStringTextValid(key[1 : len(key)-1]) {
			return 0, fmt.Errorf("the key %s at byte %d holds a bad escape", shown(key[1:len(key)-1]), i)
		}
		keyAt := i
		i = skipJSONSpace(data, keyEnd)
		if i == len(data) || data[i] != ':' {
			return 0, fmt.Errorf("the key %s at byte %d has no colon after it", shown(key[1:len(key)-1]), keyAt)
		}
		start := skipJSONSpace(data, i+1)
		end, err := endOfJSONValue(data, start)
		if err != nil {
			return 0, fmt.Errorf("the value of the key %s at byte %d: %w", shown(key[1:len(key)-1]), keyAt, err)
		}
		visit(key, data[start:end])
		i = skipJSONSpace(data, end)
		if i == len(data) {
			return 0, errors.New("the object has no end")
		}
		switch data[i] {
		case ',':
			i = skipJSONSpace(data, i+1)
		case '}':
			return i + 1, nil
		default:
			return 0, fmt.Errorf("byte %d is neither a comma nor the object's end", i)
		}
	}
}

func jsonStringTextValid(text []byte) bool {
	if bytes.IndexByte(text, '\\') < 0 {
		return true
	}
	for i := 0; i < len(text); i++ {
		switch c := text[i]; {
		case c < 0x20:
			return false
		case c == '\\':
			i++
			if i == len(text) {
				return false
			}
			switch text[i] {
			case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
			case 'u':
				if len(text)-i-1 < 4 {
					return false
				}
				for _, digit := range text[i+1 : i+5] {
					if _, ok := hexDigit(digit); !ok {
						return false
					}
				}
				i += 4
			default:
				return false
			}
		}
	}
	return true
}

// KeyNames compares a validated JSON key token with an ASCII field name.
func KeyNames(key []byte, name string) bool {
	text := key[1 : len(key)-1]
	if bytes.IndexByte(text, '\\') < 0 {
		return string(text) == name
	}
	n := 0
	for i := 0; i < len(text); i++ {
		c := text[i]
		if c == '\\' {
			i++
			switch text[i] {
			case 'b':
				c = '\b'
			case 'f':
				c = '\f'
			case 'n':
				c = '\n'
			case 'r':
				c = '\r'
			case 't':
				c = '\t'
			case 'u':
				var r rune
				for _, digit := range text[i+1 : i+5] {
					value, _ := hexDigit(digit)
					r = r<<4 | value
				}
				i += 4
				if r >= 0x80 {
					return false
				}
				c = byte(r)
			default:
				c = text[i]
			}
		}
		if n == len(name) || name[n] != c {
			return false
		}
		n++
	}
	return n == len(name)
}

func hexDigit(digit byte) (rune, bool) {
	switch {
	case '0' <= digit && digit <= '9':
		return rune(digit - '0'), true
	case 'a' <= digit && digit <= 'f':
		return rune(digit-'a') + 10, true
	case 'A' <= digit && digit <= 'F':
		return rune(digit-'A') + 10, true
	}
	return 0, false
}

const shownChars = 40

func shown(text []byte) string {
	var quoted strings.Builder
	quoted.WriteByte('"')
	i := 0
	for i < len(text) {
		_, size := utf8.DecodeRune(text[i:])
		part := strconv.Quote(string(text[i : i+size]))
		part = part[1 : len(part)-1]
		if quoted.Len()-1+len(part) > shownChars {
			break
		}
		quoted.WriteString(part)
		i += size
	}
	quoted.WriteByte('"')
	if i == len(text) {
		return quoted.String()
	}
	return fmt.Sprintf("%s... (%d bytes)", quoted.String(), len(text))
}

// JSONKey decodes a validated JSON key token.
func JSONKey(token []byte) string {
	if bytes.IndexByte(token, '\\') < 0 {
		return string(token[1 : len(token)-1])
	}
	var key string
	_ = json.Unmarshal(token, &key)
	return key
}

func endOfJSONValue(data []byte, i int) (int, error) {
	if i == len(data) {
		return 0, errors.New("it is missing")
	}
	switch data[i] {
	case '"':
		return endOfJSONString(data, i)
	case '{', '[':
		depth := 0
		for j := i; j < len(data); j++ {
			switch data[j] {
			case '"':
				end, err := endOfJSONString(data, j)
				if err != nil {
					return 0, err
				}
				j = end - 1
			case '{', '[':
				depth++
			case '}', ']':
				depth--
				if depth == 0 {
					return j + 1, nil
				}
			}
		}
		return 0, errors.New("an object or array has no end")
	}
	j := i
	for j < len(data) && !strings.ContainsRune(",}] \t\n\r", rune(data[j])) {
		j++
	}
	if j == i {
		return 0, errors.New("it is missing")
	}
	return j, nil
}

func endOfJSONString(data []byte, i int) (int, error) {
	for j := i + 1; j < len(data); j++ {
		switch data[j] {
		case '\\':
			j++
		case '"':
			return j + 1, nil
		}
	}
	return 0, fmt.Errorf("the string at byte %d has no end", i)
}

func endOfJSONDocument(data []byte, i int) error {
	if skipJSONSpace(data, i) != len(data) {
		return errors.New("text follows the object")
	}
	return nil
}

func skipJSONSpace(data []byte, i int) int {
	for i < len(data) && (data[i] == ' ' || data[i] == '\t' || data[i] == '\n' || data[i] == '\r') {
		i++
	}
	return i
}

// FieldText reads a string field, treating an absent or null value as empty.
func FieldText(name string, raw json.RawMessage) (string, error) {
	if raw == nil || string(raw) == "null" {
		return "", nil
	}
	var value string
	if raw[0] != '"' || json.Unmarshal(raw, &value) != nil {
		return "", fmt.Errorf("its %s is %s, not a string", name, jsonType(raw))
	}
	return value, nil
}

func jsonType(raw json.RawMessage) string {
	switch raw[0] {
	case '{':
		return "a JSON object"
	case '[':
		return "a JSON array"
	case '"':
		return "a JSON string that does not decode"
	}
	switch {
	case string(raw) == "true" || string(raw) == "false":
		return "a JSON boolean"
	case json.Valid(raw):
		return "a JSON number"
	}
	return "no JSON value"
}

// Envelope extracts every decodable envelope field and whole int64 numeric value.
// Fields that do not decode retain their zero values.
func (f Frame) Envelope() contracts.Envelope {
	item, _ := f.envelope()
	return item
}

// WholeEnvelope reads the envelope as Envelope does, and refuses a frame that is
// no valid JSON or holds an envelope field that does not decode.
// Its error names the field and holds no text of the frame.
func (f Frame) WholeEnvelope() (contracts.Envelope, error) {
	if !utf8.Valid(f.Data) || !json.Valid(f.Data) {
		return contracts.Envelope{}, fmt.Errorf("%w: it is no valid JSON", ErrUnreadable)
	}
	item, undecoded := f.envelope()
	if undecoded != "" {
		return contracts.Envelope{}, fmt.Errorf("%w: its %s does not decode", ErrUnreadable, undecoded)
	}
	return item, nil
}

func (f Frame) envelope() (item contracts.Envelope, undecoded string) {
	fields := map[string]json.RawMessage{}
	_ = EachTopLevelField(f.Data, func(key, value []byte) { fields[JSONKey(key)] = value })
	value := reflect.ValueOf(&item).Elem()
	for i := range value.NumField() {
		field := value.Type().Field(i)
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		raw, ok := fields[name]
		if !ok || name == "" || name == "-" {
			continue
		}
		slot := reflect.New(field.Type)
		if err := json.Unmarshal(raw, slot.Interface()); err == nil {
			value.Field(i).Set(slot.Elem())
			continue
		}
		whole, ok := wholeNumber(raw)
		switch {
		case ok && field.Type.Kind() == reflect.Int64:
			value.Field(i).SetInt(whole)
		case ok && field.Type.Kind() == reflect.Pointer && field.Type.Elem().Kind() == reflect.Int64:
			value.Field(i).Set(reflect.ValueOf(&whole))
		default:
			undecoded = name
		}
	}
	return item, undecoded
}

func wholeNumber(raw json.RawMessage) (int64, bool) {
	if len(raw) == 0 || raw[0] == '"' {
		return 0, false
	}
	var number json.Number
	if err := json.Unmarshal(raw, &number); err != nil {
		return 0, false
	}
	parsed, err := strconv.ParseFloat(number.String(), 64)
	if err != nil || parsed != math.Trunc(parsed) || math.Abs(parsed) >= math.MaxInt64 {
		return 0, false
	}
	return int64(parsed), true
}
