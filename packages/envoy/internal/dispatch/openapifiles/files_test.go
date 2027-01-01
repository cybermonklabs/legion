package openapifiles_test

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/openapifiles"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/openapifiles/openapifilestest"
)

func TestEntriesRoundTripAndCatchDrift(t *testing.T) {
	path := filepath.Join(t.TempDir(), "openapi.json")
	original := []byte("{\n  \"openapi\": \"3.1.0\",\n  \"info\": {\n    \"title\": \"test\"\n  },\n  \"paths\": {\n    \"/items\": {}\n  },\n  \"components\": {\n    \"schemas\": {\n      \"Item\": {\n        \"type\": \"string\"\n      }\n    }\n  }\n}\n")
	if err := openapifiles.Write(path, original); err != nil {
		t.Fatal(err)
	}
	got, err := openapifilestest.Read(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, original) {
		t.Fatalf("round trip differs:\n%s", got)
	}
	if err := openapifiles.Check(path, original); err != nil {
		t.Fatal(err)
	}
	declared := []byte("{\n  \"openapi\": \"3.1.0\",\n  \"info\": {\n    \"title\": \"test\"\n  },\n  \"paths\": {},\n  \"components\": {},\n  \"x-dispatch-invocations\": false\n}\n")
	declaredPath := filepath.Join(t.TempDir(), "declared.json")
	if err := openapifiles.Write(declaredPath, declared); err != nil {
		t.Fatal(err)
	}
	got, err = openapifilestest.Read(declaredPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, declared) {
		t.Fatalf("round trip drops the root declaration:\n%s", got)
	}
	if err := openapifiles.Check(declaredPath, declared); err != nil {
		t.Fatal(err)
	}
	entry := filepath.Join(openapifiles.Directory(path), "paths", "%2Fitems.json")
	if err := os.WriteFile(entry, []byte("{\"get\":{}}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := openapifiles.Check(path, original); err == nil {
		t.Fatal("a changed path passed")
	}
	if err := openapifiles.Write(path, original); err != nil {
		t.Fatal(err)
	}
	extra := filepath.Join(openapifiles.Directory(path), "paths", "%2Fextra.json")
	if err := os.WriteFile(extra, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := openapifiles.Check(path, original); err == nil {
		t.Fatal("an extra path passed")
	}
	if err := openapifiles.Write(path, original); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(extra); !os.IsNotExist(err) {
		t.Fatalf("stale entry survived: %v", err)
	}
}

func TestDifferentPathsHaveIndependentEntries(t *testing.T) {
	first, err := openapifiles.Split([]byte(`{"openapi":"3.1.0","paths":{"/a":{}},"components":{"schemas":{}}}`))
	if err != nil {
		t.Fatal(err)
	}
	second, err := openapifiles.Split([]byte(`{"openapi":"3.1.0","paths":{"/a":{},"/b":{}},"components":{"schemas":{}}}`))
	if err != nil {
		t.Fatal(err)
	}
	for name, data := range first {
		if !bytes.Equal(data, second[name]) {
			t.Fatalf("adding /b changed %s", name)
		}
	}
	if len(second) != len(first)+1 {
		t.Fatalf("adding /b changed %d entries", len(second)-len(first))
	}
}

func TestScratchPathAdditionsMergeAndTheMonolithControlConflicts(t *testing.T) {
	for _, monolith := range []bool{true, false} {
		name := "entries merge"
		if monolith {
			name = "monolith control conflicts"
		}
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, "openapi.json")
			run := func(args ...string) error {
				cmd := exec.Command("git", args...)
				cmd.Dir = root
				cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.invalid", "GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.invalid")
				output, err := cmd.CombinedOutput()
				if err != nil {
					return fmt.Errorf("%v: %w: %s", args, err, output)
				}
				return nil
			}
			must := func(args ...string) {
				t.Helper()
				if err := run(args...); err != nil {
					t.Fatal(err)
				}
			}
			write := func(paths string) {
				t.Helper()
				data := []byte(`{"openapi":"3.1.0","info":{},"paths":{` + paths + `},"components":{"schemas":{}}}`)
				if err := openapifiles.Write(path, data); err != nil {
					t.Fatal(err)
				}
				if monolith {
					if err := os.WriteFile(path, data, 0o644); err != nil {
						t.Fatal(err)
					}
				}
				must("add", "-A")
			}
			must("init", "-q", "-b", "base")
			write(`"/base":{}`)
			must("commit", "-qm", "base")
			must("checkout", "-qb", "left")
			write(`"/base":{},"/left":{}`)
			must("commit", "-qm", "add left path")
			must("checkout", "-qb", "right", "base")
			write(`"/base":{},"/right":{}`)
			must("commit", "-qm", "add right path")
			err := run("merge", "--no-edit", "left")
			if monolith {
				if err == nil {
					t.Fatal("the committed monolith did not conflict")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			assembled, err := openapifilestest.Read(path)
			if err != nil {
				t.Fatal(err)
			}
			for _, route := range []string{`"/base"`, `"/left"`, `"/right"`} {
				if !bytes.Contains(assembled, []byte(route)) {
					t.Fatalf("merged document lost %s", route)
				}
			}
		})
	}
}
