package tsbridge_test

//ci:reads bun.lock TestTypeScriptPinIsTheRootLockfiles reads the root lockfile's typescript entry under ../../../..

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/moves/internal/refuse"
	"github.com/sjawhar/legion/tools/moves/internal/testrepo"
	. "github.com/sjawhar/legion/tools/moves/internal/tsbridge"
)

// testBridge is a context whose bridge every Acquire under it shares, stopped when the test ends:
// one Bun process for the test function and its subtests.
func testBridge(t *testing.T) context.Context {
	t.Helper()
	testrepo.RequireBun(t)
	ctx, stop := With(context.Background())
	t.Cleanup(func() {
		if err := stop(); err != nil {
			t.Error(err)
		}
	})
	return ctx
}

// acquire is the bridge of ctx, failing t when it cannot start.
func acquire(t *testing.T, ctx context.Context) *Bridge {
	t.Helper()
	b, release, err := Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := release(); err != nil {
			t.Error(err)
		}
	})
	return b
}

// parseOne is the bridge's answer for the one file path holding source.
func parseOne(t *testing.T, b *Bridge, path, source string) Parsed {
	t.Helper()
	parsed, err := b.Parse([]File{{Path: path, Source: []byte(source)}})
	if err != nil {
		t.Fatal(err)
	}
	if len(parsed) != 1 {
		t.Fatalf("Parse of one file gave %d answers", len(parsed))
	}
	return parsed[0]
}

// diff lists got and want side by side, one line per index, marking with "!" each index where
// they differ.
func diff[T comparable](got, want []T) string {
	var out strings.Builder
	for i := range max(len(got), len(want)) {
		mark := " "
		var g, w string
		if i < len(got) {
			g = fmt.Sprintf("%+v", got[i])
		}
		if i < len(want) {
			w = fmt.Sprintf("%+v", want[i])
		}
		if i >= len(got) || i >= len(want) || got[i] != want[i] {
			mark = "!"
		}
		fmt.Fprintf(&out, "%s [%d]\n    got  %s\n    want %s\n", mark, i, g, w)
	}
	return out.String()
}

// parseCases are the sources of TestParseForms: one per form, each with the whole list of records
// the bridge must give for it.
var parseCases = []struct {
	form, path, source string
	want               []Specifier
}{
	{
		// "é" is two bytes and "🚀" four (two UTF-16 code units), so the literal starts at byte 28
		// where TypeScript's UTF-16 offset is 25. A bare specifier gives no record.
		form:   "import",
		path:   "a.ts",
		source: "// café 🚀\nimport x from \"./a\";\nimport React from \"react\";\n",
		want:   []Specifier{{Start: 28, End: 33, Form: "import", Text: `"./a"`, Quote: `"`, Value: "./a"}},
	},
	{
		// The second literal's escape decodes: its value is "./a", its text the source's.
		form:   "export",
		path:   "b.ts",
		source: "export * from '../b';\n" + `export { a } from "./\u0061";` + "\n",
		want: []Specifier{
			{Start: 14, End: 20, Form: "export", Text: `'../b'`, Quote: `'`, Value: "../b"},
			{Start: 40, End: 50, Form: "export", Text: `"./\u0061"`, Quote: `"`, Value: "./a"},
		},
	},
	{
		// A .tsx file parses as TSX: its JSX is no syntax error, and its attribute's string no
		// specifier.
		form:   "import-call",
		path:   "c.tsx",
		source: "const App = () => <div className=\"x\">hi</div>;\nconst lazy = import(`./c`);\n",
		want:   []Specifier{{Start: 67, End: 72, Form: "import-call", Text: "`./c`", Quote: "`", Value: "./c"}},
	},
	{
		form:   "import-type",
		path:   "d.ts",
		source: "type T = typeof import(\"./d\");\n",
		want:   []Specifier{{Start: 23, End: 28, Form: "import-type", Text: `"./d"`, Quote: `"`, Value: "./d"}},
	},
	{
		form:   "import-equals",
		path:   "e.ts",
		source: "import e = require(\"./e\");\n",
		want:   []Specifier{{Start: 19, End: 24, Form: "import-equals", Text: `"./e"`, Quote: `"`, Value: "./e"}},
	},
	{
		form:   "require",
		path:   "f.js",
		source: "const fs = require(\"node:fs\");\nconst f = require(\"./f\");\n",
		want:   []Specifier{{Start: 49, End: 54, Form: "require", Text: `"./f"`, Quote: `"`, Value: "./f"}},
	},
	{
		form:   "new-url",
		path:   "g.ts",
		source: "const g = new URL(\"./g/\", import.meta.url);\n",
		want:   []Specifier{{Start: 18, End: 24, Form: "new-url", Text: `"./g/"`, Quote: `"`, Value: "./g/"}},
	},
	{
		form:   "mock-module",
		path:   "h.test.ts",
		source: "mock.module(\"./h\", () => ({}));\n",
		want:   []Specifier{{Start: 12, End: 17, Form: "mock-module", Text: `"./h"`, Quote: `"`, Value: "./h"}},
	},
}

