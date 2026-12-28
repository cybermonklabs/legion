package tools

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/cybermonklabs/legion/tools/quality/internal/testgit"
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
	if err := os.Unsetenv("QUALITY_NPM_CACHE"); err != nil {
		return err
	}
	return os.Setenv("BUN_INSTALL_CACHE_DIR", cache)
}
