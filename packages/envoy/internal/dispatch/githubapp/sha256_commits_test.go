package githubapp

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// sha256Commit and sha256Parent are commits of a SHA-256 repository, whose commits, trees and
// parents GitHub names in 64 lowercase hex digits.
var (
	sha256Commit = strings.Repeat("c7", 32)
	sha256Parent = strings.Repeat("d8", 32)
)

// TestEachReadOfASHA256RepositoryTakesItsCommits: GitHub names a SHA-256 repository's commits in
// 64 digits, and each read that answers one takes it as it takes a SHA-1 repository's 40: the head
// a branch resolves to (Ref), a check run's head (CheckRun), and a commit's root tree and parents
// (GitCommit). An answer of 63 digits is still refused. Each fails where the read takes 40 digits
// alone.
func TestEachReadOfASHA256RepositoryTakesItsCommits(t *testing.T) {
	t.Parallel()
	t.Run("Ref", func(t *testing.T) {
		t.Parallel()
		client, token := newReaderFixture(t, &fakeGitHub{t: t, commits: map[string]string{"main": sha256Commit, "short": sha256Commit[:63]}})
		if sha, err := client.Ref(context.Background(), token, "legion", "arch", "main"); err != nil || sha != sha256Commit {
			t.Fatalf("Ref = %q, %v; want %s", sha, err, sha256Commit)
		}
		if sha, err := client.Ref(context.Background(), token, "legion", "arch", "short"); err == nil {
			t.Fatalf("Ref of a 63-digit answer = %q, want an error", sha)
		}
	})
	t.Run("CheckRun", func(t *testing.T) {
		t.Parallel()
		client, _ := startPollGitHub(t, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = fmt.Fprintf(w, `{"id":97,"name":"go-checks","head_sha":%q,"app":{"id":15368}}`, sha256Commit)
		})
		if run, err := client.CheckRun(context.Background(), "installation-token", "acme", "web", 97); err != nil || run.HeadSHA != sha256Commit {
			t.Fatalf("CheckRun = %+v, %v; want the run at %s", run, err, sha256Commit)
		}
	})
	t.Run("GitCommit", func(t *testing.T) {
		t.Parallel()
		tree := strings.Repeat("e9", 32)
		for _, tc := range []struct {
			name, parent string
			whole        bool
		}{{"a 64-digit parent", sha256Parent, true}, {"a 63-digit parent", sha256Parent[:63], false}} {
			client, _ := startPollGitHub(t, func(w http.ResponseWriter, _ *http.Request) {
				_, _ = fmt.Fprintf(w, `{"sha":%q,"tree":{"sha":%q},"parents":[{"sha":%q}]}`, sha256Commit, tree, tc.parent)
			})
			commit, err := client.GitCommit(context.Background(), "installation-token", "acme", "web", sha256Commit)
			switch {
			case tc.whole && (err != nil || commit.Tree != tree || len(commit.Parents) != 1 || commit.Parents[0] != sha256Parent):
				t.Fatalf("%s: GitCommit = %+v, %v; want tree %s and parent %s", tc.name, commit, err, tree, sha256Parent)
			case !tc.whole && err == nil:
				t.Fatalf("%s: GitCommit = %+v, want an error", tc.name, commit)
			}
		}
	})
}
