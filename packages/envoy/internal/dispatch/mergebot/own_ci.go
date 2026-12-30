package mergebot

import (
	"context"
	"slices"
)

// OwnCIConfig names the pull request workflow, job and work step.
type OwnCIConfig struct {
	Workflow, Job, BuildStep string
}

// OwnCIState is the answer of the fact on a pull request's own ci at its current head (INFRA-7964's
// R16, dispatch://INFRA-7964/spec#b-r-timeout-ready).
type OwnCIState string

const (
	// OwnCIPassed is the configured job's success in the latest attempt of the selected pull request
	// run at the head. The reader passes over completed runs that skipped every job and have none of
	// the configured job.
	OwnCIPassed OwnCIState = "passed"
	// OwnCIStoppedAtLimit is a job whose sole failing step reached its limit in a run that names this pull request and base.
	OwnCIStoppedAtLimit OwnCIState = "stopped_at_limit"
	// OwnCINotPassed is any other state of that ci: another failure, a cancelled or unfinished run,
	// or no run.
	OwnCINotPassed OwnCIState = "not_passed"
	// OwnCIUnread is a result that could not be read, or a timeout that could not be tied to this
	// pull request.
	OwnCIUnread OwnCIState = "unread"
)

// OwnCI is the fact on a pull request's own ci at its head: its State, the run it was read from
// (Run, 0 where none), and Why, a code that says what decided a state other than OwnCIPassed.
type OwnCI struct {
	State OwnCIState
	Job   string
	Run   int64
	Why   string
}

// OwnCIReader reads the fact on pull request number's own ci at head in repo, whose base branch is
// baseRef. A read that fails answers OwnCIUnread, never an error.
type OwnCIReader func(ctx context.Context, repo string, number int, head, baseRef string) OwnCI

// LeftOutFactOwnCI is the fact a LeftOutFactNotRead names where the pull request's own ci was not
// read, or a timeout of it could not be tied to the pull request.
const LeftOutFactOwnCI = "own_ci"

// OwnCIUnfinished is the reason for an own CI run at the head that has not completed.
const OwnCIUnfinished = "unfinished"

func ownCIWaiting(ci *OwnCI) bool {
	return ci != nil && ci.State == OwnCINotPassed && (ci.Why == OwnCIUnfinished || ci.Run == 0 && ci.Why == "no_run")
}

func ownCIReadiness(ci *OwnCI, required []string) (Readiness, bool) {
	switch {
	case ci == nil, ci.State == OwnCIPassed, ci.State == OwnCIStoppedAtLimit && !slices.Contains(required, ci.Job):
		return Readiness{}, false
	case ci.State == OwnCIUnread:
		return notRead(LeftOutFactOwnCI), true
	}
	return Readiness{Reason: LeftOutCheckNotPassed, Check: ci.Job, Copied: false}, true
}
