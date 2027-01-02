package editorcode

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
)

// Places finds where code, links, questions, answers and the decision card stand, as the editor reads
// each piece.
func (c *codec) Places(ctx context.Context, pieces []doctext.Piece) ([]doctext.Places, error) {
	if len(pieces) == 0 {
		return nil, nil
	}
	request := wireRequest{Op: "find places"}
	for _, piece := range pieces {
		request.Pieces = append(request.Pieces, wirePiece{
			Markdown: piece.Markdown, Source: sourceNames[piece.Source], Place: placeNames[piece.Place], Footnotes: piece.Footnotes,
		})
	}
	encoded, err := encode(request)
	if err != nil {
		return nil, err
	}
	return underOneSchema(ctx, c, func() ([]doctext.Places, error) {
		answer, err := c.engine.Call(ctx, encoded)
		if err != nil {
			return nil, err
		}
		var found []doctext.Places
		if err := json.Unmarshal([]byte(answer), &found); err != nil {
			return nil, fmt.Errorf("decode the answer: %w", err)
		}
		if len(found) != len(pieces) {
			return nil, fmt.Errorf("the places of %d pieces came for %d", len(found), len(pieces))
		}
		return found, nil
	})
}
