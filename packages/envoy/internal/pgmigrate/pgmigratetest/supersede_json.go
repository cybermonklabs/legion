package pgmigratetest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math/big"
	"slices"
	"strconv"
	"strings"
)

// The two comparisons a supersede case's JSON values are held to, both read with the standard
// decoder and UseNumber, so no number passes through a float64:
//
//   - SupersedeJSONEqual, for an assertion's expected value and for the version table's snapshot:
//     the two values are the same JSON value. An object has the same members, in any order, each
//     with an equal value; an array the same length and an equal value at each index; a string,
//     a boolean and null are equal as JSON writes them; and a number is equal by its exact decimal
//     value, so 100, 100.0 and 1e2 are one number, and 9007199254740993 is not 9007199254740992.
//   - SupersedeJSONMatch, for a consumer probe's expected answer: the same, but for an object that
//     declares members: the answer's object holds each declared member with a matching value, and
//     may hold more, such as a time the server writes. It applies at every depth, objects inside an
//     ordered array included. An expected empty object declares nothing and matches the empty
//     object alone, so it never accepts an arbitrary one, and a member missing from the answer is
//     never the member written null.
//
// Each answers nil where the values agree and otherwise an error naming the first place they
// differ, as a path from the value's root ($, $.member, $[index]), and what each holds there.

// SupersedeJSONEqual answers nil where expected and actual are one JSON value each and the same
// value, as the comparisons above say. Malformed actual JSON is shortened in the error; valid
// mismatched strings are quoted in full.
func SupersedeJSONEqual(expected, actual []byte) error {
	return compareSupersedeJSON(expected, actual, false)
}

// SupersedeJSONMatch answers nil where actual is one JSON value that matches expected, as a
// consumer probe compares an answer (above).
func SupersedeJSONMatch(expected, actual []byte) error {
	return compareSupersedeJSON(expected, actual, true)
}

func compareSupersedeJSON(expected, actual []byte, declared bool) error {
	want, err := decodeSupersedeJSON(expected)
	if err != nil {
		return fmt.Errorf("the expected value is no JSON value: %w", err)
	}
	got, err := decodeSupersedeJSON(actual)
	if err != nil {
		return fmt.Errorf("the answer is no JSON value: %w: %s", err, excerpt(actual))
	}
	return jsonValuesAgree("$", want, got, declared)
}

// decodeSupersedeJSON decodes text as exactly one JSON value, keeping each number's text.
func decodeSupersedeJSON(text []byte) (any, error) {
	decoder := json.NewDecoder(bytes.NewReader(text))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, fmt.Errorf("it holds more than one JSON value")
	}
	return value, nil
}

func jsonValuesAgree(at string, want, got any, declared bool) error {
	switch want := want.(type) {
	case map[string]any:
		object, ok := got.(map[string]any)
		if !ok {
			return fmt.Errorf("%s: want an object, got %s", at, describeJSON(got))
		}
		if len(want) == 0 && len(object) != 0 {
			return fmt.Errorf("%s: want the empty object, got an object of %d members (%s)", at, len(object), strings.Join(slices.Sorted(maps.Keys(object)), ", "))
		}
		for _, member := range slices.Sorted(maps.Keys(want)) {
			value, present := object[member]
			if !present {
				return fmt.Errorf("%s: want the member %q, which the object does not hold", at, member)
			}
			if err := jsonValuesAgree(at+"."+member, want[member], value, declared); err != nil {
				return err
			}
		}
		if !declared {
			for _, member := range slices.Sorted(maps.Keys(object)) {
				if _, wanted := want[member]; !wanted {
					return fmt.Errorf("%s: the object holds the member %q, which the expected value does not", at, member)
				}
			}
		}
		return nil
	case []any:
		array, ok := got.([]any)
		if !ok {
			return fmt.Errorf("%s: want an array of %d values, got %s", at, len(want), describeJSON(got))
		}
		if len(array) != len(want) {
			return fmt.Errorf("%s: want an array of %d values, got one of %d", at, len(want), len(array))
		}
		for i := range want {
			if err := jsonValuesAgree(at+"["+strconv.Itoa(i)+"]", want[i], array[i], declared); err != nil {
				return err
			}
		}
		return nil
	case json.Number:
		number, ok := got.(json.Number)
		if !ok {
			return fmt.Errorf("%s: want the number %s, got %s", at, want, describeJSON(got))
		}
		same, err := sameDecimal(want, number)
		if err != nil {
			return fmt.Errorf("%s: %w", at, err)
		}
		if !same {
			return fmt.Errorf("%s: want the number %s, got %s", at, want, number)
		}
		return nil
	default:
		// A string, a boolean or null: equal where both are the same Go value of the same type.
		if want != got {
			return fmt.Errorf("%s: want %s, got %s", at, describeJSON(want), describeJSON(got))
		}
		return nil
	}
}

// sameDecimal says whether a and b, numbers as JSON writes them, are the same exact decimal
// value: each is read as a sign, its digits with no leading or trailing zero, and a power of ten,
// so no spelling of one number differs from another and no exponent is ever expanded.
func sameDecimal(a, b json.Number) (bool, error) {
	left, err := readDecimal(string(a))
	if err != nil {
		return false, err
	}
	right, err := readDecimal(string(b))
	if err != nil {
		return false, err
	}
	if left.digits == "" || right.digits == "" {
		return left.digits == right.digits, nil
	}
	return left.negative == right.negative && left.digits == right.digits && left.exponent.Cmp(right.exponent) == 0, nil
}

// decimal is a number as digits × 10^exponent with its sign; zero has no digits.
type decimal struct {
	negative bool
	digits   string
	exponent *big.Int
}

// readDecimal reads text, a number in JSON's grammar, which the decoder has already held it to.
func readDecimal(text string) (decimal, error) {
	d := decimal{exponent: new(big.Int)}
	rest := text
	if strings.HasPrefix(rest, "-") {
		d.negative, rest = true, rest[1:]
	}
	if at := strings.IndexAny(rest, "eE"); at >= 0 {
		if _, ok := d.exponent.SetString(strings.TrimPrefix(rest[at+1:], "+"), 10); !ok {
			return decimal{}, fmt.Errorf("the number %s has no exponent this reads", text)
		}
		rest = rest[:at]
	}
	whole, fraction, _ := strings.Cut(rest, ".")
	digits := strings.TrimLeft(whole+fraction, "0")
	d.exponent.Sub(d.exponent, big.NewInt(int64(len(fraction))))
	trimmed := strings.TrimRight(digits, "0")
	d.exponent.Add(d.exponent, big.NewInt(int64(len(digits)-len(trimmed))))
	d.digits = trimmed
	return d, nil
}

func describeJSON(value any) string {
	switch value := value.(type) {
	case nil:
		return "null"
	case map[string]any:
		return fmt.Sprintf("an object of %d members", len(value))
	case []any:
		return fmt.Sprintf("an array of %d values", len(value))
	case json.Number:
		return "the number " + value.String()
	case string:
		return strconv.Quote(value)
	default:
		return fmt.Sprint(value)
	}
}

// excerpt is text cut to a length an error line can carry.
func excerpt(text []byte) string {
	const limit = 512
	if len(text) <= limit {
		return string(text)
	}
	return string(text[:limit]) + fmt.Sprintf("... (%d bytes)", len(text))
}
