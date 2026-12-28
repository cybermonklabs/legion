package routing

import (
	"encoding"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/danielgtaylor/huma/v2"
)

// SchemaSets holds the types that FinishSchemas reads for one version, as the old emitter derives
// them from the routes it sees.
type SchemaSets struct {
	// Requests holds each type that a request body reaches: its object stays open in /api/v2.
	Requests []reflect.Type
	// RequestOnly holds each type of Requests that no answer reaches: it requires only the members
	// tagged required:"true".
	RequestOnly []reflect.Type
	// Recipients holds each answer type whose object gains the optional write_recipients member.
	Recipients []reflect.Type
	// WriteRecipients is the type of the write_recipients member.
	WriteRecipients reflect.Type
}

type proxied struct {
	of   reflect.Type
	name string
}

// proxies is keyed by proxy type: a proxy has one name in every registry, and Huma gives the namer
// the proxy, never the type it stands for.
var proxies sync.Map

// NewRegistry returns Huma's map registry, the one type into which Huma copies its configuration's
// schema settings, with a namer that names each type as the old emitter does: its own name method,
// then overrides, then the name its proxy was registered under, then SchemaName.
func NewRegistry(overrides map[reflect.Type]string) huma.Registry {
	owners := map[string]reflect.Type{}
	registry := huma.NewMapRegistry(SchemaPrefix, func(t reflect.Type, hint string) string {
		for t.Kind() == reflect.Pointer {
			t = t.Elem()
		}
		name := typeName(t, overrides)
		if name == "" {
			return huma.DefaultSchemaNamer(t, hint)
		}
		if !getsReference(t) {
			return name
		}
		switch owner, taken := owners[name]; {
		case !taken:
			owners[name] = t
		case owner != t:
			panic(fmt.Sprintf("schema name %s is wanted by both %s and %s: name one of them in the overrides",
				name, GoTypeName(owner), GoTypeName(t)))
		}
		return name
	})
	registry.RegisterTypeAlias(reflect.TypeFor[int](), reflect.TypeFor[plainInt]())
	return registry
}

// plainInt stands for int, to which Huma gives the format int64 and today's document gives none.
// Huma drops a pointer when it reads an alias, so a *int member that can be null is tagged
// nullable:"true".
type plainInt int

func (plainInt) Schema(huma.Registry) *huma.Schema { return &huma.Schema{Type: huma.TypeInteger} }

func typeName(t reflect.Type, overrides map[reflect.Type]string) string {
	if name, named := NameMethod(t); named {
		return name
	}
	if name, overridden := overrides[t]; overridden {
		return name
	}
	if proxy, ok := proxies.Load(t); ok {
		return proxy.(proxied).name
	}
	return SchemaName(t)
}

// getsReference reports whether Huma's map registry gives the named type t a component of its own
// (registry.go:99-117); only such a type can clash with another under one name.
func getsReference(t reflect.Type) bool {
	if t.Kind() != reflect.Struct || t == reflect.TypeFor[time.Time]() {
		return false
	}
	for _, each := range []reflect.Type{t, reflect.PointerTo(t)} {
		if each.Implements(reflect.TypeFor[huma.SchemaProvider]()) || each.Implements(reflect.TypeFor[encoding.TextUnmarshaler]()) {
			return false
		}
	}
	return t.Name() != ""
}

// Alias makes r read proxy in place of t, and names proxy's schema name.
func Alias(r huma.Registry, t, proxy reflect.Type, name string) {
	if held, loaded := proxies.LoadOrStore(proxy, proxied{of: t, name: name}); loaded && held != (proxied{of: t, name: name}) {
		panic(fmt.Sprintf("proxy %s stands for %s as %s, not for %s as %s",
			GoTypeName(proxy), GoTypeName(held.(proxied).of), held.(proxied).name, GoTypeName(t), name))
	}
	r.RegisterTypeAlias(t, proxy)
}

// FinishSchemas is the pass after the build: it gives each request body's object today's required
// members, closes each other object in /api/v2 and none in /api/v1, and adds the optional
// write_recipients member to each answer object of sets.
func FinishSchemas(r huma.Registry, version int, sets SchemaSets) {
	requests, requestOnly := typeSet(sets.Requests), typeSet(sets.RequestOnly)
	components := r.Map()
	for _, name := range slices.Sorted(maps.Keys(components)) {
		schema := components[name]
		built := r.TypeFromRef(SchemaPrefix + name)
		if built == nil || built.Kind() != reflect.Struct || schema.Type != huma.TypeObject {
			continue
		}
		of := built
		if proxy, ok := proxies.Load(built); ok {
			of = proxy.(proxied).of
		}
		if requestOnly[of] {
			schema.Required = taggedRequired(built)
		}
		schema.AdditionalProperties = nil
		if version == 2 && !requests[of] {
			schema.AdditionalProperties = false
		}
		schema.PrecomputeMessages()
	}
	if len(sets.Recipients) == 0 {
		return
	}
	recipients := r.Schema(sets.WriteRecipients, true, "")
	for _, answer := range sets.Recipients {
		reference := r.Schema(answer, true, "").Ref
		schema := components[strings.TrimPrefix(reference, SchemaPrefix)]
		if reference == "" || schema == nil || schema.Properties == nil {
			panic(fmt.Sprintf("answer type %s has no object to hold write_recipients", GoTypeName(answer)))
		}
		schema.Properties["write_recipients"] = recipients
		schema.PrecomputeMessages()
	}
}

func typeSet(types []reflect.Type) map[reflect.Type]bool {
	set := make(map[reflect.Type]bool, len(types))
	for _, t := range types {
		set[t] = true
	}
	return set
}

// taggedRequired is the one read of a struct's fields that the pass makes: a request body requires
// only the members tagged required:"true".
func taggedRequired(t reflect.Type) []string {
	var required []string
	for _, field := range reflect.VisibleFields(t) {
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		if !field.IsExported() || name == "-" || field.Tag.Get("required") != "true" {
			continue
		}
		if name == "" {
			name = field.Name
		}
		required = append(required, name)
	}
	return required
}
