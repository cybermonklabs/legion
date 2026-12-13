//go:build engineparity

package pmdoc

import (
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
)

type parityCodeRange struct {
	Start int
	End   int
	Block bool
}

// The reference index's code contexts (text.CodeRanges, mentions.Mentions with no resolver) and
// the excerpt cuts (mentions.HeadRefs) at three bounds.
func init() {
	origins := text.NewOrigins("https://dispatch.example.com")
	parityFacts["code_ranges"] = func(markdown string) (any, error) {
		value, err := parityResult(text.CodeRanges, markdown)
		if err != nil {
			return nil, err
		}
		ranges := value.([]text.CodeRange)
		out := make([]parityCodeRange, len(ranges))
		for index, each := range ranges {
			out[index] = parityCodeRange{Start: each.Start, End: each.End, Block: each.Block}
		}
		return out, nil
	}
	parityFacts["mentions"] = func(markdown string) (any, error) {
		return mentions.Mentions(markdown, origins, nil)
	}
	parityFacts["head_refs"] = func(markdown string) (any, error) {
		heads := map[int]string{}
		for _, limit := range []int{24, 80, 280} {
			value, err := parityResult(mentions.HeadRefs, markdown, limit, "…", origins)
			if err != nil {
				return nil, err
			}
			heads[limit] = value.(string)
		}
		return heads, nil
	}
}
