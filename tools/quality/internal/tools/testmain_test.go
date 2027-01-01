package tools

import (
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/sjawhar/legion/tools/quality/internal/testgit"
)

func TestMain(m *testing.M) {
	if archive := os.Getenv("QUALITY_NPM_CACHE"); archive != "" {
		if err := installTestNpmCache(archive); err != nil {
			fmt.Fprintln(os.Stderr, "prepare quality npm cache:", err)
			os.Exit(1)
		}
	}
	testgit.Main(m)
}

func installTestNpmCache(key string) error {
	archive := filepath.Join(os.Getenv("TEST_SRCDIR"), key)
	cache, err := os.MkdirTemp(os.Getenv("TEST_TMPDIR"), "quality-npm-")
	if err != nil {
		return err
	}
	if output, err := exec.Command("tar", "-xf", archive, "-C", cache).CombinedOutput(); err != nil {
		return fmt.Errorf("extract %s: %w: %s", archive, err, output)
	}
	if err := refuseBuildMachineLinks(cache); err != nil {
		return err
	}
	if err := os.Unsetenv("QUALITY_NPM_CACHE"); err != nil {
		return err
	}
	return os.Setenv("BUN_INSTALL_CACHE_DIR", cache)
}

// refuseBuildMachineLinks fails on an absolute link in the cache. Such a link names a directory of the
// machine that built the archive, so each build's archive has another digest, and Bazel's remote
// cache answers none of the tests that read it.
func refuseBuildMachineLinks(cache string) error {
	return filepath.WalkDir(cache, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.Type()&fs.ModeSymlink == 0 {
			return err
		}
		target, err := os.Readlink(path)
		if err == nil && filepath.IsAbs(target) {
			return fmt.Errorf("%s in the npm cache links to %s on the machine that built it", entry.Name(), target)
		}
		return err
	})
}
