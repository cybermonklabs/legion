// Package goingplan builds the rows a person reviews before a command-bar change.
package goingplan

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
)

// MaxRows is the most changes one plan holds.
const MaxRows = 50

// Holder identifies the holder of the issue's claim as shown to the person.
type Holder struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

// Observation is the person-visible result of inspecting a proposed change.
// Before may include inherited priority for display; it is not a value to write back. Tag is the
// ETag of the read Before came from, where the call's route takes If-Match; it is never stored.
// Leaves says, for a row whose call has no Undo, what an Undo of the run leaves behind of it, as its
// route declares: that a record it makes stays, or that what it sends is sent.
// Also says, in fixed words with counts and the keys of issues that the row's person sees, what the
// change does beside what Says names, such as the questions a close withdraws or the closed issues a
// reopen also reopens; Undo names each of these it leaves. For a call whose record lies past
// the pages of its list that Dispatch reads, Also says instead that Dispatch could not read what the
// change changes, and Before is null. Was is what the call's target
// held as its row was shown, such as the text of each block a block edit changes, read as the
// person once when the row is planned or shown anew, for the person to see beside the change: an
// approval reads only the target's record, keeps it, and never compares it or writes it back.
// Asks and Under are, for a change of an issue whose Also counts them, the ids of the issue's asks
// and the keys of the issues under it at any depth, closed ones too, as the read found them for
// SameSinceShown; they are never stored or sent.
type Observation struct {
	Item     string                `json:"item"`
	Issue    string                `json:"issue,omitempty"`
	Fields   []string              `json:"fields,omitempty"`
	Before   json.RawMessage       `json:"before"`
	After    json.RawMessage       `json:"after"`
	Claim    *Holder               `json:"claim,omitempty"`
	Undoable bool                  `json:"undoable"`
	Leaves   goingapi.Leaves       `json:"leaves,omitempty" enum:"stays,sent"`
	Editable []string              `json:"editable,omitempty"`
	Says     string                `json:"says,omitempty"`
	Also     string                `json:"also,omitempty"`
	Was      json.RawMessage       `json:"was,omitempty"`
	Document *DocumentAt           `json:"document,omitempty"`
	Values   []goingapi.Value      `json:"values,omitempty"`
	Source   *Source               `json:"source,omitempty"`
	Deleted  bool                  `json:"-"`
	Keeps    goingtools.WriteClass `json:"-"`
	Tag      string                `json:"-"`
	Asks     []string              `json:"-"`
	Under    []string              `json:"-"`
}

// Row is a proposed change. Needs names zero-based earlier rows, not issue IDs. Created is the
// key of the issue a done row filed, Reason says in words why a row failed or was skipped,
// Unchanged says a done row's write found its change already made and changed nothing, and Retry
// says a failed row's refusal may pass when the person asks for the change again; only a read of
// the plan fills them, from what the rows' landings recorded. Delivered says what became of the
// message a done row sent, or of each recipient's message of a broadcast it sent, read from their
// delivery attempts on each read of the plan. A row that Carry carried from the
// plan of the run its run continues says what became of it there: OutcomeUnknown that its call was
// sent there with no outcome kept, so the change may have been made, and ChangedSinceApproval that
// its item no longer holds what its person approved there. ChangedSinceApproval also marks a row that
// its write put back to waiting, since its item no longer held what its person approved, so a read
// of the plan says why it waits again. CallKey is the request key its call was
// sent under there, which CallKey gives it again while it sends the same call. Tries is how many
// times its approved change was sent in this plan.
type Row struct {
	Number               int                   `json:"row"`
	Tool                 string                `json:"tool"`
	Class                goingtools.WriteClass `json:"class" enum:"field,link,claim,create_plain,document,call"`
	State                string                `json:"state" enum:"waiting,approved,done,failed,skipped,unknown"`
	Arguments            json.RawMessage       `json:"arguments"`
	Needs                []int                 `json:"needs"`
	Created              string                `json:"created,omitempty"`
	Reason               string                `json:"reason,omitempty"`
	Unchanged            bool                  `json:"unchanged,omitempty"`
	Retry                bool                  `json:"retry,omitempty"`
	Delivered            []Delivered           `json:"delivered,omitempty"`
	OutcomeUnknown       bool                  `json:"outcome_unknown,omitempty"`
	ChangedSinceApproval bool                  `json:"changed_since_approval,omitempty"`
	Tries                int                   `json:"tries,omitempty"`
	CallKey              string                `json:"-"`
	Review               *RowReview            `json:"review,omitempty"`
	Observation
}

