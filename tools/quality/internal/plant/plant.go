// Package plant writes the files of a planted pull request: one finding for each tool of the
// quality report, one ShellCheck error, one path with no class and one SQL file sqruff cannot
// parse. One scratch draft pull request then shows every row of the report; a draft's run starts
// no test job and its pr-title runs no ShellCheck, so neither stop runs for it, where a ready pull
// request's run runs both. The files live under testdata, at the paths they are planted at, so
// this repository's own census classes them as test data and no gate or tool reads them where
// they are kept.
package plant

import (
	"context"
	"embed"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/sjawhar/legion/tools/quality/internal/gitx"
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
func Write(ctx context.Context, repo string) error {
	out, err := gitx.Run(ctx, repo, nil, "status", "--porcelain")
	if err != nil {
		return err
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
