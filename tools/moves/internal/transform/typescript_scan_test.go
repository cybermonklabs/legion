package transform_test

import (
	"testing"

	"github.com/sjawhar/legion/tools/moves/internal/transform"
)

// TestScanSpecifiersDecodesEscapes reads each specifier's value with its escapes and line
// continuations decoded. The scanner's refusals are tsUnscanned's rows in typescript_test.go.
func TestScanSpecifiersDecodesEscapes(t *testing.T) {
	src := "import \"../shell/rov\\x69ng\";\n" +
		"import \"../shell/rov\\u0069ng\";\n" +
		"import \"../shell/rov\\u{69}ng\";\n" +
		"import \".\\\n/line-cont\";\n" +
		"const r = require(`../shell/roving`);\n"
	specs, err := transform.ScanSpecifiers("src/a.ts", []byte(src))
	if err != nil {
		t.Fatalf("ScanSpecifiers error: %v", err)
	}
	wantVals := []string{
		"../shell/roving",
		"../shell/roving",
		"../shell/roving",
		"./line-cont",
		"../shell/roving",
	}
	if len(specs) != len(wantVals) {
		t.Fatalf("got %d specs, want %d: %+v", len(specs), len(wantVals), specs)
	}
	for i, want := range wantVals {
		if specs[i].Value != want {
			t.Errorf("specs[%d].Value = %q, want %q", i, specs[i].Value, want)
		}
	}
	if specs[4].Quote != '`' || specs[4].Form != transform.FormRequire {
		t.Errorf("specs[4] = %+v, want backtick require", specs[4])
	}
}

// TestScanSpecifiersImportTypeInGenericAndAssertion pins the specifier form ("import-type") that
// TypeScript 5.9.3's parser reports for import(...) inside a generic arrow's type parameters and
// inside an angle-bracket type assertion, so specifier-corpus agrees with TypeScript.
func TestScanSpecifiersImportTypeInGenericAndAssertion(t *testing.T) {
	rows := []struct {
		name string
		path string
		src  string
	}{
		{
			name: "generic_arrow_extends_ts",
			path: "src/a.ts",
			src:  `const f = <T extends import("./real").T>(x: T) => x;` + "\n",
		},
		{
			name: "generic_arrow_extends_tsx",
			path: "src/a.tsx",
			src:  `const f = <T extends import("./real").T,>(x: T) => x;` + "\n",
		},
		{
			name: "generic_arrow_default_tsx",
			path: "src/a.tsx",
			src:  `const f = <T = import("./real").T,>(x: T) => x;` + "\n",
		},
		{
			name: "angle_bracket_assertion_ts",
			path: "src/a.ts",
			src:  "declare const y: unknown;\nconst x = <import(\"./real\").T>y;\n",
		},
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			specs, err := transform.ScanSpecifiers(tc.path, []byte(tc.src))
			if err != nil {
				t.Fatalf("ScanSpecifiers(%s) error: %v", tc.path, err)
			}
			if len(specs) != 1 {
				t.Fatalf("got %d specs, want 1: %+v", len(specs), specs)
			}
			if specs[0].Value != "./real" || specs[0].Form != "import-type" {
				t.Errorf("specs[0] = {Value:%q Form:%q}, want {Value:\"./real\" Form:\"import-type\"}",
					specs[0].Value, specs[0].Form)
			}
		})
	}
}

// TestScanSpecifiersImportTypeInTypeLists holds the form ("import-type") TypeScript 5.9.3's parser
// reports for import(...) in a type the scanner reads inside a type list, a template literal type
// or a return type: under a bracket a type parameter or argument list opens, after "<<" that
// starts a function type's type parameters, in a template literal type's substitution, after an
// object literal method's parameters, and in a JavaScript file's type parameters, which
// TypeScript reads in every dialect.
func TestScanSpecifiersImportTypeInTypeLists(t *testing.T) {
	rows := []struct {
		name string
		path string
		src  string
	}{
		{"function_object_constraint", "src/a.ts", `function f<T extends { a: import("./real").T }>(x: T) {}` + "\n"},
		{"function_expression_object_constraint", "src/a.ts", `const g = function <T extends { a: import("./real").T }>(x: T) { return x };` + "\n"},
		{"generic_arrow_object_constraint", "src/a.ts", `const f = <T extends { a: import("./real").T }>(x: T) => x;` + "\n"},
		{"call_object_type_argument", "src/a.ts", `f<{ a: import("./real").T }>();` + "\n"},
		{"shift_function_type_argument", "src/a.ts", `type X = A<<U>() => import("./real").T>;` + "\n"},
		{"template_literal_type", "src/a.ts", "type X = `a${import(\"./real\").T}`;\n"},
		{"object_method_return_type", "src/a.ts", `const o = { m(): import("./real").T { return y } };` + "\n"},
		{"object_arrow_return_type", "src/a.ts", `const o = { a: (x): import("./real").T => x };` + "\n"},
		{"js_function_type_parameters", "src/a.js", `function f<T extends import("./real").T>(x) {}` + "\n"},
		{"js_generator_method_type_parameters", "src/a.js", `class C { *m<T extends import("./real").T>() {} }` + "\n"},
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) { requireOneSpecifier(t, tc.path, tc.src, transform.FormImportType) })
	}
}

