// Package compare compares a new question with the questions that a person already answered, and keeps
// one row of what came of it in near_copy_checks, which the check of new issues fills too.
//
// It finds nothing and judges nothing itself: a Finder gives the nearest answered questions, and a
// Judge says which of them settle the new one.
package compare

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"golang.org/x/sync/semaphore"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/credentialtext"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// JudgeLimit is how long a Judge has, of the contracts.AskComparisonLimit that a whole comparison
// has. A slow search leaves it less.
const JudgeLimit = 14 * time.Second

const (
	mostEarlier = 20
	mostShown   = 5
	saveLimit   = time.Second
)

// ErrStopped says that the server stopped during the comparison.
var ErrStopped = errors.New("the server stopped during the comparison")

// ErrBusy is the error of a Finder that let other searches run and had no turn for this one. The
// comparison is then not made for its time.
var ErrBusy = errors.New("no turn to search for answered questions came free")

// Finder finds answered questions. Vectors embeds the sought one, and Nearest gives the ids of those
// nearest to these vectors, nearest first, and none that the sought one's viewer may not read.
type Finder interface {
	Vectors(ctx context.Context, sought Sought) ([][]float32, error)
	Nearest(ctx context.Context, sought Sought, vectors [][]float32) (ids []string, read string, err error)
}

// Sought is what a Finder looks for: at most Limit questions that were answered before
// AnsweredBefore, in Project or on the Parent of the question's Issue.
type Sought struct {
	Question       string
	Options        []model.AskOption
	Project        string
	Issue, Parent  *string
	Viewer         model.Viewer
	AnsweredBefore time.Time
	Limit          int
}

// Judge says which of the earlier questions settle the new one. An error that wraps
// context.DeadlineExceeded says that it has no time to judge, also where some is left: a quota can
// refuse at once a call that it could not serve in that time. The comparison is then not made for
// its time, and for every other error because of the model.
type Judge interface {
	Settling(ctx context.Context, question Question, earlier []Earlier) (Judgment, error)
}

// Question is the new question as a Judge reads it. Place is the key of its issue, or
// "a project document". Each option is its label, with " — " and its description where it has one.
type Question struct {
	Asked   time.Time
	Place   string
	Text    credentialtext.Masked
	Options []credentialtext.Masked
}

// Earlier is an answered question as a Judge reads it. Options are written as a Question's and
// joined with "; ". Answer is "Chose: " and the chosen options, " | ", and "Wrote: " and the words,
// without the half that the answer lacks. Own is true where the person gave the answer themselves,
// and not an agent for them.
type Earlier struct {
	Ask                       string
	Own                       bool
	Asked, Answered           time.Time
	Place                     string
	Question, Options, Answer credentialtext.Masked
}

// Waited is how long a comparison waited for the embedder, for its turn and its read of the nearest
// questions, and for the Judge, each in milliseconds. A step that did not begin has nil. SearchRead is
// how that read went, in the Finder's word, or "" where it ended before that was known.
type Waited struct {
	EmbedMS    *int64 `json:"embed_ms,omitempty"`
	SearchMS   *int64 `json:"search_ms,omitempty"`
	ModelMS    *int64 `json:"model_ms,omitempty"`
	SearchRead string `json:"search_read,omitempty"`
}

// Attrs are the fields of w in a log line, without those of the steps that did not begin.
func (w Waited) Attrs() []slog.Attr {
	var attrs []slog.Attr
	for _, step := range []struct {
		name string
		ms   *int64
	}{{"embed_ms", w.EmbedMS}, {"search_ms", w.SearchMS}, {"model_ms", w.ModelMS}} {
		if step.ms != nil {
			attrs = append(attrs, slog.Int64(step.name, *step.ms))
		}
	}
	if w.SearchRead != "" {
		attrs = append(attrs, slog.String("search_read", w.SearchRead))
	}
	return attrs
}

// Judgment is what a Judge says. Named are the indexes of the earlier questions that settle the new
// one, each once. Model and Prompt say what judged, also where the Judge failed.
type Judgment struct {
	Named         []int
	Model, Prompt string
}

// Comparisons makes the comparisons of a server and ties each to the question that is then created.
// Judge is nil on a server that has no model for it. Turns holds one turn for each comparison that may
// be open at one time: one that finds none free is not made for its time. Build is the commit that the
// server was built from, or "".
type Comparisons struct {
	Pool   *store.Pool
	Finder Finder
	Judge  Judge
	Turns  *semaphore.Weighted
	Clock  clock.Clock
	Log    *slog.Logger
	Build  string
}
