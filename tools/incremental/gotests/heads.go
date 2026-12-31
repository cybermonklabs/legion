package main

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// heads answers for the test files in the directory of a package that a test imports, which go test does not compile. The go command
// reads them all the same, as far as their imports, and builds nothing that imports the package where it can't take one of them in
// (Context.Import in go/build). What they import is nothing to it, and it does not see what comes after that.
func heads(root, dir string) full {
	rests, parts := []question{{kind: "dir", of: dir}}, []string{}
	for _, name := range testFiles(root, dir) {
		file := filepath.Join(dir, name)
		rests, parts = append(rests, question{kind: "file", of: file}), append(parts, name, headOf(under(root, file)))
	}
	return full{Answer: digest(parts...), RestsOn: rests, Complete: true}
}

// testFiles are the names of the test files in a directory that the go command reads.
func testFiles(root, dir string) (names []string) {
	entries, _ := os.ReadDir(under(root, dir))
	for _, one := range entries {
		if name := one.Name(); strings.HasSuffix(name, "_test.go") && !strings.HasPrefix(name, "_") && !strings.HasPrefix(name, ".") && !one.IsDir() {
			names = append(names, name)
		}
	}
	return names
}

// headOf is what the go command takes from a test file of a package that is only imported: the package, the constraints of its build, and
// whether it wants C, which no test file may. A file of which that is not all it reads stands here whole.
func headOf(file string) string {
	src, err := os.ReadFile(file)
	if err != nil {
		return "it can't be read"
	}
	read, err := parser.ParseFile(token.NewFileSet(), file, src, parser.ImportsOnly|parser.ParseComments)
	if err != nil {
		return "whole: " + string(src)
	}
	parts := []string{"package " + read.Name.Name}
	for _, group := range read.Comments {
		for _, line := range group.List {
			if line.Pos() < read.Package && strings.Contains(line.Text, "build") {
				parts = append(parts, line.Text)
			}
		}
	}
	for _, one := range read.Imports {
		switch path, _ := strconv.Unquote(one.Path.Value); path {
		case "C":
			parts = append(parts, "C")
		case "embed":
			// Then it reads each //go:embed line of the file.
			return "whole: " + string(src)
		}
	}
	return strings.Join(parts, "\n")
}

// under gives a name as within gives it, as a path.
func under(root, name string) string {
	if filepath.IsAbs(name) {
		return name
	}
	return filepath.Join(root, name)
}
