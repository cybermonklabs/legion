package tsbridge_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/moves/internal/refuse"
	"github.com/sjawhar/legion/tools/moves/internal/testrepo"
	. "github.com/sjawhar/legion/tools/moves/internal/tsbridge"
)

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
	parsed, err := b.Parse(t.Context(), []File{{Path: path, Source: []byte(source)}})
	if err != nil {
		t.Fatal(err)
	}
	if len(parsed) != 1 {
		t.Fatalf("Parse of one file gave %d answers", len(parsed))
	}
	return parsed[0]
}

// ownCache points the user cache directory, where the bridge installs its TypeScript, at a
// directory of the test's own and returns it. os.UserCacheDir reads XDG_CACHE_HOME on Linux and
// HOME on macOS, so the test sets both and writes neither system's real cache.
func ownCache(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", home)
	t.Setenv("HOME", home)
	cache, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	return cache
}

// diff lists got and want side by side, one line per index, marking with "!" each index where
// same says they differ.
func diff[T any](got, want []T, same func(a, b T) bool) string {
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
		if i >= len(got) || i >= len(want) || !same(got[i], want[i]) {
			mark = "!"
		}
		fmt.Fprintf(&out, "%s [%d]\n    got  %s\n    want %s\n", mark, i, g, w)
	}
	return out.String()
}

// equal reports whether a and b are equal.
func equal[T comparable](a, b T) bool { return a == b }

// sameSpecifier reports whether a and b are the same specifier, with the same modes: no mode and
// an empty list of them are the same.
func sameSpecifier(a, b Specifier) bool {
	modes := slices.Equal(a.Modes, b.Modes)
	a.Modes, b.Modes = nil, nil
	return modes && reflect.DeepEqual(a, b)
}

// deep is a statement whose expression is 20,000 "x" + terms: a binary expression 20,000 levels
// deep, which a walk that recurses once per level cannot read.
var deep = "export const s = " + strings.Repeat(`"x" + `, 20000) + "\"x\";\n"

// parseCases are the sources of TestParseForms: one per form, and more, each with the whole list
// of records the bridge must give for it.
var parseCases = []struct {
	name, path, source string
	want               []Specifier
}{
	{
		// "é" is two bytes and "🚀" four (two UTF-16 code units), so the literal starts at byte 28
		// where TypeScript's UTF-16 offset is 25. A bare specifier gives no record.
		name:   "import",
		path:   "a.ts",
		source: "// café 🚀\nimport x from \"./a\";\nimport React from \"react\";\n",
		want:   []Specifier{{Start: 28, End: 33, Form: "import", Text: `"./a"`, Quote: `"`, Value: "./a"}},
	},
	{
		// The second literal's escape decodes: its value is "./a", its text the source's.
		name:   "export",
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
		name:   "import-call",
		path:   "c.tsx",
		source: "const App = () => <div className=\"x\">hi</div>;\nconst lazy = import(`./c`);\n",
		want:   []Specifier{{Start: 67, End: 72, Form: "import-call", Text: "`./c`", Quote: "`", Value: "./c"}},
	},
	{
		name:   "import-type",
		path:   "d.ts",
		source: "type T = typeof import(\"./d\");\n",
		want:   []Specifier{{Start: 23, End: 28, Form: "import-type", Text: `"./d"`, Quote: `"`, Value: "./d"}},
	},
	{
		name:   "import-equals",
		path:   "e.ts",
		source: "import e = require(\"./e\");\n",
		want:   []Specifier{{Start: 19, End: 24, Form: "import-equals", Text: `"./e"`, Quote: `"`, Value: "./e"}},
	},
	{
		name:   "require",
		path:   "f.js",
		source: "const fs = require(\"node:fs\");\nconst f = require(\"./f\");\n",
		want:   []Specifier{{Start: 49, End: 54, Form: "require", Text: `"./f"`, Quote: `"`, Value: "./f"}},
	},
	{
		name:   "new-url",
		path:   "g.ts",
		source: "const g = new URL(\"./g/\", import.meta.url);\n",
		want:   []Specifier{{Start: 18, End: 24, Form: "new-url", Text: `"./g/"`, Quote: `"`, Value: "./g/"}},
	},
	{
		name:   "mock-module",
		path:   "h.test.ts",
		source: "mock.module(\"./h\", () => ({}));\n",
		want:   []Specifier{{Start: 12, End: 17, Form: "mock-module", Text: `"./h"`, Quote: `"`, Value: "./h"}},
	},
	// A byte that is not UTF-8 decodes to U+FFFD, as TypeScript's ts.sys.readFile decodes it, and
	// each range still counts the file's own bytes.
	{
		name:   "a byte that is not UTF-8 before and after an import",
		path:   "a.ts",
		source: "// \xff\nimport x from \"./a\";\n// \xfe\n",
		want:   []Specifier{{Start: 19, End: 24, Form: "import", Text: "\"./a\"", Quote: "\"", Value: "./a"}},
	},
	{
		// A truncated sequence, a surrogate's and an overlong one: each byte range the decoder
		// replaces gives one U+FFFD or more, which re-encode to more bytes than they replace.
		name:   "sequences that are not UTF-8 before an import",
		path:   "b.ts",
		source: "/* \xE2\x82 \xF0\x9F\x98 \xED\xA0\x80 \xC0\xAF */ import y from './b';\nexport * from \"../c\";\n",
		want: []Specifier{
			{Start: 34, End: 39, Form: "import", Text: "'./b'", Quote: "'", Value: "./b"},
			{Start: 55, End: 61, Form: "export", Text: "\"../c\"", Quote: "\"", Value: "../c"},
		},
	},
	{
		// TypeScript reads the text after a UTF-8 byte order mark, and the offsets count its 3 bytes.
		name:   "a byte order mark and a byte that is not UTF-8",
		path:   "c.ts",
		source: "\xEF\xBB\xBF// \xff\nimport z from \"./z\";\n",
		want:   []Specifier{{Start: 22, End: 27, Form: "import", Text: "\"./z\"", Quote: "\"", Value: "./z"}},
	},
	{
		// The literal's range is its 6 bytes, and its text and value hold U+FFFD for the byte.
		name:   "a byte that is not UTF-8 in a literal",
		path:   "d.ts",
		source: "import x from \"./a\xff\";\n",
		want:   []Specifier{{Start: 14, End: 20, Form: "import", Text: "\"./a\uFFFD\"", Quote: "\"", Value: "./a\uFFFD"}},
	},
	{
		name:   "a deep expression",
		path:   "deep.ts",
		source: deep + "import y from \"./y\";\n",
		want:   []Specifier{{Start: len(deep) + 14, End: len(deep) + 19, Form: "import", Text: `"./y"`, Quote: `"`, Value: "./y"}},
	},
}

