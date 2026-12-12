//go:build engineparity

package pmdoc

import (
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
)

// The reference index's code contexts (text.CodeRanges, mentions.Mentions with no resolver) and
// the excerpt cuts (mentions.HeadRefs) at three bounds.
func init() {
	origins := text.NewOrigins("https://dispatch.example.com")
	parityFacts["code_ranges"] = func(markdown string) (any, error) {
		return text.CodeRanges(markdown), nil
	}
	parityFacts["mentions"] = func(markdown string) (any, error) {
		return mentions.Mentions(markdown, origins, nil)
	}
	parityFacts["head_refs"] = func(markdown string) (any, error) {
		heads := map[int]string{}
		for _, limit := range []int{24, 80, 280} {
			heads[limit] = mentions.HeadRefs(markdown, limit, "…", origins)
		}
		return heads, nil
	}
}
