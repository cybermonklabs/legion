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
// it opens an object type. So are a "++" and a "--" there, before an operand (TypeScript reads
// no postfix one after a line break), after which a "/" starts a regular expression, also after a
// type argument list that the line break ends. as and satisfies there are names, not operators, at
// which a type can end; a "<" there ends the type of an as expression, and compares where no type
// argument list closes after it (y as const, then < b and a line whose "||" no type holds); and in
// or instanceof after a name is an operator, whose "{" opens an object literal. Each import after
// it is a call.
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
		{"prefix_increment", "x\n++ " + regex},
		{"prefix_decrement", "x\n-- " + regex},
		{"prefix_increment_after_type_arguments", "const v = new C<?(string)>\n++ /'/.test(s) ? import(\"./real\") : 0 // '\n"},
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) { requireOneSpecifier(t, "src/a.ts", tc.src, transform.FormImportCall) })
	}
}

// TestScanSpecifiersConditionalTypeArguments reads a "?" or ":" between a "<" and a ">" as
// TypeScript 5.9.3 does: outside every bracket of a type argument list, a ":" comes only in a
// conditional type, after its extends and "?", and a "?" that is no type's only there too
// (TestScanSpecifiersNullableTypeArguments holds the types). So in a < b ? 1 : 2 > c, in
// a < b ? c > d and in { k: a < b, c: d > e } the "<" and ">" compare and the "/" after ">"
// starts a regular expression, while f<A extends B ? C : D>(1) holds type arguments, after whose
// call a "/" divides. After a "." or "?." extends is a member's name, which starts no conditional
// type, so a < b.extends ? c : d > e compares too. Where typeList.isForeign runs, the list ends at
// a "?." (TypeScript's type grammar holds no "?."), so a < b?.extends ? c : d > e compares as
// well; after a "{" in a template literal type's substitution, where it does not run
// (typeList.misread), the extends after a "?." starts no conditional type, so in
// f < `${`${{}[`${B}`]}`}`?.extends ? x : y > e the "<" and ">" compare too. An is on the line
// after this or after a "=>" and a name, after asserts whose name is on the next line, after
// asserts and a "|", or after a "=>" and a prefix "!" is a name, no type predicate's, so no type
// starts after it and the "?" after it is a ternary's. Each import is a call.
func TestScanSpecifiersConditionalTypeArguments(t *testing.T) {
	rows := []struct {
		name string
		src  string
	}{
		{"ternary_comparison", `const q = a < b ? 1 : 2 > /'/.test(s) ? import("./real") : 0 // '` + "\n"},
		{"ternary_with_comparison", `const v = a < b ? c > /'/.test(s) ? import("./real") : 0 : 1 // '` + "\n"},
		{"member_extends", `const v = a < b.extends ? c : d > /'/.test(s) ? import("./real") : 0 // '` + "\n"},
		{"optional_member_extends", `const v = a < b?.extends ? c : d > /'/.test(s) ? import("./real") : 0 // '` + "\n"},
		{"optional_member_extends_after_brace_in_substitution", "const v = f < `${`${{}[`${B}`]}`}`?.extends ? x : y > /'/.test(s) ? import(\"./real\") : 0 // '\n"},
		{"member_extends_with_comparison", `const v = a < b.extends ? c > /'/.test(s) ? import("./real") : 0 : 1 // '` + "\n"},
		{"object_literal_comparison", `const o = { k: a < b, c: d > /'/.test(s) ? import("./real") : 0 } // '` + "\n"},
		{"conditional_type_argument", `const v = f<A extends B ? C : D>(1) / 2 + import("./real") / '/'` + "\n"},
		{"this_then_is_on_next_line", `const v = a < this` + "\n" + `is ? import("./real").T > (c) : d` + "\n"},
		{"arrow_name_then_is_on_next_line", `a < b, (c) => x` + "\n" + `is ? import("./real").T > (c) : d` + "\n"},
		{"asserts_then_name_on_next_line", `const v = a < asserts` + "\n" + `x` + "\n" + `is ? import("./real").T > (c) : d` + "\n"},
		{"asserts_union_is", `const v = a < asserts | is ? import("./real").T > (c) : d` + "\n"},
		{"arrow_prefix_bang_is", `const v = a < (() => !is ? import("./real").T : c) > (d)` + "\n"},
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) { requireOneSpecifier(t, "src/a.ts", tc.src, transform.FormImportCall) })
	}
}