// The bridge gives each relative specifier of a file as TypeScript's parser reads it: its byte
// range in the file, its form, its source text, its quote and its decoded value.
func TestParseForms(t *testing.T) {
	ctx := testrepo.Bridge(t)
	for _, tc := range parseCases {
		t.Run(tc.name, func(t *testing.T) {
			got := parseOne(t, acquire(t, ctx), tc.path, tc.source)
			if len(got.Diagnostics) != 0 {
				t.Fatalf("Parse(%s) diagnostics %+v, want none", tc.path, got.Diagnostics)
			}
			if !slices.EqualFunc(got.Specifiers, tc.want, sameSpecifier) {
				t.Fatalf("Parse(%s) specifiers differ:\n%s", tc.path, diff(got.Specifiers, tc.want, sameSpecifier))
			}
		})
	}
	// An empty file, whose Source is nil, has no specifier and no diagnostic.
	t.Run("empty file", func(t *testing.T) {
		parsed, err := acquire(t, ctx).Parse(t.Context(), []File{{Path: "empty.ts"}})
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
		parsed, err := acquire(t, ctx).Parse(t.Context(), files)
		if err != nil {
			t.Fatal(err)
		}
		if len(parsed) != len(files) {
			t.Fatalf("Parse of %d files gave %d answers", len(files), len(parsed))
		}
		for i, tc := range parseCases {
			if !slices.EqualFunc(parsed[i].Specifiers, tc.want, sameSpecifier) {
				t.Errorf("answer %d (%s) differs:\n%s", i, tc.path, diff(parsed[i].Specifiers, tc.want, sameSpecifier))
			}
		}
	})
}

// A file TypeScript cannot parse gives its parse diagnostics, each at its 1-based line.
func TestParseDiagnostics(t *testing.T) {
	ctx := testrepo.Bridge(t)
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
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := parseOne(t, acquire(t, ctx), tc.path, tc.source)
			if !slices.Equal(got.Diagnostics, tc.want) {
				t.Fatalf("Parse(%s) diagnostics differ:\n%s", tc.path, diff(got.Diagnostics, tc.want, equal))
			}
		})
	}
}