// TestScanSpecifiersSourceOrder holds calls whose matcher records the call's argument before the
// scan reaches the import type in the call's type arguments: ScanSpecifiers returns both in
// source order.
func TestScanSpecifiersSourceOrder(t *testing.T) {
	src := `const r = require<typeof import("./a")>("./b");` + "\n" +
		`mock.module<typeof import("./c")>("./d", () => ({}));` + "\n" +
		`const u = new URL<typeof import("./e")>("./f", import.meta.url);` + "\n"
	specs, err := transform.ScanSpecifiers("src/a.ts", []byte(src))
	if err != nil {
		t.Fatalf("ScanSpecifiers error: %v", err)
	}
	want := []struct {
		value string
		form  transform.SpecifierForm
	}{
		{"./a", transform.FormImportType}, {"./b", transform.FormRequire},
		{"./c", transform.FormImportType}, {"./d", transform.FormMockModule},
		{"./e", transform.FormImportType}, {"./f", transform.FormNewURL},
	}
	if len(specs) != len(want) {
		t.Fatalf("got %d specs, want %d: %+v", len(specs), len(want), specs)
	}
	for i, w := range want {
		if specs[i].Value != w.value || specs[i].Form != w.form {
			t.Errorf("specs[%d] = {Value:%q Form:%q}, want {Value:%q Form:%q}", i, specs[i].Value, specs[i].Form, w.value, w.form)
		}
		if i > 0 && specs[i].Start < specs[i-1].End {
			t.Errorf("specs[%d] starts at %d, before specs[%d] ends at %d", i, specs[i].Start, i-1, specs[i-1].End)
		}
	}
}

// TestScanSpecifiersKeywordNames reads keywords that name a member, in a TypeScript file and a
// JavaScript file: class, yield and function as an object literal's keys; class and function as
// a class field's name and as an object literal's method; and function as an async method of an
// object literal and of a class, and as a class method on the line after a field with no
// initializer. No head starts at the name, so the "<" of a < b after it compares, and the import
// after the member is a call.
func TestScanSpecifiersKeywordNames(t *testing.T) {
	rows := []struct {
		name string
		src  string
	}{
		{"object_keys", `const o = { class: "x", yield: a < b, b: () => import("./real") };` + "\n"},
		{"object_method", `const o = { class() { return a < b }, b: import("./real") };` + "\n"},
		{"class_field", `class C { class = a < b; m() { return import("./real") } }` + "\n"},
		{"function_object_key", `const o = { function: a < b, b: () => import("./real") };` + "\n"},
		{"function_object_method", `const o = { function() { return a < b }, b: import("./real") };` + "\n"},
		{"function_class_field", `class C { function = a < b; m() { return import("./real") } }` + "\n"},
		{"async_function_object_method", `const o = { async function() { return a < b }, b: import("./real") };` + "\n"},
		{"async_function_class_method", `class C { async function() { return a < b } m() { return import("./real") } }` + "\n"},
		{"function_method_after_field", "class C { x\n  function() { return a < b } m() { return import(\"./real\") } }\n"},
	}
	for _, tc := range rows {
		for _, path := range []string{"src/a.ts", "src/a.js"} {
			t.Run(tc.name+"/"+path, func(t *testing.T) { requireOneSpecifier(t, path, tc.src, transform.FormImportCall) })
		}
	}
}

// TestScanSpecifiersFunctionValues reads a function, an async function and a class where an
// operand goes in an object literal and a class body, in a JavaScript and a TSX file: after a
// key's ":", after a field's "=", on the line after a field's "=", and on the line after a
// ternary's "?" or ":" in a field. Each is an expression, whose "}" ends it, so the "/" after it
// divides and the import between the two divisions is a call.
func TestScanSpecifiersFunctionValues(t *testing.T) {
	const tail = ` / 2 + import("./real") / 3 // "` + "\n"
	rows := []struct {
		name string
		src  string
	}{
		{"async_function_after_key", `const o = { run: async function () { return 1 }` + tail + "};\n"},
		{"async_function_after_field", `class C { f = async function () { return 1 }` + tail + "}\n"},
		{"function_after_field_line_break", "class C { static f =\n  function () { return 1 }" + tail + "}\n"},
		{"class_after_field_line_break", "class C { static f =\n  class K { }" + tail + "}\n"},
		{"function_after_ternary_question", "class C { f = c ?\n  function () { return 1 }" + tail + "  : 0\n}\n"},
		{"class_after_ternary_colon", "class C { f = c ? 0 :\n  class K { }" + tail + "}\n"},
	}
	for _, tc := range rows {
		for _, path := range []string{"src/a.js", "src/a.tsx"} {
			t.Run(tc.name+"/"+path, func(t *testing.T) { requireOneSpecifier(t, path, tc.src, transform.FormImportCall) })
		}
	}
}