// The bridge gives each relative specifier of a file as TypeScript's parser reads it: its byte
// range in the file, its form, its source text, its quote and its decoded value.
func TestParseForms(t *testing.T) {
	ctx := testBridge(t)
	for _, tc := range parseCases {
		t.Run(tc.form, func(t *testing.T) {
			got := parseOne(t, acquire(t, ctx), tc.path, tc.source)
			if len(got.Diagnostics) != 0 {
				t.Fatalf("Parse(%s) diagnostics %+v, want none", tc.path, got.Diagnostics)
			}
			if !slices.Equal(got.Specifiers, tc.want) {
				t.Fatalf("Parse(%s) specifiers differ:\n%s", tc.path, diff(got.Specifiers, tc.want))
			}
		})
	}
	// An empty file, whose Source is nil, has no specifier and no diagnostic.
	t.Run("empty file", func(t *testing.T) {
		parsed, err := acquire(t, ctx).Parse([]File{{Path: "empty.ts"}})
		if err != nil {
			t.Fatal(err)
		}
		if len(parsed) != 1 || len(parsed[0].Specifiers) != 0 || len(parsed[0].Diagnostics) != 0 {
			t.Fatalf("Parse of an empty file = %+v, want one answer with no specifier and no diagnostic", parsed)
		}
	})
	// One call that sends every file gets every answer, each in its request's place.
	t.Run("one call", func(t *testing.T) {
		files := make([]File, len(parseCases))
		for i, tc := range parseCases {
			files[i] = File{Path: tc.path, Source: []byte(tc.source)}
		}
		parsed, err := acquire(t, ctx).Parse(files)
		if err != nil {
			t.Fatal(err)
		}
		if len(parsed) != len(files) {
			t.Fatalf("Parse of %d files gave %d answers", len(files), len(parsed))
		}
		for i, tc := range parseCases {
			if !slices.Equal(parsed[i].Specifiers, tc.want) {
				t.Errorf("answer %d (%s) differs:\n%s", i, tc.path, diff(parsed[i].Specifiers, tc.want))
			}
		}
	})
}

// A file TypeScript cannot parse gives its parse diagnostics, each at its 1-based line, and a file
// that is not UTF-8 gives one diagnostic and no specifier.
func TestParseDiagnostics(t *testing.T) {
	ctx := testBridge(t)
	for _, tc := range []struct {
		name, path, source string
		want               []Diagnostic
	}{
		{
			name:   "unterminated string",
			path:   "s.ts",
			source: "const a = 1;\nconst b = \"oops;\n",
			want:   []Diagnostic{{Line: 2, Message: "Unterminated string literal."}},
		},
		{
			// TypeScript places the error where the text ends, on the comment's last line.
			name:   "unterminated block comment",
			path:   "m.ts",
			source: "const a = 1;\n\n/* never\nclosed",
			want:   []Diagnostic{{Line: 4, Message: "'*/' expected."}},
		},
		{
			name:   "not UTF-8",
			path:   "u.ts",
			source: "import x from \"./a\";\n\xff\n",
			want:   []Diagnostic{{Line: 1, Message: "the file is not valid UTF-8"}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := parseOne(t, acquire(t, ctx), tc.path, tc.source)
			if !slices.Equal(got.Diagnostics, tc.want) {
				t.Fatalf("Parse(%s) diagnostics differ:\n%s", tc.path, diff(got.Diagnostics, tc.want))
			}
			if tc.name == "not UTF-8" && len(got.Specifiers) != 0 {
				t.Fatalf("Parse(%s) gave specifiers %+v for a file it cannot decode", tc.path, got.Specifiers)
			}
		})
	}
}

