package cancel

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

const Channel = "dispatch_merge_group_cancel"

const Retention = 72 * time.Hour

const QueueRefPrefix = "refs/heads/gh-readonly-queue/"

type Entry struct {
	Repo, Workflow string
}

var workflowFile = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,250}\.ya?ml$`)

// ParseEntries reads a DISPATCH_MERGE_GROUP_CANCELS value: owner/name/workflow file entries split
// by commas, each repository a GitHub owner/name (conflicts.CheckRepo) kept without case, each
// workflow a file name ending .yaml or .yml with no directory, kept as written, and each entry once,
// where it first stands. A blank value is no entry. Its error names the entry, repository or
// workflow it refuses, and the caller names the setting.
func ParseEntries(raw string) ([]Entry, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	var entries []Entry
	seen := map[Entry]bool{}
	for _, value := range strings.Split(raw, ",") {
		entry := strings.TrimSpace(value)
		owner, rest, _ := strings.Cut(entry, "/")
		name, workflow, ok := strings.Cut(rest, "/")
		if !ok {
			return nil, fmt.Errorf("entry %q: must be owner/name/workflow file, such as acme/widgets/ci.yaml", entry)
		}
		repo := strings.ToLower(owner + "/" + name)
		if err := conflicts.CheckRepo(repo); err != nil {
			return nil, fmt.Errorf("repository %q: %w", owner+"/"+name, err)
		}
		if !workflowFile.MatchString(workflow) {
			return nil, fmt.Errorf("workflow %q of entry %q: must be a workflow's file name ending .yaml or .yml, with no directory", workflow, entry)
		}
		parsed := Entry{Repo: repo, Workflow: workflow}
		if !seen[parsed] {
			entries = append(entries, parsed)
			seen[parsed] = true
		}
	}
	return entries, nil
}

type Action string

const (
	ChecksRequested Action = "checks_requested"
	Destroyed       Action = "destroyed"
)

var Actions = []Action{ChecksRequested, Destroyed}

type Outcome string

const (
	OutcomeCancelled Outcome = "cancelled"
	OutcomeKept      Outcome = "kept"
	OutcomeHandedOff Outcome = "handed_off"
	OutcomeFailed    Outcome = "failed"
)

func (o Outcome) valid() bool {
	switch o {
	case OutcomeCancelled, OutcomeKept, OutcomeHandedOff, OutcomeFailed:
		return true
	}
	return false
}

type CallState string

const (
	CallAttempting CallState = "attempting"
	CallAnswered   CallState = "answered"
	CallUnknown    CallState = "unknown"
)

var CallStates = []CallState{CallAttempting, CallAnswered, CallUnknown}

var ErrNotOwner = errors.New("merge group cancel: the owner token does not hold the event")

type DB interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Begin(ctx context.Context) (pgx.Tx, error)
}

type Delivery struct {
	Key                                string
	GUID                               string
	Repo, Workflow                     string
	Action                             Action
	HeadRef, HeadSHA, BaseRef, BaseSHA string
	Reason                             string
	IssuedAt                           time.Time
}

type Recorded int

const (
	EventInserted Recorded = iota + 1
	EventReopened
	EventUnchanged
)

func (r Recorded) String() string {
	switch r {
	case EventInserted:
		return "inserted"
	case EventReopened:
		return "reopened"
	case EventUnchanged:
		return "unchanged"
	}
	return "unrecorded"
}

type RefSnapshot struct {
	At           time.Time
	Branch, Base string
}

type Event struct {
	ID              int64
	DeliveryKey     string
	GUID            string
	Repo            string
	Workflow        string
	Action          Action
	HeadRef         string
	HeadSHA         string
	BaseRef         string
	BaseSHA         string
	Reason          string
	IssuedAt        time.Time
	ReceivedAt      time.Time
	NextDueAt       time.Time
	First, Second   *RefSnapshot
	Owner           string
	ClaimExpiresAt  time.Time
	RequestDeadline time.Time
	WaitingWorker   string
	DecidedAt       time.Time
	Outcome         Outcome
}

type Claimed struct {
	Event
	PreviousOwner string
}

type Progress struct {
	NextDueAt     time.Time
	First, Second *RefSnapshot
}

type Call struct {
	Repo        string
	RunID       int64
	GUID        string
	State       CallState
	Owner       string
	AttemptedAt time.Time
	Status      int
	AnsweredAt  time.Time
}

func (c Call) Accepted() bool {
	return c.State == CallAnswered && acceptedStatus(c.Status)
}

func acceptedStatus(status int) bool {
	return status == http.StatusAccepted || status == http.StatusConflict
}