// A file nested too deep for TypeScript's parser, which runs out of stack on it, fails alone: it
// is TooDeep with no specifier, and the file after it in the same call gets its specifiers.
func TestParseFailsAFileTooDeepAlone(t *testing.T) {
	ctx := testrepo.Bridge(t)
	tooDeep := "export const a = " + strings.Repeat("[", 100000) + strings.Repeat("]", 100000) + ";\nimport \"./b\";\n"
	parsed, err := acquire(t, ctx).Parse(t.Context(), []File{
		{Path: "deep.ts", Source: []byte(tooDeep)},
		{Path: "a.ts", Source: []byte("import x from \"./a\";\n")},
	})
	if err != nil {
		t.Fatalf("Parse of a file too deep and an ordinary one returned %v, want an answer for each", err)
	}
	if len(parsed) != 2 {
		t.Fatalf("Parse of two files gave %d answers", len(parsed))
	}
	if got := parsed[0]; !got.TooDeep || len(got.Specifiers) != 0 || len(got.Diagnostics) != 0 {
		t.Errorf("the file too deep got TooDeep %t, the specifiers %+v and the diagnostics %+v; want TooDeep and neither", got.TooDeep, got.Specifiers, got.Diagnostics)
	}
	want := []Specifier{{Start: 14, End: 19, Form: "import", Text: `"./a"`, Quote: `"`, Value: "./a"}}
	if got := parsed[1]; got.TooDeep || !slices.EqualFunc(got.Specifiers, want, sameSpecifier) {
		t.Errorf("the file after it got TooDeep %t and the specifiers:\n%s", got.TooDeep, diff(got.Specifiers, want, sameSpecifier))
	}
}

// A call whose context ended before it sends nothing, and the bridge answers the next call; a
// call whose context ends while the bridge works ends the bridge, which fails that call and every
// later one with the context's error, and its stop still removes its directory.
func TestParseEndsWithItsContext(t *testing.T) {
	testrepo.RequireBun(t)
	b, release, err := Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := release(); err != nil {
			t.Error(err)
		}
	})
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := b.Parse(ended, []File{{Path: "a.ts"}}); !errors.Is(err, context.Canceled) {
		t.Fatalf("Parse under a context that ended returned %v, want its error", err)
	}
	if got := parseOne(t, b, "a.ts", "import \"./a\";\n"); len(got.Specifiers) != 1 {
		t.Fatalf("after a call whose context had ended, the bridge answered %+v, want one specifier", got)
	}
	// Each file takes the bridge milliseconds, so the call is still being answered when the
	// context ends.
	files := make([]File, 300)
	for i := range files {
		files[i] = File{Path: fmt.Sprintf("f%d.ts", i), Source: []byte(deep)}
	}
	ctx, cancelLater := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancelLater()
	start := time.Now()
	_, err = b.Parse(ctx, files)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Parse whose context ended while the bridge worked returned %v after %s, want the context's error", err, time.Since(start))
	}
	if _, again := b.Parse(t.Context(), []File{{Path: "a.ts"}}); !errors.Is(again, context.DeadlineExceeded) {
		t.Fatalf("the next Parse returned %v, want the context's error again", again)
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(b.Dir()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the stopped bridge's directory %s is still there (stat: %v)", b.Dir(), err)
	}
}

