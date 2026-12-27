package genbytealg

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func goroot(t *testing.T) string {
	t.Helper()
	out, err := exec.Command("go", "env", "GOROOT").Output()
	if err != nil {
		t.Fatalf("go env GOROOT: %v", err)
	}
	return strings.TrimSpace(string(out))
}

func runtimeCalls(t *testing.T, name string, src []byte) map[string][]string {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), name, src, parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("parse %s: %v", name, err)
	}
	calls := map[string][]string{}
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok {
				if id, ok := call.Fun.(*ast.Ident); ok && strings.HasPrefix(id.Name, "mem") && (strings.HasPrefix(id.Name, "memmove") || strings.HasPrefix(id.Name, "memclrNoHeapPointers")) {
					calls[fn.Name.Name] = append(calls[fn.Name.Name], id.Name)
				}
			}
			return true
		})
	}
	return calls
}

func TestRuntimeOverlaySendsEachRuntimeCopyAndClearToItsOwnEntry(t *testing.T) {
	t.Parallel()
	root := goroot(t)
	files, err := runtimeOverlay(root)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(filepath.Join(root, "src", "runtime"))
	if err != nil {
		t.Fatal(err)
	}
	sites := 0
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		original, err := os.ReadFile(filepath.Join(root, "src", "runtime", name))
		if err != nil {
			t.Fatal(err)
		}
		before := runtimeCalls(t, name, original)
		after := before
		if generated, ok := files["runtime/"+name]; ok {
			after = runtimeCalls(t, name, generated)
		}
		for fn, calls := range before {
			sites += len(calls)
			if len(after[fn]) != len(calls) {
				t.Errorf("%s: %s makes %d copies or clears in GOROOT and %d in the overlay", name, fn, len(calls), len(after[fn]))
			}
			for i, call := range after[fn] {
				switch {
				case call == "memmove" || call == "memclrNoHeapPointers":
					t.Errorf("%s: %s still calls the counted %s, which would credit the runtime's own work", name, fn, call)
				case strings.HasSuffix(call, "User") && !runtimeUserWork[fn]:
					t.Errorf("%s: %s's %s counts as its caller's work, but %s does the runtime's own", name, fn, call, fn)
				case strings.HasSuffix(call, "Uncounted") && runtimeUserWork[fn] && !(fn == "makeslicecopy" && before[fn][i] == "memclrNoHeapPointers"):
					t.Errorf("%s: %s's %s is left out, but %s does work its caller asked for", name, fn, call, fn)
				}
			}
		}
	}
	if sites == 0 {
		t.Fatal("found no copy or clear in the runtime's sources")
	}
}

