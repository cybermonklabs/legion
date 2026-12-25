package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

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
	pairs := []string{mappingRecord(t, goFile, "pkg/a/a.go"), mappingRecord(t, other, "pkg/a/BUILD.bazel"), mappingRecord(t, nested, "pkg/a/testdata/m/go.mod")}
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
	if err := run([]string{filepath.Join(dir, "out3"), mappingRecord(t, goFile, "../escape.go")}); err == nil {
		t.Fatal("run accepted a path outside its output directory")
	}
}

func TestRunRejectsUnsafePaths(t *testing.T) {
	for _, path := range []string{
		"",
		".",
		"/escape.go",
		"../escape.go",
		"pkg/../../escape.go",
		"pkg/../a.go",
		"pkg/./a.go",
		"pkg//a.go",
		`pkg\a.go`,
		`pkg/..\escape.go`,
		"pkg/",
		"pkg/\x00a.go",
	} {
		t.Run(path, func(t *testing.T) {
			dir := t.TempDir()
			file := filepath.Join(dir, "input.go")
			if err := os.WriteFile(file, []byte("package a\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			out := filepath.Join(dir, "out")
			err := run([]string{out, mappingRecord(t, file, "pkg/valid.go"), mappingRecord(t, file, path)})
			if err == nil {
				t.Fatalf("run accepted unsafe destination %q", path)
			}
			if _, err := os.Stat(out); !os.IsNotExist(err) {
				t.Fatalf("run created output before rejecting %q (stat: %v)", path, err)
			}
		})
	}
}

func TestRunRejectsDestinationCollisions(t *testing.T) {
	for _, paths := range [][]string{
		{"pkg/a.go", "pkg/a.go"},
		{"pkg/a.go", "pkg/a.go/child.go"},
		{"pkg/a.go/child.go", "pkg/a.go"},
		{"pkg/go.mod", "pkg/go.mod"},
		{"pkg/go.mod/nested.go", "pkg/go.mod"},
	} {
		t.Run(paths[0]+"="+paths[1], func(t *testing.T) {
			dir := t.TempDir()
			first, second := filepath.Join(dir, "first.go"), filepath.Join(dir, "second.go")
			if err := os.WriteFile(first, []byte("package first\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(second, []byte("package second\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			out := filepath.Join(dir, "out")
			if err := run([]string{out, mappingRecord(t, first, paths[0]), mappingRecord(t, second, paths[1])}); err == nil {
				t.Fatal("run accepted colliding destinations")
			}
			if _, err := os.Stat(out); !os.IsNotExist(err) {
				t.Fatalf("run created output before rejecting collisions (stat: %v)", err)
			}
		})
	}
}

func TestRunDoesNotOverwrite(t *testing.T) {
	dir := t.TempDir()
	file, out := filepath.Join(dir, "input.go"), filepath.Join(dir, "out")
	if err := os.WriteFile(file, []byte("package replacement\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(out, "pkg"), 0o755); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(out, "pkg", "a.go")
	if err := os.WriteFile(dest, []byte("package original\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{out, mappingRecord(t, file, "pkg/a.go")}); err == nil {
		t.Fatal("run overwrote an existing destination")
	}
	got, err := os.ReadFile(dest)
	if err != nil || string(got) != "package original\n" {
		t.Fatalf("existing destination = %q (%v), want its original contents", got, err)
	}
}

func TestRunPreservesOriginalPaths(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "out")
	var args []string
	files := []struct {
		path, src, want string
	}{
		{"packages/envoy/internal/dispatch/app/node_modules/demo/.hidden.go", "package demo\n\nimport \"fmt\"\n\nvar _ = fmt.Println\n", "package demo\n\nimport \"fmt\"\n"},
		{"packages/envoy/internal/dispatch/app/node_modules/demo/..name.go", "package demo\n\nvar N = 1\n", "package demo\n"},
		{"packages/envoy/internal/dispatch/app/node_modules/demo/demo_test.go", "package demo_test\n\nimport \"testing\"\n\nfunc TestDemo(t *testing.T) {}\n", "package demo_test\n\nimport \"testing\"\n"},
		{"packages/envoy/internal/dispatch/app/node_modules/demo/nested/go.mod", "module example.com/nested\n\ngo 1.27\n", "module example.com/nested\n\ngo 1.27\n"},
		{"packages/envoy/internal/dispatch/app/node_modules/demo/nested/.dir/code.go", "package code\n\nvar N = 1\n", "package code\n"},
	}
	for _, file := range files {
		source := filepath.Join(dir, "external", "inventory", filepath.FromSlash(file.path))
		if err := os.MkdirAll(filepath.Dir(source), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(source, []byte(file.src), 0o644); err != nil {
			t.Fatal(err)
		}
		args = append(args, mappingRecord(t, source, file.path))
	}
	if err := run(append([]string{out}, args...)); err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		got, err := os.ReadFile(filepath.Join(out, filepath.FromSlash(file.path)))
		if err != nil || string(got) != file.want {
			t.Errorf("original destination %s = %q (%v), want %q", file.path, got, err, file.want)
		}
	}
	if _, err := os.Stat(filepath.Join(out, "external")); !os.IsNotExist(err) {
		t.Fatalf("run retained the external repository prefix (stat: %v)", err)
	}
}

func mappingRecord(t *testing.T, source, destination string) string {
	t.Helper()
	record, err := json.Marshal([2]string{source, destination})
	if err != nil {
		t.Fatal(err)
	}
	return string(record)
}

func TestRunPreservesMappingNames(t *testing.T) {
	for _, name := range []string{
		"safe.go=bad.go",
		"safe.go bad.go",
		"safe.go\tbad.go",
		"safe.go\nbad.go",
		"safe.go=bad name\twith\nline.go",
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			in := filepath.Join(dir, "in")
			if err := os.MkdirAll(in, 0o755); err != nil {
				t.Fatal(err)
			}
			const root = "packages/envoy/internal/dispatch/app/node_modules/demo/"
			files := []struct {
				name, body, want string
			}{
				{"safe.go", "package demo\n\nimport \"strings\"\n\nvar _ = strings.TrimSpace\n", "package demo\n\nimport \"strings\"\n"},
				{name, "package demo\n\nimport \"net/http\"\n\nvar _ = http.Get\n", "package demo\n\nimport \"net/http\"\n"},
			}
			var records []string
			for _, file := range files {
				source := filepath.Join(in, file.name)
				if err := os.WriteFile(source, []byte(file.body), 0o644); err != nil {
					t.Fatal(err)
				}
				records = append(records, mappingRecord(t, source, root+file.name))
			}
			params := filepath.Join(dir, "file list=\t\n.params")
			if err := os.WriteFile(params, []byte(strings.Join(records, "\n")+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			for _, mode := range []string{"direct", "params"} {
				t.Run(mode, func(t *testing.T) {
					out := filepath.Join(dir, mode)
					args := append([]string{out}, records...)
					if mode == "params" {
						args = []string{out, "@" + params}
					}
					if err := run(args); err != nil {
						t.Fatal(err)
					}
					for _, file := range files {
						got, err := os.ReadFile(filepath.Join(out, filepath.FromSlash(root+file.name)))
						if err != nil || string(got) != file.want {
							t.Errorf("destination %q = %q (%v), want %q", root+file.name, got, err, file.want)
						}
					}
				})
			}
		})
	}
}

func TestRunRejectsMalformedRecords(t *testing.T) {
	for _, record := range []string{
		"source.go=pkg/a.go",
		`"source.go=pkg/a.go"`,
		"{",
		"null",
		"[]",
		`["source.go"]`,
		`["source.go", "pkg/a.go", "extra"]`,
		`[1, "pkg/a.go"]`,
		`["source.go", false]`,
		`[null, "pkg/a.go"]`,
		`["source.go", null]`,
		`["", "pkg/a.go"]`,
		`{"source":"source.go","destination":"pkg/a.go"}`,
		`["source.go", "pkg/a.go"`,
		`["source.go", "pkg/a.go"] trailing`,
	} {
		t.Run(record, func(t *testing.T) {
			dir := t.TempDir()
			source := filepath.Join(dir, "input.go")
			if err := os.WriteFile(source, []byte("package valid\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			valid := mappingRecord(t, source, "pkg/valid.go")
			params := filepath.Join(dir, "params")
			if err := os.WriteFile(params, []byte(valid+"\n"+record+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			for _, mode := range []string{"direct", "params"} {
				t.Run(mode, func(t *testing.T) {
					out := filepath.Join(dir, "out-"+mode)
					args := []string{out, valid, record}
					if mode == "params" {
						args = []string{out, "@" + params}
					}
					if err := run(args); err == nil {
						t.Fatal("run accepted a malformed mapping record")
					}
					if _, err := os.Stat(out); !os.IsNotExist(err) {
						t.Fatalf("run created output before rejecting malformed mappings (stat: %v)", err)
					}
				})
			}
		})
	}
}

func TestRunLargeParameterRecord(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "input.go")
	if err := os.WriteFile(source, []byte("package input\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	params := filepath.Join(dir, "params")
	record := strings.Repeat(" ", 70<<10) + mappingRecord(t, source, "pkg/input.go") + "\n"
	if err := os.WriteFile(params, []byte(record), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "out")
	if err := run([]string{out, "@" + params}); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(out, "pkg", "input.go"))
	if err != nil || string(got) != "package input\n" {
		t.Fatalf("large parameter record wrote %q (%v), want the skeleton", got, err)
	}
}
