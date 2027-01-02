package doctext

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
)

// Heads cuts each of cuts to the head that a write stores, at a place no reference crosses
// (mentions.HeadRefs). An error is that of Codec.Places, and then there is no head to store.
func (t *Texts) Heads(ctx context.Context, cuts []mentions.Cut, origins text.Origins) ([]string, error) {
	if t == nil || t.codec.Writer() != EditorWriter {
		return goHeads(cuts, origins), nil
	}
	var failure error
	heads := editorHeads(cuts, origins, func(pieces []Piece) []*Places {
		answers := make([]*Places, len(pieces))
		for _, place := range []Place{Whole, Inside} {
			var texts []string
			var of []int
			for index, piece := range pieces {
				if piece.Place == place {
					texts, of = append(texts, piece.Markdown), append(of, index)
				}
			}
			if len(texts) == 0 || failure != nil {
				continue
			}
			var places []Places
			places, failure = t.Places(ctx, place, texts...)
			for at := range places {
				answers[of[at]] = &places[at]
			}
		}
		return answers
	})
	if failure != nil {
		return nil, failure
	}
	return heads, nil
}

func goHeads(cuts []mentions.Cut, origins text.Origins) []string {
	heads := make([]string, len(cuts))
	for index, cut := range cuts {
		heads[index] = cut.Head(origins)
	}
	return heads
}

func editorHeads(cuts []mentions.Cut, origins text.Origins, read func(pieces []Piece) []*Places) []string {
	return mentions.Heads(cuts, origins, mentions.MarksReader{
		Name: fmt.Sprintf("%d of schema %d", EditorWriter, pmdoc.ServedSchema().Serial()),
		Read: func(windows []mentions.Window) []*mentions.Marks {
			pieces := make([]Piece, len(windows))
			for index, window := range windows {
				pieces[index] = Piece{Markdown: window.Text, Source: Stored, Place: Whole}
				if window.Piece {
					pieces[index].Place = Inside
				}
			}
			marks := make([]*mentions.Marks, len(windows))
			for index, places := range read(pieces) {
				if places != nil {
					marks[index] = &mentions.Marks{Code: places.Code, Links: places.Links}
				}
			}
			return marks
		},
	})
}
