package apiform

import (
	"reflect"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

type Setter struct {
	who    string
	anyone bool
}

// IdentityOf is the name of an actor that SetBy and ChangesNothing compare.
func IdentityOf(actor model.Actor) string {
	if actor.Kind == "user" {
		return "user:" + model.CanonicalLogin(actor.ID)
	}
	return actor.Kind + ":" + actor.ID
}

func SetBy(who string) Setter {
	return Setter{who: who}
}

var NoSetterRecorded = Setter{anyone: true}

func ChangesNothing[T any](sent, current T, setter Setter, caller string) bool {
	if !setter.anyone && (setter.who == "" || setter.who != caller) {
		return false
	}
	return sameMembers(reflect.ValueOf(&sent).Elem(), reflect.ValueOf(&current).Elem())
}

// OnWire says that a request or an answer carries the field. The tag dispatch:"private" keeps a field
// off the wire that another package needs exported.
func OnWire(field reflect.StructField) bool {
	return field.IsExported() && field.Tag.Get("dispatch") != "private"
}

func sameMembers(sent, current reflect.Value) bool {
	if sent.Type() == reflect.TypeFor[time.Time]() {
		return sent.Interface().(time.Time).Equal(current.Interface().(time.Time))
	}
	switch sent.Kind() {
	case reflect.Pointer, reflect.Interface:
		if sent.IsNil() || current.IsNil() {
			return sent.IsNil() == current.IsNil()
		}
		if sent.Kind() == reflect.Interface && sent.Elem().Type() != current.Elem().Type() {
			return false
		}
		return sameMembers(sent.Elem(), current.Elem())
	case reflect.Struct:
		for index := range sent.NumField() {
			field := sent.Type().Field(index)
			if (OnWire(field) || field.Anonymous) && !sameMembers(sent.Field(index), current.Field(index)) {
				return false
			}
		}
		return true
	case reflect.Slice, reflect.Array:
		if sent.Len() != current.Len() {
			return false
		}
		for index := range sent.Len() {
			if !sameMembers(sent.Index(index), current.Index(index)) {
				return false
			}
		}
		return true
	case reflect.Map:
		if sent.Len() != current.Len() {
			return false
		}
		for _, key := range sent.MapKeys() {
			other := current.MapIndex(key)
			if !other.IsValid() || !sameMembers(sent.MapIndex(key), other) {
				return false
			}
		}
		return true
	case reflect.Func, reflect.Chan, reflect.UnsafePointer:
		return false
	}
	return sent.Equal(current)
}
