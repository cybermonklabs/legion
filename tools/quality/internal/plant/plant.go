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

	"github.com/cybermonklabs/legion/tools/quality/internal/gitx"
)

//go:embed testdata
var planted embed.FS

const storedSuffix = ".planted"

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
