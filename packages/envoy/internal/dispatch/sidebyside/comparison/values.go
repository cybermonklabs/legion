package comparison

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/continuation"
)

// DecodeJSON decodes a text that holds one JSON value and nothing besides, and keeps its numbers as written.
func DecodeJSON(text []byte) (any, error) {
	decoder := json.NewDecoder(bytes.NewReader(text))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("more than one JSON value")
	}
	return value, nil
}

// Render writes a value as a Difference shows it.
func Render(value any) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		return fmt.Sprint(value)
	}
	return string(encoded)
}

// Plain is a string as it is and any other value as Render writes it.
func Plain(value any) string {
	if text, ok := value.(string); ok {
		return text
	}
	return Render(value)
}

// PointerStep is the step of a JSON pointer to the member name.
func PointerStep(name string) string {
	return "/" + strings.NewReplacer("~", "~0", "/", "~1").Replace(name)
}

var anyStep = regexp.MustCompile(`/(?:[0-9]+|[0-9a-fA-F]{8}(?:-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}|[0-9a-f]{32,})(/| |$)`)

// Pointer writes a JSON pointer with each array index, and each member named by a generated id, as *.
func Pointer(pointer string) string {
	return anyStep.ReplaceAllString(anyStep.ReplaceAllString(pointer, "/*$1"), "/*$1")
}

type fields struct {
	prefix  string
	leftOut map[string]string
	differ  func(where, l, r string)
}

func (c *Context) values(of fields, pointer string, left, right any) {
	where := strings.TrimSpace(of.prefix + pointer)
	switch l := left.(type) {
	case map[string]any:
		r, ok := right.(map[string]any)
		if !ok {
			of.differ(where, Render(left), Render(right))
			return
		}
		keys := map[string]bool{}
		for key := range l {
			keys[key] = true
		}
		for key := range r {
			keys[key] = true
		}
		for _, key := range slices.Sorted(maps.Keys(keys)) {
			lv, lok := l[key]
			rv, rok := r[key]
			c.member(of, pointer+PointerStep(key), key, lv, rv, lok, rok)
		}
	case []any:
		r, ok := right.([]any)
		if !ok {
			of.differ(where, Render(left), Render(right))
			return
		}
		r = c.placedBlocks(strings.TrimSpace(of.prefix+Pointer(pointer)), l, r)
		for k := range max(len(l), len(r)) {
			step := pointer + "/" + strconv.Itoa(k)
			switch {
			case k >= len(r):
				of.differ(of.prefix+step, Render(l[k]), Absent)
			case k >= len(l):
				of.differ(of.prefix+step, Absent, Render(r[k]))
			default:
				c.values(of, step, l[k], r[k])
			}
		}
	default:
		if !c.judged("", strings.TrimSpace(of.prefix+Pointer(pointer)), func() bool { return c.sameAny(left, right) }) {
			of.differ(where, Render(left), Render(right))
		}
	}
}

func (c *Context) member(of fields, pointer, name string, left, right any, held, also bool) {
	where, place := of.prefix+pointer, of.prefix+Pointer(pointer)
	why, out := of.leftOut[Pointer(pointer)]
	switch {
	case !also:
		of.differ(where, Render(left), Absent)
	case !held:
		of.differ(where, Absent, Render(right))
	case out:
		if kindOf(left) != kindOf(right) {
			of.differ(where, Render(left), Render(right))
			return
		}
		c.leave("", place, why)
	case c.judged("", place, func() bool { return c.sameTokenPart(name, left, right) || c.sameSize(name, left, right) }):
	case of.prefix == bodyPrefix && computedTimes[pointer] != "" && c.judged("", place, func() bool { return c.sameComputed(left, right, computedTimes[pointer]) }):
	case of.prefix == bodyPrefix && ages[Pointer(pointer)] != "":
		if !c.judged("", place, func() bool { return c.sameAge(left, right) }) {
			of.differ(where, Render(left), Render(right))
		}
	default:
		c.values(of, pointer, left, right)
	}
}

func (c *Context) sameAny(left, right any) bool {
	within := c.within
	defer func() { c.within = within }()
	switch l := left.(type) {
	case map[string]any:
		r, ok := right.(map[string]any)
		if !ok || len(l) != len(r) {
			return false
		}
		for _, key := range slices.Sorted(maps.Keys(l)) {
			value, ok := r[key]
			c.within = within + PointerStep(key)
			why, out := c.leftOut[key]
			switch {
			case !ok, out && kindOf(l[key]) != kindOf(value):
				return false
			case out:
				c.take(leftOut(why))
			case !c.sameTokenPart(key, l[key], value) && !c.sameSize(key, l[key], value) && !c.sameAny(l[key], value):
				return false
			}
		}
		return true
	case []any:
		r, ok := right.([]any)
		if !ok || len(l) != len(r) {
			return false
		}
		for k := range l {
			c.within = within + "/" + strconv.Itoa(k)
			if !c.sameAny(l[k], r[k]) {
				return false
			}
		}
		return true
	case string:
		r, ok := right.(string)
		return ok && c.sameString(l, r)
	}
	return c.sameScalar(left, right)
}

