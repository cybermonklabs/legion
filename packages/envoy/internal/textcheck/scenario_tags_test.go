package textcheck

import (
	"go/build/constraint"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// scenarioTags are the build tags that cmd/dispatch's two-build scenarios build this module's
// servers and broker under (cmd/dispatch/BUILD.bazel's _TWOBUILD_GOTAGS and _BASEBUILD_GOTAGS, and
// cmd/cipherd's cipherd_twobuild), so that those binaries share their inner test's compiles.
var scenarioTags = []string{"basebuild", "twobuild"}

// A binary built under a scenario tag is the binary production runs only while every file it
// compiles is a file that a build without the tag compiles too. So only a test file may have a
// build constraint that names one, negated or not. Each other file that names one fails here.
func TestOnlyATestFileNamesATwoBuildScenarioTag(t *testing.T) {
	t.Parallel()
	found, err := scenarioTagFiles(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range found {
		t.Errorf("%s: its build constraint names %s, which only a test file may name: the two-build scenarios build the servers and the broker under it (cmd/dispatch/BUILD.bazel), and a file that is no test and names it makes them differ from the binaries production runs", file.path, strings.Join(file.tags, " and "))
	}
}

func TestTheScenarioTagRuleFindsEachConstraintThatNamesATag(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	for path, text := range map[string]string{
		"a/plain.go":         "//go:build twobuild\n\npackage a\n",
		"a/negated.go":       "//go:build !basebuild\n\npackage a\n",
		"a/expression.go":    "// A file with a doc comment first.\n\n//go:build linux && (x || twobuild)\n\npackage a\n",
		"a/legacy.go":        "// +build twobuild\n\npackage a\n",
		"a/both.go":          "//go:build basebuild && twobuild\n\npackage a\n",
		"a/scenario_test.go": "//go:build twobuild\n\npackage a\n",
		"a/other.go":         "//go:build twobuildx || testhooks\n\npackage a\n",
		"a/block.go":         "/*\n//go:build twobuild\n*/\n\npackage a\n",
		"a/after.go":         "package a\n\n//go:build twobuild\n",
		"a/prose.go":         "// The twobuild scenarios read this package.\npackage a\n",
		"a/testdata/t.go":    "//go:build twobuild\n\npackage t\n",
		"a/_skip/s.go":       "//go:build twobuild\n\npackage s\n",
		"a/.hidden/h.go":     "//go:build twobuild\n\npackage h\n",
	} {
		full := filepath.Join(root, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	found, err := scenarioTagFiles(root)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, file := range found {
		got = append(got, file.path+" "+strings.Join(file.tags, ","))
	}
	want := []string{
		"a/both.go basebuild,twobuild",
		"a/expression.go twobuild",
		"a/legacy.go twobuild",
		"a/negated.go basebuild",
		"a/plain.go twobuild",
	}
	if !slices.Equal(got, want) {
		t.Errorf("the rule found\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// scenarioTagFile is a file that is no test and has a build constraint naming scenario tags.
type scenarioTagFile struct {
	path string
	tags []string
}

// scenarioTagFiles walks the Go files below root that the go command reads, as it skips a
// testdata directory and one whose name starts with a dot or an underscore, and answers each that
// is no test and whose build constraint, in a //go:build line or a legacy // +build line of the
// file's header, names a scenario tag. Paths are relative to root, with slashes.
func scenarioTagFiles(root string) ([]scenarioTagFile, error) {
	var found []scenarioTagFile
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := entry.Name()
		if entry.IsDir() {
			if path != root && (name == "testdata" || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		tags, err := constraintScenarioTags(path)
		if err != nil || len(tags) == 0 {
			return err
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		found = append(found, scenarioTagFile{path: filepath.ToSlash(relative), tags: tags})
		return nil
	})
	return found, err
}

// constraintScenarioTags answers the scenario tags that the build constraint lines of the Go file
// at path name: its line comments before the package clause, as the go command reads them.
func constraintScenarioTags(path string) ([]string, error) {
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.PackageClauseOnly|parser.ParseComments)
	if err != nil {
		return nil, err
	}
	var tags []string
	for _, group := range file.Comments {
		if group.Pos() >= file.Package {
			break
		}
		for _, comment := range group.List {
			line := comment.Text
			if !constraint.IsGoBuild(line) && !constraint.IsPlusBuild(line) {
				continue
			}
			expression, err := constraint.Parse(line)
			if err != nil {
				return nil, err
			}
			for _, tag := range constraintTags(expression) {
				if slices.Contains(scenarioTags, tag) && !slices.Contains(tags, tag) {
					tags = append(tags, tag)
				}
			}
		}
	}
	slices.Sort(tags)
	return tags, nil
}

// constraintTags answers every tag a build constraint expression names, at any depth: Expr.Eval
// stops at the first operand that decides an && or an ||.
func constraintTags(expression constraint.Expr) []string {
	switch expression := expression.(type) {
	case *constraint.TagExpr:
		return []string{expression.Tag}
	case *constraint.NotExpr:
		return constraintTags(expression.X)
	case *constraint.AndExpr:
		return append(constraintTags(expression.X), constraintTags(expression.Y)...)
	case *constraint.OrExpr:
		return append(constraintTags(expression.X), constraintTags(expression.Y)...)
	}
	return nil
}