// TestScanSpecifiersTypeAcrossFieldLineBreak reads a class field whose type of an as or satisfies
// expression is still open at the end of its line, after as, satisfies or keyof: the type goes on
// with the name on the next line, which starts no member, so the "?" after that name is a
// ternary's and the import after it is a call.
func TestScanSpecifiersTypeAcrossFieldLineBreak(t *testing.T) {
	rows := []struct {
		name string
		src  string
	}{
		{"as", "class C { x = y as\n  T ? import(\"./real\") : 0 }\n"},
		{"satisfies", "class C { x = y satisfies\n  T ? import(\"./real\") : 0 }\n"},
		{"keyof", "class C { x = y as keyof\n  T ? import(\"./real\") : 0 }\n"},
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) { requireOneSpecifier(t, "src/a.ts", tc.src, transform.FormImportCall) })
	}
}

// TestScanSpecifiersAsInBraces reads an as in an object literal and in a JSX expression outside
// every other bracket: it starts a type there, as everywhere (in an import's or an export's braces
// the "}" ends that type), so the import on the line after it is an import type.
func TestScanSpecifiersAsInBraces(t *testing.T) {
	rows := []struct {
		name string
		path string
		src  string
	}{
		{"object_literal", "src/a.ts", "const o = { k: y as\n  import(\"./real\") };\n"},
		{"export_default_object_literal", "src/a.ts", "export default { k: y satisfies\n  import(\"./real\") };\n"},
		{"jsx_expression", "src/a.tsx", "const e = <div>{y as\n  import(\"./real\")}</div>;\n"},
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) { requireOneSpecifier(t, tc.path, tc.src, transform.FormImportType) })
	}
}

// TestScanSpecifiersDeclaredName reads the token after a declaration's first name as TypeScript
// 5.9.3 does. A "!" on the line after the name is a prefix one, whose "{" opens an object literal,
// and in or instanceof after as const, or after a let that is a variable's name, is an operator:
// the "/" after the "}" divides, so the import after it is a string's text, or a call where a
// second "/" divides. A declared name whose text is a keyword's ends the declaration at the line
// break, so a regular expression can start the next line.
func TestScanSpecifiersDeclaredName(t *testing.T) {
	rows := []struct {
		name string
		path string
		src  string
		form transform.SpecifierForm // the form of the one specifier ./real, or "" for none
	}{
		{"prefix_bang_string", "src/a.ts", "let v\n!{} /'/ + import(\"./real\") // '\n", ""},
		{"as_const_in_string", "src/a.ts", `const k = "a" as const in {} /'/ + import("./real") // '` + "\n", ""},
		{"as_const_instanceof_string", "src/a.ts", `const k = "a" as const instanceof {} /'/ + import("./real") // '` + "\n", ""},
		{"let_in_string", "src/a.js", "let in {} /'/ + import(\"./real\") // '\n", ""},
		{"prefix_bang_division", "src/a.ts", "let v\n!{} / 2 + import(\"./real\") / '/'\n", transform.FormImportCall},
		{"let_of_regex", "src/a.ts", "let of\n/'/.test(s); import(\"./real\"); //'\n", transform.FormImportCall},
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			if tc.form == "" {
				requireNoSpecifier(t, tc.path, tc.src)
				return
			}
			requireOneSpecifier(t, tc.path, tc.src, tc.form)
		})
	}
}

// TestScanSpecifiersLineStart reads the token that starts a line as TypeScript 5.9.3 does. A "!"
// there is a prefix one: the type of an as expression before it ends, and in a type the "{" after
// it opens an object type. as and satisfies there are names, not operators, at which a type can
// end; a "<" there ends the type of an as expression, and compares where no type argument list
// closes after it (y as const, then < b and a line whose "||" no type holds); and in or
// instanceof after a name is an operator, whose "{" opens an object literal. Each import after it
// is a call.
func TestScanSpecifiersLineStart(t *testing.T) {
	const probe = `a < b || c > /'/.test(s) ? import("./real") : 0 // '` + "\n"
	const regex = `/'/.test(s); import("./real"); //'` + "\n"
	rows := []struct {
		name string
		src  string
	}{
		{"prefix_bang_after_name", "y\n!" + regex},
		{"prefix_bang_after_as_type", "y as const\n!" + regex},
		{"prefix_bang_object_type", "f(y as\n  !{} / 2 + import(\"./real\") / '/')\n"},
		{"as_name", "y\nas\n" + probe},
		{"satisfies_name", "y\nsatisfies\n" + probe},
		{"as_type_name", "y as\nas\nimport(\"./real\")\n"},
		{"less_than_after_as_type", "y as const\n< b\n" + probe},
		{"in_after_declare", "declare\nin {} / 2 + import(\"./real\") / '/'\n"},
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) { requireOneSpecifier(t, "src/a.ts", tc.src, transform.FormImportCall) })
	}
}

