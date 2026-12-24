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

func skeleton(src []byte) []byte {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "", src, parser.ImportsOnly|parser.ParseComments)
	if err != nil {
		return src
	}
	end := f.Name.End()
	if len(f.Decls) > 0 {
		end = f.Decls[len(f.Decls)-1].End()
	}
	cut := fset.Position(end).Offset
	return append(append([]byte{}, src[:cut]...), '\n')
}
