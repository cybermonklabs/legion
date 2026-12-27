package rolelease

import (
	"encoding/json/v2"
	"maps"
	"reflect"
	"slices"
	"strings"
)

// Record is one decoded key and the value under it. Value is the kind's decoded record, such as
// a Lease, a Stamp or a Complete, and nil for another owner's key, whose value no codec here reads.
type Record struct {
	Key   KeyInfo
	Value any
}

// DecodeValue reads key's kind and decodes value with that kind's strict codec. A key of no known
// form, and a value that its kind's codec refuses, refuse with a *DecodeError that names the kind.
// Another owner's key returns KindOtherOwner and decodes nothing, so no scan reads it as a lease.
func DecodeValue(key string, value []byte) (Record, error) {
	info, err := ParseKey(key)
	if err != nil {
		return Record{}, err
	}
	if info.Kind == KindOtherOwner {
		return Record{Key: info}, nil
	}
	decode, ok := valueDecoders[info.Kind]
	if !ok {
		return Record{}, malformed(info.Kind, key, "no codec decodes a %s value", info.Kind)
	}
	decoded, err := decode(key, value)
	if err != nil {
		return Record{}, err
	}
	return Record{Key: info, Value: decoded}, nil
}

var valueDecoders = map[Kind]func(key string, value []byte) (any, error){
	KindLease:                decodeAs(DecodeLease),
	KindStamp:                decodeAs(DecodeStamp),
	KindProbe:                decodeAs(DecodeProbe),
	KindComplete:             decodeAs(DecodeComplete),
	KindAdmission:            decodeAs(DecodeAdmissionRecord),
	KindIndex:                decodeAs(DecodeIndexEntry),
	KindForward:              decodeAs(DecodeForwardRecord),
	KindRebuilt:              decodeAs(DecodeRebuiltRecord),
	KindRebuiltClosed:        decodeAs(DecodeRebuiltClosed),
	KindCopyRecord:           decodeAs(DecodeCopyRecord),
	KindImportGroup:          decodeAs(DecodeImportGroup),
	KindImportCoverage:       decodeAs(DecodeImportCoverage),
	KindMoveDecision:         decodeAs(DecodeMoveDecision),
	KindControlHead:          decodeAs(DecodeControlHead),
	KindControlOperation:     decodeAs(DecodeControlOperation),
	KindAccountsMoved:        decodeAs(DecodeAccountsMoved),
	KindMarkerCheckpoint:     decodeAs(DecodeMarkerCollectionCheckpoint),
	KindSuccessionLink:       decodeAs(DecodeSuccessionLink),
	KindSuccessionCheckpoint: decodeAs(DecodeSuccessionCheckpoint),
	KindSuspended:            decodeAs(DecodeSuspendRecord),
}

func decodeAs[T any](decode func(key string, value []byte) (T, error)) func(string, []byte) (any, error) {
	return func(key string, value []byte) (any, error) { return decode(key, value) }
}

func decodeRecord(kind Kind, key string, value []byte, v any) error {
	if err := decodeStrict(kind, key, value, v); err != nil {
		return err
	}
	var tree any
	if err := json.Unmarshal(value, &tree); err != nil {
		return malformed(kind, key, "%w", err)
	}
	return requireMembers(kind, key, "", tree, reflect.TypeOf(v))
}

func requireMembers(kind Kind, key, place string, value any, t reflect.Type) error {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch t.Kind() {
	case reflect.Struct:
		object, ok := value.(map[string]any)
		if !ok {
			return nil
		}
		return requireFields(kind, key, place, object, t)
	case reflect.Map:
		object, _ := value.(map[string]any)
		for _, name := range slices.Sorted(maps.Keys(object)) {
			if err := requireMembers(kind, key, place+"/"+name, object[name], t.Elem()); err != nil {
				return err
			}
		}
	case reflect.Slice, reflect.Array:
		list, _ := value.([]any)
		for _, item := range list {
			if err := requireMembers(kind, key, place+"/*", item, t.Elem()); err != nil {
				return err
			}
		}
	}
	return nil
}

func requireFields(kind Kind, key, place string, object map[string]any, t reflect.Type) error {
	for i := range t.NumField() {
		field := t.Field(i)
		if !field.IsExported() {
			continue
		}
		tag := field.Tag.Get("json")
		name, options, _ := strings.Cut(tag, ",")
		if name == "-" {
			continue
		}
		if strings.Contains(","+options+",", ",embed,") {
			if err := requireFields(kind, key, place, object, field.Type); err != nil {
				return err
			}
			continue
		}
		if name == "" {
			name = field.Name
		}
		member, present := object[name]
		if !present {
			if strings.Contains(","+options+",", ",omitzero,") {
				continue
			}
			return malformed(kind, key, "the member %q is missing", place+"/"+name)
		}
		if err := requireMembers(kind, key, place+"/"+name, member, field.Type); err != nil {
			return err
		}
	}
	return nil
}