// TestScanSpecifiersNullableTypeArguments reads a "?" type in a type argument list as TypeScript
// 5.9.3 does: a "?" where a type starts is a type of its own (?string, or ? alone): after the
// list's "<", a "," of it or of a nested list, a "|" or "&", a conditional type's extends, "?" or
// ":", a function type's "=>", a type parameter's "=", a type predicate's is, a template literal
// type's "${", a prefix "!" or "?" ("??" is two), and a type operator (keyof, readonly, unique);
// a type starts after a tuple's "..." too (-1 there).
// One on a type's line before a ">", a "," or a conditional type's ":" or extends, or before the
// end of a template literal type's substitution, is that type's (string?), also in a nested list,
// after an array or a tuple, in a union, and in a conditional type's branches. Each list holds
// type arguments, which end the expression at the line break, so the "/" that starts the next line
// divides and the import after it is a string's text. Where a "?" is a ternary's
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
		{"after_comma", "const v = f<string, ?number>"},
		{"after_union", "const v = f<string | ?number>"},
		{"after_intersection", "const v = f<string & ?number>"},
		{"nested_list_leading", "const v = f<Map<?string, number>>"},
		{"conditional_extends_type", "const v = f<A extends ?B ? C : D>"},
		{"conditional_true_type_leading", "const v = f<A extends B ? ?C : D>"},
		{"conditional_false_type_leading", "const v = f<A extends B ? C : ?D>"},
		{"function_return_type", "const v = f<() => ?string>"},
		{"type_parameter_default", "const v = f<<T = ?string>() => T>"},
		{"rest_element_number", "const v = f<[...-1]?>"},
		{"template_head", "const v = f<`a${?string}`>"},
		{"template_middle", "const v = f<`a${string}b${?string}`>"},
		{"prefix_bang", "const v = f<!?string>"},
		{"double_question", "const v = f<?(??-1)>"},
		{"keyof", "const v = f<keyof ?T>"},
		{"readonly", "const v = f<readonly ?T>"},
		{"unique", "const v = f<unique ?T>"},
		{"predicate", "const v = f<(x: any) => x is ?string>"},
		{"asserts_predicate", "const v = f<(x: any) => asserts x is ?string>"},
		{"this_predicate", "const v = f<() => this is ?string>"},
		{"this_predicate_alone", "const v = f<this is ?string>"},
		{"trailing_before_comma", "const v = f<string?, number>"},
		{"trailing_before_extends", "const v = f<A? extends B ? C : D>"},
		{"template_tail_trailing", "const v = f<`a${string?}`>"},
		{"template_middle_trailing", "const v = f<`a${string?}b${number}`>"},
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) { requireNoSpecifier(t, "src/a.ts", tc.line+"\n"+probe) })
	}
	t.Run("ternary", func(t *testing.T) {
		requireOneSpecifier(t, "src/a.ts", "const v = a < b ? c : d >\n"+probe, transform.FormImportCall)
	})
}

