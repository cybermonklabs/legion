package refs

import (
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

func (s *referencedBySeed) indexedBlockLinks(document string, version int, at time.Time, paragraphs ...string) {
	s.t.Helper()
	markdown := strings.Join(paragraphs, "\n")
	var blocks []model.ArtifactBlock
	from := 0
	for index, paragraph := range paragraphs {
		blocks = append(blocks, model.ArtifactBlock{ID: "b" + strconv.Itoa(index+1), Type: "paragraph", From: from, To: from + len(paragraph)})
		from += len(paragraph) + 1
	}
	located := text.ExtractAt(markdown, referencedByOrigins)
	_, won, write, err := IndexBlocks(s.ctx, s.tx, versions.HeadForm, document, version, at, markdown, blocks, located, nil, referencedByOrigins, TypedFacts{})
	if err != nil || !won {
		s.t.Fatalf("index version %d of %s (won %v): %v", version, document, won, err)
	}
	if err := graphstore.Caused(s.ctx, s.tx, write, graphstore.NoEvent); err != nil {
		s.t.Fatalf("append what version %d of %s stated: %v", version, document, err)
	}
}
