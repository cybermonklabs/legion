package doctext

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/bytelru"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const (
	keptTextsBytes     = 16 << 20
	keptTextEntryBytes = 256
)

// Texts reads the texts of comments, questions and messages with the Codec of the process, and keeps
// the answers. So a write reads its text before its transaction opens, and asks again inside it
// without a call to the Codec. A nil Texts reads with the server's Go code.
type Texts struct {
	codec Codec
	kept  *bytelru.Cache[textKey, []byte]
}

// NewTexts is a Texts that reads with codec.
func NewTexts(codec Codec) *Texts {
	return &Texts{codec: codec, kept: bytelru.New[textKey, []byte](keptTextsBytes)}
}

type textKey struct {
	question string
	place    Place
	schema   uint64
	text     [sha256.Size]byte
}

// Division is the top-level blocks of a text, or Refused where the text cannot be read.
type Division struct {
	Refused bool
	Blocks  []TopBlock
}

// TopBlock is the type of a top-level block and the byte where it starts, or -1 where no byte stands
// for it.
type TopBlock struct {
	Type  string
	Start int
}

// Divide answers how each of texts divides into blocks. An error is that of Codec.Read.
func (t *Texts) Divide(ctx context.Context, texts ...string) ([]Division, error) {
	return ask(ctx, t, "divide", Whole, texts, divisions)
}

// Places answers what stands where in each of texts, which all stand in one place. An error is that of
// Codec.Places.
func (t *Texts) Places(ctx context.Context, place Place, texts ...string) ([]Places, error) {
	return ask(ctx, t, "places", place, texts, Codec.Places)
}

func divisions(codec Codec, ctx context.Context, pieces []Piece) ([]Division, error) {
	readings, err := codec.Read(ctx, pieces)
	if err != nil {
		return nil, err
	}
	divided := make([]Division, len(readings))
	for index, reading := range readings {
		if reading.Refused != nil {
			divided[index].Refused = true
			continue
		}
		for at, block := range reading.Blocks {
			divided[index].Blocks = append(divided[index].Blocks, TopBlock{Type: block.Type, Start: reading.Starts[at]})
		}
	}
	return divided, nil
}

func ask[Answer any](
	ctx context.Context, texts *Texts, question string, place Place, bodies []string,
	read func(Codec, context.Context, []Piece) ([]Answer, error),
) ([]Answer, error) {
	pieces := make([]Piece, len(bodies))
	for index, body := range bodies {
		pieces[index] = Piece{Markdown: body, Source: Stored, Place: place}
	}
	if texts == nil {
		return read(Go(), ctx, pieces)
	}
	var unread []int
	keyOf := func(schema pmdoc.Schema, body string) textKey {
		return textKey{question: question, place: place, schema: schema.Serial(), text: sha256.Sum256([]byte(body))}
	}
	answers, schema, err := pmdoc.UnderOneSchema(ctx, func(schema pmdoc.Schema) ([]Answer, error) {
		answers := make([]Answer, len(pieces))
		unread = unread[:0]
		var asked []Piece
		for index, piece := range pieces {
			if kept, held := texts.kept.Get(keyOf(schema, piece.Markdown)); held {
				if err := json.Unmarshal(kept, &answers[index]); err != nil {
					return nil, fmt.Errorf("decode what was read in a text: %w", err)
				}
				continue
			}
			unread, asked = append(unread, index), append(asked, piece)
		}
		if len(asked) == 0 {
			return answers, nil
		}
		read, err := read(texts.codec, ctx, asked)
		if err != nil {
			return nil, err
		}
		for at, index := range unread {
			answers[index] = read[at]
		}
		return answers, nil
	})
	if err != nil {
		return nil, err
	}
	for _, index := range unread {
		kept, err := json.Marshal(answers[index])
		if err != nil {
			return nil, fmt.Errorf("encode what was read in a text: %w", err)
		}
		texts.kept.PutSize(keyOf(schema, bodies[index]), kept, int64(len(kept)+keptTextEntryBytes))
	}
	return answers, nil
}
