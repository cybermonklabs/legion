package docs

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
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

// mustMentions is reader.Mentions, failing t where the Markdown engine reads no syntax of body.
func mustMentions(t testing.TB, reader *refs.Reader, body string) []text.Located {
	t.Helper()
	located, err := reader.Mentions(body)
	if err != nil {
		t.Fatalf("Mentions(%.80q): %v", body, err)
	}
	return located
}

// mustMentionExcerpts is refs.MentionExcerpts of markdown's mentions as reader reads them,
// failing t where the Markdown engine reads no syntax of markdown or cuts no excerpt.
func mustMentionExcerpts(t testing.TB, reader *refs.Reader, markdown string, blocks []model.ArtifactBlock, origins text.Origins) map[refs.Target]model.GraphExcerpt {
	t.Helper()
	excerpts, err := refs.MentionExcerpts(markdown, blocks, mustMentions(t, reader, markdown), origins)
	if err != nil {
		t.Fatalf("refs.MentionExcerpts(%.80q): %v", markdown, err)
	}
	return excerpts
}
