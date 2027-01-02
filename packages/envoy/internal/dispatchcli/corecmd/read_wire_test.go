package corecmd

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/dispatchwire/posts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
)

type routeSchema struct {
	Ref        string                 `json:"$ref"`
	Type       json.RawMessage        `json:"type"`
	AnyOf      []routeSchema          `json:"anyOf"`
	Items      *routeSchema           `json:"items"`
	Properties map[string]routeSchema `json:"properties"`
}

type routeAnswers struct {
	Paths map[string]map[string]struct {
		Responses map[string]struct {
			Content map[string]struct {
				Schema routeSchema `json:"schema"`
			} `json:"content"`
		} `json:"responses"`
	} `json:"paths"`
	Components struct {
		Schemas map[string]routeSchema `json:"schemas"`
	} `json:"components"`
}

func (d routeAnswers) resolve(schema routeSchema) routeSchema {
	for seen := 0; schema.Ref != "" && seen < 32; seen++ {
		schema = d.Components.Schemas[strings.TrimPrefix(schema.Ref, "#/components/schemas/")]
	}
	return schema
}

func (d routeAnswers) element(schema routeSchema) routeSchema {
	schema = d.resolve(schema)
	for _, branch := range schema.AnyOf {
		if branch := d.resolve(branch); !slices.Equal(d.kinds(branch), []string{"null"}) {
			schema = branch
			break
		}
	}
	if schema.Items != nil {
		return d.resolve(*schema.Items)
	}
	return schema
}

func (d routeAnswers) kinds(schema routeSchema) []string {
	schema = d.resolve(schema)
	var kinds []string
	for _, branch := range schema.AnyOf {
		kinds = append(kinds, d.kinds(branch)...)
	}
	var one string
	if json.Unmarshal(schema.Type, &one) == nil {
		kinds = append(kinds, one)
	} else {
		var many []string
		_ = json.Unmarshal(schema.Type, &many)
		kinds = append(kinds, many...)
	}
	if len(kinds) == 0 && schema.Properties != nil {
		kinds = append(kinds, "object")
	}
	return kinds
}

func wireMembers(typ reflect.Type) map[string]reflect.StructField {
	members := map[string]reflect.StructField{}
	depths := map[string]int{}
	var walk func(reflect.Type, int)
	walk = func(typ reflect.Type, depth int) {
		for i := range typ.NumField() {
			field := typ.Field(i)
			name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
			if name == "-" {
				continue
			}
			if field.Anonymous && name == "" && field.Type.Kind() == reflect.Struct {
				walk(field.Type, depth+1)
				continue
			}
			if !field.IsExported() {
				continue
			}
			if name == "" {
				name = field.Name
			}
			if known, ok := depths[name]; ok && known <= depth {
				continue
			}
			members[name], depths[name] = field, depth
		}
	}
	walk(typ, 0)
	return members
}

func jsonKind(typ reflect.Type) string {
	for typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	switch typ {
	case reflect.TypeFor[json.RawMessage]():
		return ""
	case reflect.TypeFor[time.Time]():
		return "string"
	}
	switch typ.Kind() {
	case reflect.String:
		return "string"
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64, reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return "integer"
	case reflect.Float32, reflect.Float64:
		return "number"
	case reflect.Bool:
		return "boolean"
	case reflect.Slice, reflect.Array:
		return "array"
	default:
		return "object"
	}
}

func elementType(typ reflect.Type) reflect.Type {
	for typ.Kind() == reflect.Pointer || typ.Kind() == reflect.Slice {
		typ = typ.Elem()
	}
	return typ
}

var ownWireTypes = map[reflect.Type]bool{
	reflect.TypeFor[posts.Anchor]():           true,
	reflect.TypeFor[posts.AskAnswer]():        true,
	reflect.TypeFor[posts.Ask]():              true,
	reflect.TypeFor[posts.AskV2]():            true,
	reflect.TypeFor[posts.AskThread]():        true,
	reflect.TypeFor[posts.Comment]():          true,
	reflect.TypeFor[posts.Message]():          true,
	reflect.TypeFor[posts.Correction]():       true,
	reflect.TypeFor[issues.IssueTreeNode]():   true,
	reflect.TypeFor[issues.IssueTreeParent](): true,
}

