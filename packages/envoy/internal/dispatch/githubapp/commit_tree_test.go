package githubapp

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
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

func TestGitCommitReadsACommitWhoseSignedTextIsLong(t *testing.T) {
	tree := "abcdef0123456789abcdef0123456789abcdef01"
	line := "* a squashed pull request's message line\n"
	for _, tc := range []struct {
		name      string
		signed    int
		pastBound bool
	}{
		{name: "a signed text of 1,000 bytes", signed: 1_000},
		{name: "a signed text of 1,724,755 bytes", signed: 1_724_755},
		{name: "an answer past the poll bound", signed: PollResponseLimit/2 + 1, pastBound: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text := strings.Repeat(line, tc.signed/len(line)+1)[:tc.signed]
			answer, err := json.Marshal(map[string]any{
				"sha": checkRunCommit, "tree": map[string]any{"sha": tree}, "parents": []any{map[string]any{"sha": tree}},
				"committer": map[string]any{"date": "2026-12-07T10:00:05Z"}, "message": text,
				"verification": map[string]any{"verified": true, "reason": "valid", "payload": "tree " + tree + "\n\n" + text},
			})
			if err != nil || len(answer) <= 2*tc.signed || (len(answer) > PollResponseLimit) != tc.pastBound {
				t.Fatalf("control: the answer is %d bytes (%v); want the text of %d bytes twice, and past %d for the last row alone", len(answer), err, tc.signed, PollResponseLimit)
			}
			client, _ := startPollGitHub(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(answer) })
			got, err := client.GitCommit(t.Context(), "token", "acme", "web", checkRunCommit)
			if tc.pastBound {
				var tooLarge *ResponseTooLargeError
				if !errors.As(err, &tooLarge) || tooLarge.Limit != PollResponseLimit {
					t.Fatalf("GitCommit = %v; want a *ResponseTooLargeError at %d", err, PollResponseLimit)
				}
				return
			}
			if err != nil || got.Tree != tree || len(got.Message) != tc.signed {
				t.Fatalf("GitCommit of an answer of %d bytes = tree %q, a message of %d bytes, %v; want its tree and message", len(answer), got.Tree, len(got.Message), err)
			}
		})
	}
}