// The outcomes of Auto-review's judgment of a row.
const (
	ReviewPassed = "passed"
	ReviewWaits  = "waits"
)

// RowReview is how Auto-review judged a row of a run in that mode: passed, so the row was written
// with no wait, or waits for the person, and why. NeedsRow names the earlier row whose wait a row
// that needs it waits for. A plan of a run in Ask has none.
type RowReview struct {
	Outcome  string `json:"outcome" enum:"passed,waits"`
	Reason   string `json:"reason" enum:"asked,not_asked,unsure,needs,always_waits,agent_session,text,another_holder"`
	NeedsRow *int   `json:"needs_row,omitempty"`
}

// Delivered is how many of the messages a done row sent stand at Outcome: one message, or one for
// each recipient of a broadcast. A message stands sent where any attempt of it was sent, else
// queued where any was queued, for the listener took it then and a later failure does not take it
// back, else pending where any attempt is still pending, else failed. A message with no attempt is
// posted where it names no target, so no delivery was tried, and unknown where it names one.
type Delivered struct {
	Outcome string `json:"outcome" enum:"sent,queued,pending,failed,unknown,posted"`
	Count   int    `json:"count"`
}

// The outcomes of Delivered, in the order a plan read gives them.
const (
	DeliveredSent    = "sent"
	DeliveredQueued  = "queued"
	DeliveredPending = "pending"
	DeliveredFailed  = "failed"
	DeliveredUnknown = "unknown"
	DeliveredPosted  = "posted"
)

// Plan is the persisted, person-visible review and execution state of one proposal. Titles maps
// each issue key its rows name to the issue's title, and People each login its rows name to the
// person's name, as a read of the plan gives them; People is not sent.
type Plan struct {
	Run     string            `json:"run"`
	Number  int               `json:"plan"`
	Mode    string            `json:"mode" enum:"ask,auto_review"`
	State   string            `json:"state" enum:"waiting,approved,done,rejected"`
	Summary string            `json:"summary"`
	Rows    []Row             `json:"rows"`
	Version string            `json:"version"`
	Titles  map[string]string `json:"titles,omitempty"`
	People  map[string]string `json:"-"`
}

// Backend is bound to the authenticated person for the run. None of its methods
// may send a write to learn whether the operation is allowed.
type Backend interface {
	// Authorize checks the ordinary permission for this operation (not just
	// read access). Earlier contains the waiting rows named by any new-issue
	// reference in the change. Inputs to both methods are read-only.
	Authorize(ctx context.Context, change agentwire.PlanChange, earlier []Row) error
	Observe(ctx context.Context, change agentwire.PlanChange) (Observation, error)
}

// Refusal identifies invalid proposal input rather than a failure of the backend.
type Refusal struct{ Reason string }

func (r Refusal) Error() string { return r.Reason }

type refusalContext struct {
	prefix string
	err    error
}

func (e *refusalContext) Error() string { return e.prefix + e.err.Error() }

func (e *refusalContext) Unwrap() error { return e.err }

// RefusalText is err's whole text and true where err is a Refusal wrapped only by this package's
// own prefixes (refusalContext), each of which Dispatch writes itself, from a change's index and
// tool or a read's kind and reference. For any other err, nil included, and for a Refusal under any
// other wrapper, which can add upstream text, it is "" and false.
func RefusalText(err error) (string, bool) {
	for cause := err; ; {
		switch causeError := cause.(type) {
		case Refusal:
			return err.Error(), true
		case *refusalContext:
			cause = causeError.err
		default:
			return "", false
		}
	}
}

