package mergebotstore_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

func TestASilentHeadStaysUntilGitHubAnswersOrTheHeadMoves(t *testing.T) {
	t.Parallel()
	s, _ := openStore(t)
	const repo = "acme/silent"
	for _, h := range []mergebot.SilentHead{
		{Number: 1, Head: "head-1", Fact: mergebot.LeftOutFactPullRequest, Reason: "GitHub does not answer the merge bot's read of #1"},
		{Number: 2, Head: "head-2", Fact: mergebot.LeftOutFactChangedFiles, Reason: "GitHub does not list the files of #2"},
		{Number: 3, Head: "head-3", Fact: mergebot.LeftOutFactLayerBase, Reason: "GitHub does not answer the base of #3"},
		{Number: 1, Head: "head-1", Fact: mergebot.LeftOutFactChangedFiles, Reason: "a second departure of the same head"},
	} {
		if err := s.RecordSilentHead(t.Context(), repo, h); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.RecordSilentHead(t.Context(), "acme/other", mergebot.SilentHead{Number: 1, Head: "head-1", Fact: mergebot.LeftOutFactPullRequest}); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordSilentHead(t.Context(), repo, mergebot.SilentHead{Number: 4, Head: "head-4"}); err == nil {
		t.Fatal("a silent head without a fact was stored")
	}
	open := []mergebot.Member{{Number: 1, Head: "head-1"}, {Number: 2, Head: "head-2"}, {Number: 3, Head: "head-3"}}
	read := func(candidates []mergebot.Member) []int {
		t.Helper()
		heads, err := s.SilentHeads(t.Context(), repo, candidates)
		if err != nil {
			t.Fatal(err)
		}
		var numbers []int
		for _, h := range heads {
			if h.Since.IsZero() || h.Reason == "" {
				t.Fatalf("silent head %+v lacks its time or reason", h)
			}
			numbers = append(numbers, h.Number)
		}
		return numbers
	}
	heads, err := s.SilentHeads(t.Context(), repo, open[:1])
	if err != nil || len(heads) != 1 || heads[0].Fact != mergebot.LeftOutFactPullRequest || heads[0].Reason != "GitHub does not answer the merge bot's read of #1" {
		t.Fatalf("silent heads of #1 = %+v, %v; want the first departure's fact and reason alone", heads, err)
	}
	if got := read(open); !slices.Equal(got, []int{1, 2, 3}) {
		t.Fatalf("silent heads = %v, want #1, #2 and #3", got)
	}
	if got := read([]mergebot.Member{{Number: 1, Head: "head-1b"}}); len(got) != 0 {
		t.Fatalf("a moved head reads the silent head of its former head: %v", got)
	}
	moved := []mergebot.Member{{Number: 1, Head: "head-1"}, {Number: 2, Head: "head-2b"}}
	if err := s.ForgetSilentHeads(t.Context(), repo, moved, []mergebot.Member{{Number: 1, Head: "head-1"}}); err != nil {
		t.Fatal(err)
	}
	if got := read(open); len(got) != 0 {
		t.Fatalf("after GitHub answered #1, #2 moved and #3 closed, silent heads = %v, want none", got)
	}
	others, err := s.SilentHeads(t.Context(), "acme/other", open[:1])
	if err != nil || len(others) != 1 {
		t.Fatalf("another repository's silent head = %+v, %v; want it kept", others, err)
	}
}
