package api

import (
	"cmp"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// routeBodyKey identifies one answer body declared in the route tables, keyed
// by (method, route, status, part, type) so two answers of one type at
// different statuses or parts stay distinct rows in both inventory tests.
type routeBodyKey struct {
	Method string
	Route  string
	Status int
	Part   string
	Type   string
}

func (k routeBodyKey) String() string {
	return fmt.Sprintf("%s %s %d %s %s", k.Method, k.Route, k.Status, k.Part, k.Type)
}

// routeBodyEntry is one answer body yielded by walkRouteShapeBodies.
type routeBodyEntry struct {
	Key      routeBodyKey
	BodyType reflect.Type
}

// The fields of routeShape and routeAnswer that can hold a body, partitioned
// between the answer fields walkRouteShapeBodies visits and the request parts
// it intentionally leaves out. TestTheInventoriesWalkEveryBodyOfARouteShape
// holds both structs to these lists so a new body field fails the test until
// both inventories walk it.
var (
	routeShapeAnswerFields = map[string]bool{
		"Response":    true,
		"Advice":      true,
		"OtherAdvice": true,
		"Also":        true,
		"Refusals":    true,
	}
	routeShapeRequestFields = map[string]bool{
		"Request": true,
		"Params":  true,
	}
	routeAnswerBodyFields = map[string]bool{
		"Body":        true,
		"Advice":      true,
		"OtherAdvice": true,
	}
)

// walkRouteShapeBodies walks every answer body declared by every mounted route
// across /api/v1 and /api/v2: routeShape's Response, Advice and OtherAdvice,
// and each routeAnswer of its Also and Refusals for that answer's Body, Advice
// and OtherAdvice. Both the ask-source inventory and the actor-run inventory
// take their bodies from this one walk.
func walkRouteShapeBodies() []routeBodyEntry {
	var entries []routeBodyEntry
	add := func(route apiRoute, status int, part string, body any) {
		if body == nil {
			return
		}
		t := reflect.TypeOf(body)
		entries = append(entries, routeBodyEntry{
			Key: routeBodyKey{
				Method: route.Method,
				Route:  route.Pattern,
				Status: status,
				Part:   part,
				Type:   t.String(),
			},
			BodyType: t,
		})
	}
	for _, route := range (&server{}).routes() {
		shape := route.shape()
		add(route, shape.Status, "Response", shape.Response)
		add(route, shape.Status, "Advice", shape.Advice)
		for _, advice := range shape.OtherAdvice {
			add(route, shape.Status, "OtherAdvice", advice)
		}
		for _, also := range shape.Also {
			add(route, also.Status, "Also.Body", also.Body)
			add(route, also.Status, "Also.Advice", also.Advice)
			for _, advice := range also.OtherAdvice {
				add(route, also.Status, "Also.OtherAdvice", advice)
			}
		}
		for _, refusal := range shape.Refusals {
			add(route, refusal.Status, "Refusals.Body", refusal.Body)
			add(route, refusal.Status, "Refusals.Advice", refusal.Advice)
			for _, advice := range refusal.OtherAdvice {
				add(route, refusal.Status, "Refusals.OtherAdvice", advice)
			}
		}
	}
	slices.SortFunc(entries, func(a, b routeBodyEntry) int {
		return cmp.Or(
			strings.Compare(a.Key.Route, b.Key.Route),
			strings.Compare(a.Key.Method, b.Key.Method),
			cmp.Compare(a.Key.Status, b.Key.Status),
			strings.Compare(a.Key.Part, b.Key.Part),
			strings.Compare(a.Key.Type, b.Key.Type),
		)
	})
	return entries
}

// wireTypeReaches reports whether any JSON-marshalled field reachable from root
// has one of targets as its type (following pointers, slices, arrays, maps and
// structs, including embedded structs).
func wireTypeReaches(root reflect.Type, targets ...reflect.Type) bool {
	seen := map[reflect.Type]bool{}
	var walk func(reflect.Type) bool
	walk = func(t reflect.Type) bool {
		for t != nil && (t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice || t.Kind() == reflect.Array) {
			t = t.Elem()
		}
		if t == nil {
			return false
		}
		for _, target := range targets {
			if t == target {
				return true
			}
		}
		if seen[t] {
			return false
		}
		seen[t] = true
		switch t.Kind() {
		case reflect.Map:
			return walk(t.Elem())
		case reflect.Struct:
			for index := range t.NumField() {
				field := t.Field(index)
				if !field.IsExported() && !field.Anonymous {
					continue
				}
				if tag := field.Tag.Get("json"); tag == "-" {
					continue
				}
				if walk(field.Type) {
					return true
				}
			}
		}
		return false
	}
	return walk(root)
}

// isBodyHolderField reports whether a struct field's Go type can hold a route
// body or a slice of bodies/answers: any, []any or []routeAnswer.
func isBodyHolderField(t reflect.Type) bool {
	anyType := reflect.TypeFor[any]()
	switch t {
	case anyType, reflect.SliceOf(anyType), reflect.TypeFor[[]routeAnswer]():
		return true
	}
	return false
}

// TestTheInventoriesWalkEveryBodyOfARouteShape holds walkRouteShapeBodies to
// every body-holding field of routeShape and routeAnswer, so a new body field
// added to either type fails this test until both inventories walk it.
func TestTheInventoriesWalkEveryBodyOfARouteShape(t *testing.T) {
	t.Parallel()

	shapeType := reflect.TypeFor[routeShape]()
	seenShape := map[string]bool{}
	for index := range shapeType.NumField() {
		field := shapeType.Field(index)
		if !isBodyHolderField(field.Type) {
			continue
		}
		seenShape[field.Name] = true
		if !routeShapeAnswerFields[field.Name] && !routeShapeRequestFields[field.Name] {
			t.Errorf("routeShape.%s (%s) can hold a body, and walkRouteShapeBodies does not visit it or list it as a request part",
				field.Name, field.Type)
		}
	}
	for name := range routeShapeAnswerFields {
		if !seenShape[name] {
			t.Errorf("routeShapeAnswerFields names %q, which is no longer a body-holding field of routeShape", name)
		}
	}
	for name := range routeShapeRequestFields {
		if !seenShape[name] {
			t.Errorf("routeShapeRequestFields names %q, which is no longer a body-holding field of routeShape", name)
		}
	}

	answerType := reflect.TypeFor[routeAnswer]()
	seenAnswer := map[string]bool{}
	for index := range answerType.NumField() {
		field := answerType.Field(index)
		if !isBodyHolderField(field.Type) {
			continue
		}
		seenAnswer[field.Name] = true
		if !routeAnswerBodyFields[field.Name] {
			t.Errorf("routeAnswer.%s (%s) can hold a body, and walkRouteShapeBodies does not visit it",
				field.Name, field.Type)
		}
	}
	for name := range routeAnswerBodyFields {
		if !seenAnswer[name] {
			t.Errorf("routeAnswerBodyFields names %q, which is no longer a body-holding field of routeAnswer", name)
		}
	}

	if bodies := walkRouteShapeBodies(); len(bodies) == 0 {
		t.Fatal("walkRouteShapeBodies returned no route bodies")
	}
}
