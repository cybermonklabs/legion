package main

//ci:reads tools/moves/internal/transform/testdata/specifiers/** TestSpecifiersPrintsTheFixturesResolutions copies the specifier pass's fixture from ../../internal/transform/testdata/specifiers and holds the command's output to its expected.jsonl

import (
	"flag"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/tools/moves/internal/testrepo"
)

// specifiersFixture is the fixture of the specifier pass (its README.md says what each row
// covers), and specifiersExpected what legion-carry specifiers prints for it.
const (
	specifiersFixture  = "../../internal/transform/testdata/specifiers"
	specifiersExpected = specifiersFixture + "/expected.jsonl"
)

var update = flag.Bool("update", false, "rewrite "+specifiersExpected+" with what legion-carry specifiers prints for the fixture")

// legion-carry specifiers, run on the fixture committed at the root of a repository, prints
// exactly expected.jsonl: each relative specifier the pass reads, in path and then source order,
// with where TypeScript and Bun resolve it. -update rewrites expected.jsonl from this run.
func TestSpecifiersPrintsTheFixturesResolutions(t *testing.T) {
	testrepo.RequireBun(t)
	testrepo.Isolate(t)
	fixture := os.DirFS(specifiersFixture)
	files := map[string]string{}
	err := fs.WalkDir(fixture, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := fs.ReadFile(fixture, p)
		files[p] = string(data)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	dir := testrepo.Init(t, files)

	out := legionCarry("specifiers", "-C", dir)
	if out.code != 0 || out.stderr != "" {
		t.Fatalf("legion-carry specifiers on the fixture:\n%s", out)
	}
	if *update {
		if err := os.WriteFile(specifiersExpected, []byte(out.stdout), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(specifiersExpected)
	if err != nil {
		t.Fatal(err)
	}
	if out.stdout == string(want) {
		return
	}
	got, wantLines := strings.Split(out.stdout, "\n"), strings.Split(string(want), "\n")
	for i := range max(len(got), len(wantLines)) {
		var g, w string
		if i < len(got) {
			g = got[i]
		}
		if i < len(wantLines) {
			w = wantLines[i]
		}
		if g != w {
			t.Fatalf("legion-carry specifiers differs from %s at line %d (go test -run %s -update rewrites it):\ngot:  %s\nwant: %s", specifiersExpected, i+1, t.Name(), g, w)
		}
	}
}

// A file TypeScript cannot parse is one line of its diagnostics, and the command still prints
// every other file's lines before it exits 1; the paths after -- select the files it reads.
func TestSpecifiersPrintsAFileTypeScriptCannotParseAndExits1(t *testing.T) {
	testrepo.RequireBun(t)
	testrepo.Isolate(t)
	dir := testrepo.Init(t, map[string]string{
		"app/bad.ts":  "import { from \"../lib/lib\";\n",
		"app/main.ts": "import { x } from \"../lib/lib\";\n",
		"lib/lib.ts":  "export const x = 1;\n",
	})

	out := legionCarry("specifiers", "-C", dir)
	lines := strings.Split(strings.TrimSuffix(out.stdout, "\n"), "\n")
	if out.code != 1 || out.stderr != "" || len(lines) != 2 ||
		!strings.HasPrefix(lines[0], `{"file":"app/bad.ts","diagnostics":[{"line":1,"message":`) ||
		lines[1] != `{"file":"app/main.ts","form":"import","start":18,"end":30,"text":"\"../lib/lib\"","quote":"\"","value":"../lib/lib","api":"module","tsconfig":"","configErrors":[],"typescript":["lib/lib.ts"],"bun":["lib/lib.ts"],"targets":[{"path":"lib/lib.ts","directory":false}]}` {
		t.Fatalf("legion-carry specifiers with a file TypeScript cannot parse:\n%s", out)
	}

	selected := legionCarry("specifiers", "-C", dir, "HEAD", "--", "app/main.ts")
	if selected.code != 0 || selected.stdout != lines[1]+"\n" {
		t.Fatalf("legion-carry specifiers HEAD -- app/main.ts:\n%s", selected)
	}
}

// A file the specifier pass refuses for another cause than TypeScript's diagnostics is one line
// of the refusal's reason, and the command still prints every other file's lines before it exits
// 1: a file that starts with a UTF-16 byte-order mark, a file whose path is not valid UTF-8 (its
// file holds U+FFFD for the byte, as encoding/json writes it, and the reason names the path), and
// a specifier whose literal holds a byte that is not valid UTF-8.
func TestSpecifiersPrintsAFileThePassRefusesAndExits1(t *testing.T) {
	testrepo.RequireBun(t)
	testrepo.Isolate(t)
	const importer = "import { x } from \"../lib/lib\";\n"
	dir := testrepo.Init(t, map[string]string{
		"app/bom.ts":     "\xff\xfe" + importer,
		"app/caf\xe9.ts": importer,
		"app/literal.ts": "import { x } from \"../lib/lib\xff\";\n",
		"app/main.ts":    importer,
		"lib/lib.ts":     "export const x = 1;\n",
	})

	out := legionCarry("specifiers", "-C", dir, "HEAD", "--", "app")
	want := strings.Join([]string{
		`{"file":"app/bom.ts","refused":"it starts with the UTF-16 byte-order mark FF FE: TypeScript reads it as UTF-16, and the rewrite writes UTF-8 bytes"}`,
		`{"file":"app/caf` + "\uFFFD" + `.ts","refused":"its path \"app/caf\\xe9.ts\" is not valid UTF-8, and TypeScript's and Bun's resolvers take a path as text"}`,
		`{"file":"app/literal.ts","refused":"at line 1, a specifier's literal holds a byte that is not valid UTF-8, which TypeScript reads as U+FFFD"}`,
		`{"file":"app/main.ts","form":"import","start":18,"end":30,"text":"\"../lib/lib\"","quote":"\"","value":"../lib/lib","api":"module","tsconfig":"","configErrors":[],"typescript":["lib/lib.ts"],"bun":["lib/lib.ts"],"targets":[{"path":"lib/lib.ts","directory":false}]}`,
	}, "\n") + "\n"
	if out.code != 1 || out.stderr != "" || out.stdout != want {
		t.Fatalf("legion-carry specifiers with files the pass refuses:\n%s\nwant stdout:\n%s", out, want)
	}
}

// With no bun on PATH the command refuses as every refusal is printed, naming Bun, and prints no
// line.
func TestSpecifiersWithNoBunIsARefusal(t *testing.T) {
	testrepo.Isolate(t)
	dir := testrepo.Init(t, map[string]string{"main.ts": "import \"./lib\";\n", "lib.ts": ""})
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	if err := os.Symlink(git, filepath.Join(bin, "git")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)

	out := legionCarry("specifiers", "-C", dir)
	if out.code != 1 || out.stdout != "" || !strings.Contains(out.stderr, "legion-carry: REFUSED [no-bun]: bun: ") || !strings.Contains(out.stderr, "\nNext: ") {
		t.Fatalf("legion-carry specifiers with no bun on PATH:\n%s", out)
	}
}
