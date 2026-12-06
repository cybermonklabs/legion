package transform

import (
	"bytes"
	"strings"
	"testing"
)

// TestScanJSXTrialsOncePerLessThan scans nested JSX that never matches its closing tags, which
// fails every JSX trial: each "<" starts at most one trial, at depth 30 as at depth 10, where a
// scan that tried a "<" again for each way back to it would start thousands. With the closing
// tags on lines of their own the scan reads to the trailing import.
func TestScanJSXTrialsOncePerLessThan(t *testing.T) {
	for _, depth := range []int{10, 20, 30} {
		for _, closer := range []string{"}</b>", "}</b>\n"} {
			src := []byte("const x = " + strings.Repeat("<a>{", depth) + strings.Repeat(closer, depth) +
				";\nimport(\"./real\");\n")
			s := newTSScanner("src/a.tsx", src)
			err := s.scan()
			if lt := bytes.Count(src, []byte("<")); s.jsxTrials > lt {
				t.Fatalf("depth %d, closer %q: %d JSX trials for %d \"<\"", depth, closer, s.jsxTrials, lt)
			}
			if !strings.HasSuffix(closer, "\n") {
				continue
			}
			if err != nil {
				t.Fatalf("depth %d, closer %q: %v", depth, closer, err)
			}
			if len(s.specs) != 1 || s.specs[0].Value != "./real" || s.specs[0].Form != FormImportCall {
				t.Fatalf("depth %d, closer %q: specs %+v, want one import-call of ./real", depth, closer, s.specs)
			}
		}
	}
}
