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
	if specs[4].Quote != '`' || specs[4].Form != "require" {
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
