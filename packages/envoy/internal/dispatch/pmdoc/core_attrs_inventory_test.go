package pmdoc

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"
)

func TestEveryCoreNodeAndMarkAttributeTheEditorDeclaresIsTyped(t *testing.T) {
	t.Parallel()
	type editorField struct {
		HasDefault bool `json:"hasDefault"`
		Default    any  `json:"default"`
	}
	var editor struct {
		Nodes map[string]map[string]editorField `json:"nodes"`
		Marks map[string]map[string]editorField `json:"marks"`
	}
	raw, err := os.ReadFile("testdata/editor-attributes.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &editor); err != nil {
		t.Fatal(err)
	}
	// These are all the entries the base omitted, including the types that share a struct.
	omittedNodes := map[string]map[string]any{
		"heading":             {"id": "", "level": 1.0},
		"code_block":          {"language": ""},
		"image":               {"src": "", "alt": "", "title": ""},
		"hardbreak":           {"isInline": false},
		"html":                {"value": ""},
		"bullet_list":         {"spread": false},
		"ordered_list":        {"order": 1.0, "spread": false},
		"footnote_definition": {"label": ""},
		"footnote_reference":  {"label": ""},
		"list_item":           {"label": "•", "listType": "bullet", "checked": nil},
		"table_cell":          {"colspan": 1.0, "rowspan": 1.0, "colwidth": nil},
		"table_header":        {"colspan": 1.0, "rowspan": 1.0, "colwidth": nil},
	}
	omittedMarks := map[string]map[string]any{"link": {"title": nil}}
	check := func(t *testing.T, core any, declarations []attrDecl, want map[string]editorField, omitted map[string]any) {
		t.Helper()
		fields := make(map[string]reflect.StructField)
		if core != nil {
			typ := reflect.TypeOf(core)
			if typ.Kind() != reflect.Struct {
				t.Fatalf("Core holds %s, want a struct value", typ)
			}
			for field := range typ.Fields() {
				name := field.Tag.Get("attr")
				if name == "" || fields[name].Name != "" {
					t.Errorf("field %s has a missing or duplicate attr tag %q", field.Name, name)
				}
				fields[name] = field
			}
		}
		seen := make(map[string]bool)
		for _, declaration := range declarations {
			name := declaration.name
			if seen[name] {
				t.Errorf("two declarations of %q", name)
			}
			seen[name] = true
			field, typed := fields[name]
			if !typed {
				t.Errorf("no typed field with attr tag %q", name)
			} else if _, ok := field.Type.MethodByName("Get"); !ok {
				t.Errorf("field %q has type %s, want an Attr", name, field.Type)
			}
			def, declared := want[name]
			if !declared {
				t.Errorf("field %q is not declared by the editor", name)
			} else if def.HasDefault != declaration.hasDefault || !reflect.DeepEqual(def.Default, declaration.editorDefault) {
				t.Errorf("field %q declares default %v (present %t), editor declares %v (present %t)", name, declaration.editorDefault, declaration.hasDefault, def.Default, def.HasDefault)
			}
			wire, leftOut := omitted[name]
			if leftOut != declaration.omit || leftOut && !reflect.DeepEqual(wire, declaration.editorDefault) {
				t.Errorf("field %q omit at %v = %t, base omit at %v = %t", name, declaration.editorDefault, declaration.omit, wire, leftOut)
			}
		}
		for name := range want {
			if name != BlockIDAttr && !seen[name] {
				t.Errorf("editor attribute %q has no declaration", name)
			}
		}
		for name := range fields {
			if !seen[name] {
				t.Errorf("typed field %q has no declaration", name)
			}
		}
		for name := range omitted {
			if !seen[name] {
				t.Errorf("base omitted %q but it has no declaration", name)
			}
		}
	}
	for name := range embedded.nodes {
		t.Run("node/"+name, func(t *testing.T) {
			want, ok := editor.Nodes[name]
			if !ok {
				t.Fatal("node missing from editor capture")
			}
			check(t, decodeNodeAttrs(name, nil, false, false).Core, nodeAttrCodecs[name].decls, want, omittedNodes[name])
		})
	}
	for name := range embedded.marks {
		t.Run("mark/"+name, func(t *testing.T) {
			want, ok := editor.Marks[name]
			if !ok {
				t.Fatal("mark missing from editor capture")
			}
			check(t, decodeMarkAttrs(name, nil, false).Core, markAttrCodecs[name].decls, want, omittedMarks[name])
		})
	}
}
