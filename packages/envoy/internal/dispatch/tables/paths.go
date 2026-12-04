package tables

import (
	"fmt"
	"io/fs"
	"os"
	"strings"
)

// ReadRepositoryPaths reads one repository-relative file path per nonempty line.
// An empty filename means no list was supplied.
func ReadRepositoryPaths(file string) (map[string]bool, error) {
	if file == "" {
		return nil, nil
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	paths := make(map[string]bool)
	for name := range strings.SplitSeq(string(data), "\n") {
		if name == "" {
			continue
		}
		if !fs.ValidPath(name) || name == "." {
			return nil, fmt.Errorf("%s: not a repository-relative file: %q", file, name)
		}
		paths[name] = true
	}
	return paths, nil
}
