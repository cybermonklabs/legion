// Package model is the file the block tests of split.go and join.go split: its table,
// testdata/blocks.table, cuts a var block and a const block between parts, and gives another
// const block whole to one part.
package model

import (
	"errors"
	"fmt"
)

// Version comes before the first start, so the skeleton keeps it.
const Version = "1"

// The refusals of the package, which three parts and the skeleton share.
var (
	// ErrAskMissing is an ask no row holds.
	ErrAskMissing = errors.New("ask missing")
	ErrAskClosed  = errors.New("ask closed") // a closed ask takes no answer
	ErrTask       = errors.New("task")
	ErrTaskLate   = fmt.Errorf("%w: late", ErrTask) // past its due date

	// ErrNoteEmpty is a note with no text.
	ErrNoteEmpty      = errors.New("note empty")
	ErrNoteTooLongNow = errors.New("note too long")
	ErrUnknown        = errors.New("unknown")
	ErrAskStale       = errors.New("ask stale")
)

// The kinds of a task, which its part holds whole.
const (
	TaskOpen = "open"
	TaskDone = "done"
)

// The limits of a note and of an ask, which two parts share.
const (
	NoteMax = 4000
	AskMax  = 200
)

// Describe names a task's kind.
func Describe(kind string) string {
	return fmt.Sprint("task ", kind)
}
