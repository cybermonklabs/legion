package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"go/build/constraint"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
)

// goFile is one Go file the inventory covers: a file of a module of the root go.work, outside
// testdata and the paths Gazelle excludes, whose constraint is not `ignore`.
type goFile struct {
	Path       string // slash path from the repository root
	Constraint string // its //go:build expression, "" for none; its name's _GOOS/_GOARCH is in Path
}

// workModules is the directories the root go.work uses, as slash paths from the root.
func workModules(root string) ([]string, error) {
	cmd := exec.Command("go", "work", "edit", "-json")
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GOWORK="+filepath.Join(root, "go.work"))
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go work edit -json in %s: %v: %s", root, err, strings.TrimSpace(stderr.String()))
	}
	var work struct{ Use []struct{ DiskPath string } }
	if err := json.Unmarshal(out, &work); err != nil {
		return nil, fmt.Errorf("go work edit -json: %v", err)
	}
	var dirs []string
	for _, use := range work.Use {
		dir := path.Clean(filepath.ToSlash(use.DiskPath))
		if path.IsAbs(dir) || dir == ".." || strings.HasPrefix(dir, "../") {
			return nil, fmt.Errorf("go.work uses %s, which is outside the repository", use.DiskPath)
		}
		dirs = append(dirs, dir)
	}
	return dirs, nil
}

// listFiles is every file the inventory covers in the modules.
func listFiles(root string, modules []string) ([]goFile, error) {
	excl := newExcluder(root)
	var files []goFile
	for _, module := range modules {
		found, err := walkModule(root, module, excl)
		if err != nil {
			return nil, err
		}
		files = append(files, found...)
	}
	return files, nil
}

// walkModule lists the Go files of the module whose directory is module (a slash path from
// root), as the go command's ./... walks it: no testdata, node_modules or nested module, no
// name starting with `.` or `_`; and none that a `# gazelle:exclude` of a BUILD file names.
func walkModule(root, module string, excl *excluder) ([]goFile, error) {
	var files []goFile
	top := filepath.Join(root, filepath.FromSlash(module))
	err := filepath.WalkDir(top, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		name := d.Name()
		if d.IsDir() {
			if p == top {
				return nil
			}
			if name == "testdata" || name == "node_modules" || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") {
				return filepath.SkipDir
			}
			if _, err := os.Stat(filepath.Join(p, "go.mod")); err == nil {
				return filepath.SkipDir
			}
			excluded, err := excl.excludes(path.Dir(rel), rel)
			if err != nil {
				return err
			}
			if excluded {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(name, ".go") || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") || !d.Type().IsRegular() {
			return nil
		}
		excluded, err := excl.excludes(path.Dir(rel), rel)
		if err != nil || excluded {
			return err
		}
		expr, err := buildConstraint(p)
		if err != nil {
			return fmt.Errorf("%s: %v", rel, err)
		}
		if expr == "ignore" {
			return nil
		}
		files = append(files, goFile{Path: rel, Constraint: expr})
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("listing the Go files of %s: %w", module, err)
	}
	return files, nil
}

// buildConstraint is the //go:build expression in the file's header, "" for none: the lines
// before the package clause, as go/build reads them.
func buildConstraint(file string) (string, error) {
	f, err := os.Open(file)
	if err != nil {
		return "", err
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	inBlock := false
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		switch {
		case inBlock:
			if i := strings.Index(line, "*/"); i >= 0 {
				inBlock = false
			}
			continue
		case line == "":
			continue
		case constraint.IsGoBuild(line):
			expr, err := constraint.Parse(line)
			if err != nil {
				return "", err
			}
			return expr.String(), nil
		case strings.HasPrefix(line, "//"):
			continue
		case strings.HasPrefix(line, "/*"):
			inBlock = !strings.Contains(line[2:], "*/")
			continue
		}
		return "", nil
	}
	return "", scanner.Err()
}

// excluder reads the `# gazelle:exclude` directives of the BUILD files from the root down, each a
// doublestar pattern relative to its file's directory, as Gazelle applies them to that
// directory and every directory below it.
type excluder struct {
	root  string
	cache map[string][]string // directory → the patterns in force there, as paths from the root
}

func newExcluder(root string) *excluder {
	return &excluder{root: root, cache: map[string][]string{}}
}

// excludes reports whether a pattern in force in dir (a slash path from the root) matches rel.
func (e *excluder) excludes(dir, rel string) (bool, error) {
	patterns, err := e.patterns(dir)
	if err != nil {
		return false, err
	}
	for _, p := range patterns {
		if matchDoublestar(p, rel) {
			return true, nil
		}
	}
	return false, nil
}

func (e *excluder) patterns(dir string) ([]string, error) {
	if patterns, ok := e.cache[dir]; ok {
		return patterns, nil
	}
	var inherited []string
	if dir != "." {
		var err error
		if inherited, err = e.patterns(path.Dir(dir)); err != nil {
			return nil, err
		}
	}
	own, err := e.directives(dir)
	if err != nil {
		return nil, err
	}
	patterns := append(append([]string(nil), inherited...), own...)
	e.cache[dir] = patterns
	return patterns, nil
}

// directives is the exclude patterns of dir's own BUILD.bazel (or BUILD), as paths from the root.
func (e *excluder) directives(dir string) ([]string, error) {
	for _, name := range []string{"BUILD.bazel", "BUILD"} {
		raw, err := os.ReadFile(filepath.Join(e.root, filepath.FromSlash(dir), name))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		var patterns []string
		for _, line := range strings.Split(string(raw), "\n") {
			fields := strings.Fields(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "#")))
			if len(fields) == 2 && fields[0] == "gazelle:exclude" {
				patterns = append(patterns, path.Join(dir, fields[1]))
			}
		}
		return patterns, nil
	}
	return nil, nil
}

// matchDoublestar reports whether the slash path matches the pattern, where a `**` segment
// matches any number of segments and every other segment matches as path.Match does.
func matchDoublestar(pattern, name string) bool {
	return matchSegments(strings.Split(pattern, "/"), strings.Split(name, "/"))
}

func matchSegments(pattern, name []string) bool {
	for len(pattern) > 0 {
		if pattern[0] == "**" {
			for i := 0; i <= len(name); i++ {
				if matchSegments(pattern[1:], name[i:]) {
					return true
				}
			}
			return false
		}
		if len(name) == 0 {
			return false
		}
		if ok, err := path.Match(pattern[0], name[0]); err != nil || !ok {
			return false
		}
		pattern, name = pattern[1:], name[1:]
	}
	return len(name) == 0
}
