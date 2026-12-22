package main

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/bazelci/bep"
)

const uploads = "uploads"

func testdata(parts ...string) string {
	return filepath.Join(append([]string{"..", "..", "testdata"}, parts...)...)
}

func copyDir(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
}

type jobArtifacts struct {
	results string
	token   string
	attempt int
}

func newJob(t *testing.T, token string, attempt int) jobArtifacts {
	t.Helper()
	j := jobArtifacts{results: t.TempDir(), token: token, attempt: attempt}
	// Historical artifacts can hold a request record beside their invocation directories.
	if err := os.WriteFile(filepath.Join(j.results, "s3-requests.jsonl"), []byte("{\"method\":\"GET\",\"status\":404}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return j
}

type staged struct{ results string }

func (j jobArtifacts) add(t *testing.T, set, name string, run int64) staged {
	t.Helper()
	a, err := bep.ReadArtifact(testdata(set, name, "results"))
	if err != nil {
		t.Fatal(err)
	}
	s := staged{results: filepath.Join(j.results, a.Manifest.Origin.Invocation)}
	copyDir(t, testdata(set, name, "results"), s.results)
	path := filepath.Join(s.results, "manifest.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	for field, value := range map[string]any{"run_id": run, "attempt": j.attempt, "job": j.token} {
		m["origin"].(map[string]any)[field] = value
	}
	data, err = json.MarshalIndent(m, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return s
}

type result struct {
	status int
	out    string
}

func (r result) require(t *testing.T, status int, texts ...string) {
	t.Helper()
	if r.status != status {
		t.Fatalf("bazel-cache exited %d, want %d:\n%s", r.status, status, r.out)
	}
	for _, text := range texts {
		if !strings.Contains(r.out, text) {
			t.Errorf("the output holds no %q:\n%s", text, r.out)
		}
	}
}
