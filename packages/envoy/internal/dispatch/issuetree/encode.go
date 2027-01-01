package issuetree

import (
	"encoding/json"
	"reflect"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
)

// EncodeWithin marshals issue-tree wire values only after their encoding fits the allowance.
func EncodeWithin(value any, allowance int) ([]byte, error) {
	left := allowance
	if allowance < 0 || !encodedWithin(reflect.ValueOf(value), &left) {
		return nil, ErrNodeTooLarge
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	if len(encoded) > allowance {
		return nil, ErrNodeTooLarge
	}
	return encoded, nil
}

func takeEncoded(left *int, size int) bool {
	if size < 0 || size > *left {
		return false
	}
	*left -= size
	return true
}

func encodedWithin(value reflect.Value, left *int) bool {
	if !value.IsValid() {
		return takeEncoded(left, 4)
	}
	if value.Type() == reflect.TypeFor[time.Time]() {
		var scratch [128]byte
		instant, _ := reflect.TypeAssert[time.Time](value)
		text, err := instant.AppendText(scratch[:0])
		if err != nil {
			return takeEncoded(left, 2)
		}
		return takeEncoded(left, 2) && takeEncoded(left, len(text))
	}
	if value.Type() == reflect.TypeFor[displaymodel.DisplayTree]() || value.Type() == reflect.TypeFor[json.RawMessage]() {
		if value.IsNil() {
			return takeEncoded(left, 4)
		}
		return rawJSONWithin(value.Bytes(), left)
	}
	switch value.Kind() {
	case reflect.Pointer, reflect.Interface:
		if value.IsNil() {
			return takeEncoded(left, 4)
		}
		return encodedWithin(value.Elem(), left)
	case reflect.String:
		return stringWithin(value.String(), left)
	case reflect.Bool:
		if value.Bool() {
			return takeEncoded(left, len("true"))
		}
		return takeEncoded(left, len("false"))
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		var scratch [20]byte
		return takeEncoded(left, len(strconv.AppendInt(scratch[:0], value.Int(), 10)))
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		var scratch [20]byte
		return takeEncoded(left, len(strconv.AppendUint(scratch[:0], value.Uint(), 10)))
	case reflect.Struct:
		if !takeEncoded(left, 2) {
			return false
		}
		first := true
		return structFieldsWithin(value, left, &first)
	case reflect.Map:
		if value.IsNil() {
			return takeEncoded(left, 4)
		}
		if !takeEncoded(left, 2) {
			return false
		}
		entries := value.MapRange()
		first := true
		for entries.Next() {
			if !first && !takeEncoded(left, 1) {
				return false
			}
			first = false
			if !encodedWithin(entries.Key(), left) || !takeEncoded(left, 1) || !encodedWithin(entries.Value(), left) {
				return false
			}
		}
		return true
	case reflect.Slice, reflect.Array:
		if value.Kind() == reflect.Slice && value.IsNil() {
			return takeEncoded(left, 4)
		}
		if !takeEncoded(left, 2) {
			return false
		}
		for index := range value.Len() {
			if index > 0 && !takeEncoded(left, 1) || !encodedWithin(value.Index(index), left) {
				return false
			}
		}
		return true
	default:
		return false
	}
}

func stringWithin(value string, left *int) bool {
	if !takeEncoded(left, 2) || len(value) > *left {
		return false
	}
	for index := 0; index < len(value); {
		size := 1
		character := value[index]
		if character < utf8.RuneSelf {
			index++
			switch character {
			case '"', '\\', '\b', '\f', '\n', '\r', '\t':
				size = 2
			case '<', '>', '&':
				size = 6
			default:
				if character < 0x20 {
					size = 6
				}
			}
		} else {
			character, width := utf8.DecodeRuneInString(value[index:])
			index += width
			size = width
			if character == utf8.RuneError && width == 1 {
				size = len("\ufffd")
			} else if character == '\u2028' || character == '\u2029' {
				size = 6
			}
		}
		if !takeEncoded(left, size) {
			return false
		}
	}
	return true
}

func rawJSONWithin(value []byte, left *int) bool {
	quoted, escaped := false, false
	for index := 0; index < len(value); index++ {
		character := value[index]
		if !quoted && (character == ' ' || character == '\n' || character == '\r' || character == '\t') {
			continue
		}
		size := 1
		if escaped {
			escaped = false
		} else if quoted && character == '\\' {
			escaped = true
		} else if character == '"' {
			quoted = !quoted
		} else if quoted {
			switch character {
			case '<', '>', '&':
				size = 6
			case 0xe2:
				if len(value)-index >= 3 && value[index+1] == 0x80 && (value[index+2] == 0xa8 || value[index+2] == 0xa9) {
					size = 6
					index += 2
				}
			}
		}
		if !takeEncoded(left, size) {
			return false
		}
	}
	return true
}

func structFieldsWithin(value reflect.Value, left *int, first *bool) bool {
	for index := range value.NumField() {
		field := value.Type().Field(index)
		if !field.IsExported() {
			continue
		}
		name, options, _ := strings.Cut(field.Tag.Get("json"), ",")
		if name == "-" {
			continue
		}
		item := value.Field(index)
		if field.Anonymous && name == "" {
			if item.Kind() == reflect.Pointer {
				if item.IsNil() {
					continue
				}
				item = item.Elem()
			}
			if item.Kind() == reflect.Struct {
				if !structFieldsWithin(item, left, first) {
					return false
				}
				continue
			}
		}
		if jsonOption(options, "omitempty") && jsonEmpty(item) || jsonOption(options, "omitzero") && jsonZero(item) {
			continue
		}
		if name == "" {
			name = field.Name
		}
		if !*first && !takeEncoded(left, 1) {
			return false
		}
		*first = false
		if !stringWithin(name, left) || !takeEncoded(left, 1) || !encodedWithin(item, left) {
			return false
		}
	}
	return true
}

func jsonOption(options, wanted string) bool {
	for options != "" {
		var option string
		option, options, _ = strings.Cut(options, ",")
		if option == wanted {
			return true
		}
	}
	return false
}

func jsonEmpty(value reflect.Value) bool {
	switch value.Kind() {
	case reflect.Array, reflect.Map, reflect.Slice, reflect.String:
		return value.Len() == 0
	case reflect.Bool, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr,
		reflect.Float32, reflect.Float64, reflect.Interface, reflect.Pointer:
		return value.IsZero()
	default:
		return false
	}
}

func jsonZero(value reflect.Value) bool {
	if value.Type() == reflect.TypeFor[time.Time]() {
		instant, _ := reflect.TypeAssert[time.Time](value)
		return instant.IsZero()
	}
	return value.IsZero()
}