// TestScanSpecifiersTypeListEnds reads a type argument list as TypeScript 5.9.3 does: the list
// ends at a token that TypeScript's type grammar never holds where it stands, so its "<" compares,
// and a "?" before that token is a ternary's or one in an expression's type. Such a token is an
// operator no type holds ("/", "++", "--", "?.", a "-" or "*" after a type, a "+", "??" or "*"
// after a type in a parenthesized type, a token other than a number after a "-"), a "..." outside
// a tuple, a "=" other than a type parameter's default, a "=>" after no ")", a ">" in a bracket
// that no "<" in it opened, and after a type: as or satisfies, a "(", a literal or a template
// (after a line break too), a name other than extends after a ">", a "." after a bracket, and a
// "[" or a "<" on a new line (no type reference takes type arguments across a line break:
// Map\n<K>); a list with no "?" ends there too (a < g<T>(x) > e). A function after a "." is a
// member's name, whose "(" opens a parenthesized type, not a JSDoc function type's parameters
// (b.function(c / d)). The tokens after a "{" in a template literal type's substitution are read
// as before ({} | c(d) is no substitution).
// No type starts at a "?" after a "-" (b - unique ?), after a postfix "!" (b! ?), or after a keyof
// that a prefix "!" or typeof makes a name (!keyof ?, typeof keyof ?), and in an indexed access a
// "?" that is neither postfix nor a conditional type's ends the list too (c[d ? e : f]). In each
// row the "<" and ">" compare, the "/" after ">" starts a regular expression, and the import after
// it is a call.
func TestScanSpecifiersTypeListEnds(t *testing.T) {
	// The rest of each row: a ">" that compares, then a regular expression.
	const tail = ` > /'/.test(s) ? import("./real") : 0 : 1 // '` + "\n"
	const regex = ` > /'/.test(s) ? import("./real") : 0 // '` + "\n"
	rows := []struct {
		name string
		src  string
	}{
		{"generic_call_without_question", "const v = a < g<T>(x)" + regex},
		{"minus_without_question", "const v = a < b - c" + regex},
		{"as_without_question", "const v = a < b as c" + regex},
		{"string_after_line_break", "const v = a < b\n\"s\"" + regex},
		{"number_after_line_break", "const v = a < b\n1" + regex},
		{"object_then_call", "const v = a < keyof ? {} | c(d)" + tail},
		{"tagged_template_substitution", "const v = a < keyof ? c`a${d}`" + tail},
		{"comparison_in_parentheses_in_list", "const v = a < b < keyof ? (c > d) >> /'/.test(s) ? import(\"./real\") : 0 : 1 // '\n"},
		{"comparison_before_index_in_list", "const v = a < b < keyof ? (c > [d]) >> /'/.test(s) ? import(\"./real\") : 0 : 1 // '\n"},
		{"assignment_in_nested_list", "const v = (a < b, c < d, e = f >> /'/.test(s) ? import(\"./real\") : 0) // '\n"},
		{"minus_unique", "const v = a < b - unique ? c" + tail},
		{"prefix_bang_keyof", "const v = a < !keyof ? b" + tail},
		{"typeof_keyof", "const v = a < typeof keyof ? c" + tail},
		{"postfix_bang", "const v = a < b! ? c" + tail},
		{"division", "const v = a < keyof ? c / d" + tail},
		{"increment", "const v = a < keyof ? c++" + tail},
		{"decrement", "const v = a < keyof ? c--" + tail},
		{"optional_chain", "const v = a < keyof ? c?.d" + tail},
		{"plus_in_parentheses", "const v = a < keyof ? (c + d)" + tail},
		{"coalesce_in_parentheses", "const v = a < keyof ? (c ?? d)" + tail},
		{"times_in_parentheses", "const v = a < keyof ? (c * d)" + tail},
		{"minus_after_type", "const v = a < keyof ? c - d" + tail},
		{"minus_number_after_type", "const v = a < keyof ? c - 1" + tail},
		{"minus_before_name", "const v = a < keyof ? -c" + tail},
		{"times_after_type", "const v = a < keyof ? c * d" + tail},
		{"spread", `f(a < b, ...keyof ? c > /'/.test(s) ? import("./real") : 0 : 1) // '` + "\n"},
		{"assignment", `const v = (a < b, c = keyof ? d > /'/.test(s) ? import("./real") : 0 : 1) // '` + "\n"},
		{"arrow", `const v = (a < b, c => keyof ? d > /'/.test(s) ? import("./real") : 0 : 1) // '` + "\n"},
		{"comparison_in_parentheses", "const v = a < keyof ? (c > d)" + tail},
		{"name_after_type_arguments", "const v = a < b < keyof ? c > d" + tail},
		{"name_after_type_parameters", `const v = a < <T?>x > /'/.test(s) ? import("./real") : 0 // '` + "\n"},
		{"as", `const v = a < b as C? > /'/.test(s) ? import("./real") : 0 // '` + "\n"},
		{"satisfies", `const v = a < b satisfies C? > /'/.test(s) ? import("./real") : 0 // '` + "\n"},
		{"call", "const v = a < keyof ? c(d)" + tail},
		{"generic_call", `const v = a < g<T?>(x) > /'/.test(s) ? import("./real") : 0 // '` + "\n"},
		{"tagged_template", "const v = a < keyof ? c`t`" + tail},
		{"member_after_index", "const v = a < keyof ? c[0].d" + tail},
		{"member_after_parentheses", "const v = a < keyof ? (c).d" + tail},
		{"index_on_new_line", "const v = a < keyof ? c\n[0]" + tail},
		{"ternary_in_index", "const v = a < keyof ? c[d ? e : f]" + tail},
		{"member_extends_in_index", "const v = a < keyof ? c[d.extends ? e : f]" + tail},
		{"type_arguments_on_new_line", "const v = a < Map\n<K>[]" + regex},
		{"type_arguments_on_new_line_with_comparison", "const v = a < (Map\n<K, (x = a > b) => V>)" + regex},
		{"member_named_function", "const v = a < b.function(c / d)" + regex},
		{"division_in_parenthesized_tuple", "const v = a < ([b / c])" + regex},
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) { requireOneSpecifier(t, "src/a.ts", tc.src, transform.FormImportCall) })
	}
}

