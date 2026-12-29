// Package goingplan builds the rows a person reviews before a command-bar change.
package goingplan

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/going/agentwire"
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
// Before may include inherited priority for display; it is not a value to write back.
type Observation struct {
	Item   string          `json:"item"`
	Issue  string          `json:"issue,omitempty"`
	Fields []string        `json:"fields,omitempty"`
	Before json.RawMessage `json:"before"`
	After  json.RawMessage `json:"after"`
	Claim  *Holder         `json:"claim,omitempty"`
	// Changed says, on a comment or message sent back by a review, why its words may no longer
	// hold: the review changed a row it needs after the words were written.
	Changed string `json:"changed,omitempty"`
	Deleted bool   `json:"-"`
}

// Row is a proposed change. Needs names zero-based earlier rows, not issue IDs. Created is the
// key of the issue a done row filed, Reason says in words why a row failed or was skipped, and
// Result says whether Undo reversed a done row (undone), reversed a comment whose links had
// already reached agents (undone_delivered), or whether a sent row stays sent (sent_not_undone).
// Delivered says of a done message row whether the listener sent the message to the running
// session (sent), keeps it for a session that is not running (queued), has not taken it yet
// (waiting), or refused it (refused, with the listener's words in Reason). It is unknown when the
// last attempt failed with a reason that leaves open that the message arrived all the same. Only a
// read of the plan fills these, from what the rows' landings and the message's delivery attempts
// recorded.
type Row struct {
	Number    int                   `json:"row"`
	Tool      string                `json:"tool"`
	Class     goingtools.WriteClass `json:"class" enum:"field,link,claim,create_plain,document,text,send"`
	State     string                `json:"state" enum:"waiting,approved,done,failed,skipped"`
	Arguments json.RawMessage       `json:"arguments"`
	Needs     []int                 `json:"needs"`
	Created   string                `json:"created,omitempty"`
	Reason    string                `json:"reason,omitempty"`
	Result    string                `json:"result,omitempty" enum:"undone,undone_delivered,sent_not_undone"`
	Delivered string                `json:"delivered,omitempty" enum:"sent,queued,waiting,refused,unknown"`
	Observation
}

// Plan is the persisted, person-visible review and execution state of one proposal.
type Plan struct {
	Run     string            `json:"run"`
	Number  int               `json:"plan"`
	Mode    string            `json:"mode" enum:"ask,auto_review"`
	State   string            `json:"state" enum:"waiting,approved,done,rejected"`
	Summary string            `json:"summary"`
	Rows    []Row             `json:"rows"`
	Version string            `json:"version"`
	Titles  map[string]string `json:"titles,omitempty"`
}

// Backend is bound to the authenticated person for the run. None of its methods
// may send a write to learn whether the operation is allowed.
type Backend interface {
	// Authorize checks the ordinary permission for this operation (not just
	// read access). Earlier contains the waiting rows named by any new-issue
	// reference in the change. Inputs to both methods are read-only.
	Authorize(ctx context.Context, change agentwire.PlanChange, earlier []Row) error
	Observe(ctx context.Context, change agentwire.PlanChange) (Observation, error)
	// StatusSteps reads the ordinary status plan in route order, with the person's
	// visibility. It must neither run the status route nor return hidden issues.
	StatusSteps(ctx context.Context, options StatusOptions) ([]StatusStep, error)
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

var registeredWrites = func() map[string]goingtools.Tool {
	writes := goingtools.Writes()
	byName := make(map[string]goingtools.Tool, len(writes))
	for _, tool := range writes {
		byName[tool.Spec.Name] = tool
	}
	return byName
}()

// Build validates the complete proposal before inspection, expands status options into
// separate rows, and checks the person's permission for each resulting operation.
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
	changes, err := expandStatusOptions(ctx, inputs, backend)
	if err != nil {
		return Plan{}, err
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
		plan.Rows = append(plan.Rows, Row{
			Number: index, Tool: change.Tool, Class: registeredWrites[change.Tool].Class, State: agentwire.StateWaiting,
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
	args map[string]any
	need []int
}

func proposalInputs(changes []agentwire.PlanChange) ([]proposalInput, error) {
	inputs := make([]proposalInput, len(changes))
	for index, change := range changes {
		tool, ok := registeredWrites[change.Tool]
		if !ok {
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
			err = checkArguments(tool, arguments)
		}
		if err == nil {
			err = checkIssueRefs(tool, arguments, needs, changes[:index])
		}
		if err != nil {
			return nil, changeError(index, change.Tool, err)
		}
		inputs[index] = proposalInput{tool: change.Tool, args: arguments, need: needs}
	}
	return inputs, nil
}
