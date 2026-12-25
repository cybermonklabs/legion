package main

import (
	"encoding/json"
	"fmt"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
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
		return fmt.Errorf("usage: go-import-skeleton <out> '[\"source\", \"destination\"]'... | @<params>")
	}
	out, files := args[0], args[1:]
	var input io.Reader
	if len(files) == 1 && strings.HasPrefix(files[0], "@") {
		params, err := os.Open(strings.TrimPrefix(files[0], "@"))
		if err != nil {
			return err
		}
		defer params.Close()
		input = params
	} else {
		input = strings.NewReader(strings.Join(files, "\n"))
	}
	type mapping struct {
		file, path string
	}
	mappings := make([]mapping, 0, len(files))
	destinations := make(map[string]string, len(files))
	directories := make(map[string]bool)
	decoder := json.NewDecoder(input)
	for {
		var pair []string
		if err := decoder.Decode(&pair); err == io.EOF {
			break
		} else if err != nil {
			return fmt.Errorf("decode source mapping: %w", err)
		}
		if len(pair) != 2 {
			return fmt.Errorf("source mapping must be a JSON array of two strings")
		}
		file, path := pair[0], pair[1]
		if file == "" || path == "." || !fs.ValidPath(path) || strings.ContainsAny(path, "\\\x00") {
			return fmt.Errorf("mapping %q needs a nonempty source and a normalized relative destination", pair)
		}
		isGo, isMod := strings.HasSuffix(path, ".go"), strings.HasSuffix(path, "/go.mod") || path == "go.mod"
		if !isGo && !isMod {
			continue
		}
		if previous, exists := destinations[path]; exists {
			return fmt.Errorf("destination %q is repeated by %q and %q", path, previous, file)
		}
		if directories[path] {
			return fmt.Errorf("destination %q collides with an output directory", path)
		}
		for i := strings.LastIndexByte(path, '/'); i >= 0; i = strings.LastIndexByte(path[:i], '/') {
			parent := path[:i]
			if _, exists := destinations[parent]; exists {
				return fmt.Errorf("destination %q collides with output file %q", path, parent)
			}
			directories[parent] = true
		}
		destinations[path] = file
		mappings = append(mappings, mapping{file, path})
	}
	for _, mapping := range mappings {
		file, path := mapping.file, mapping.path
		src, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		if strings.HasSuffix(path, ".go") {
			src = skeleton(src)
		}
		dest := filepath.Join(out, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			return err
		}
		output, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err != nil {
			return err
		}
		_, writeErr := output.Write(src)
		closeErr := output.Close()
		if writeErr != nil {
			return writeErr
		}
		if closeErr != nil {
			return closeErr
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
