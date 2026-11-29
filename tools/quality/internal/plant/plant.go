// Package plant writes the files of a planted pull request: one finding for each tool of the
// quality report, one ShellCheck error, one path with no class and one SQL file sqruff cannot
// parse. One scratch pull request then shows every row of the report and each stop of the lint
// job. The files live under testdata, at the paths they are planted at, so this repository's own
// census classes them as test data and no gate or tool reads them where they are kept.
package plant

import (
	"bytes"
	"embed"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
)

//go:embed testdata
var planted embed.FS

// storedSuffix ends the stored name of a planted shell file: the repository adds no shell file
// (no .sh name, no execute bit), so Files strips it and Write makes the file executable.
const storedSuffix = ".planted"

// Files returns each planted file's repository path and its bytes.
func Files() (map[string][]byte, error) {
	files := map[string][]byte{}
	err := fs.WalkDir(planted, "testdata", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := planted.ReadFile(p)
		if err != nil {
			return err
		}
		files[strings.TrimSuffix(strings.TrimPrefix(p, "testdata/"), storedSuffix)] = data
		return nil
	})
	return files, err
}

// Write writes every planted file into the work tree of repo, a shell file executable. It refuses
// a work tree whose `git status --porcelain` lists anything, so the planted commit holds the
// planted files alone.
func Write(repo string) error {
	cmd := exec.Command("git", "-C", repo, "status", "--porcelain")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("git status --porcelain: %v: %s", err, strings.TrimSpace(stderr.String()))
	}
	if dirty := strings.TrimSpace(string(out)); dirty != "" {
		return fmt.Errorf("the work tree of %s is not clean; commit or stash these first:\n%s", repo, dirty)
	}
	files, err := Files()
	if err != nil {
		return err
	}
	for p, data := range files {
		full := filepath.Join(repo, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			return err
		}
		mode := os.FileMode(0o644)
		if path.Ext(p) == ".sh" {
			mode = 0o755
		}
		if err := os.WriteFile(full, data, mode); err != nil {
			return err
		}
	}
	return nil
}
