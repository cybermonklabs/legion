package textreaders

import (
	"errors"
	"fmt"
	"go/build"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// CheckPassless applies the census to packages no Linux tag set builds, and in the stale mode
// reports each writer of messages.txt the module lacks. The caller must supply the module's
// complete declared Go sources: a nogo action holds only its package's sources, so another
// package's files cannot be read or tracked there.
func CheckPassless(root string, stale bool) ([]string, error) {
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		return nil, fmt.Errorf("textreaders: module root: %w", err)
	}
	return newRule(TextReaders, Messages, stale).checkPassless(root, build.Default.GOARCH, build.Default.ReleaseTags)
}

func (r rule) checkPassless(root, goarch string, releaseTags []string) ([]string, error) {
	fset := token.NewFileSet()
	files, err := passless(fset, root, goarch, releaseTags)
	if err != nil {
		return nil, err
	}
	var diagnostics []string
	reportf := func(pos token.Pos, format string, args ...any) {
		position := fset.PositionFor(pos, false)
		name, err := filepath.Rel(root, position.Filename)
		if err != nil {
			name = position.Filename
		}
		diagnostics = append(diagnostics, fmt.Sprintf("%s:%d:%d: %s: ", filepath.ToSlash(name), position.Line, position.Column, Analyzer.Name)+fmt.Sprintf(format, args...))
	}
	for _, file := range files {
		if slices.Contains(Passed, path.Dir(file.path)) {
			continue
		}
		counts, _ := r.judge(reportf, file)
		if r.stale {
			reportStale(reportf, file, r.readers[file.path], counts)
		}
	}
	if !r.stale {
		return diagnostics, nil
	}
	for _, message := range r.messages {
		for _, writer := range message.Writers {
			_, err := os.Stat(filepath.Join(root, filepath.FromSlash(writer)))
			switch {
			case errors.Is(err, fs.ErrNotExist):
				diagnostics = append(diagnostics, fmt.Sprintf("%s/messages.txt: %s: messages.txt names %s as a writer of %q, and the module holds no such file or directory: "+
					"name the files that write the message now, or delete its line", censusPackage, Analyzer.Name, writer, message.Text))
			case err != nil:
				return nil, fmt.Errorf("textreaders: %s, a writer messages.txt names: %w", writer, err)
			}
		}
	}
	return diagnostics, nil
}

// passless is each Go file under root, the module's directory, that no pass reads, parsed into
// fset with its path within the module: those of a directory none of whose Go files a linux tag set
// compiles (builtBySomeSet), so that neither go vet nor nogo makes a pass of its package, and its
// files are read by their syntax alone. The directories go skips (testdata, vendor, a name that
// starts with . or _) and another module's (one that holds a go.mod) hold none.
func passless(fset *token.FileSet, root, goarch string, releaseTags []string) ([]heldFile, error) {
	var held []heldFile
	var walk func(directory string) error
	walk = func(directory string) error {
		entries, err := os.ReadDir(directory)
		if err != nil {
			return err
		}
		var names []string
		for _, entry := range entries {
			name := entry.Name()
			switch {
			case entry.IsDir() || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_"):
			case name == "go.mod" && directory != root:
				return nil
			case strings.HasSuffix(name, ".go"):
				names = append(names, filepath.Join(directory, name))
			}
		}
		files, err := unbuilt(fset, root, names, goarch, releaseTags)
		if err != nil {
			return err
		}
		held = append(held, files...)
		for _, entry := range entries {
			name := entry.Name()
			if entry.IsDir() && name != "testdata" && name != "vendor" && !strings.HasPrefix(name, ".") && !strings.HasPrefix(name, "_") {
				if err := walk(filepath.Join(directory, name)); err != nil {
					return err
				}
			}
		}
		return nil
	}
	err := walk(root)
	return held, err
}

// unbuilt is names, the Go files of one directory under root, parsed into fset, where no linux tag
// set compiles any of them, and none where one compiles some: the header alone of each decides it.
func unbuilt(fset *token.FileSet, root string, names []string, goarch string, releaseTags []string) ([]heldFile, error) {
	for _, name := range names {
		header, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.PackageClauseOnly|parser.ParseComments)
		if err != nil {
			return nil, err
		}
		if builtBySomeSet(name, header, goarch, releaseTags) {
			return nil, nil
		}
	}
	held := make([]heldFile, 0, len(names))
	for _, name := range names {
		file, err := parser.ParseFile(fset, name, nil, parser.ParseComments|parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		within, err := filepath.Rel(root, name)
		if err != nil {
			return nil, err
		}
		held = append(held, heldFile{file, filepath.ToSlash(within), nil})
	}
	return held, nil
}
