package doctext

import (
	"context"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// Admit admits a stored text by the schema version that it declares. Where that is refused, codec reads
// the text to name the element that this build does not know, and the error is that of codec where it
// gives no answer.
func Admit(ctx context.Context, codec Codec, declared int, markdown string) error {
	var failed error
	err := pmdoc.AdmitDeclaredWith(declared, func() error {
		reading, err := readStored(ctx, codec, markdown)
		failed = err
		return reading.Refused
	})
	if failed != nil {
		return failed
	}
	return err
}

// ReadStored reads the Markdown of a stored version as a document. A block whose Markdown carries no id
// gets one from mint, or a random one where mint is nil. The error is the refusal of the text, or the
// error of codec where that gives no answer (ErrNoAnswer).
func ReadStored(ctx context.Context, codec Codec, markdown string, mint func() string) (*pmdoc.Node, Reading, error) {
	tree, reading, err := ReadUnstamped(ctx, codec, markdown)
	if err == nil {
		pmdoc.EnsureBlockIDsWith(tree, mint)
	}
	return tree, reading, err
}

// ReadUnstamped is ReadStored where the caller gives the ids: a block whose Markdown carries none has
// none.
func ReadUnstamped(ctx context.Context, codec Codec, markdown string) (*pmdoc.Node, Reading, error) {
	reading, err := readStored(ctx, codec, markdown)
	if err == nil {
		err = reading.Refused
	}
	if err != nil {
		return nil, reading, err
	}
	return &pmdoc.Node{Type: "doc", Children: reading.Blocks}, reading, nil
}

func readStored(ctx context.Context, codec Codec, markdown string) (Reading, error) {
	readings, err := codec.Read(ctx, []Piece{{Markdown: markdown, Source: Stored, Place: Whole}})
	if err != nil {
		return Reading{}, err
	}
	return readings[0], nil
}

// ReadSource lists the blocks of a stored text, as Reading.Source does. A text that codec refuses has
// a list too where codec can make one. Otherwise the error is the refusal, or that of codec.
func ReadSource(ctx context.Context, codec Codec, markdown string) ([]pmdoc.SourceBlock, error) {
	reading, err := readStored(ctx, codec, markdown)
	if err == nil && reading.Source == nil {
		err = reading.Refused
	}
	return reading.Source, err
}

var taskBoxes = []string{"[ ]", "[x]", "[X]", "[\t]"}

// CountTasks counts the task items of a stored text. In a text that codec refuses it counts those of the
// blocks that can be read all the same, and the error is the refusal only where no block can be read.
func CountTasks(ctx context.Context, codec Codec, markdown string) (pmdoc.TaskProgress, error) {
	if !slices.ContainsFunc(taskBoxes, func(box string) bool { return strings.Contains(markdown, box) }) {
		return pmdoc.TaskProgress{}, nil
	}
	reading, err := readStored(ctx, codec, markdown)
	if err == nil && len(reading.Blocks) == 0 {
		err = reading.Refused
	}
	return pmdoc.CountTasks(&pmdoc.Node{Type: "doc", Children: reading.Blocks}), err
}
