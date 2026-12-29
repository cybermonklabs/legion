package orbitimports

import (
	"fmt"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/sync/errgroup"
)

func TestOnlyTheBusImportsOrbit(t *testing.T) {
	t.Parallel()
	const orbit = "github.com/synadia-io/orbit.go"
	const busDir = "packages/envoy/internal/bus"
	const root = "../../../.."
	type source struct {
		at, rel   string
		forbidden []string
		err       error
	}
	var sources []source
	walkErr := filepath.WalkDir(root, func(at string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			name := entry.Name()
			if at != root && (name == "node_modules" || name == ".git" || name == ".jj") {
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
		sources = append(sources, source{at: at, rel: rel})
		return nil
	})
	var group errgroup.Group
	group.SetLimit(8)
	for i := range sources {
		group.Go(func() error {
			src := &sources[i]
			file, err := parser.ParseFile(token.NewFileSet(), src.at, nil, parser.ImportsOnly|parser.SkipObjectResolution)
			if err != nil {
				src.err = fmt.Errorf("parse imports in %s: %w", src.rel, err)
				return nil
			}
			for _, spec := range file.Imports {
				importPath, err := strconv.Unquote(spec.Path.Value)
				if err != nil {
					src.err = fmt.Errorf("unquote import in %s: %w", src.rel, err)
					break
				}
				if (importPath == orbit || strings.HasPrefix(importPath, orbit+"/")) && filepath.Dir(src.rel) != busDir {
					src.forbidden = append(src.forbidden, importPath)
				}
			}
			return nil
		})
	}
	_ = group.Wait()
	for _, src := range sources {
		for _, importPath := range src.forbidden {
			t.Errorf("%s imports %q outside %s", src.rel, importPath, busDir)
		}
		if src.err != nil {
			t.Fatalf("read the Go files under %s: %v", root, src.err)
		}
	}
	if walkErr != nil {
		t.Fatalf("read the Go files under %s: %v", root, walkErr)
	}
	if len(sources) == 0 {
		t.Fatalf("read no Go file under %s: the check cannot see the repository", root)
	}
}