// TestScanSpecifiersConditionalTypeArguments reads a "?" or ":" between a "<" and a ">" as
// TypeScript 5.9.3 does: outside every bracket of a type argument list, a ":" comes only in a
// conditional type, after its extends and "?", and a "?" that is no type's only there too
// (TestScanSpecifiersNullableTypeArguments holds the types). So in a < b ? 1 : 2 > c and in
// { k: a < b, c: d > e } the "<" and ">" compare and the "/" after ">" starts a regular
// expression, while f<A extends B ? C : D>(1) holds type arguments, after whose call a "/"
// divides. Each import is a call.
func TestScanSpecifiersConditionalTypeArguments(t *testing.T) {
	rows := []struct {
		name string
		src  string
	}{
		{"ternary_comparison", `const q = a < b ? 1 : 2 > /'/.test(s) ? import("./real") : 0 // '` + "\n"},
		{"object_literal_comparison", `const o = { k: a < b, c: d > /'/.test(s) ? import("./real") : 0 } // '` + "\n"},
		{"conditional_type_argument", `const v = f<A extends B ? C : D>(1) / 2 + import("./real") / '/'` + "\n"},
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) { requireOneSpecifier(t, "src/a.ts", tc.src, transform.FormImportCall) })
	}
}

// TestScanSpecifiersNullableTypeArguments reads a "?" type in a type argument list as TypeScript
// 5.9.3 does: a "?" where a type starts is a type of its own (?string, or ? alone), and one on a
// type's line before a ">", a "," or a conditional type's ":" is that type's (string?), also in a
// nested list, after an array or a tuple, in a union, and in a conditional type's branches. Each
// list holds type arguments, which end the expression at the line break, so the "/" that starts
// the next line divides and the import after it is a string's text. Where a "?" is a ternary's
// (a < b ? c : d > e), the list ends at it: the "<" and ">" compare, the "/" after ">" starts a
// regular expression, and the import after it is a call.
func TestScanSpecifiersNullableTypeArguments(t *testing.T) {
	const probe = `/'/.test(s) ? import("./real") : 0 // '` + "\n"
	rows := []struct {
		name string
		line string
	}{
		{"trailing", "const v = f<string?>"},
		{"leading", "const v = f<?string>"},
		{"alone", "const v = f<?>"},
		{"nested_list", "const v = f<Map<string, number?>>"},
		{"array", "const v = f<string[]?>"},
		{"union", "const v = f<string | number?>"},
		{"tuple", "const v = f<[string, number]?>"},
		{"conditional_true_type", "const v = f<A extends B ? C? : D>"},
		{"conditional_false_type", "const v = f<A extends B ? C : D?>"},
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) { requireNoSpecifier(t, "src/a.ts", tc.line+"\n"+probe) })
	}
	t.Run("ternary", func(t *testing.T) {
		requireOneSpecifier(t, "src/a.ts", "const v = a < b ? c : d >\n"+probe, transform.FormImportCall)
	})
}

// requireOneSpecifier scans src as the file path and requires one specifier in it: ./real, of
// the form form.
func requireOneSpecifier(t *testing.T, path, src string, form transform.SpecifierForm) {
	t.Helper()
	specs, err := transform.ScanSpecifiers(path, []byte(src))
	if err != nil {
		t.Fatalf("ScanSpecifiers(%s) error: %v", path, err)
	}
	if len(specs) != 1 || specs[0].Value != "./real" || specs[0].Form != form {
		t.Fatalf("got %+v, want one {Value:\"./real\" Form:%q}", specs, form)
	}
}

// requireNoSpecifier scans src as the file path and requires no specifier in it.
func requireNoSpecifier(t *testing.T, path, src string) {
	t.Helper()
	specs, err := transform.ScanSpecifiers(path, []byte(src))
	if err != nil {
		t.Fatalf("ScanSpecifiers(%s) error: %v", path, err)
	}
	if len(specs) != 0 {
		t.Fatalf("got %+v, want no specifier", specs)
	}
}
