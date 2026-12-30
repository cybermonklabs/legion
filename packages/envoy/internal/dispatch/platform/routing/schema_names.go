package routing

import "reflect"

type schemaNamer interface {
	SchemaName() (string, reflect.Type)
}

// NameMethod is the schema name a type gives itself through its own SchemaName method, which both
// namers read before their override tables. The method returns the type it names, and the name is
// used only for that exact type: a struct that embeds a named type inherits its method and keeps
// its own name. A generic type's method may name an instance from its type argument (as a page
// does from its item's PageSchemaName), since Go allows no method on one instance.
func NameMethod(t reflect.Type) (string, bool) {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	namer, ok := reflect.New(t).Interface().(schemaNamer)
	if !ok {
		return "", false
	}
	name, named := namer.SchemaName()
	if named != t || name == "" {
		return "", false
	}
	return name, true
}
