package pmdoc

import (
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"html"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// checkWithRun is a check block alone in its document whose run attribute holds run, as a tree a
// write or the browser editor holds it.
func checkWithRun(t *testing.T, run string) *Node {
	t.Helper()
	doc, err := Parse(":::check{#c-x}\nA check.\n:::\n")
	if err != nil {
		t.Fatal(err)
	}
	CheckOf(doc.Children[0]).SetRun(run)
	return doc
}

// checkRun is the run attribute a check block holds, or nil where it holds none.
func checkRun(check *Node) any {
	if run, held := CheckOf(check).Run(); held {
		return run
	}
	return nil
}

// blockAttrs is the type and the attributes of doc's first block, for a failure message.
func blockAttrs(doc *Node) string {
	if doc == nil || len(doc.Children) == 0 {
		return "no block"
	}
	return fmt.Sprintf("%s %#v", doc.Children[0].Type, doc.Children[0].Attrs)
}

// A typed block's attribute is printed by `dispatch doc-read` as it is stored, so it must read as
// the characters stored wherever the attribute syntax allows: an agent quotes what it reads and
// sends it back. A check's `run="cd x && test a < b > c"` was printed `cd x &amp;&amp; test a < b
// &gt; c` (INFRA-4345 R17). `&`, `<` and `>` are written as themselves, an `&` that starts a
// character reference either reader decodes is written `&amp;`, and a quote and a line ending as
// their references. Each row's rendering must hold the attribute as written, read back as the value
// in Go's Parse, in ReadForDisplay and in the browser editor's engine, and render again to the same
// bytes, so a doc-read whose text is sent back as read stores the same run.
func TestATypedBlockAttributeReadsBackAsStored(t *testing.T) {
	t.Parallel()
	rows := []struct{ run, written string }{
		{"&&", "&&"},
		{"<", "<"},
		{">", ">"},
		{"a & b", "a & b"},
		{"R&D", "R&D"},
		{"?a=1&b=2", "?a=1&b=2"},
		{"cd x && test a < b > c", "cd x && test a < b > c"},
		{"&amp;", "&amp;amp;"},
		{"&#32;", "&amp;#32;"},
		{"&#x22;", "&amp;#x22;"},
		{"&lt;", "&amp;lt;"},
		{"&reg=1", "&amp;reg=1"},
		{"&nLt;", "&amp;nLt;"},
		{"&amp", "&amp;amp"},
		// The engine decodes a numeric reference with no `;`, one digit and all, where Go does not.
		{"a&#9b", "a&amp;#9b"},
		{`say "hi"`, "say &#x22;hi&#x22;"},
		{"one\ntwo", "one&#xA;two"},
	}
	docs := make([]*Node, len(rows))
	rendered := make([]string, len(rows))
	for index, row := range rows {
		docs[index] = checkWithRun(t, row.run)
		markdown, err := Render(docs[index])
		if err != nil {
			t.Fatalf("Render of run %q: %v", row.run, err)
		}
		rendered[index] = markdown
	}
	readings := engineReadings(t, rendered)
	for index, row := range rows {
		doc, markdown := docs[index], rendered[index]
		// A check's `when` has a default, which the renderer writes after the run.
		if want := ":::check{#c-x run=\"" + row.written + "\" when=\"before_merge\"}\n"; !strings.HasPrefix(markdown, want) {
			t.Errorf("run %q is written\n%s\nwant its opening line %q", row.run, markdown, want)
		}
		back, err := Parse(markdown)
		if err != nil || !back.Equal(doc) {
			t.Errorf("%q reads back in Go as %s (%v), want %s", markdown, blockAttrs(back), err, blockAttrs(doc))
		} else if again, err := Render(back); err != nil || again != markdown {
			t.Errorf("%q, read and written again, is %q (%v)", markdown, again, err)
		}
		if display := ReadForDisplay(markdown, DisplayVersion); len(display.Children) != 1 || checkRun(display.Children[0]) != row.run {
			t.Errorf("%q reads for display as %s, want run %q", markdown, blockAttrs(display), row.run)
		}
		if readings[index] == nil || !readings[index].Equal(doc) {
			t.Errorf("%q reads in the engine as %s, want %s", markdown, blockAttrs(readings[index]), blockAttrs(doc))
		}
	}
}

// goEntityNames is every name in Go's html entity table: the string keys of the map literals in
// the toolchain's own src/html/entity.go, the source the decoder Parse uses is built from. The
// package exports no list of them, so reading that source enumerates exactly the names Go decodes,
// where a list typed here would go stale unseen. A name with no `;` is one Go decodes without it,
// a legacy name.
func goEntityNames(t *testing.T) []string {
	t.Helper()
	pkg, err := build.Import("html", "", build.FindOnly)
	if err != nil {
		t.Fatalf("find the html package's source: %v", err)
	}
	path := filepath.Join(pkg.Dir, "entity.go")
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	var names []string
	ast.Inspect(file, func(node ast.Node) bool {
		literal, ok := node.(*ast.CompositeLit)
		if !ok {
			return true
		}
		if _, isMap := literal.Type.(*ast.MapType); !isMap {
			return true
		}
		for _, element := range literal.Elts {
			pair, ok := element.(*ast.KeyValueExpr)
			if !ok {
				continue
			}
			if key, ok := pair.Key.(*ast.BasicLit); ok && key.Kind == token.STRING {
				name, err := strconv.Unquote(key.Value)
				if err != nil {
					t.Fatalf("%s: key %s: %v", path, key.Value, err)
				}
				names = append(names, name)
			}
		}
		return false
	})
	if len(names) <= 2000 {
		t.Fatalf("%s holds %d names, want the more than 2,000 of HTML's table", path, len(names))
	}
	// A key the decoder does not decode would mean the walk read something other than its table.
	for _, name := range names {
		if reference := "&" + name; html.UnescapeString(reference) == reference {
			t.Fatalf("%s holds %q, which html.UnescapeString does not decode", path, name)
		}
	}
	return names
}

// The rows above are the references someone thought of; Go's decoder and the engine's each know
// more than 2,000 names, numeric references and legacy names with no `;`, and an `&` written as
// itself before any one of them would read back as its character. Every name of Go's table
// (goEntityNames, read from Go's own source), every name the engine loads (gen/engine.ts
// `entityNames`, the `character-entities` keys its parser decodes with), numeric references in decimal and hex -
// 0, 0x80 to 0x9F, surrogates, noncharacters, past U+10FFFF, with leading zeros, with no `;` - and
// each legacy name followed by `=`, by a letter and at the value's end is held as the text of a
// check's run, and Go and the engine must read every rendering back as that text.
func TestEveryCharacterReferenceInAnAttributeReadsBackAsStored(t *testing.T) {
	t.Parallel()
	seen := map[string]bool{}
	var values []string
	add := func(value string) {
		if !seen[value] {
			seen[value] = true
			values = append(values, value)
		}
	}
	goNames := goEntityNames(t)
	for _, name := range goNames {
		add("&" + name)
		if !strings.HasSuffix(name, ";") {
			add("&" + name + "=1")
			add("&" + name + "x")
		}
	}
	engineNames := engineEntityNames(t)
	if len(engineNames) <= 2000 {
		t.Fatalf("the engine's answer holds %d entity names, want the more than 2,000 of character-entities", len(engineNames))
	}
	for _, name := range engineNames {
		add("&" + name + ";")
	}
	codes := []int{0, 9, 10, 13, 32, 34, 38, 60, 62, 65, 0x7F}
	for code := 0x80; code <= 0x9F; code++ {
		codes = append(codes, code)
	}
	codes = append(codes, 0xA0, 0xD800, 0xDBFF, 0xDC00, 0xDFFF, 0xFDD0, 0xFFFD, 0xFFFE, 0xFFFF,
		0x1F600, 0x10FFFF, 0x110000, 0x7FFFFFFF, 4294967361)
	for _, code := range codes {
		for _, form := range []string{"&#%d;", "&#x%X;", "&#X%x;", "&#%08d;", "&#x%07X;", "&#%d", "&#x%X", "&#%d z", "&#x%Xz"} {
			add(fmt.Sprintf(form, code))
		}
	}
	for _, value := range []string{"&", "&#", "&#x", "&#;", "&#x;", "&#a;", "&;", "&#9", "a&#9b"} {
		add(value)
	}
	rendered := make([]string, len(values))
	for index, value := range values {
		markdown, err := Render(checkWithRun(t, value))
		if err != nil {
			t.Fatalf("Render of run %q: %v", value, err)
		}
		rendered[index] = markdown
	}
	readings := engineReadings(t, rendered)
	for index, value := range values {
		markdown := rendered[index]
		if back, err := Parse(markdown); err != nil || len(back.Children) != 1 || checkRun(back.Children[0]) != value {
			t.Errorf("%q reads back in Go as %s (%v), want run %q", markdown, blockAttrs(back), err, value)
		}
		if engine := readings[index]; engine == nil || len(engine.Children) != 1 || checkRun(engine.Children[0]) != value {
			t.Errorf("%q reads in the engine as %s, want run %q", markdown, blockAttrs(engine), value)
		}
	}
	t.Logf("%d values: %d names of Go's table, %d of the engine's", len(values), len(goNames), len(engineNames))
}
