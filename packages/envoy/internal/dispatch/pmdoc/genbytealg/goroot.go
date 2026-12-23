package genbytealg

import (
	"os"
	"path/filepath"
	"strings"
)

// The cover subprocess opens GOROOT paths directly rather than applying go's overlay.
// Changed sources must be real files; untouched subtrees can share the original SDK.
func writeGOROOT(root, private string, sources map[string][]byte) error {
	root, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	var stage func(string) error
	stage = func(relative string) error {
		if err := os.Mkdir(filepath.Join(private, relative), 0o755); err != nil {
			return err
		}
		entries, err := os.ReadDir(filepath.Join(root, relative))
		if err != nil {
			return err
		}
		for _, entry := range entries {
			path := filepath.Join(relative, entry.Name())
			if _, replaced := sources[path]; replaced {
				continue
			}
			expanded := false
			for source := range sources {
				if strings.HasPrefix(source, path+string(filepath.Separator)) {
					expanded = true
					break
				}
			}
			if expanded {
				if err := stage(path); err != nil {
					return err
				}
			} else if err := os.Symlink(filepath.Join(root, path), filepath.Join(private, path)); err != nil {
				return err
			}
		}
		return nil
	}
	if err := stage(""); err != nil {
		return err
	}
	for path, data := range sources {
		if data == nil {
			continue
		}
		if err := os.WriteFile(filepath.Join(private, path), data, 0o644); err != nil {
			return err
		}
	}
	return nil
}