func (c *Context) sameScalar(left, right any) bool {
	if Render(left) == Render(right) {
		return true
	}
	l, lok := epochOf(left)
	r, rok := epochOf(right)
	return lok && rok && c.sameTime(l, r)
}

func (c *Context) sameString(left, right string) bool {
	if lb, ok := decodedBytes(left); ok && left != right {
		if rb, ok := decodedBytes(right); ok {
			return c.sameBytes(lb, rb)
		}
	}
	if l, ok := cursorObject(left); ok {
		if r, ok := cursorObject(right); ok {
			return c.sameBytes(l, r) && (left == right || c.take(aCursor))
		}
	}
	if left != right {
		left, right = c.withoutSizes(left, right)
	}
	l, r := Segments(left), Segments(right)
	if len(l) != len(r) {
		return false
	}
	for k := range l {
		if l[k].Kind != r[k].Kind || !c.sameSegment(l[k], r[k]) {
			return false
		}
	}
	return true
}

func (c *Context) sameSegment(left, right Segment) bool {
	switch left.Kind {
	case timeKind:
		return c.sameTimeText(left.Text, right.Text)
	case pageKind:
		return c.samePage(left.Text, right.Text)
	case idKind:
		return formOf(left.Text) == formOf(right.Text) && c.match(left.Text, right.Text) && (left == right || c.take(aGeneratedID))
	}
	return left == right || c.withHeadsPathValue(left.Text) == right.Text && c.take(aPathValue)
}

func (c *Context) sameBytes(left, right []byte) bool {
	l, lerr := DecodeJSON(left)
	r, rerr := DecodeJSON(right)
	if lerr != nil || rerr != nil {
		return c.sameString(string(left), string(right))
	}
	if !c.sameAny(l, r) {
		return false
	}
	alike := true
	c.writing("", left, right, nil, func(string, string, string) { alike = false })
	return alike
}

func formOf(id string) string {
	if prefix, _, token := strings.Cut(id, "_"); token {
		return prefix
	}
	if strings.Contains(id, "-") {
		switch id {
		case strings.ToLower(id):
			return "UUID"
		case strings.ToUpper(id):
			return "UUID in upper case"
		}
		return "UUID in mixed case"
	}
	return strconv.Itoa(len(id)) + " hex digits"
}

func (c *Context) samePage(left, right string) bool {
	if left == right {
		return true
	}
	l, lerr := PageToken(left)
	r, rerr := PageToken(right)
	return lerr == nil && rerr == nil && l.Place == r.Place && c.match(l.ID.String(), r.ID.String()) && c.sameTime(l.Expires, r.Expires) && c.take(aPageToken)
}

// PageToken reads the page token that sidebyside.Generated matched with the key before it.
func PageToken(text string) (continuation.Token, error) {
	_, token, _ := strings.Cut(text, "=")
	return continuation.DecodeToken(token)
}

func kindOf(value any) string {
	switch value.(type) {
	case nil:
		return "null"
	case string:
		return "string"
	case bool:
		return "boolean"
	case map[string]any:
		return "object"
	case []any:
		return "array"
	}
	return "number"
}

const epochMillisLow, epochMillisHigh = 1_500_000_000_000, 4_200_000_000_000

func epochOf(value any) (time.Time, bool) {
	var n int64
	switch v := value.(type) {
	case json.Number:
		parsed, err := v.Int64()
		if err != nil {
			return time.Time{}, false
		}
		n = parsed
	case int64:
		n = v
	case int:
		n = int64(v)
	default:
		return time.Time{}, false
	}
	if n < epochMillisLow || n > epochMillisHigh {
		return time.Time{}, false
	}
	return time.UnixMilli(n), true
}

// objectInBase64 starts each JSON object that holds a member and is written in base64: it is `{"`.
const objectInBase64 = "eyJ"

// cursorObject decodes a text that is a JSON object in base64, as a list's cursor is.
func cursorObject(text string) ([]byte, bool) {
	if !strings.HasPrefix(text, objectInBase64) {
		return nil, false
	}
	decoded, err := base64.RawURLEncoding.DecodeString(text)
	return decoded, err == nil && json.Valid(decoded)
}

func decodedBytes(text string) ([]byte, bool) {
	digits, ok := strings.CutPrefix(text, `\x`)
	if !ok || len(digits)%2 != 0 {
		return nil, false
	}
	decoded, err := hex.DecodeString(digits)
	return decoded, err == nil
}