func fakeRoot(t *testing.T, real string, linked []string, copied, file string, edit func(string) string) string {
	t.Helper()
	root := t.TempDir()
	for _, dir := range linked {
		target := filepath.Join(root, "src", dir)
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(real, "src", dir), target); err != nil {
			t.Fatal(err)
		}
	}
	entries, err := os.ReadDir(filepath.Join(real, "src", copied))
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "src", copied)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		data, err := os.ReadFile(filepath.Join(real, "src", copied, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if entry.Name() == file {
			data = []byte(edit(string(data)))
		}
		if err := os.WriteFile(filepath.Join(dir, entry.Name()), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestRuntimeOverlayRefusesAnEqualityEntryItHasNoRuleFor(t *testing.T) {
	t.Parallel()
	real := goroot(t)
	root := fakeRoot(t, real, []string{"runtime", "internal/runtime/maps"}, "internal/bytealg", "equal_amd64.s",
		func(src string) string {
			return src + "\nTEXT runtime·memequal_other<ABIInternal>(SB),NOSPLIT,$0-25\n\tRET\n"
		})
	if _, err := runtimeOverlay(root); err == nil {
		t.Fatal("runtimeOverlay accepted an equal_amd64.s with an entry it does not count")
	}
}

func TestSHA256OverlayRefusesABlockItHasNoRuleFor(t *testing.T) {
	t.Parallel()
	real := goroot(t)
	root := fakeRoot(t, real, nil, "crypto/internal/fips140/sha256", "sha256block_arm64.go",
		func(src string) string {
			return strings.Replace(src, "func block(dig *Digest, p []byte)", "func block(dig *Digest, p []byte, n int)", 1)
		})
	if _, err := sha256Overlay(root); err == nil {
		t.Fatal("sha256Overlay accepted a block whose signature it does not know")
	}
}

func TestRuntimeOverlayRefusesMissingOrChangedCompilerHooks(t *testing.T) {
	t.Parallel()
	real := goroot(t)
	for _, tc := range []struct {
		name, file, old, replacement string
	}{
		{"missing proc", "proc.go", "", ""},
		{"renamed newproc1", "proc.go", "func newproc1(", "func newproc2("},
		{"changed newproc1", "proc.go", "callergp *g", "callergp uintptr"},
		{"renamed countrunes", "utf8.go", "func countrunes(", "func countRunes("},
		{"changed countrunes", "utf8.go", "n++", "n += 2"},
		{"missing alg", "alg.go", "", ""},
		{"renamed f32hash", "alg.go", "func f32hash(", "func float32hash("},
		{"renamed f64hash", "alg.go", "func f64hash(", "func float64hash("},
		{"changed f32hash signature", "alg.go", "func f32hash(p unsafe.Pointer, h uintptr) uintptr", "func f32hash(p unsafe.Pointer, h uint64) uintptr"},
		{"changed f64hash signature", "alg.go", "func f64hash(p unsafe.Pointer, h uintptr) uintptr", "func f64hash(p unsafe.Pointer, h uint64) uintptr"},
		{"changed f32hash load", "alg.go", "f := *(*float32)(p)", "f := *(*float64)(p)"},
		{"changed f64hash load", "alg.go", "f := *(*float64)(p)", "f := *(*float32)(p)"},
		{"changed f32hash zero branch", "alg.go", "f := *(*float32)(p)\n\tswitch {\n\tcase f == 0:", "f := *(*float32)(p)\n\tswitch {\n\tcase f <= 0:"},
		{"changed f64hash zero branch", "alg.go", "f := *(*float64)(p)\n\tswitch {\n\tcase f == 0:", "f := *(*float64)(p)\n\tswitch {\n\tcase f <= 0:"},
		{"changed NaN randomness", "alg.go", "c0 ^ h ^ uintptr(rand())", "c0 ^ h"},
		{"changed f32hash default", "alg.go", "return memhash(p, h, 4)", "return memhash(p, h, 8)"},
		{"changed f64hash default", "alg.go", "return memhash(p, h, 8)", "return memhash(p, h, 4)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := fakeRoot(t, real, []string{"internal/bytealg", "internal/runtime/maps"}, "runtime", tc.file, func(src string) string {
				if tc.old == "" {
					return src
				}
				if !strings.Contains(src, tc.old) {
					t.Fatalf("%s has no %q", tc.file, tc.old)
				}
				return strings.Replace(src, tc.old, tc.replacement, 1)
			})
			if tc.old == "" {
				if err := os.Remove(filepath.Join(root, "src", "runtime", tc.file)); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := runtimeOverlay(root); err == nil {
				t.Fatalf("runtimeOverlay accepted %s", tc.name)
			}
		})
	}
}

func TestRuntimeOverlayRefusesChangedHashAdapters(t *testing.T) {
	t.Parallel()
	real := goroot(t)
	for _, file := range []string{"memhash_aes.go", "memhash_noaes.go"} {
		t.Run(file, func(t *testing.T) {
			root := fakeRoot(t, real, []string{"runtime", "internal/bytealg"}, "internal/runtime/maps", file, func(src string) string {
				const call = "memHashFallback(p, h, s)"
				if !strings.Contains(src, call) {
					t.Fatalf("%s has no %q", file, call)
				}
				return strings.Replace(src, call, "memHashFallback(p, h, s+1)", 1)
			})
			if _, err := runtimeOverlay(root); err == nil {
				t.Fatal("runtimeOverlay accepted a changed hash adapter whose byte count is unknown")
			}
		})
	}
}
