package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
)

var (
	docLine  = regexp.MustCompile(`(?:^|[\s"'=(,:\[{])(?:\.{1,2}/)*(?:skills|docs)(?:/|$|[\s"'),\]}])`)
	docLabel = regexp.MustCompile(`//(?:skills|docs)(?:[/:"]|$)|//:(?:skills|docs)/`)
)

func namesDocPath(value string) bool {
	for {
		trimmed := strings.TrimPrefix(strings.TrimPrefix(value, "./"), "../")
		if trimmed == value {
			break
		}
		value = trimmed
	}
	for _, dir := range []string{"skills", "docs"} {
		if value == dir || strings.HasPrefix(value, dir+"/") {
			return true
		}
	}
	return false
}

func goTestDocPaths(fset *token.FileSet, name string, source []byte) ([]string, error) {
	file, err := parser.ParseFile(fset, name, source, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	tags := map[*ast.BasicLit]bool{}
	ast.Inspect(file, func(node ast.Node) bool {
		if field, ok := node.(*ast.Field); ok && field.Tag != nil {
			tags[field.Tag] = true
		}
		return true
	})
	var found []string
	ast.Inspect(file, func(node ast.Node) bool {
		literal, ok := node.(*ast.BasicLit)
		if !ok || literal.Kind != token.STRING || tags[literal] {
			return true
		}
		if value, err := strconv.Unquote(literal.Value); err == nil && namesDocPath(value) {
			found = append(found, fset.Position(literal.Pos()).String()+": "+literal.Value)
		}
		return true
	})
	return found, nil
}

func lineDocPaths(name string, source []byte, pattern *regexp.Regexp) []string {
	var found []string
	for i, line := range strings.Split(string(source), "\n") {
		if pattern.MatchString(line) {
			found = append(found, name+":"+strconv.Itoa(i+1)+": "+strings.TrimSpace(line))
		}
	}
	return found
}

// TestDispatchTestsReadNoSkillsOrDocs is finding answer F-clis-005: no test of the dispatch command
// reads a file under skills/ or docs/. It reads each Go test file, each testdata file and each
// BUILD.bazel of the packages under internal/dispatchcli and dispatchclient, and fails on a Go
// string, a testdata line or a Bazel label that names a path under skills/ or docs/ (a string
// that is skills or docs, or starts with them after ./ and ../). Under Bazel the test reads the
// all_files of those packages that its data declares, and fails UNKNOWN when a package that
// dispatch links under internal/dispatchcli has no BUILD.bazel there. It skips its own file, whose
// readers name the two directories. A control runs the three readers over a test, a script line
// and a label that do name such paths.
func TestDispatchTestsReadNoSkillsOrDocs(t *testing.T) {
	fset := token.NewFileSet()
	control, err := goTestDocPaths(fset, "control_test.go", []byte("package x\nimport \"os\"\nvar _, _ = os.ReadFile(\"../../../../skills/dispatch/SKILL.md\")\nvar _ = []string{\"docs\", \"site\"}\n"))
	if err != nil || len(control) != 2 ||
		len(lineDocPaths("script.txtar", []byte("exec cat ../../docs/site/for-agents.md\n"), docLine)) != 1 ||
		len(lineDocPaths("BUILD.bazel", []byte("    data = [\"//skills/dispatch:files\", \"//:docs/x.md\"],\n"), docLabel)) != 1 ||
		len(lineDocPaths("script.txtar", []byte("stdout 'https://example.com/docs/x'\n"), docLine)) != 0 {
		t.Fatalf("control: the readers did not find exactly the planted paths (%v, %v): UNKNOWN", control, err)
	}

	module := filepath.Join(testcheckout.Dir(t), "..", "..", "..")
	read := map[string]bool{}
	tests := 0
	for _, tree := range []string{"internal/dispatchcli", "dispatchclient"} {
		err := filepath.WalkDir(filepath.Join(module, tree), func(name string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() {
				return err
			}
			rel, err := filepath.Rel(module, name)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)
			if rel == "internal/dispatchcli/dispatchmain/docfiles_test.go" {
				return nil
			}
			inTestdata := strings.Contains("/"+rel, "/testdata/")
			base := entry.Name()
			if !inTestdata && base != "BUILD.bazel" && !strings.HasSuffix(base, "_test.go") {
				return nil
			}
			source, err := os.ReadFile(name)
			if err != nil {
				return err
			}
			var found []string
			switch {
			case base == "BUILD.bazel":
				read[filepath.ToSlash(filepath.Dir(rel))] = true
				found = lineDocPaths(rel, source, docLabel)
			case strings.HasSuffix(base, ".go") && !inTestdata:
				tests++
				if found, err = goTestDocPaths(fset, rel, source); err != nil {
					return err
				}
			default:
				found = lineDocPaths(rel, source, docLine)
			}
			for _, path := range found {
				t.Errorf("%s names a path under skills/ or docs/", path)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("read %s: %v: UNKNOWN", tree, err)
		}
	}
	if tests == 0 {
		t.Fatal("the walk found no Go test file: UNKNOWN")
	}
	for _, pkg := range goListDeps(t, ".") {
		if !isUnder(pkg.ImportPath, dispatchcliPath) {
			continue
		}
		dir := strings.TrimPrefix(pkg.ImportPath, envoyModule+"/")
		if !read[dir] {
			t.Errorf("dispatch links %s, and the test read no %s/BUILD.bazel: name //packages/envoy/%s:all_files in its data: UNKNOWN", pkg.ImportPath, dir, dir)
		}
	}
	if !read["dispatchclient"] {
		t.Error("the test read no dispatchclient/BUILD.bazel: name //packages/envoy/dispatchclient:all_files in its data: UNKNOWN")
	}
}
