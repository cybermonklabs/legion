package listenerwire

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// The decoder and encoder of fan-out's records, by the field tables of fanout_generated.go, which
// packages/contracts' scripts/gen-go.ts writes from the one declaration in src/envoy-fanout.ts:
// the twin of that module's decodeFanout and encodeFanout, and both run the vectors under
// testdata/fanout/. A decoder reads JSON as the catch-up decoders do (UTF-8, no escaped lone
// surrogate, digits alone for a number, each name matched exactly), refuses a missing or malformed
// field and a value past its bound, and keeps each field it does not know. The encoder writes each
// field in table order as ECMAScript's JSON.stringify writes it, then each kept field in ascending
// order of its name's bytes, and refuses what the decoder refuses.

// FanoutUnknown is each field a fan-out value holds that this release does not know, by its name,
// as its JSON text with no white space outside its strings, as encoding/json's Compact writes it.
type FanoutUnknown map[string]string

// fanoutKind is the JSON type and rule of one field (FanoutFieldType in the TypeScript).
type fanoutKind int

const (
	fanoutSeq fanoutKind = iota
	fanoutHolder
	fanoutStreamID
	fanoutSession
	fanoutText
	fanoutTime
	fanoutDigest
	fanoutProject
	fanoutAuthorityKey
	fanoutRandomID
	fanoutEnum
	fanoutObject
	fanoutList
)

// fanoutField is one field of a shape, or a list's item, which has no name. A maxItems of 0 is no
// count of the list's own; every list names each item, or each object item's values of its by
// fields together, once.
type fanoutField struct {
	json, goName string
	kind         fanoutKind
	min          uint64
	max          uint64
	maxBytes     int
	list         string
	shape        string
	item         *fanoutField
	minItems     int
	maxItems     int
	sorted       bool
	by           []string
	optional     bool
}

