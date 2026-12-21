package registry_test

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/moves/internal/check"
	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/manifest"
	"github.com/sjawhar/legion/tools/moves/internal/tsbridge"
)

// A comparison has only the registry directory and changed-path facts the immutability check
// reads. A new directory also needs the two complete trees and the raw Git map-ordering logs.
type comparison struct {
	Base, Head string
	BaseIDs    []byte `json:"base_ids"`
	HeadIDs    []byte `json:"head_ids"`
	MainIDs    []byte `json:"main_ids"`
	Changed    []byte
	BaseTree   string `json:"base_tree"`
	HeadTree   string `json:"head_tree"`
	Logs       map[string][]byte
}

func splitPaths(raw []byte) []string {
	if len(raw) == 0 {
		return nil
	}
	return strings.Split(string(raw), "\x00")
}

func runfile(t *testing.T, variable string) string {
	t.Helper()
	path := os.Getenv(variable)
	if path == "" {
		t.Fatalf("Bazel did not declare %s", variable)
	}
	return filepath.Join(os.Getenv("TEST_SRCDIR"), path)
}

func checkDeclared(t *testing.T) {
	t.Helper()
	path := runfile(t, "LEGION_REGISTRY_COMPARISON")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var data struct {
		State, Mode  string
		ObjectFormat string `json:"object_format"`
		Entries      []comparison
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		t.Fatal(err)
	}
	switch data.State {
	case "none":
		t.Skip("this run has no base (CI_COMPARISON_KIND=none): no registry map is checked against a base")
	case "unset":
		t.Fatal("Bazel registry test requires LEGION_BASE_SHA or CI_COMPARISON_KIND=none; use go test for the local origin/main comparison")
	case "base":
		if data.Entries == nil || (data.Mode != "head" && data.Mode != "merged-range") {
			t.Fatalf("missing registry comparisons or unknown mode %q", data.Mode)
		}
	default:
		t.Fatalf("unknown registry comparison state %q", data.State)
	}

	ctx := t.Context()
	var r *gitx.Repo
	var ids []string
	for _, entry := range data.Entries {
		kept := splitPaths(entry.HeadIDs)
		added := manifest.AddedIDs(splitPaths(entry.BaseIDs), kept)
		if len(added) > 0 {
			if entry.BaseTree == "" || entry.HeadTree == "" || entry.Base == "" || entry.Head == "" {
				t.Fatal("new registry directories need complete base and head trees and their commit IDs")
			}
			if r == nil {
				setupMoveTools(t)
				var stopBridge func() error
				ctx, stopBridge = tsbridge.With(tsbridge.WithTypeScript(ctx, runfile(t, "LEGION_REGISTRY_TYPESCRIPT")))
				t.Cleanup(func() {
					if err := stopBridge(); err != nil {
						t.Error(err)
					}
				})
				r = loadTrees(t, filepath.Join(filepath.Dir(path), "trees.pack"), data.ObjectFormat)
			}
			moves, err := manifest.ReadOrdered(ctx, r, entry.HeadTree, entry.Head, entry.Base, added, func(tip, stop string) ([]byte, error) {
				log, ok := entry.Logs[tip+" "+stop]
				if !ok {
					return nil, fmt.Errorf("no declared registry ordering history for %s..%s", stop, tip)
				}
				return log, nil
			})
			if err != nil {
				failRegistry(t, err)
			}
			for _, move := range moves {
				ids = append(ids, move.ID)
				if err := check.CheckRegeneratesTrees(ctx, r, entry.HeadTree, entry.BaseTree, move); err != nil {
					t.Errorf("registry entry %s against %s: %v", entry.Head, entry.Base, err)
				}
			}
		}
		if err := check.CheckUneditedPaths("the checked head", "its selected base", splitPaths(entry.MainIDs), kept, splitPaths(entry.Changed)); err != nil {
			t.Error(err)
		}
	}
	t.Logf("checked registry maps [%s] in %d %s comparisons", strings.Join(ids, " "), len(data.Entries), data.Mode)
}

func setupMoveTools(t *testing.T) {
	t.Helper()
	goBin, err := filepath.EvalSymlinks(runfile(t, "LEGION_REGISTRY_GO"))
	if err != nil {
		t.Fatal(err)
	}
	bun := runfile(t, "LEGION_REGISTRY_BUN")
	t.Setenv("PATH", strings.Join([]string{filepath.Dir(bun), filepath.Dir(goBin), os.Getenv("PATH")}, string(os.PathListSeparator)))
	t.Setenv("GOROOT", filepath.Dir(filepath.Dir(goBin)))
	tmp := t.TempDir()
	t.Setenv("GOCACHE", filepath.Join(tmp, "cache"))
	t.Setenv("GOMODCACHE", filepath.Join(tmp, "modcache"))
	t.Setenv("GOPATH", filepath.Join(tmp, "gopath"))
	t.Setenv("GOTOOLCHAIN", "local")
	t.Setenv("GOENV", "off")
	t.Setenv("GOPROXY", "off")
}

func loadTrees(t *testing.T, path, format string) *gitx.Repo {
	t.Helper()
	if format != "sha1" && format != "sha256" {
		t.Fatalf("unknown comparison object format %q", format)
	}
	pack, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := pack.Close(); err != nil {
			t.Error(err)
		}
	}()
	dir := t.TempDir()
	r := &gitx.Repo{Dir: dir, GitDir: dir}
	if _, err := r.Run(t.Context(), nil, "init", "--bare", "--template=", "--object-format="+format); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), "git", "--git-dir="+dir, "index-pack", "--stdin")
	cmd.Dir = dir
	cmd.Stdin = pack
	cmd.Env = append(slices.DeleteFunc(os.Environ(), func(s string) bool { return strings.HasPrefix(s, "GIT_") }),
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("read registry tree pack: %v\n%s", err, out)
	}
	return r
}
