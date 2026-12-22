package githubevent

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

// EachTopLevelField reads data, past JSON whitespace, as a JSON object, and calls visit with each
// of its top-level fields in order: the key's token as written, its quotes and escapes included,
// and the value's raw text (TopLevelFields). A repeated key is visited each time, so a caller
// that keeps the last value keeps what the plugins' JSON.parse does. It refuses, beside what
// TopLevelFields refuses, text after the object, as JSON.parse does (endOfJSONDocument).
func EachTopLevelField(data []byte, visit func(key, value []byte)) error {
	end, err := TopLevelFields(data, visit)
	if err != nil {
		return err
	}
	return endOfJSONDocument(data, end)
}

// TopLevelFields reads data, past JSON whitespace, as a JSON object, calls visit with each of
// its top-level fields in order - the key's token as written, its quotes and escapes included, and
// the value's raw text - and answers the index just past the object's closing brace. It is the one
// reader of a frame's top-level fields: the relay's (EachTopLevelField, under cmd/listener's
// readRoleFrame) and the edge's (exactJSONField, cmd/listener's exactJSONObject) both read through
// it, so the two cannot split a frame's fields differently. It finds each value's end by its
// brackets and strings alone, at any depth: encoding/json refuses a document nested deeper than
// 10,000 and JSON.parse does not, so a reader with that limit would tell a role message with a
// value nested that deep a message whose role cannot be read, and the session's plugin would read
// it as the role message it is. It refuses a document that is not a JSON object, such as `null` or
// an array, which JSON.parse reads but which holds no topic or role mark to tell, and otherwise
// only what JSON.parse refuses too: a string with no end, a key that is no string or holds a bad
// escape, a missing colon or comma, a value that is missing, and an object or array with no end.
// It reads nothing after the closing brace, which each caller judges (EachTopLevelField, IsJSON),
// and checks no more of a value than where it ends, so a value JSON.parse would refuse is kept as
// its raw text, which the field's own read (cmd/listener's fieldText and roleFrame.envelope,
// ExactString) refuses in turn. Its error names a key by its first shownChars quoted characters
// and where it starts.
func TopLevelFields(data []byte, visit func(key, value []byte)) (int, error) {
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

// jsonStringTextValid reports whether text, the text between a JSON string's quotes, is what
// encoding/json's scanner takes there, for text that holds an escape: each backslash before one of
// " \ / b f n r t, or before u and four hex digits, and no control character. Text with no escape
// is taken whole, as the reader has always taken a key with none. A key that passes is one
// encoding/json decodes (Key), and KeyNames reads its escapes alike.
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

// KeyNames reports whether key, a JSON string token EachTopLevelField took, names name, a key of
// ASCII letters and underscores: its text, each escape read as encoding/json reads one, so a key
// written top\u0069c names the topic. It reads into no memory of its own, so the relay's first
// read of a frame makes no allocation for each of its keys. A \u escape of a character past ASCII,
// a surrogate among them, is no character of name.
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

// hexDigit is the value of the hex digit digit, and whether it is one.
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

// shownChars is how many characters of a key, as an error of the read quotes it, the error holds: a
// key, like a value, can be as long as the message, and the kept lane's walk logs the error whole
// (cmd/listener's judgeKeptRoleCopy). The bound is on the quoted text, not on the key's bytes: the
// quote writes a byte that is no UTF-8 or a control byte as four characters (\xff), and a rune it
// cannot print as up to ten (\U0010ffff).
const shownChars = 40

// shown is text quoted for an error, with as many of its runes as fit in shownChars quoted
// characters, whole, followed by its length when the quote holds less than all of it.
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

// Key is the key a JSON string token EachTopLevelField took names: its text, with any escape
// read as encoding/json reads one, so a key written top\u0069c is the topic.
func Key(token []byte) string {
	if bytes.IndexByte(token, '\\') < 0 {
		return string(token[1 : len(token)-1])
	}
	var key string
	// EachTopLevelField refuses a key whose escapes encoding/json does not take
	// (jsonStringTextValid), so this decode does not fail.
	_ = json.Unmarshal(token, &key)
	return key
}

// endOfJSONValue is the index just past the JSON value that starts at data[i]: a string, an
// object or array found by counting its brackets outside strings, with no limit on depth, or a
// scalar that runs to the next comma, closing bracket or whitespace.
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

// endOfJSONString is the index just past the JSON string whose opening quote is data[i]; a
// backslash escapes the byte after it.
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

// endOfJSONDocument refuses text after the object that ends at data[i-1], as JSON.parse does.
func endOfJSONDocument(data []byte, i int) error {
	if skipJSONSpace(data, i) != len(data) {
		return errors.New("text follows the object")
	}
	return nil
}

// skipJSONSpace is the index of the first byte at or after i that is not JSON whitespace.
func skipJSONSpace(data []byte, i int) int {
	for i < len(data) && (data[i] == ' ' || data[i] == '\t' || data[i] == '\n' || data[i] == '\r') {
		i++
	}
	return i
}
