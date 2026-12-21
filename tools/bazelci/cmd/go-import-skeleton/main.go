// Command go-import-skeleton writes the import skeleton of a Go source tree: each .go file cut
// after its import declarations, so it holds what the go command reads to load a package's imports
// (the build constraints and other comments above the package clause, the package clause, the
// imports, and a cgo preamble) and nothing a change to a function body touches, and each go.mod
// whole, since a nested module's go.mod marks where its parent module's packages end.
//
// A go command whose module downloads and requirement edits depend only on which packages import
// which (go work sync and go mod tidy, .github/scripts/check-go-work-sum.sh) reads the skeleton as
// it reads the tree, so a Bazel target that runs one takes the skeleton in place of the tree, and
// an edit that changes no import leaves its key, and its cached result, as they were.
//
// Usage:
//
//	go-import-skeleton <out> <file>=<path>...
//	go-import-skeleton <out> @<params>
//
// Each <file> is written to <out>/<path>: a .go file as its skeleton, or whole where it does not
// parse up to its imports (the go command then reports the same error for both), and a go.mod
// whole. Other files are not written. @<params> names a file of <file>=<path> arguments, one a
// line, as a Bazel action's parameter file passes them.
package main

import (
	"fmt"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "go-import-skeleton:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) < 1 {
		return fmt.Errorf("usage: go-import-skeleton <out> <file>=<path>... | @<params>")
	}
	out, files := args[0], args[1:]
	if len(files) == 1 && strings.HasPrefix(files[0], "@") {
		params, err := os.ReadFile(strings.TrimPrefix(files[0], "@"))
		if err != nil {
			return err
		}
		files = strings.Fields(string(params))
	}
	for _, arg := range files {
		file, path, ok := strings.Cut(arg, "=")
		if !ok || file == "" || path == "" || filepath.IsAbs(path) || strings.HasPrefix(filepath.Clean(path), "..") {
			return fmt.Errorf("argument %q is no <file>=<relative path>", arg)
		}
		isGo, isMod := strings.HasSuffix(path, ".go"), filepath.Base(path) == "go.mod"
		if !isGo && !isMod {
			continue
		}
		src, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		if isGo {
			src = skeleton(src)
		}
		dest := filepath.Join(out, path)
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(dest, src, 0o644); err != nil {
			return err
		}
	}
	return nil
}

// skeleton is src cut after its last import declaration, or after its package clause where it
// imports nothing, with a final newline; src whole where it does not parse that far.
func skeleton(src []byte) []byte {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "", src, parser.ImportsOnly|parser.ParseComments)
	if err != nil {
		return src
	}
	end := f.Name.End()
	if len(f.Decls) > 0 {
		// In ImportsOnly mode the file's declarations are its import declarations alone.
		end = f.Decls[len(f.Decls)-1].End()
	}
	cut := fset.Position(end).Offset
	return append(append([]byte{}, src[:cut]...), '\n')
}
