package githubapp

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// sha256Commit and sha256Base are commits of a SHA-256 repository, whose commits, trees and merge
// bases GitHub names in 64 lowercase hex digits.
var (
	sha256Commit = strings.Repeat("c7", 32)
	sha256Base   = strings.Repeat("d8", 32)
)

// TestEachReadOfASHA256RepositoryTakesItsCommits: GitHub names a SHA-256 repository's commits in
// 64 digits, and each read that answers one takes it as it takes a SHA-1 repository's 40: the head
// a branch resolves to (Ref), a check run's head (CheckRun) and a merge base (MergeBase). An
// answer of 63 digits is still refused. Each fails at main, which takes 40 digits alone.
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
	t.Run("MergeBase", func(t *testing.T) {
		t.Parallel()
		client := branchServer(t, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = fmt.Fprint(w, `{"merge_base_commit":{"sha":"`+sha256Base+`"}}`)
		})
		if base, err := client.MergeBase(context.Background(), "ghs_installation", "acme", "widgets", sha256Commit); err != nil || base != sha256Base {
			t.Fatalf("MergeBase = %q, %v; want %s", base, err, sha256Base)
		}
	})
}
