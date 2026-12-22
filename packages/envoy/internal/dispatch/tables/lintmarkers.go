package tables

import (
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"
)

// LintPackagesDir is the directory in PackageDir that holds the lint's package patterns, one marker
// file for each, so that two changes that each add a package each add a file and edit none.
const LintPackagesDir = "lint-packages"

// LintMarker is the name of the marker file of a lint pattern in LintPackagesDir: the pattern
// without its leading ./ and its trailing /..., each / written as --, so that ./cmd/dispatch-grant/...
// is cmd--dispatch-grant. The marker holds the pattern, and a reader takes the pattern from the
// file, never from its name.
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

// ReadLintPackages reads the lint's package patterns from the markers of LintPackagesDir in repo,
// the repository's tree: the pattern that each marker holds, sorted. An absent directory holds no
// marker, as git keeps no empty directory. A marker that holds no pattern or more than one, and a
// directory among the markers, are errors.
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