// Every Acquire under a context made by With gets the one bridge, whose release does nothing, and
// the stop With returns ends it; an Acquire under any other context gets a bridge of its own,
// which its release stops.
func TestWithSharesOneBridge(t *testing.T) {
	testrepo.RequireBun(t)
	ctx, stop := With(context.Background())
	first, releaseFirst, err := Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	second, releaseSecond, err := Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if first != second {
		t.Fatal("two Acquires under one With context got two bridges")
	}
	if err := errors.Join(releaseFirst(), releaseSecond()); err != nil {
		t.Fatal(err)
	}
	if got := parseOne(t, first, "a.ts", "import \"./a\";\n"); len(got.Specifiers) != 1 {
		t.Fatalf("after its releases, the context's bridge answered %+v, want one specifier", got)
	}
	own, releaseOwn, err := Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if own == first {
		t.Fatal("an Acquire under a context without a bridge got the With context's bridge")
	}
	if err := releaseOwn(); err != nil {
		t.Fatal(err)
	}
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	for _, b := range []*Bridge{own, first} {
		if _, err := os.Stat(b.Dir()); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the stopped bridge's directory %s is still there (stat: %v)", b.Dir(), err)
		}
		if _, err := b.Parse([]File{{Path: "a.ts"}}); err == nil {
			t.Errorf("a stopped bridge answered a parse")
		}
	}
}

// A bridge that exits instead of answering fails the call with how it ended and the end of its
// standard error, and every later call with the same error.
func TestBridgeThatExitsFails(t *testing.T) {
	testrepo.RequireBun(t)
	bun, err := exec.LookPath("bun")
	if err != nil {
		t.Fatal(err)
	}
	// The TypeScript the bridge loads is missing, so its import fails and Bun exits.
	missing := filepath.Join(t.TempDir(), "no-typescript")
	b, err := Launch(bun, t.TempDir(), missing)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.Stop() })
	_, err = b.Parse([]File{{Path: "a.ts", Source: []byte("import \"./a\";\n")}})
	if err == nil || !strings.Contains(err.Error(), "exited 1") || !strings.Contains(err.Error(), missing) {
		t.Fatalf("Parse on a bridge that exits returned %v, want an error naming its exit and its standard error, which names %s", err, missing)
	}
	if _, again := b.Parse([]File{{Path: "a.ts"}}); again == nil || again.Error() != err.Error() {
		t.Fatalf("the next Parse returned %v, want the first failure again", again)
	}
}

// With no bun on PATH, a bridge cannot start, and Acquire refuses naming Bun.
func TestNoBun(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	_, _, err := Acquire(context.Background())
	var refusal *refuse.Refusal
	if !errors.As(err, &refusal) || refusal.Kind != "no-bun" || refusal.Subject != "bun" || !strings.Contains(refusal.Reason, "Bun") {
		t.Fatalf("Acquire with no bun on PATH returned %v, want a no-bun refusal whose reason names Bun", err)
	}
}

// lockTypeScript is a bun.lock's top-level typescript entry: `"typescript":
// ["typescript@5.9.3", ...]`. A nested copy is keyed `"<dependent>/typescript"`.
var lockTypeScript = regexp.MustCompile(`(?m)^\s*"typescript":\s*\["typescript@([^"]+)"`)

// The TypeScript the bridge installs is the root bun.lock's: its package.json pins that version
// and its own bun.lock resolves it.
func TestTypeScriptPinIsTheRootLockfiles(t *testing.T) {
	rootLock, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "bun.lock"))
	if err != nil {
		t.Fatal(err)
	}
	m := lockTypeScript.FindSubmatch(rootLock)
	if m == nil {
		t.Fatal("the root bun.lock holds no top-level typescript entry")
	}
	root := string(m[1])
	data, err := Embedded.ReadFile("package.json")
	if err != nil {
		t.Fatal(err)
	}
	var manifest struct {
		Dependencies map[string]string `json:"dependencies"`
	}
	if err := json.Unmarshal(data, &manifest); err != nil {
		t.Fatal(err)
	}
	if got := manifest.Dependencies["typescript"]; got != root {
		t.Fatalf("tools/moves/internal/tsbridge/package.json pins typescript %q, and the root bun.lock resolves %q: "+
			"the carry would read specifiers with another TypeScript than the repository's", got, root)
	}
	lock, err := Embedded.ReadFile("bun.lock")
	if err != nil {
		t.Fatal(err)
	}
	if m := lockTypeScript.FindSubmatch(lock); m == nil || string(m[1]) != root {
		t.Fatalf("tools/moves/internal/tsbridge/bun.lock resolves typescript %q, want the root bun.lock's %q", m, root)
	}
}
