// Package argumentbytes shares argument traversal without initializing database fixtures.
package argumentbytes

import "reflect"

// Held counts the text and binary bytes reachable from value with the traversal
// storetest.LargeArguments uses, including unexported fields. It visits each pointer once,
// so pointer cycles terminate.
func Held(value any) int {
	return heldBytes(reflect.ValueOf(value), map[uintptr]struct{}{})
}

// heldBytes is the bytes of text and binary data value holds, whatever its kind: every string and
// byte slice or array it reaches through pointers, interfaces, slices, arrays, maps and struct
// fields, each pointer read once.
func heldBytes(value reflect.Value, seen map[uintptr]struct{}) int {
	switch value.Kind() {
	case reflect.String:
		return value.Len()
	case reflect.Pointer:
		if value.IsNil() {
			return 0
		}
		if _, read := seen[value.Pointer()]; read {
			return 0
		}
		seen[value.Pointer()] = struct{}{}
		return heldBytes(value.Elem(), seen)
	case reflect.Interface:
		if value.IsNil() {
			return 0
		}
		return heldBytes(value.Elem(), seen)
	case reflect.Slice, reflect.Array:
		if value.Type().Elem().Kind() == reflect.Uint8 {
			return value.Len()
		}
		bytes := 0
		for index := range value.Len() {
			bytes += heldBytes(value.Index(index), seen)
		}
		return bytes
	case reflect.Map:
		bytes := 0
		for entry := value.MapRange(); entry.Next(); {
			bytes += heldBytes(entry.Key(), seen) + heldBytes(entry.Value(), seen)
		}
		return bytes
	case reflect.Struct:
		bytes := 0
		for index := range value.NumField() {
			bytes += heldBytes(value.Field(index), seen)
		}
		return bytes
	}
	return 0
}
