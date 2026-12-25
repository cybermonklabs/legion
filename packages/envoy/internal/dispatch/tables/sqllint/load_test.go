package sqllint

import (
	"go/token"
	"maps"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
	"github.com/sjawhar/envoy/internal/dispatch/tables/sqlsites"
	"github.com/sjawhar/envoy/testcheckout"
)

func TestLint(t *testing.T) {
	start := time.Now()
	srcdir := os.Getenv("TEST_SRCDIR")
	root := filepath.Join(testcheckout.Dir(t), "../../../../../..")

	var (
		census *Census
		err    error
	)
	if manifest := os.Getenv("SQLLINT_EXPORTS"); srcdir != "" && manifest != "" {
		set, err := tables.Load(os.DirFS(root))
		if err != nil {
			t.Fatal(err)
		}
		if len(set.ModuleClaims()) == 0 {
			t.Fatalf("the module notes below %s claim nothing", root)
		}
		fset := token.NewFileSet()
		imports, err := sqlsites.ExportImporter(srcdir, manifest, fset)
		if err != nil {
			t.Fatal(err)
		}
		census, err = load(root, set, fset, imports)
		if err != nil {
			t.Fatal(err)
		}
	} else {
		census, err = loadCheckout(t.Context(), root)
		if err != nil {
			t.Fatal(err)
		}
	}
	scope := map[string]bool{}
	for _, file := range census.Files {
		scope[path.Dir(file)] = true
	}
	for _, dir := range slices.Sorted(maps.Keys(scope)) {
		t.Logf("read package %s", dir)
	}

	if census.Packages == 0 || len(census.Files) == 0 {
		t.Fatalf("the run read %d packages and %d files", census.Packages, len(census.Files))
	}
	if !slices.ContainsFunc(census.Files, func(name string) bool { return path.Dir(name) == "packages/envoy/going/eval" }) {
		t.Error("the run did not type-check packages/envoy/going/eval")
	}
	for _, required := range []string{
		"packages/envoy/internal/cistore/marks.go",
		"packages/envoy/internal/cistore/reader.go",
		"packages/envoy/internal/cistore/verify_watch.go",
	} {
		if !slices.Contains(census.Files, required) {
			t.Errorf("the run did not type-check %s", required)
		}
	}

	head, err := readLists(census.Repo)
	if err != nil {
		t.Fatal(err)
	}
	var b *base
	if rel := os.Getenv("SQLLINT_BASE_STATE"); rel != "" {
		sourceRel := os.Getenv("SQLLINT_SOURCE_BASE_STATE")
		sourcePath := ""
		if sourceRel != "" {
			sourcePath = filepath.Join(srcdir, sourceRel)
		}
		b, err = readBase(filepath.Join(srcdir, rel), sourcePath, os.Getenv("LEGION_BASE_REQUIRED") == "1")
		if err != nil {
			t.Fatal(err)
		}
	} else if os.Getenv("LEGION_BASE_REQUIRED") == "1" {
		t.Fatal("SQLLINT_BASE_STATE is unset while LEGION_BASE_REQUIRED=1")
	}
	var numbers []int
	if rel := os.Getenv("DISPATCH_CHANGE_PULL_REQUESTS"); rel != "" {
		numbers, err = readNumbers(filepath.Join(srcdir, rel))
		if err != nil {
			t.Fatal(err)
		}
	}

	refusals := judge{census: census, head: head, base: b, numbers: numbers}.refusals()
	lines, rules := 0, map[string]int{}
	for _, list := range census.Lists {
		for key := range list {
			lines++
			rules[key.Rule]++
		}
	}
	var usage syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &usage); err == nil {
		t.Logf("cpu user=%.2fs system=%.2fs GOMAXPROCS=%d maxrss=%d MiB",
			time.Duration(usage.Utime.Nano()).Seconds(), time.Duration(usage.Stime.Nano()).Seconds(), runtime.GOMAXPROCS(0), usage.Maxrss>>10)
	}
	t.Logf("modules=%d packages=%d files=%d files outside Linux=%d SQL sites=%d lines=%d by rule=%v time=%s",
		len(census.Set.Modules), census.Packages, len(census.Files), census.OtherBuilds, census.SQLSites, lines, rules, time.Since(start).Round(time.Millisecond))
	for _, refusal := range refusals {
		t.Error(refusal)
	}
}
