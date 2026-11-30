package fetch

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/quality/internal/testgit"
)

// actionIntegrity is the action half of TestPinnedNodeAndActionIntegrity: Action takes a
// repository at the commit it is asked for, and nothing else.
func actionIntegrity(t *testing.T) {
	files := map[string]string{
		"action.yml":    "name: Paths filter\nruns:\n  using: node24\n  main: dist/index.js\n",
		"dist/index.js": "console.log('filter')\n",
	}
	repo := testgit.Init(t, files)
	commit := testgit.Git(t, repo, "rev-parse", "HEAD")
	testgit.Git(t, repo, "tag", "-a", "v1", "-m", "v1")
	tag := testgit.Git(t, repo, "rev-parse", "v1")
	bare := testgit.Commit(t, repo, nil, []string{"action.yml"}, "no action here")
	setVar(t, &repoURL, func(string) string { return "file://" + repo })

	t.Run("the commit asked for is exported without its .git", func(t *testing.T) {
		cache := Cache{Dir: t.TempDir()}
		dir, err := cache.Action(context.Background(), "dorny/paths-filter", commit)
		if err != nil {
			t.Fatalf("Action: %v", err)
		}
		for name, want := range files {
			got, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil || string(got) != want {
				t.Fatalf("%s holds %q (%v), want %q", name, got, err, want)
			}
		}
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			t.Fatal("the export holds a .git")
		}
		t.Setenv("PATH", t.TempDir())
		if again, err := cache.Action(context.Background(), "dorny/paths-filter", commit); err != nil || again != dir {
			t.Fatalf("the cached action = %q, %v; want %q without git", again, err, dir)
		}
	})

	refusals := []struct {
		name, repo, sha, names string
	}{
		{"a tag whose commit is another object", "dorny/paths-filter", tag, commit},
		{"a commit the repository does not hold", "dorny/paths-filter", strings.Repeat("1", 40), strings.Repeat("1", 40)},
		{"an abbreviated commit", "dorny/paths-filter", commit[:12], commit[:12]},
		{"a ref name", "dorny/paths-filter", "HEAD", "HEAD"},
		{"a repository path that climbs", "../paths-filter", commit, "../paths-filter"},
		{"a repository with three parts", "dorny/paths-filter/x", commit, "dorny/paths-filter/x"},
		{"a commit with no action.yml", "dorny/paths-filter", bare, "action.yml"},
	}
	for _, tc := range refusals {
		t.Run("refuses "+tc.name, func(t *testing.T) {
			cache := Cache{Dir: t.TempDir()}
			_, err := cache.Action(context.Background(), tc.repo, tc.sha)
			if err == nil || !strings.Contains(err.Error(), tc.names) {
				t.Fatalf("Action = %v, want a refusal naming %s", err, tc.names)
			}
			if files := regularFiles(t, cache.Dir); len(files) != 0 {
				t.Fatalf("the refused export is still in the cache: %q", files)
			}
		})
	}
}