// Build validates the complete proposal before inspection and checks the person's permission for
// each operation.
// On refusal it returns no plan. All rows wait, irrespective of the run's mode.
func Build(ctx context.Context, run goingrun.Run, proposal agentwire.PlanProposal, backend Backend) (Plan, error) {
	if count := len(proposal.Changes); count < 1 || count > MaxRows {
		return Plan{}, refusal("a plan needs 1 to %d changes; got %d", MaxRows, count)
	}
	if backend == nil {
		return Plan{}, errors.New("plan building needs a person-bound backend")
	}
	inputs, err := proposalInputs(proposal.Changes)
	if err != nil {
		return Plan{}, err
	}
	changes := make([]agentwire.PlanChange, len(inputs))
	for index, input := range inputs {
		arguments, err := json.Marshal(input.args)
		if err != nil {
			return Plan{}, changeError(index, input.tool, err)
		}
		changes[index] = agentwire.PlanChange{Tool: input.tool, Arguments: arguments, Needs: append([]int{}, input.need...)}
	}
	plan := Plan{Run: run.ID, Mode: run.Mode, State: agentwire.StateWaiting, Summary: proposal.Summary, Rows: make([]Row, 0, len(changes))}
	for index, change := range changes {
		if err := backend.Authorize(ctx, change, plan.Rows); err != nil {
			return Plan{}, changeError(index, change.Tool, err)
		}
		shown, err := backend.Observe(ctx, change)
		if err != nil {
			return Plan{}, changeError(index, change.Tool, err)
		}
		if shown.Deleted {
			return Plan{}, changeError(index, change.Tool, refusal("the item was deleted"))
		}
		if shown.Item == "" {
			return Plan{}, changeError(index, change.Tool, errors.New("backend did not identify the item"))
		}
		class := cmp.Or(shown.Keeps, goingtools.Call)
		plan.Rows = append(plan.Rows, Row{
			Number: index, Tool: change.Tool, Class: class, State: agentwire.StateWaiting,
			Arguments: change.Arguments, Needs: change.Needs, Observation: shown,
		})
	}
	plan.Version, err = Version(plan)
	if err != nil {
		return Plan{}, err
	}
	return plan, nil
}

// Version identifies the shown state, ordered rows and the preceding revision.
func Version(plan Plan) (string, error) {
	shown, err := json.Marshal(struct {
		State   string `json:"state"`
		Summary string `json:"summary"`
		Rows    []Row  `json:"rows"`
		Prior   string `json:"prior,omitempty"`
	}{plan.State, plan.Summary, plan.Rows, plan.Version})
	if err != nil {
		return "", fmt.Errorf("encode the shown plan: %w", err)
	}
	digest := sha256.Sum256(shown)
	return hex.EncodeToString(digest[:]), nil
}

func refusal(format string, args ...any) error {
	return Refusal{Reason: fmt.Sprintf(format, args...)}
}

func changeError(index int, tool string, err error) error {
	return &refusalContext{prefix: fmt.Sprintf("change %d (%s): ", index, tool), err: err}
}

type proposalInput struct {
	tool string
	args goingtools.Arguments
	need []int
}

func proposalInputs(changes []agentwire.PlanChange) ([]proposalInput, error) {
	inputs := make([]proposalInput, len(changes))
	for index, change := range changes {
		if !IsCall(change.Tool) {
			return nil, changeError(index, change.Tool, refusal("not a registered write"))
		}
		needs := slices.Clone(change.Needs)
		slices.Sort(needs)
		needs = slices.Compact(needs)
		for _, need := range needs {
			if need < 0 || need >= index {
				return nil, changeError(index, change.Tool, refusal("need %d is not an earlier change", need))
			}
		}
		arguments, err := decodeArguments(change.Arguments)
		if err == nil {
			_, err = checkCallInput(change.Arguments, needs, changes[:index])
		}
		if err != nil {
			return nil, changeError(index, change.Tool, err)
		}
		inputs[index] = proposalInput{tool: change.Tool, args: arguments, need: needs}
	}
	return inputs, nil
}
