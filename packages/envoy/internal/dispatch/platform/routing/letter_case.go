package routing

import (
	"bytes"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/danielgtaylor/huma/v2"
)

// CheckLetterCase refuses a member of data whose name differs in letter case alone from one that typ
// declares in its place. ReadJSON matches a name in its own letter case and passes over any other that
// typ does not declare, so the value that such a member gives would be lost in silence. RefuseBody reads
// the error. Data that is no JSON is left to its read.
func CheckLetterCase(typ reflect.Type, data []byte) error {
	for typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	if typ.Kind() == reflect.Interface {
		return nil
	}
	var refusal error
	declared := declaredBody(typ)
	walk := memberWalk{schemas: declared.schemas, sent: jsontext.NewDecoder(bytes.NewReader(data), jsontext.AllowInvalidUTF8(true))}
	walk.undeclared = func(near string) error {
		if near == "off" {
			refusal = otherLetterCase(walk.sent.StackPointer(), near)
		}
		return refusal
	}
	_ = walk.value([]*huma.Schema{declared.body})
	return refusal
}

func otherLetterCase(at jsontext.Pointer, declared string) error {
	return &jsonv2.SemanticError{JSONPointer: at, Err: fmt.Errorf("the member is named %s, and letter case counts", declared)}
}

type declaredSchema struct {
	schemas huma.Registry
	body    *huma.Schema
}

var declaredBodies sync.Map

func declaredBody(typ reflect.Type) declaredSchema {
	if held, ok := declaredBodies.Load(typ); ok {
		return held.(declaredSchema)
	}
	// FinishSchemas changes the schemas of the document's registry, and a reader knows its type and no API.
	// Two local types can have one name, at which Huma panics, so the types are numbered.
	numbers := map[reflect.Type]string{}
	schemas := huma.NewMapRegistry(SchemaPrefix, func(t reflect.Type, _ string) string {
		for t.Kind() == reflect.Pointer {
			t = t.Elem()
		}
		if _, numbered := numbers[t]; !numbered {
			numbers[t] = strconv.Itoa(len(numbers))
		}
		return numbers[t]
	})
	held, _ := declaredBodies.LoadOrStore(typ, declaredSchema{schemas: schemas, body: schemas.Schema(typ, true, "")})
	return held.(declaredSchema)
}

type memberWalk struct {
	schemas    huma.Registry
	sent       *jsontext.Decoder
	undeclared func(near string) error
}

func (walk memberWalk) value(schemas []*huma.Schema) error {
	switch walk.sent.PeekKind() {
	case '{':
		if stated := walk.stated(nil, schemas); slices.ContainsFunc(stated, statesMembers) {
			return walk.object(stated)
		}
	case '[':
		var items []*huma.Schema
		for _, schema := range walk.stated(nil, schemas) {
			if schema.Items != nil {
				items = append(items, schema.Items)
			}
		}
		if len(items) > 0 {
			return walk.array(items)
		}
	}
	return walk.sent.SkipValue()
}

func (walk memberWalk) array(items []*huma.Schema) error {
	if _, err := walk.sent.ReadToken(); err != nil {
		return err
	}
	for walk.sent.PeekKind() != ']' {
		if err := walk.value(items); err != nil {
			return err
		}
	}
	_, err := walk.sent.ReadToken()
	return err
}

func (walk memberWalk) object(stated []*huma.Schema) error {
	if _, err := walk.sent.ReadToken(); err != nil {
		return err
	}
	for walk.sent.PeekKind() != '}' {
		token, err := walk.sent.ReadToken()
		if err != nil {
			return err
		}
		name := token.String()
		var member []*huma.Schema
		for _, schema := range stated {
			if declared := schema.Properties[name]; declared != nil {
				member = append(member, declared)
			} else if values, maps := schema.AdditionalProperties.(*huma.Schema); maps {
				member = append(member, values)
			}
		}
		if len(member) == 0 {
			if err := walk.undeclared(nearName(stated, name)); err != nil {
				return err
			}
		}
		if err := walk.value(member); err != nil {
			return err
		}
	}
	_, err := walk.sent.ReadToken()
	return err
}

func (walk memberWalk) stated(held, schemas []*huma.Schema) []*huma.Schema {
	for _, schema := range schemas {
		if schema.Ref != "" {
			schema = walk.schemas.SchemaFromRef(schema.Ref)
		}
		// A type that holds itself in two arms of a choice would double at each depth.
		if slices.Contains(held, schema) {
			continue
		}
		held = append(held, schema)
		// Which arm fits is Huma's to decide, so a member that any arm declares is declared.
		for _, arms := range [][]*huma.Schema{schema.OneOf, schema.AnyOf, schema.AllOf} {
			held = walk.stated(held, arms)
		}
	}
	return held
}

func statesMembers(schema *huma.Schema) bool {
	_, maps := schema.AdditionalProperties.(*huma.Schema)
	return maps || schema.Properties != nil
}

func nearName(stated []*huma.Schema, name string) string {
	near := ""
	for _, schema := range stated {
		for declared := range schema.Properties {
			// encoding/json folds names so, and the server's decoder takes a body with it.
			if strings.EqualFold(declared, name) && (near == "" || declared < near) {
				near = declared
			}
		}
	}
	return near
}
