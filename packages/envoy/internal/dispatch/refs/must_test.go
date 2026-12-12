package refs

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// mustExtract is text.Extract, failing t where the Markdown engine reads no syntax of body.
func mustExtract(t testing.TB, body string, origins text.Origins) []text.Ref {
	t.Helper()
	found, err := text.Extract(body, origins)
	if err != nil {
		t.Fatalf("text.Extract(%.80q): %v", body, err)
	}
	return found
}

// mustExtractAt is text.ExtractAt, failing t where the Markdown engine reads no syntax of body.
func mustExtractAt(t testing.TB, body string, origins text.Origins) []text.Located {
	t.Helper()
	located, err := text.ExtractAt(body, origins)
	if err != nil {
		t.Fatalf("text.ExtractAt(%.80q): %v", body, err)
	}
	return located
}

// mustMentions is r.Mentions, failing t where the Markdown engine reads no syntax of body.
func (r *Reader) mustMentions(t testing.TB, body string) []text.Located {
	t.Helper()
	located, err := r.Mentions(body)
	if err != nil {
		t.Fatalf("Mentions(%.80q): %v", body, err)
	}
	return located
}

// mustMentionExcerpts is MentionExcerpts, failing t where the Markdown engine cuts no excerpt.
func mustMentionExcerpts(t testing.TB, markdown string, blocks []model.ArtifactBlock, located []text.Located, origins text.Origins) map[Target]model.GraphExcerpt {
	t.Helper()
	excerpts, err := MentionExcerpts(markdown, blocks, located, origins)
	if err != nil {
		t.Fatalf("MentionExcerpts(%.80q): %v", markdown, err)
	}
	return excerpts
}
