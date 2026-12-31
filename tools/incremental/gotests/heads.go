package main

import (
	"bytes"
	"errors"
	gobuild "go/build"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"os"
	"path/filepath"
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

// headOf is what the go command takes from a test file of a package that is only imported: the package and the constraints of its build. A
// file that it refuses under some constraint stands here whole. Its own package decides that, so no rule of it is written down here.
func headOf(file string) string {
	src, err := os.ReadFile(file)
	if err != nil {
		return "it can't be read"
	}
	dir, name := filepath.Split(file)
	alone := gobuild.Default
	alone.UseAllFiles = true
	alone.ReadDir = func(string) ([]fs.FileInfo, error) {
		one, err := os.Stat(file)
		return []fs.FileInfo{one}, err
	}
	alone.OpenFile = func(string) (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(src)), nil }
	var none *gobuild.NoGoError
	if _, err := alone.ImportDir(dir, 0); err != nil && !errors.As(err, &none) {
		return "whole: " + string(src)
	}
	read, err := parser.ParseFile(token.NewFileSet(), name, src, parser.PackageClauseOnly|parser.ParseComments)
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
	return strings.Join(parts, "\n")
}

// under gives a name as within gives it, as a path.
func under(root, name string) string {
	if filepath.IsAbs(name) {
		return name
	}
	return filepath.Join(root, name)
}
