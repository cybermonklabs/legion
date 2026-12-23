package main

import (
	"os"
	"path/filepath"
	"testing"
)

// skeleton keeps what the go command reads to load a file's imports (the build constraint, the
// package clause, every import and a cgo preamble) and drops the rest, so an edit below the imports
// leaves the skeleton as it was.
func TestSkeleton(t *testing.T) {
	for _, tc := range []struct {
		name, src, want string
	}{
		{
			name: "imports",
			src:  "//go:build linux\n\n// Package a does a.\npackage a\n\nimport (\n\t\"fmt\"\n\tx \"example.com/x\"\n)\n\nimport \"os\"\n\nfunc F() { fmt.Println(x.Y, os.Args) }\n",
			want: "//go:build linux\n\n// Package a does a.\npackage a\n\nimport (\n\t\"fmt\"\n\tx \"example.com/x\"\n)\n\nimport \"os\"\n",
		},
		{
			name: "no imports",
			src:  "package a // the clause\n\nconst C = 1\n",
			want: "package a\n",
		},
		{
			name: "cgo preamble",
			src:  "package a\n\n// #include <stdio.h>\nimport \"C\"\n\nvar _ = C.int(0)\n",
			want: "package a\n\n// #include <stdio.h>\nimport \"C\"\n",
		},
		{
			name: "an embed directive below the imports is dropped",
			src:  "package a\n\nimport _ \"embed\"\n\n//go:embed data.txt\nvar data string\n",
			want: "package a\n\nimport _ \"embed\"\n",
		},
		{
			name: "a file that does not parse to its imports is kept whole",
			src:  "package a\n\nimport (\n\t\"fmt\"\n",
			want: "package a\n\nimport (\n\t\"fmt\"\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := string(skeleton([]byte(tc.src))); got != tc.want {
				t.Fatalf("skeleton(%q) = %q, want %q", tc.src, got, tc.want)
			}
		})
	}
}

// run writes the skeleton of each .go file and each go.mod whole at its path under out, from
// arguments or from a parameter file, writes no other file, and refuses a path outside out.
func TestRun(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) string {
		path := filepath.Join(dir, "in", name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	const mod = "module example.com/nested\n\ngo 1.27\n"
	goFile := write("a.go", "package a\n\nimport \"fmt\"\n\nfunc F() { fmt.Println() }\n")
	other := write("BUILD.bazel", "go_library()\n")
	nested := write("go.mod", mod)
	pairs := []string{goFile + "=pkg/a/a.go", other + "=pkg/a/BUILD.bazel", nested + "=pkg/a/testdata/m/go.mod"}
	params := write("params", pairs[0]+"\n"+pairs[1]+"\n"+pairs[2]+"\n")
	for _, args := range [][]string{
		append([]string{filepath.Join(dir, "out1")}, pairs...),
		{filepath.Join(dir, "out2"), "@" + params},
	} {
		if err := run(args); err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(filepath.Join(args[0], "pkg", "a", "a.go"))
		if err != nil || string(got) != "package a\n\nimport \"fmt\"\n" {
			t.Fatalf("run %q wrote %q (%v), want the skeleton", args, got, err)
		}
		got, err = os.ReadFile(filepath.Join(args[0], "pkg", "a", "testdata", "m", "go.mod"))
		if err != nil || string(got) != mod {
			t.Fatalf("run %q wrote the go.mod %q (%v), want it whole", args, got, err)
		}
		if _, err := os.Stat(filepath.Join(args[0], "pkg", "a", "BUILD.bazel")); !os.IsNotExist(err) {
			t.Fatalf("run %q wrote a file that is neither Go source nor a go.mod (stat: %v)", args, err)
		}
	}
	if err := run([]string{filepath.Join(dir, "out3"), goFile + "=../escape.go"}); err == nil {
		t.Fatal("run accepted a path outside its output directory")
	}
}
