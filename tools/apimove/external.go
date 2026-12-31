package main

import (
	"os"
	"path/filepath"
	"strings"
)

// rewriteExternal rewrites the files outside the source package that name its declarations or quote
// its source in text. root is the api directory.
func (rw *rewriter) rewriteExternal(root string, out fileChanges) error {
	moduleDir, _, ok := moduleOf(root, rw.p.apiPath())
	if !ok {
		return nil
	}
	if err := rw.rewriteIssueKeyCensus(root, moduleDir, out); err != nil {
		return err
	}
	return rw.rewriteRuntimeSourceEdits(root, moduleDir, out)
}

// moduleOf gives the directory and the path of the module that holds the api package of root and
// path. It gives false where the package does not stand at internal/dispatch/api of a module.
func moduleOf(root, path string) (dir, modulePath string, ok bool) {
	const suffix = "/internal/dispatch/api"
	modulePath, ok = strings.CutSuffix(path, suffix)
	dir = filepath.Join(root, "..", "..", "..")
	return dir, modulePath, ok && filepath.Join(dir, filepath.FromSlash(suffix[1:])) == root
}

func externalGoFile(name string) bool {
	return strings.HasSuffix(name, ".go") && !strings.HasPrefix(name, ".") && !strings.HasPrefix(name, "_")
}

// externalSource gives the text of a file outside the source package: as this move writes it, or as
// it stands on disk. A file that this move deletes gives nil.
func externalSource(filename string, out fileChanges) ([]byte, error) {
	if src, staged := out[filename]; staged {
		return src, nil
	}
	return os.ReadFile(filename)
}

func externalPackageFiles(dir string, out fileChanges) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	files := map[string]bool{}
	for _, entry := range entries {
		if entry.Type().IsRegular() && externalGoFile(entry.Name()) {
			files[filepath.Join(dir, entry.Name())] = true
		}
	}
	for filename := range out {
		if filepath.Dir(filename) == dir && externalGoFile(filepath.Base(filename)) {
			files[filename] = true
		}
	}
	return sorted(files), nil
}
