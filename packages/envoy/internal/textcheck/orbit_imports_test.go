package textcheck

import (
	"fmt"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
)

func TestOnlyTheBusImportsOrbit(t *testing.T) {
	t.Parallel()
	const orbit = "github.com/synadia-io/orbit.go"
	const bus = "packages/envoy/internal/bus/"
	root := testcheckout.In(t, "../../../..")
	files := token.NewFileSet()
	read := 0
	err := filepath.WalkDir(root, func(at string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			name := entry.Name()
			if at != root && (name == "node_modules" || name == ".git" || name == ".jj" || strings.HasPrefix(name, "bazel-")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(entry.Name(), ".go") {
			return nil
		}
		rel, err := filepath.Rel(root, at)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		file, err := parser.ParseFile(files, at, nil, parser.ImportsOnly)
		if err != nil {
			return fmt.Errorf("parse imports in %s: %w", rel, err)
		}
		read++
		for _, spec := range file.Imports {
			importPath, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				return fmt.Errorf("unquote import in %s: %w", rel, err)
			}
			if (importPath == orbit || strings.HasPrefix(importPath, orbit+"/")) && !strings.HasPrefix(rel, bus) {
				t.Errorf("%s imports %q outside %s", rel, importPath, bus)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("read the Go files under %s: %v", root, err)
	}
	if read == 0 {
		t.Fatalf("read no Go file under %s: the check cannot see the repository", root)
	}
}
