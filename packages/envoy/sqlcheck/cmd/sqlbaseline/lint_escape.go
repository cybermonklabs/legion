package main

import (
	"bytes"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"io/fs"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/architecture/notes"
	"github.com/sjawhar/envoy/internal/dispatch/tables"
)

func checkLintEscapes(repo fs.FS, base string, git func(...string) ([]byte, error)) error {
	modules, err := tables.Load(repo)
	if errors.Is(err, notes.ErrNoDirectory) {
		return nil // No module notes claim files.
	}
	if err != nil {
		return err
	}

	var findings []string
	envoyDir := strings.TrimSuffix(envoyPath, "/")
	err = fs.WalkDir(repo, envoyDir, func(name string, entry fs.DirEntry, err error) error {
		if name == envoyDir && errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if entry.IsDir() {
			// Go's ./... does not load packages under these directories.
			dir := entry.Name()
			if name != envoyDir && (dir == "testdata" || strings.HasPrefix(dir, ".") || strings.HasPrefix(dir, "_")) {
				return fs.SkipDir
			}
			return nil
		}
		if !isNonTestGo(name) {
			return nil
		}
		module, err := modules.ModuleOf(name)
		if err != nil || module == "" {
			return err
		}
		if mode := entry.Type(); !mode.IsRegular() {
			if mode&fs.ModeSymlink == 0 {
				return nil
			}
			// Go can load a symbolic link to a regular source file.
			info, err := fs.Stat(repo, name)
			if err != nil {
				return err
			}
			if !info.Mode().IsRegular() {
				return nil
			}
		}
		data, err := fs.ReadFile(repo, name)
		if err != nil {
			return err
		}
		head := lintEscapes(name, data)
		if len(head) == 0 {
			return nil
		}

		// Check for an absent path without treating other Git errors as an empty base.
		paths, err := git("ls-tree", "-z", "--full-tree", "--name-only", base, "--", ":(literal)"+name)
		if err != nil {
			return err
		}
		var before int
		if len(paths) > 0 {
			data, err := git("show", base+":"+name)
			if err != nil {
				return err
			}
			before = len(lintEscapes(name, data))
		}
		if len(head) > before {
			findings = append(findings, fmt.Sprintf("%s: lint escape count rose from %d to %d: %s. The blocking lint step skips issues these directives cover", name, before, len(head), strings.Join(head, "; ")))
		}
		return nil
	})
	if err != nil {
		return err
	}
	if len(findings) > 0 {
		slices.Sort(findings)
		return errors.New(strings.Join(findings, "\n"))
	}
	return nil
}

func lintEscapes(name string, data []byte) []string {
	// The Go parser removes carriage returns from comment text.
	if !bytes.Contains(data, []byte("nolint")) && bytes.IndexByte(data, '\r') < 0 {
		return nil
	}
	file, err := parser.ParseFile(token.NewFileSet(), name, data, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		return nil // golangci-lint does not filter issues in a file it cannot parse.
	}
	var directives []string
	for _, group := range file.Comments {
		for _, comment := range group.List {
			if skipsBoundaryLint(comment.Text) {
				directives = append(directives, comment.Text)
			}
		}
	}
	return directives
}

// Match golangci-lint v2.15.0's NolintFilter.extractInlineRangeFromComment.
func skipsBoundaryLint(text string) bool {
	text = strings.TrimLeft(text, "/ ")
	if text == "nolint" || strings.HasPrefix(text, "nolint ") || strings.HasPrefix(text, "nolint:all") {
		return true
	}
	names, ok := strings.CutPrefix(text, "nolint:")
	if !ok {
		return false
	}
	names, _, _ = strings.Cut(names, "//")
	for name := range strings.SplitSeq(names, ",") {
		switch strings.ToLower(strings.TrimSpace(name)) {
		case "all", "sqlowner", "depguard":
			return true
		}
	}
	return false
}