// TestScanSpecifiersQuestionTypeLists reads type argument lists that hold a "?" type (?A) next to
// type grammar TypeScript 5.9.3 holds, at none of which the list ends: as as a name after asserts
// and after a type parameter's const, in or out; a "(" in function(…), whose parameters hold what
// no parenthesized type holds (A | B=), in import(…), whose "." goes on, and after a function
// type's type parameters (<T>(x: T) => T, new <T>() => T); function types, also with a
// parameter's default, which no parenthesized type holds, and with a "<" or ">" in that default,
// which opens and closes no type's list, where TypeScript tells their "(" from a parenthesized
// type's by the parameter it holds first (a name, after a modifier or a modifier alone, before a
// ":", ",", "?" or "="; a binding pattern, there or before a ")" that a "=>" follows; a "...")
// (isUnambiguouslyStartOfFunctionType); extends after a bracket; a "-" before a number and a "*"
// where a type starts; a nested list, a "-", a "?" type, postfix "?"s and a conditional type in a
// tuple; a parenthesized union, also with a postfix "?" before its ")", and a postfix "?" before
// an indexed access's "]"; and an object type in a template literal type's substitution,
// whose "}" the scan reads as the substitution's end. Each list holds type arguments, which end
// the expression at the line break, so the "/" that starts the next line divides and the import
// after it is a string's text; import("./real").T is an import type.
func TestScanSpecifiersQuestionTypeLists(t *testing.T) {
	const probe = `/'/.test(s) ? import("./real") : 0 // '` + "\n"
	rows := []struct {
		name string
		line string
	}{
		{"asserts_as", "const v = f<?A, (x: any) => asserts as>"},
		{"const_as", "const v = f<?A, <const as>() => void>"},
		{"in_as", "const v = f<?A, <in as>() => void>"},
		{"out_as", "const v = f<?A, <out as>() => void>"},
		{"jsdoc_function", "const v = f<?A, function(string)>"},
		{"jsdoc_function_optional_union", "const v = f<?A, function(A | B=)>"},
		{"type_parameters", "const v = f<?A, <T>(x: T) => T>"},
		{"constructor_type_parameters", "const v = f<?A, new <T>() => T>"},
		{"parameter_name", "const v = f<?A, (x) => B>"},
		{"parameter_type", "const v = f<?A, (x: B = 1) => C>"},
		{"parameters", "const v = f<?A, (x, y = 1) => C>"},
		{"optional_parameter", "const v = f<?A, (x?, y = 1) => C>"},
		{"parameter_initializer", "const v = f<?A, (x = 1) => C>"},
		{"no_parameters", "const v = f<?A, () => C>"},
		{"rest_parameter", "const v = f<?A, (...x) => C>"},
		{"rest_parameter_initializer", "const v = f<?A, (...x = 1) => C>"},
		{"parameter_modifier", "const v = f<?A, (public x = 1) => C>"},
		{"modifier_name", "const v = f<?A, (readonly = 1) => C>"},
		{"parameter_pattern", "const v = f<?A, ({ a } = {}) => C>"},
		{"array_parameter_pattern", "const v = f<?A, ([a] = []) => C>"},
		{"array_pattern_element_default", "const v = f<?A, ([a = 1]) => C>"},
		{"less_than_in_parameter_default", "const v = f<?A, [G<(x = a < b) => V>]>"},
		{"greater_than_in_parameter_default", "const v = f<?A, [Map<K, (x = a > b) => V>]>"},
		{"nested_parameter_pattern", "const v = f<?A, ({ a: [b] } = {}) => C>"},
		{"modifier_object_pattern", "const v = f<?A, (public { a } = {}) => C>"},
		{"modifier_array_pattern", "const v = f<?A, (public [a] = []) => C>"},
		{"extends_after_bracket", "const v = f<?A, B[] extends C ? D : E>"},
		{"negative_number", "const v = f<?A, -1>"},
		{"all_type", "const v = f<?A, *>"},
		{"tuple_nested_list", "const v = f<?A, [Map<B, C>]>"},
		{"tuple_negative_number", "const v = f<?A, [-1]>"},
		{"tuple_leading", "const v = f<?A, [?string]>"},
		{"tuple_trailing_before_comma", "const v = f<?A, [string?, number]>"},
		{"tuple_trailing", "const v = f<?A, [string?]>"},
		{"tuple_conditional", "const v = f<?A, [B extends C ? D : E]>"},
		{"parenthesized_union", "const v = f<?A, (B | C)[]>"},
		{"parenthesized_trailing", "const v = f<?A, (B | C?)>"},
		{"index_trailing", "const v = f<?A, B[C?]>"},
		{"template_object_type", "const v = f<?A, `${`${{}[`${B}`]}`}`>"},
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) { requireNoSpecifier(t, "src/a.ts", tc.line+"\n"+probe) })
	}
	t.Run("import_type", func(t *testing.T) {
		requireOneSpecifier(t, "src/a.ts", "const v = f<?A, import(\"./real\").T>\n"+probe, transform.FormImportType)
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