func holdsRouteMembers(t *testing.T, doc routeAnswers, where string, schema routeSchema, typ reflect.Type, subset bool) {
	t.Helper()
	schema = doc.resolve(schema)
	if len(schema.Properties) == 0 {
		t.Errorf("%s: the route's schema names no member for %s: UNKNOWN", where, typ)
		return
	}
	members := wireMembers(typ)
	for name := range schema.Properties {
		if _, ok := members[name]; !ok && !subset && name != "write_recipients" {
			t.Errorf("%s: %s lacks the member %s that the route answers", where, typ, name)
		}
	}
	for name, field := range members {
		member, ok := schema.Properties[name]
		if !ok {
			t.Errorf("%s: %s has the member %s, which the route does not answer", where, typ, name)
			continue
		}
		if got, want := jsonKind(field.Type), doc.kinds(member); got != "" && !slices.Contains(want, got) {
			t.Errorf("%s.%s: %s is JSON %s, and the route answers %v", where, name, field.Type, got, want)
		}
		if inner := elementType(field.Type); ownWireTypes[inner] {
			holdsRouteMembers(t, doc, where+"."+name, doc.element(member), inner, false)
		}
	}
}

// TestReadWireTypesHoldTheRouteMembers holds each dispatchwire answer type that dispatch read
// decodes to the OpenAPI document that the server renders for its route: the type has each member
// that the route's answer has and no other, each of the same JSON kind, and so has each member type
// of its own down to the members it leaves as raw JSON. write_recipients, which the documents give
// each post shape that a write answers, is no member of a read. IssueFieldPresence, which holds only
// the members an older server leaves out, need only be members of the issue's read.
func TestReadWireTypesHoldTheRouteMembers(t *testing.T) {
	files, err := api.RenderOpenAPI()
	if err != nil {
		t.Fatal(err)
	}
	docs := map[int]routeAnswers{}
	for _, file := range files {
		if file.Version != 1 && file.Version != 2 {
			continue
		}
		var doc routeAnswers
		if err := json.Unmarshal(file.Bytes, &doc); err != nil {
			t.Fatal(err)
		}
		docs[file.Version] = doc
	}
	for _, c := range []struct {
		version int
		path    string
		typ     reflect.Type
		subset  bool
	}{
		{2, "/api/v2/asks/{id}", reflect.TypeFor[posts.AskV2](), false},
		{1, "/api/v1/asks/{id}", reflect.TypeFor[posts.AskRead](), false},
		{2, "/api/v2/issues/{key}/asks", reflect.TypeFor[dispatchwire.Page[posts.AskV2]](), false},
		{2, "/api/v2/artifacts/{id}/asks", reflect.TypeFor[dispatchwire.Page[posts.AskV2]](), false},
		{2, "/api/v2/comments/{id}", reflect.TypeFor[posts.CommentReadV2](), false},
		{1, "/api/v1/comments/{id}", reflect.TypeFor[posts.CommentRead](), false},
		{2, "/api/v2/issues/{key}/comments", reflect.TypeFor[dispatchwire.Page[posts.Comment]](), false},
		{2, "/api/v2/artifacts/{id}/comments", reflect.TypeFor[dispatchwire.Page[posts.Comment]](), false},
		{2, "/api/v2/messages/{id}", reflect.TypeFor[posts.MessageReadV2](), false},
		{1, "/api/v1/messages/{id}", reflect.TypeFor[posts.MessageRead](), false},
		{2, "/api/v2/comments/{id}/corrections", reflect.TypeFor[posts.Corrections](), false},
		{2, "/api/v2/messages/{id}/corrections", reflect.TypeFor[posts.Corrections](), false},
		{2, "/api/v2/issues/{key}/tree", reflect.TypeFor[issues.IssueTreeRead](), false},
		{2, "/api/v2/issues/{key}", reflect.TypeFor[issues.IssueFieldPresence](), true},
	} {
		t.Run(strings.TrimPrefix(c.path, "/api/"), func(t *testing.T) {
			content := docs[c.version].Paths[c.path]["get"].Responses["200"].Content["application/json"]
			holdsRouteMembers(t, docs[c.version], c.path, content.Schema, c.typ, c.subset)
		})
	}
}
