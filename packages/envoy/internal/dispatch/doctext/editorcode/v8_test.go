//go:build editorengine

package editorcode_test

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/editorcode"
	"github.com/sjawhar/envoy/internal/dispatch/editorengine"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func TestTheEditorsCodeAnswersAsUnderBun(t *testing.T) {
	t.Parallel()
	engine, err := editorengine.New(editorengine.Config{Instances: 2})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(engine.Close)
	inV8 := editorcode.New(engine, pmdoc.ServedSchema)
	underBun := editorcode.New(bunAnswers(t), pmdoc.ServedSchema)
	compared := 0
	for _, given := range bunExchanges(t) {
		var request struct {
			Pieces []struct {
				Markdown, Source, Place string
				Footnotes               []string
			}
		}
		if err := json.Unmarshal([]byte(given.Request), &request); err != nil {
			t.Fatal(err)
		}
		for _, own := range request.Pieces {
			piece := doctext.Piece{Markdown: own.Markdown, Source: sources[own.Source], Place: places[own.Place], Footnotes: own.Footnotes, WriteBack: true}
			got, want := readOne(t, inV8, piece), readOne(t, underBun, piece)
			if given, held := answerIn(t, got), answerIn(t, want); given != held {
				t.Errorf("%.300q: V8 answers\n%.600s, and Bun\n%.600s", own.Markdown, given, held)
			}
			compared++
		}
	}
	if compared < 1000 {
		t.Errorf("%d pieces were compared, fewer than 1,000", compared)
	}
}

func answerIn(t *testing.T, reading doctext.Reading) string {
	t.Helper()
	refused := ""
	if reading.Refused != nil {
		refused = reading.Refused.Error()
	}
	blocks := blocksIn(t, reading.Blocks)
	reading.Refused, reading.Blocks = nil, nil
	answer, err := json.Marshal([]any{refused, blocks, reading})
	if err != nil {
		t.Fatal(err)
	}
	return string(answer)
}