// fanoutShape is a record's or a record part's fields; a maxBytes above 0 bounds its encoding,
// each group of together is held whole or not at all, each group of heldWhen is held whole where
<<<<<<< ours
// its enum field holds its word and not at all otherwise, each pair of ordered names two sequence
// fields, the first required, the first at most the second where the value holds it, and each
// group of requiredUnless is held whole, or not at all where the value holds one field and lacks
// another.
type fanoutShape struct {
	maxBytes       int
	together       [][]string
	heldWhen       []fanoutHeldWhen
	ordered        [][2]string
	requiredUnless []fanoutRequiredUnless
	fields         []fanoutField
=======
// its enum field holds its word and not at all otherwise, each rule of onlyWith holds its fields
// only where its field is held, each rule of onlyWhen holds its fields only where its enum field
// holds its word, and each pair of ordered names two sequence fields, the first required, the
// first at most the second where the value holds it.
type fanoutShape struct {
	maxBytes int
	together [][]string
	heldWhen []fanoutHeldWhen
	onlyWith []fanoutOnlyWith
	onlyWhen []fanoutOnlyWhen
	ordered  [][2]string
	fields   []fanoutField
>>>>>>> theirs
}

// fanoutHeldWhen is a group of optional fields, by their JSON names, that a value holds exactly
// where its enum field, by its JSON name, holds word (FanoutHeldWhen in the TypeScript).
type fanoutHeldWhen struct {
	field, word string
	fields      []string
}

<<<<<<< ours
// fanoutRequiredUnless is a group of optional fields, by their JSON names, that a value holds all
// of, or none of where it holds the field held and lacks the field lacks (FanoutRequiredUnless in
// the TypeScript).
type fanoutRequiredUnless struct {
	held, lacks string
	fields      []string
=======
type fanoutOnlyWith struct {
	field  string
	fields []string
>>>>>>> theirs
}

type fanoutOnlyWhen struct {
	field, word string
	fields      []string
}

// errFanout is every refusal of the fan-out codec.
var errFanout = errors.New("listenerwire: a fan-out record is refused")

func fanoutFail(what, format string, args ...any) error {
	return fmt.Errorf("%w: %s: %s", errFanout, what, fmt.Sprintf(format, args...))
}

// DecodeFanout is the fan-out record of type T that raw holds, each field it does not know kept in
// Unknown. It refuses text the TypeScript twin refuses: not one JSON object, a missing or malformed
// field, a value past its bound, some but not all of a group of fields that come together, a group
// of fields held where its enum field does not hold its word or lacking where it does, a group of
// fields lacking in part, or lacking whole where the value does not hold the one field and lack the
// other that allow it, a pair of sequences out of order, and an encoding past its type's bound.
func DecodeFanout[T FanoutWireType](raw []byte) (T, error) {
	var v T
	name := reflect.TypeOf(v).Name()
	if maxBytes := fanoutShapes[name].maxBytes; maxBytes > 0 && len(raw) > maxBytes {
		return v, fanoutFail(name, "an encoding of %d bytes, past %d", len(raw), maxBytes)
	}
	if err := native.CheckJSONText(raw); err != nil {
		return v, fanoutFail(name, "%v", err)
	}
	if err := decodeFanoutShape(name, name, raw, reflect.ValueOf(&v).Elem()); err != nil {
		var zero T
		return zero, err
	}
	return v, nil
}

// EncodeFanout is the JSON text of v: its fields in table order, each as JSON.stringify writes it,
// then each field it kept, in ascending order of the bytes of their names. It refuses what
// DecodeFanout refuses, so DecodeFanout takes back what it writes.
func EncodeFanout[T FanoutWireType](v T) ([]byte, error) {
	name := reflect.TypeOf(v).Name()
	raw, err := appendFanoutShape(nil, name, reflect.ValueOf(v))
	if err != nil {
		return nil, fanoutFail(name, "%v", err)
	}
	if _, err := DecodeFanout[T](raw); err != nil {
		return nil, err
	}
	return raw, nil
}

// decodeFanoutShape reads raw, an object of shape name, into v, a struct of that type: each field
// the shape declares by its type, then each group of fields that come together, each group held
// by its enum field's word, each pair of ordered sequences and each group required unless the value
// holds one field and lacks another, then each field it does not know into Unknown.
func decodeFanoutShape(what, name string, raw json.RawMessage, v reflect.Value) error {
	shape := fanoutShapes[name]
	var members map[string]json.RawMessage
	if native.IsJSONNull(raw) || json.Unmarshal(raw, &members) != nil {
		return fanoutFail(what, "not a JSON object")
	}
	for _, field := range shape.fields {
		value, present := members[field.json]
		if !present {
			if field.optional {
				continue
			}
			return fanoutFail(what, "missing field %s", field.json)
		}
		if err := decodeFanoutValue(what+" "+field.json, field, value, v.FieldByName(field.goName)); err != nil {
			return err
		}
	}
	for _, group := range shape.together {
		held := 0
		for _, name := range group {
			if _, ok := members[name]; ok {
				held++
			}
		}
		if held != 0 && held != len(group) {
			return fanoutFail(what, "holds some of %s", strings.Join(group, ", "))
		}
	}
	for _, rule := range shape.heldWhen {
		want := v.FieldByName(fanoutGoName(name, rule.field)).String() == rule.word
		for _, field := range rule.fields {
			if _, held := members[field]; held != want {
				return fanoutFail(what, "holds %s where %s is not %s, or lacks one where it is", strings.Join(rule.fields, " and "), rule.field, rule.word)
			}
		}
	}
<<<<<<< ours
=======
	for _, rule := range shape.onlyWith {
		if _, ok := members[rule.field]; ok {
			continue
		}
		for _, field := range rule.fields {
			if _, held := members[field]; held {
				return fanoutFail(what, "holds %s without %s", field, rule.field)
			}
		}
	}
	for _, rule := range shape.onlyWhen {
		if v.FieldByName(fanoutGoName(name, rule.field)).String() == rule.word {
			continue
		}
		for _, field := range rule.fields {
			if _, held := members[field]; held {
				return fanoutFail(what, "holds %s where %s is not %s", field, rule.field, rule.word)
			}
		}
	}
>>>>>>> theirs
	for _, pair := range shape.ordered {
		high := v.FieldByName(fanoutGoName(name, pair[1]))
		if high.Kind() == reflect.Pointer {
			if high.IsNil() {
				continue
			}
			high = high.Elem()
		}
		if v.FieldByName(fanoutGoName(name, pair[0])).Uint() > high.Uint() {
			return fanoutFail(what, "holds %s above %s", pair[0], pair[1])
		}
	}
	for _, rule := range shape.requiredUnless {
		held := 0
		for _, name := range rule.fields {
			if _, ok := members[name]; ok {
				held++
			}
		}
		_, holds := members[rule.held]
		_, lacks := members[rule.lacks]
		if held != len(rule.fields) && (held != 0 || !holds || lacks) {
			return fanoutFail(what, "holds some of %s, or none where it lacks %s or holds %s", strings.Join(rule.fields, ", "), rule.held, rule.lacks)
		}
	}
	var unknown FanoutUnknown
	for key, value := range members {
		if slices.ContainsFunc(shape.fields, func(f fanoutField) bool { return f.json == key }) {
			continue
		}
		var compact bytes.Buffer
		if err := json.Compact(&compact, value); err != nil {
			return fanoutFail(what, "field %s is not JSON", key)
		}
		if unknown == nil {
			unknown = FanoutUnknown{}
		}
		unknown[key] = compact.String()
	}
	v.FieldByName("Unknown").Set(reflect.ValueOf(unknown))
	return nil
}

// decodeFanoutValue reads raw, the value of one field or list item, into out.
func decodeFanoutValue(what string, field fanoutField, raw json.RawMessage, out reflect.Value) error {
	switch field.kind {
	case fanoutObject:
		if out.Kind() == reflect.Pointer {
			value := reflect.New(out.Type().Elem())
			if err := decodeFanoutShape(what, field.shape, raw, value.Elem()); err != nil {
				return err
			}
			out.Set(value)
			return nil
		}
		return decodeFanoutShape(what, field.shape, raw, out)
	case fanoutList:
		return decodeFanoutList(what, field, raw, out)
	case fanoutSeq:
		upper := uint64(native.JSONSequenceMax)
		if field.max != 0 {
			upper = field.max
		}
		number, ok := catchupNumber(raw, field.min, upper)
		if !ok {
			return fanoutFail(what, "not a whole number from %d to %d", field.min, upper)
		}
		if out.Kind() == reflect.Pointer {
			out.Set(reflect.ValueOf(&number))
		} else {
			out.SetUint(number)
		}
		return nil
	case fanoutTime:
		text, ok := catchupString(raw)
		t, canonical := parseCatchupTime(text)
		if !ok || !canonical {
			return fanoutFail(what, "not a canonical RFC 3339 time in UTC")
		}
		out.Set(reflect.ValueOf(t))
		return nil
	}
	text, ok := catchupString(raw)
	if !ok {
		return fanoutFail(what, "not a string")
	}
	if rule, valid := validFanoutText(field, text); !valid {
		return fanoutFail(what, "not %s", rule)
	}
	out.SetString(text)
	return nil
}

// validFanoutText reports whether text is a value of field's string kind, and names the rule.
func validFanoutText(field fanoutField, text string) (string, bool) {
	switch field.kind {
	case fanoutHolder:
		return "a holder", fanoutHolderPattern.MatchString(text)
	case fanoutStreamID:
		return "a stream identity", native.ValidStreamID(text)
	case fanoutSession:
		return "a session id of the native path", native.ValidNativeSessionID(text)
	case fanoutText:
		return fmt.Sprintf("non-empty text of at most %d bytes with no control character", field.maxBytes),
			text != "" && len(text) <= field.maxBytes && !strings.ContainsFunc(text, unicode.IsControl)
	case fanoutDigest:
		return "a digest of 64 lowercase hexadecimal characters", native.IsLowerHex(text, 64)
	case fanoutProject:
		return "a project key", catchupProjectKeyPattern.MatchString(text)
	case fanoutAuthorityKey:
		owner, repo, two := strings.Cut(text, ".")
		return "a repository's authority key", two && native.ValidSubjectToken(owner) && native.ValidSubjectToken(repo) &&
			len(native.AuthorityRecordPrefix)+len(text) <= native.SubjectMaxBytes
	case fanoutRandomID:
		return "128 random bits as 32 lowercase hexadecimal characters", native.IsLowerHex(text, 32)
	case fanoutEnum:
		words := fanoutClosedLists[field.list]
		return "one of " + strings.Join(words, ", "), slices.Contains(words, text)
	}
	return "a known field kind", false
}

// decodeFanoutList reads raw, a list of field's items, into out: a count within field's bounds,
// each item or each item's values of its by fields together once, and in ascending order of their
// bytes, field by field in by's order, when sorted. The values are joined by a NUL character, which
// no field a by names holds.
func decodeFanoutList(what string, field fanoutField, raw json.RawMessage, out reflect.Value) error {
	var items []json.RawMessage
	if native.IsJSONNull(raw) || json.Unmarshal(raw, &items) != nil {
		return fanoutFail(what, "not a list")
	}
	if len(items) < field.minItems || (field.maxItems > 0 && len(items) > field.maxItems) {
		return fanoutFail(what, "a list of %d items, not %d to %d", len(items), field.minItems, field.maxItems)
	}
	list := reflect.MakeSlice(out.Type(), len(items), len(items))
	seen := make(map[string]bool, len(items))
	previous := ""
	for i, item := range items {
		element := list.Index(i)
		if err := decodeFanoutValue(fmt.Sprintf("%s[%d]", what, i), *field.item, item, element); err != nil {
			return err
		}
		key := element.String()
		if len(field.by) > 0 {
			values := make([]string, len(field.by))
			for j, name := range field.by {
				values[j] = element.FieldByName(fanoutGoName(field.item.shape, name)).String()
			}
			key = strings.Join(values, "\x00")
		}
		if seen[key] {
			return fanoutFail(what, "names an item twice")
		}
		if field.sorted && i > 0 && key <= previous {
			return fanoutFail(what, "not each once in ascending order")
		}
		seen[key] = true
		previous = key
	}
	out.Set(list)
	return nil
}

// fanoutGoName is the Go name of shape's field named jsonName.
func fanoutGoName(shape, jsonName string) string {
	for _, field := range fanoutShapes[shape].fields {
		if field.json == jsonName {
			return field.goName
		}
	}
	panic(fmt.Sprintf("listenerwire: fan-out shape %s has no field %s", shape, jsonName))
}

func appendFanoutShape(dst []byte, name string, v reflect.Value) ([]byte, error) {
	shape := fanoutShapes[name]
	dst = append(dst, '{')
	first := true
	var err error
	for _, field := range shape.fields {
		value := v.FieldByName(field.goName)
		if field.optional && catchupAbsent(value) {
			continue
		}
		if !first {
			dst = append(dst, ',')
		}
		first = false
		if dst, err = appendCatchupJSONString(dst, field.json); err != nil {
			return nil, err
		}
		if dst, err = appendFanoutValue(append(dst, ':'), field, value); err != nil {
			return nil, fmt.Errorf("%s: %w", field.json, err)
		}
	}
	unknown, _ := v.FieldByName("Unknown").Interface().(FanoutUnknown)
	for _, key := range slices.Sorted(maps.Keys(unknown)) {
		if slices.ContainsFunc(shape.fields, func(f fanoutField) bool { return f.json == key }) {
			return nil, fmt.Errorf("a kept field %s that %s declares", key, name)
		}
		if !first {
			dst = append(dst, ',')
		}
		first = false
		if dst, err = appendCatchupJSONString(dst, key); err != nil {
			return nil, err
		}
		dst = append(append(dst, ':'), unknown[key]...)
	}
	return append(dst, '}'), nil
}

func appendFanoutValue(dst []byte, field fanoutField, v reflect.Value) ([]byte, error) {
	if v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return nil, errors.New("missing value")
		}
		v = v.Elem()
	}
	switch field.kind {
	case fanoutSeq:
		if v.Uint() > native.JSONSequenceMax {
			return nil, fmt.Errorf("%d is above %d", v.Uint(), uint64(native.JSONSequenceMax))
		}
		return strconv.AppendUint(dst, v.Uint(), 10), nil
	case fanoutTime:
		return appendCatchupJSONString(dst, canonicalCatchupTime(v.Interface().(time.Time)))
	case fanoutObject:
		return appendFanoutShape(dst, field.shape, v)
	case fanoutList:
		dst = append(dst, '[')
		for i := range v.Len() {
			if i > 0 {
				dst = append(dst, ',')
			}
			var err error
			if dst, err = appendFanoutValue(dst, *field.item, v.Index(i)); err != nil {
				return nil, err
			}
		}
		return append(dst, ']'), nil
	}
	return appendCatchupJSONString(dst, v.String())
}

// RouterSlot is the partition number of the read-once arm's router: the router holds the slot as a
// partition owner holds its partition, by the same acquisition, under keys and a fence of its own,
// owner.router and checkpoint.router in envoy_fanout, router in envoy_fanout_liveness and the copy
// fence notifications.envoy.fanout.owner.router in ENVOY_NOTIFICATIONS. It holds no mailbox fence,
// since it writes no copy, and so its acquisition installs one fence; it writes no copy, marker,
// control record or authority, and reads no presence or position tail as a partition's. No
// partition has this number: a partition is below the partition count, itself at most this.
const RouterSlot uint32 = 1<<32 - 1

// PartitionToken is partition's token in fan-out's keys: its number in base 10, or router for
// RouterSlot.
func PartitionToken(partition uint32) string {
	if partition == RouterSlot {
		return "router"
	}
	return strconv.FormatUint(uint64(partition), 10)
}

// CheckpointKey is partition's checkpoint in envoy_fanout (FanoutCheckpoint).
func CheckpointKey(partition uint32) string { return "checkpoint." + PartitionToken(partition) }
