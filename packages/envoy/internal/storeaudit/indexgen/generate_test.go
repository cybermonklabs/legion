package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/storeaudit/instrument"
	register "github.com/sjawhar/envoy/internal/storesites"
)

func writeInput(t *testing.T, root, path, contents string) string {
	t.Helper()
	name := filepath.Join(root, filepath.FromSlash(path))
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(contents), 0o644); err != nil {
		t.Fatal(err)
	}
	return name
}

func TestDeclaredInputsBindDirectoryMembershipAndBytes(t *testing.T) {
	root := t.TempDir()
	writeInput(t, root, "tree/one.go", "package one\n")
	files := []declaredFile{{Path: "sources", File: "tree"}}
	before, err := declaredInputs(root, files)
	if err != nil {
		t.Fatal(err)
	}
	if len(before) != 1 || before[0].Path != "sources/one.go" {
		t.Fatalf("directory inputs = %+v", before)
	}
	writeInput(t, root, "tree/one.go", "package changed\n")
	changed, err := declaredInputs(root, files)
	if err != nil {
		t.Fatal(err)
	}
	if before[0].SHA256 == changed[0].SHA256 {
		t.Fatal("changed source retained its input digest")
	}
	writeInput(t, root, "tree/two.go", "package two\n")
	added, err := declaredInputs(root, files)
	if err != nil {
		t.Fatal(err)
	}
	if len(added) != 2 || added[1].Path != "sources/two.go" {
		t.Fatalf("added source absent from directory inputs: %+v", added)
	}
	if files[0].File != "tree" || files[0].Path != "sources" {
		t.Fatalf("hashing changed its caller's declarations: %+v", files)
	}
}

func TestDeclaredInputsRejectDuplicateLogicalPaths(t *testing.T) {
	root := t.TempDir()
	writeInput(t, root, "one", "one")
	writeInput(t, root, "two", "two")
	_, err := declaredInputs(root, []declaredFile{{Path: "same", File: "one"}, {Path: "same", File: "two"}})
	if err == nil {
		t.Fatal("different files accepted under one input identity")
	}
}

func TestGeneratedSourcesRefuseOmittedSelectedFile(t *testing.T) {
	root := t.TempDir()
	writeInput(t, root, "selected/live.go", "package selected\n")
	output := &instrument.Output{Files: []instrument.File{{Path: "selected/storeaudit_generated.go", Data: []byte("package selected\n")}}}
	err := completeGeneratedSources(root, generationConfig{Sources: []string{"selected/live.go"}, Packages: []string{"selected"}}, output)
	if err == nil || !strings.Contains(err.Error(), "omitted selected source") {
		t.Fatalf("omitted selected source = %v", err)
	}
}

func TestGeneratedSourcesRefuseUndeclaredPackageAndUnsafePath(t *testing.T) {
	for _, path := range []string{"other/live.go", "../escape.go", "/absolute.go"} {
		t.Run(path, func(t *testing.T) {
			output := &instrument.Output{Files: []instrument.File{{Path: path, Data: []byte("package other\n")}}}
			if err := completeGeneratedSources(t.TempDir(), generationConfig{Packages: []string{"selected"}}, output); err == nil {
				t.Fatal("accepted output outside the declared package population")
			}
		})
	}
}

func TestTransformedInputsRequireOriginalDeclaredBytes(t *testing.T) {
	index := &register.Index{Inputs: []register.Input{{Path: "selected/live.go", SHA256: "original"}}}
	if err := verifyTransformedInputs(index, index.Inputs); err != nil {
		t.Fatal(err)
	}
	for _, inputs := range [][]register.Input{
		{{Path: "selected/live.go", SHA256: "substituted"}},
		{{Path: "selected/undeclared.go", SHA256: "original"}},
	} {
		if err := verifyTransformedInputs(index, inputs); err == nil {
			t.Fatal("accepted transformed input with no matching original declaration")
		}
	}
}

func TestDeclaredInputsFollowDeclaredDirectoryRoot(t *testing.T) {
	root := t.TempDir()
	writeInput(t, root, "actual/source.go", "package source\n")
	if err := os.Symlink(filepath.Join(root, "actual"), filepath.Join(root, "declared")); err != nil {
		t.Fatal(err)
	}
	inputs, err := declaredInputs(root, []declaredFile{{Path: "sdk", File: "declared"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(inputs) != 1 || inputs[0].Path != "sdk/source.go" {
		t.Fatalf("declared tree input = %+v", inputs)
	}
}
