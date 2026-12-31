package slackpost

import (
	"encoding/json"
	"errors"
	"io"
	"math"
	"slices"
	"strconv"
	"strings"
)

type jsKind int

const (
	jsUndefined jsKind = iota
	jsNull
	jsBool
	jsNumber
	jsString
	jsArray
	jsObject
)

// jsValue is a value of JSON.parse as JavaScript holds it, so that the poster reads and writes a
// request or an answer as the Bun poster does: property reads, String(), typeof and
// JSON.stringify with JavaScript's key order.
type jsValue struct {
	kind  jsKind
	b     bool
	n     float64
	s     string
	items []jsValue
	keys  []string
	props map[string]jsValue
}

func stringValue(s string) jsValue { return jsValue{kind: jsString, s: s} }

// parseJSON is JSON.parse: ok is false where JSON.parse throws.
func parseJSON(text string) (jsValue, bool) {
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	value, err := readJSValue(dec)
	if err != nil {
		return jsValue{}, false
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return jsValue{}, false
	}
	return value, true
}

var errNotJSON = errors.New("not a JSON value")

func readJSValue(dec *json.Decoder) (jsValue, error) {
	token, err := dec.Token()
	if err != nil {
		return jsValue{}, err
	}
	switch t := token.(type) {
	case nil:
		return jsValue{kind: jsNull}, nil
	case bool:
		return jsValue{kind: jsBool, b: t}, nil
	case string:
		return stringValue(t), nil
	case json.Number:
		n, err := strconv.ParseFloat(string(t), 64)
		if err != nil && !errors.Is(err, strconv.ErrRange) {
			return jsValue{}, err
		}
		return jsValue{kind: jsNumber, n: n}, nil
	case json.Delim:
		switch t {
		case '[':
			value := jsValue{kind: jsArray}
			for dec.More() {
				item, err := readJSValue(dec)
				if err != nil {
					return jsValue{}, err
				}
				value.items = append(value.items, item)
			}
			_, err := dec.Token()
			return value, err
		case '{':
			value := jsValue{kind: jsObject, props: map[string]jsValue{}}
			for dec.More() {
				key, err := dec.Token()
				if err != nil {
					return jsValue{}, err
				}
				name, ok := key.(string)
				if !ok {
					return jsValue{}, errNotJSON
				}
				item, err := readJSValue(dec)
				if err != nil {
					return jsValue{}, err
				}
				if _, seen := value.props[name]; !seen {
					value.keys = append(value.keys, name)
				}
				value.props[name] = item
			}
			_, err := dec.Token()
			return value, err
		}
	}
	return jsValue{}, errNotJSON
}

// get is the property read v[name] of an own data property; any other read is undefined.
func (v jsValue) get(name string) jsValue {
	if v.kind != jsObject {
		return jsValue{}
	}
	return v.props[name]
}

func (v jsValue) defined() bool { return v.kind != jsUndefined }

// nullish is v === null || v === undefined, as ?? reads it.
func (v jsValue) nullish() bool { return v.kind == jsUndefined || v.kind == jsNull }

// truthy is Boolean(v).
func (v jsValue) truthy() bool {
	switch v.kind {
	case jsUndefined, jsNull:
		return false
	case jsBool:
		return v.b
	case jsNumber:
		return v.n != 0 && !math.IsNaN(v.n)
	case jsString:
		return v.s != ""
	}
	return true
}

// isObject is typeof v === "object" for a value that is truthy: an object or an array.
func (v jsValue) isObject() bool { return v.kind == jsObject || v.kind == jsArray }

// String is JavaScript's String(v) and a template literal's ${v}.
func (v jsValue) String() string {
	switch v.kind {
	case jsUndefined:
		return "undefined"
	case jsNull:
		return "null"
	case jsBool:
		return strconv.FormatBool(v.b)
	case jsNumber:
		return jsNumberString(v.n)
	case jsString:
		return v.s
	case jsArray:
		parts := make([]string, len(v.items))
		for i, item := range v.items {
			if !item.nullish() {
				parts[i] = item.String()
			}
		}
		return strings.Join(parts, ",")
	}
	return "[object Object]"
}

// stringify is JSON.stringify(v) for a defined value.
func (v jsValue) stringify() string {
	switch v.kind {
	case jsNull, jsUndefined:
		return "null"
	case jsBool:
		return strconv.FormatBool(v.b)
	case jsNumber:
		if math.IsInf(v.n, 0) || math.IsNaN(v.n) {
			return "null"
		}
		return jsNumberString(v.n)
	case jsString:
		return jsQuote(v.s)
	case jsArray:
		parts := make([]string, len(v.items))
		for i, item := range v.items {
			parts[i] = item.stringify()
		}
		return "[" + strings.Join(parts, ",") + "]"
	}
	var members []string
	for _, key := range ownKeys(v.keys) {
		members = append(members, jsQuote(key)+":"+v.props[key].stringify())
	}
	return "{" + strings.Join(members, ",") + "}"
}

// ownKeys orders an object's keys as JavaScript does: array indexes ascending, then the other
// keys in the order they were made.
func ownKeys(keys []string) []string {
	var indexes, names []string
	for _, key := range keys {
		if _, ok := arrayIndex(key); ok {
			indexes = append(indexes, key)
		} else {
			names = append(names, key)
		}
	}
	slices.SortFunc(indexes, func(a, b string) int {
		x, _ := arrayIndex(a)
		y, _ := arrayIndex(b)
		return int(x) - int(y)
	})
	return append(indexes, names...)
}

func arrayIndex(key string) (int64, bool) {
	if key == "" || len(key) > 10 || key[0] == '0' && key != "0" {
		return 0, false
	}
	n, err := strconv.ParseInt(key, 10, 64)
	if err != nil || n < 0 || n >= math.MaxUint32 || strconv.FormatInt(n, 10) != key {
		return 0, false
	}
	return n, true
}

// jsNumberString is JavaScript's Number.prototype.toString() in base 10.
func jsNumberString(f float64) string {
	switch {
	case math.IsNaN(f):
		return "NaN"
	case math.IsInf(f, 1):
		return "Infinity"
	case math.IsInf(f, -1):
		return "-Infinity"
	case f == 0:
		return "0"
	case f < 0:
		return "-" + jsNumberString(-f)
	}
	mantissa, exponent, _ := strings.Cut(strconv.FormatFloat(f, 'e', -1, 64), "e")
	digits := strings.Replace(mantissa, ".", "", 1)
	e, _ := strconv.Atoi(exponent)
	k, n := len(digits), e+1
	switch {
	case k <= n && n <= 21:
		return digits + strings.Repeat("0", n-k)
	case 0 < n && n <= 21:
		return digits[:n] + "." + digits[n:]
	case -6 < n && n <= 0:
		return "0." + strings.Repeat("0", -n) + digits
	}
	sign := "+"
	if n-1 < 0 {
		sign = "-"
	}
	power := strconv.Itoa(max(n-1, 1-n))
	if k == 1 {
		return digits + "e" + sign + power
	}
	return digits[:1] + "." + digits[1:] + "e" + sign + power
}
