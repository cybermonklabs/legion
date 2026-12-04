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
		t.Run(tc.name, func(t *testing.T) {
			specs, err := transform.ScanSpecifiers(tc.path, []byte(tc.src))
			if err != nil {
				t.Fatalf("ScanSpecifiers(%s) error: %v", tc.path, err)
			}
			if len(specs) != 1 || specs[0].Value != "./real" || specs[0].Form != transform.FormImportType {
				t.Fatalf("got %+v, want one {Value:\"./real\" Form:\"import-type\"}", specs)
			}
		})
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

// TestScanSpecifiersKeywordNames reads class and function as an object literal's keys and a
// class field's name, before which no head starts, so a "<" after them compares.
func TestScanSpecifiersKeywordNames(t *testing.T) {
	rows := []struct {
		name string
		path string
		src  string
	}{
		{"object_keys_ts", "src/a.ts", `const o = { class: "x", yield: a < b, b: () => import("./real") };` + "\n"},
		{"object_keys_js", "src/a.js", `const o = { class: "x", yield: a < b, b: () => import("./real") };` + "\n"},
		{"object_method", "src/a.ts", `const o = { class() { return a < b }, b: import("./real") };` + "\n"},
		{"class_field", "src/a.ts", `class C { class = a < b; m() { return import("./real") } }` + "\n"},
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			specs, err := transform.ScanSpecifiers(tc.path, []byte(tc.src))
			if err != nil {
				t.Fatalf("ScanSpecifiers(%s) error: %v", tc.path, err)
			}
			if len(specs) != 1 || specs[0].Value != "./real" || specs[0].Form != transform.FormImportCall {
				t.Fatalf("got %+v, want one {Value:\"./real\" Form:\"import-call\"}", specs)
			}
		})
	}
}
