// Package compare runs the comparison of a new question with the questions that a person already
// answered, once for each id that a command makes, and keeps one row of what came of it.
//
// It finds nothing and judges nothing itself: a Finder gives the nearest answered questions, and a
// Judge says which of them settle the new one.
package compare

import (
	"context"
	"errors"
	"log/slog"
	"time"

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
)

// ErrNotFound says that the session started no comparison with the id, or that the viewer no longer
// sees the issue or the document of its question.
var ErrNotFound = errors.New("the session started no comparison with this id")

// ErrBusy is the error of a Finder that let other searches run and had no turn for this one. The
// comparison is then not made for its time.
var ErrBusy = errors.New("no turn to search for answered questions came free")

// Finder finds answered questions. Nearest gives the ids of those nearest to the sought one, nearest
// first, and none that the sought one's viewer may not read.
type Finder interface {
	Nearest(ctx context.Context, sought Sought) ([]string, error)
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

// Judgment is what a Judge says. Named are the indexes of the earlier questions that settle the new
// one, each once. Model and Prompt say what judged, also where the Judge failed.
type Judgment struct {
	Named         []int
	Model, Prompt string
}

// Comparisons starts, reads and ends the comparisons of a server. Judge is nil on a server that has
// no model for it. Build is the commit that the server was built from, or "".
type Comparisons struct {
	Pool   *store.Pool
	Finder Finder
	Judge  Judge
	Clock  clock.Clock
	Log    *slog.Logger
	Build  string
}
