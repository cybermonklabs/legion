package main

import (
	"go/types"
	"reflect"
	"testing"
)

func TestMovePreservesPrivateWireFields(t *testing.T) {
	const source = "package api\n" +
		"type display struct { Title string `json:\"title\"` }\n" +
		"type bit int\n" +
		"type Payload struct {\n" +
		"    Name string `json:\"name\"`\n" +
		"    secret string `json:\"old-secret\" enum:\"x,y\" form:\"secret\"`\n" +
		"    waits int\n" +
		"    display\n" +
		"    bit\n" +
		"}\n" +
		"func describe(p Payload) (string, int) { return p.secret + p.display.Title, p.waits + int(p.bit) }\n"
	p, fset := loadMoveFixture(t, moveFixturePath, source)
	dest := make(map[*decl]string, len(p.decls))
	for _, d := range p.decls {
		dest[d] = "core"
		if d.name() == "describe" {
			dest[d] = "api"
		}
	}
	rw, err := newRewrite(p, fset, dest)
	if err != nil {
		t.Fatal(err)
	}
	var parts []renderedDecl
	for _, d := range p.decls {
		if dest[d] != "core" {
			continue
		}
		part, err := rw.fragment(d, dest[d])
		if err != nil {
			t.Fatal(err)
		}
		parts = append(parts, part)
	}
	out, err := renderFile(fset, p.files[0], "core", parts)
	if err != nil {
		t.Fatal(err)
	}
	moved, _ := loadMoveFixture(t, moveFixturePath+"/core", string(out))
	payload := moved.types.Scope().Lookup("Payload").Type().Underlying().(*types.Struct)
	want := map[string]string{"Name": "name", "Secret": "-", "Waits": "-", "Display": "", "Bit": "-"}
	if payload.NumFields() != len(want) {
		t.Fatalf("generated %d payload fields, want %d", payload.NumFields(), len(want))
	}
	for index := range payload.NumFields() {
		field := payload.Field(index)
		tag := reflect.StructTag(payload.Tag(index))
		name, ok := want[field.Name()]
		if !ok || tag.Get("json") != name || !field.Exported() {
			t.Errorf("generated %s %q, want exported with json name %q", field.Name(), tag, name)
		}
		if field.Name() == "Secret" && (tag.Get("enum") != "x,y" || tag.Get("form") != "-") {
			t.Errorf("generated Secret tag %q, want enum preserved and form hidden", tag)
		}
	}
}
