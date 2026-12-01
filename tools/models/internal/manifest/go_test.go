package manifest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGoParallelMustBePositiveInteger(t *testing.T) {
	for _, value := range []any{0, -1, true, "16", 1.5, nil, 16} {
		f := newFixture(t)
		test := f.addGo(f.model, "replay")
		addComparison(f.model, "agrees", "replay")
		test["parallel"] = value
		if value == 16 {
			if got := f.load().Models()[0].GoTests[0].Parallel; got != 16 {
				t.Fatalf("decoded subtest parallelism = %d, want 16", got)
			}
		} else {
			f.refused("go_tests[0].parallel", "expected a positive integer")
		}
	}
}

func TestDerivedReadsIncludeReplacementAndWorkspaceInputs(t *testing.T) {
	f := newFixture(t)
	test := f.addGo(f.model, "replay")
	test["module"] = "products/app"
	test["package"] = "checks"
	f.write("products/app/go.mod", "module example.com/app\ngo 1.23\nreplace example.com/lib => ../lib\n")
	f.write("products/app/checks/check_test.go", "package checks\n")
	f.write("products/lib/go.mod", "module example.com/lib\ngo 1.23\n")
	f.write("products/lib/lib.go", "package lib\n")
	f.save()
	got, err := DerivedReads(f.root)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"go.work", "go.work.sum", "products/lib/**"} {
		if !strings.Contains("\n"+got, "\n"+path+"\n") {
			t.Errorf("missing %s in:\n%s", path, got)
		}
	}
}

func TestDerivedReadsIncludeReplacementSymlinkChain(t *testing.T) {
	f := newFixture(t)
	test := f.addGo(f.model, "replay")
	test["module"], test["package"] = "products/app", "checks"
	f.write("products/app/go.mod", "module example.com/app\ngo 1.23\nreplace example.com/lib => ../linkedlib\n")
	f.write("products/app/checks/check_test.go", "package checks\n")
	f.write("products/lib/go.mod", "module example.com/lib\ngo 1.23\n")
	if err := os.Symlink("lib", filepath.Join(f.root, "products/choice")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("choice", filepath.Join(f.root, "products/linkedlib")); err != nil {
		t.Fatal(err)
	}
	f.save()
	got, err := DerivedReads(f.root)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"products/choice", "products/linkedlib", "products/lib/**"} {
		if !strings.Contains("\n"+got, "\n"+path+"\n") {
			t.Errorf("replacement path %s missing from read inputs:\n%s", path, got)
		}
	}
}
