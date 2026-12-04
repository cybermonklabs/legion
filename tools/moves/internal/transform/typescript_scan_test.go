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
