package main

import (
	"archive/zip"
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

const architectureModule = "example.com/arm-only"

// architectureFixture is also copied beside the old comparator for its negative control.
// The local proxy supplies a versioned dependency imported only by the arm64 file.
func architectureFixture(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	data := os.Getenv("GOVERSIONS_TESTDATA")
	if data == "" {
		data = "testdata"
	}
	for _, name := range []string{"go.mod", "cmd/listener/main.go", "cmd/listener/main_arm64.go"} {
		raw, err := os.ReadFile(filepath.Join(data, "architecture", name))
		if err != nil {
			t.Fatal(err)
		}
		architectureWrite(t, filepath.Join(root, "packages/envoy", name), raw)
	}
	architectureWrite(t, filepath.Join(root, "go.work"), []byte("go 1.22\n\nuse ./packages/envoy\n"))
	architectureWrite(t, filepath.Join(root, "go.work.sum"), nil)
	mod := []byte("module " + architectureModule + "\n\ngo 1.22\n")
	proxy := filepath.Join(root, "proxy")
	base := filepath.Join(proxy, architectureModule, "@v", "v1.0.0")
	architectureWrite(t, base+".mod", mod)
	architectureWrite(t, base+".info", []byte("{\"Version\":\"v1.0.0\",\"Time\":\"2024-01-01T00:00:00Z\"}\n"))
	var archive bytes.Buffer
	zw := zip.NewWriter(&archive)
	for _, file := range []struct {
		name string
		raw  []byte
	}{
		{"go.mod", mod},
		{"only.go", []byte("package only\n")},
	} {
		w, err := zw.Create(architectureModule + "@v1.0.0/" + file.name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(file.raw); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	architectureWrite(t, base+".zip", archive.Bytes())
	t.Setenv("GOPROXY", "file://"+filepath.ToSlash(proxy))
	t.Setenv("GOSUMDB", "off")
	t.Setenv("GOMODCACHE", filepath.Join(root, "gomodcache"))
	t.Setenv("GOCACHE", filepath.Join(root, "gocache"))
	t.Setenv("GOENV", "off")
	t.Setenv("GOTOOLCHAIN", "local")
	t.Cleanup(func() {
		err := filepath.WalkDir(filepath.Join(root, "gomodcache"), func(path string, entry os.DirEntry, err error) error {
			if os.IsNotExist(err) {
				return nil
			}
			if err != nil {
				return err
			}
			if entry.IsDir() {
				return os.Chmod(path, 0o755)
			}
			return nil
		})
		if err != nil {
			t.Errorf("make fixture module cache removable: %v", err)
		}
	})
	cmd := exec.Command("go", "mod", "download", architectureModule)
	cmd.Dir = filepath.Join(root, "packages/envoy")
	cmd.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("populate fixture from its local proxy: %v: %s", err, out)
	}
	return root
}

func architectureWrite(t *testing.T, path string, raw []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
}

func architectureBazel() string {
	return "go_repository(\n    name = \"com_example_arm_only\",\n    importpath = \"example.com/arm-only\",\n    version = \"v1.1.0\",\n)\n"
}
