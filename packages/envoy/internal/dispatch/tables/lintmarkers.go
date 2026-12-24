package tables

import (
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"
)

const LintPackagesDir = "lint-packages"

func LintMarker(pattern string) (string, error) {
	dir, ok := strings.CutPrefix(pattern, "./")
	if ok {
		dir, ok = strings.CutSuffix(dir, "/...")
	}
	if !ok || dir == "" {
		return "", fmt.Errorf("the lint pattern %q is not of the form ./<directory>/...", pattern)
	}
	return strings.ReplaceAll(dir, "/", "--"), nil
}

func ReadLintPackages(repo fs.FS) ([]string, error) {
	dir := path.Join(PackageDir, LintPackagesDir)
	entries, err := fs.ReadDir(repo, dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	patterns := make([]string, 0, len(entries))
	for _, entry := range entries {
		name := path.Join(dir, entry.Name())
		if entry.IsDir() {
			return nil, fmt.Errorf("%s is a directory, and %s holds one marker file for each lint pattern", name, dir)
		}
		data, err := fs.ReadFile(repo, name)
		if err != nil {
			return nil, err
		}
		fields := strings.Fields(string(data))
		if len(fields) != 1 {
			return nil, fmt.Errorf("%s holds %d patterns, and a marker holds one", name, len(fields))
		}
		patterns = append(patterns, fields[0])
	}
	slices.Sort(patterns)
	return patterns, nil
}
