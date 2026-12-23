package githubapp

import (
	"fmt"
	"net/http"
	"testing"
)

func TestCommitTreeReadsTheRootTree(t *testing.T) {
	tree := "abcdef0123456789abcdef0123456789abcdef01"
	client, fake := startPollGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, `{"sha":%q,"tree":{"sha":%q}}`, checkRunCommit, tree)
	})
	got, err := client.CommitTree(t.Context(), "token", "acme", "web", checkRunCommit)
	if err != nil || got != tree {
		t.Fatalf("tree = %q, %v, want %q", got, err, tree)
	}
	if sent := fake.last(t); sent.path != "/repos/acme/web/git/commits/"+checkRunCommit {
		t.Fatalf("read %+v", sent)
	}
}

func TestCommitTreeRefusesMissingOrWrongCommitAndTree(t *testing.T) {
	for _, answer := range []string{`{}`, `{"sha":"wrong","tree":{"sha":"abcdef0123456789abcdef0123456789abcdef01"}}`, `{"sha":"0123456789abcdef0123456789abcdef01234567","tree":{"sha":"short"}}`} {
		t.Run(answer, func(t *testing.T) {
			client, _ := startPollGitHub(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = fmt.Fprint(w, answer) })
			if got, err := client.CommitTree(t.Context(), "token", "acme", "web", checkRunCommit); err == nil || got != "" {
				t.Fatalf("tree = %q, %v", got, err)
			}
		})
	}
}

// A committer date GitHub answers in a form the read cannot parse leaves the commit with no date,
// and the read of its tree, parents and message still answers: before the date was read, no date
// could fail it.
func TestGitCommitReadsACommitterDateItCannotParseAsNone(t *testing.T) {
	tree := "abcdef0123456789abcdef0123456789abcdef01"
	message := "A change (#7)\n\nTrain-Run: 41\nTrain-Member: #7 " + tree
	client, _ := startPollGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, `{"sha":%q,"tree":{"sha":%q},"parents":[{"sha":%q}],"committer":{"date":"Sun Dec 20 10:00:05 2026"},"message":%q}`, checkRunCommit, tree, tree, message)
	})
	got, err := client.GitCommit(t.Context(), "token", "acme", "web", checkRunCommit)
	if err != nil || got.Tree != tree || len(got.Parents) != 1 || !got.CommittedAt.IsZero() || got.Message != message {
		t.Fatalf("commit = %+v, %v; want its tree, parent and message, and no date", got, err)
	}
}
