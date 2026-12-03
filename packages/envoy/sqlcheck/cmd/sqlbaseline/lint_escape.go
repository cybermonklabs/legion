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
	"path/filepath"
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
	var mode fs.FileMode
	var reader bytes.Reader
	input := io.NopCloser(&reader)
	buildContext := build.Default
	buildContext.JoinPath = path.Join
	buildContext.OpenFile = func(name string) (io.ReadCloser, error) {
		var err error
		data, err = readLintSource(repo, name, mode)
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
		mode = entry.Type()
		if !mode.IsRegular() && mode&fs.ModeSymlink == 0 {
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

		data, err := readLintBase(base, name, git)
		if err != nil {
			return err
		}
		before := len(lintEscapes(name, data))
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

func readLintSource(repo fs.FS, name string, mode fs.FileMode) ([]byte, error) {
	if mode&fs.ModeSymlink != 0 {
		target, err := fs.ReadLink(repo, name)
		if err != nil {
			return nil, err
		}
		name, mode, err = resolveLintLink(name, target, func(p string) (fs.FileMode, string, error) {
			info, err := fs.Lstat(repo, p)
			if err != nil {
				return 0, "", err
			}
			mode := info.Mode()
			if mode&fs.ModeSymlink == 0 {
				return mode, "", nil
			}
			target, err := fs.ReadLink(repo, p)
			return mode, target, err
		})
		if err != nil || !mode.IsRegular() {
			return nil, err
		}
	}
	return fs.ReadFile(repo, name)
}

func readLintBase(base, name string, git func(...string) ([]byte, error)) ([]byte, error) {
	read := func(p string) ([]byte, error) { return git("show", base+":"+p) }
	lookup := func(p string) (fs.FileMode, string, error) {
		data, err := git("ls-tree", "-z", "--full-tree", base, "--", ":(literal)"+p)
		if err != nil {
			return 0, "", err
		}
		mode, _, _ := bytes.Cut(data, []byte(" "))
		switch string(mode) {
		case "100644", "100755":
			return 0, "", nil
		case "040000":
			return fs.ModeDir, "", nil
		case "120000":
			data, err := read(p)
			return fs.ModeSymlink, string(data), err
		default:
			return fs.ModeIrregular, "", nil
		}
	}
	mode, target, err := lookup(name)
	if mode&fs.ModeSymlink == 0 {
		if err != nil || !mode.IsRegular() {
			return nil, err
		}
		return read(name)
	}

	// A base link that leaves the repository or cannot be read counts as
	// an absent path.
	if err == nil {
		file, mode, err := resolveLintLink(name, target, lookup)
		if err == nil && mode.IsRegular() {
			if data, err := read(file); err == nil {
				return data, nil
			}
		}
	}
	return nil, nil
}

// Resolve one component at a time: cleaning ".." first would step over any
// symbolic link on its left without checking where that link points.
func resolveLintLink(name, target string, lookup func(string) (fs.FileMode, string, error)) (string, fs.FileMode, error) {
	dir := path.Dir(name)
	links := 1
	if target == "" || filepath.IsAbs(target) {
		return "", 0, fmt.Errorf("%s: invalid repository-relative symbolic link target %q", name, target)
	}
	for {
		part, rest, more := strings.Cut(target, "/")
		switch part {
		case "", ".":
		case "..":
			if dir == "." {
				return "", 0, fmt.Errorf("%s: symbolic link leaves the repository", name)
			}
			dir = path.Dir(dir)
		default:
			next := path.Join(dir, part)
			mode, dest, err := lookup(next)
			if err != nil {
				return "", 0, err
			}
			if mode&fs.ModeSymlink != 0 {
				if links == 40 {
					return "", 0, fmt.Errorf("%s: too many symbolic links", name)
				}
				links++
				if dest == "" || filepath.IsAbs(dest) {
					return "", 0, fmt.Errorf("%s: invalid repository-relative symbolic link target %q", next, dest)
				}
				target = dest
				if more {
					target += "/" + rest
				}
				continue
			}
			if !more {
				return next, mode, nil
			}
			if !mode.IsDir() {
				return "", 0, fmt.Errorf("%s: %s is not a directory", name, next)
			}
			dir = next
		}
		if !more {
			return dir, fs.ModeDir, nil
		}
		target = rest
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
