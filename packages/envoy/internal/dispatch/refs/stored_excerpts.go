package refs

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
)

// ReadBodyAhead reads with texts what the write of a comment or a message with the body body asks, so
// that a write that calls it before its transaction opens asks nothing inside it. An error is that of
// doctext.Codec.Read and Codec.Places.
func ReadBodyAhead(ctx context.Context, texts *doctext.Texts, body string, origins text.Origins) error {
	if err := texts.ReadAhead(ctx, body); err != nil {
		return err
	}
	blocks, err := itemblocks.Split(ctx, texts, body)
	if err != nil {
		return err
	}
	return readExcerptsAhead(ctx, texts, body, blocks, origins)
}

// ReadAskAhead is ReadBodyAhead for a write of ask.
func ReadAskAhead(ctx context.Context, texts *doctext.Texts, ask model.Ask, origins text.Origins) error {
	if err := texts.ReadAhead(ctx, AskTexts(ask)...); err != nil {
		return err
	}
	return readExcerptsAhead(ctx, texts, ask.Question, AskParts(ask), origins)
}

func readExcerptsAhead(ctx context.Context, texts *doctext.Texts, body string, blocks []itemblocks.Block, origins text.Origins) error {
	_, err := texts.Heads(ctx, append(blockCuts(blocks), ItemCut(body)), origins)
	return err
}

func blockExcerpts(ctx context.Context, texts *doctext.Texts, blocks []itemblocks.Block, origins text.Origins) ([]string, error) {
	return texts.Heads(ctx, blockCuts(blocks), origins)
}

func blockCuts(blocks []itemblocks.Block) []mentions.Cut {
	cuts := make([]mentions.Cut, len(blocks))
	for index, block := range blocks {
		cuts[index] = BlockCut(block.Text)
	}
	return cuts
}
