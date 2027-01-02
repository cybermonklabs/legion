package routing

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"sync"
)

var declaredMembers sync.Map

// MembersDeclaredBy is the set of the JSON members of a struct type, those of an embedded struct among them.
func MembersDeclaredBy(t reflect.Type) map[string]struct{} {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return nil
	}
	if cached, ok := declaredMembers.Load(t); ok {
		return cached.(map[string]struct{})
	}
	names := make(map[string]struct{})
	EachDeclaredMember(t, func(name string, _ reflect.Type) { names[name] = struct{}{} })
	cached, _ := declaredMembers.LoadOrStore(t, names)
	return cached.(map[string]struct{})
}

// EachDeclaredMember visits each JSON member of a struct type, those of an embedded struct among them.
func EachDeclaredMember(t reflect.Type, visit func(name string, field reflect.Type)) {
	for i := range t.NumField() {
		field := t.Field(i)
		tag := field.Tag.Get("json")
		if tag == "-" {
			continue
		}
		name, _, _ := strings.Cut(tag, ",")
		if field.Anonymous && name == "" {
			embedded := field.Type
			if embedded.Kind() == reflect.Pointer {
				embedded = embedded.Elem()
			}
			if embedded.Kind() == reflect.Struct {
				EachDeclaredMember(embedded, visit)
				continue
			}
		}
		if !OnWire(field) {
			continue
		}
		if name == "" {
			name = field.Name
		}
		visit(name, field.Type)
	}
}

// UndeclaredMembers are the members of body, in order, that value's type does not declare.
func UndeclaredMembers(value any, body []byte) []string {
	declared := MembersDeclaredBy(reflect.TypeOf(value))
	if declared == nil {
		return nil
	}
	var members map[string]json.RawMessage
	if json.Unmarshal(body, &members) != nil {
		return nil
	}
	var undeclared []string
	for member := range members {
		if !DeclaresMember(declared, member) {
			undeclared = append(undeclared, member)
		}
	}
	slices.Sort(undeclared)
	return undeclared
}

// DeclaresMember reports whether declared holds member, in any case as the JSON decoder matches it.
func DeclaresMember(declared map[string]struct{}, member string) bool {
	if _, ok := declared[member]; ok {
		return true
	}
	for name := range declared {
		if strings.EqualFold(name, member) {
			return true
		}
	}
	return false
}