// A cache whose install lost the typescript.js the bridge loads is installed again: the next
// bridge removes the broken directory, installs it anew and parses.
func TestInstallsAgainWhereTypeScriptIsGone(t *testing.T) {
	testrepo.RequireBun(t)
	cache := ownCache(t)
	b, release, err := Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := release(); err != nil {
			t.Error(err)
		}
	})
	if got := parseOne(t, b, "a.ts", "import \"./a\";\n"); len(got.Specifiers) != 1 {
		t.Fatalf("the bridge of the first install answered %+v, want one specifier", got)
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
	installs, err := filepath.Glob(filepath.Join(cache, "legion-carry", "typescript-*"))
	if err != nil || len(installs) != 1 {
		t.Fatalf("the cache holds the installs %q (%v), want one", installs, err)
	}
	loaded := filepath.Join(installs[0], "node_modules", "typescript", "lib", "typescript.js")
	if err := os.Remove(loaded); err != nil {
		t.Fatal(err)
	}
	// A file of the broken install's own, which a new install does not hold.
	stale := filepath.Join(installs[0], "stale")
	if err := os.WriteFile(stale, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	fresh, releaseFresh, err := Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := releaseFresh(); err != nil {
			t.Error(err)
		}
	})
	if got := parseOne(t, fresh, "a.ts", "import \"./a\";\n"); len(got.Specifiers) != 1 {
		t.Fatalf("the bridge of the new install answered %+v, want one specifier", got)
	}
	if _, err := os.Stat(loaded); err != nil {
		t.Errorf("the new install has no %s: %v", loaded, err)
	}
	if _, err := os.Stat(stale); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the broken install's %s is still there (stat: %v), so it was not installed anew", stale, err)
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
		if _, err := b.Parse(t.Context(), []File{{Path: "a.ts"}}); err == nil {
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
	_, err = b.Parse(t.Context(), []File{{Path: "a.ts", Source: []byte("import \"./a\";\n")}})
	if err == nil || !strings.Contains(err.Error(), "exited 1") || !strings.Contains(err.Error(), missing) {
		t.Fatalf("Parse on a bridge that exits returned %v, want an error naming its exit and its standard error, which names %s", err, missing)
	}
	if _, again := b.Parse(t.Context(), []File{{Path: "a.ts"}}); again == nil || again.Error() != err.Error() {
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

// Provide links the TypeScript of an install whose version is the bridge's pin into the cache the
// bridge loads it from, and keeps an install the cache already holds; an install of another
// version is refused, naming both versions, and one without the typescript.js the bridge loads is
// refused naming that file, each leaving the cache empty. A link to an install that lost that file,
// or is gone, is replaced by the next Provide, which leaves the files the link named alone.
func TestProvideGivesTheBridgeAnInstallsTypeScript(t *testing.T) {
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
	pin := manifest.Dependencies["typescript"]
	// install is a node_modules directory whose typescript is version.
	install := func(version string) string {
		modules := filepath.Join(t.TempDir(), "node_modules")
		for name, body := range map[string]string{
			"package.json":      fmt.Sprintf(`{"name": "typescript", "version": %q}`, version),
			"lib/typescript.js": "module.exports = {};\n",
		} {
			path := filepath.Join(modules, "typescript", name)
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return modules
	}
	cache := ownCache(t)
	installs := func() []string {
		found, err := filepath.Glob(filepath.Join(cache, "legion-carry", "typescript-*"))
		if err != nil {
			t.Fatal(err)
		}
		return found
	}

	if err := Provide(install("0.0.1")); err == nil || !strings.Contains(err.Error(), `"0.0.1"`) || !strings.Contains(err.Error(), fmt.Sprintf("%q", pin)) {
		t.Fatalf("Provide of typescript 0.0.1 returned %v, want a refusal naming 0.0.1 and the pin %s", err, pin)
	}
	if found := installs(); len(found) != 0 {
		t.Fatalf("a refused Provide left the cache holding %q", found)
	}
	lost := install(pin)
	lostJS := filepath.Join(lost, "typescript", "lib", "typescript.js")
	if err := os.Remove(lostJS); err != nil {
		t.Fatal(err)
	}
	if err := Provide(lost); err == nil || !strings.Contains(err.Error(), lostJS) {
		t.Fatalf("Provide of an install without typescript.js returned %v, want a refusal naming %s", err, lostJS)
	}
	if found := installs(); len(found) != 0 {
		t.Fatalf("a Provide of an install without typescript.js left the cache holding %q", found)
	}

	modules := install(pin)
	if err := Provide(modules); err != nil {
		t.Fatal(err)
	}
	found := installs()
	if len(found) != 1 {
		t.Fatalf("the cache holds the installs %q, want one", found)
	}
	link := filepath.Join(found[0], "node_modules", "typescript")
	if got, err := os.Readlink(link); err != nil || got != filepath.Join(modules, "typescript") {
		t.Fatalf("%s links to %q (%v), want the install's %s", link, got, err, filepath.Join(modules, "typescript"))
	}
	if err := Provide(install(pin)); err != nil {
		t.Fatal(err)
	}
	if got, err := os.Readlink(link); err != nil || got != filepath.Join(modules, "typescript") {
		t.Fatalf("a second Provide changed %s to link to %q (%v), want the first install's", link, got, err)
	}

	// relinked provides next over a cache whose link the bridge cannot load, and checks the link
	// then names next's typescript.
	relinked := func(next string) {
		t.Helper()
		if err := Provide(next); err != nil {
			t.Fatalf("Provide over a link to an install the bridge cannot load returned %v", err)
		}
		if got, err := os.Readlink(link); err != nil || got != filepath.Join(next, "typescript") {
			t.Fatalf("%s links to %q (%v), want the new install's %s", link, got, err, filepath.Join(next, "typescript"))
		}
	}
	if err := os.Remove(filepath.Join(modules, "typescript", "lib", "typescript.js")); err != nil {
		t.Fatal(err)
	}
	next := install(pin)
	relinked(next)
	if _, err := os.Stat(filepath.Join(modules, "typescript", "package.json")); err != nil {
		t.Errorf("replacing the link removed the install it named: %v", err)
	}
	if err := os.RemoveAll(next); err != nil {
		t.Fatal(err)
	}
	relinked(install(pin))
	if found := installs(); len(found) != 1 {
		t.Fatalf("after the links were replaced, the cache holds the installs %q, want one", found)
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
