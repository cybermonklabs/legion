package main

import (
	"bytes"
	"errors"
	"fmt"
	"go/build"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"path"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/architecture/notes"
	"github.com/sjawhar/envoy/internal/dispatch/tables"
)

func checkLintEscapes(repo fs.FS, base string, git func(...string) ([]byte, error)) error {
	modules, err := tables.Load(repo)
	if err != nil && !errors.Is(err, notes.ErrNoDirectory) {
		return err
	}
	packages, err := readLintPackageRoots(repo)
	if err != nil {
		return err
	}
	if modules == nil && len(packages) == 0 {
		return nil
	}

	// MatchFile opens only Go files with a name that matches the default build.
	// Keep the bytes it sees for the directive scan instead of reading them twice.
	var data []byte
	var reader bytes.Reader
	input := io.NopCloser(&reader)
	buildContext := build.Default
	buildContext.JoinPath = path.Join
	buildContext.OpenFile = func(name string) (io.ReadCloser, error) {
		var err error
		data, err = fs.ReadFile(repo, name)
		if err != nil {
			return nil, err
		}
		reader.Reset(data)
		return input, nil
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
			if name != envoyDir {
				if dir == "testdata" || strings.HasPrefix(dir, ".") || strings.HasPrefix(dir, "_") {
					return fs.SkipDir
				}
				if info, err := fs.Stat(repo, path.Join(name, "go.mod")); err == nil {
					if info.Mode().IsRegular() {
						return fs.SkipDir
					}
				} else if !errors.Is(err, fs.ErrNotExist) {
					return err
				}
			}
			return nil
		}
		if !isNonTestGo(name) {
			return nil
		}
		dir := path.Dir(name)
		if !inLintPackages(dir, envoyDir, packages) {
			if modules == nil {
				return nil
			}
			module, err := modules.ModuleOf(name)
			if err != nil || module == "" {
				return err
			}
		}
		if entry.Type()&fs.ModeSymlink != 0 {
			return fmt.Errorf("Go source path %s is a symbolic link", name)
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		match, err := buildContext.MatchFile(dir, entry.Name())
		if err != nil || !match {
			return err
		}
		head := lintEscapes(name, data)
		if len(head) == 0 {
			return nil
		}

		previous, err := git("show", base+":"+name)
		if err != nil {
			// Count an absent path as zero, but propagate other read failures.
			files, listErr := git("ls-tree", "-z", "--full-tree", "--name-only", base, "--", ":(literal)"+name)
			if listErr != nil || len(files) != 0 {
				return err
			}
		}
		before := len(lintEscapes(name, previous))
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

func readLintPackageRoots(repo fs.FS) (map[string]bool, error) {
	name := path.Join(path.Dir(tables.BaselineDir), tables.LintPackagesFile)
	data, err := fs.ReadFile(repo, name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	roots := make(map[string]bool)
	for line := range strings.Lines(string(data)) {
		switch pattern := strings.TrimSpace(line); pattern {
		case "":
		case "./...":
			roots[path.Clean(envoyPath)] = true
		default:
			dir, prefix := strings.CutPrefix(pattern, "./")
			dir, suffix := strings.CutSuffix(dir, "/...")
			if !prefix || !suffix || !fs.ValidPath(dir) || dir == "." {
				return nil, fmt.Errorf("%s: invalid recursive package pattern %q", name, pattern)
			}
			roots[envoyPath+dir] = true
		}
	}
	return roots, nil
}

func inLintPackages(dir, envoyDir string, roots map[string]bool) bool {
	if len(roots) == 0 {
		return false
	}
	for {
		if roots[dir] {
			return true
		}
		if dir == envoyDir {
			return false
		}
		dir = path.Dir(dir)
	}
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
