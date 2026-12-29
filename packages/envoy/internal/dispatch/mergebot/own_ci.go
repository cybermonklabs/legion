package mergebot

import "context"

// OwnCIState is the answer of the fact on a pull request's own ci at its current head (INFRA-7964's
// R16, dispatch://INFRA-7964/spec#b-r-timeout-ready).
type OwnCIState string

const (
	// OwnCIPassed is a passing ci job in the selected pull_request run's latest attempt at the
	// head. The reader passes over completed runs that skipped every job and have no ci job. The
	// default branch's copy of the run's workflow, or the copy at the head's merge base with the
	// default branch, names the steps of job ci that may fail and the steps that must run: the job
	// lists each step that must run as often as that copy holds it, each a success, and the head's
	// copy lets no job or step fail that that copy does not. The head's steps are matched to that
	// copy's by name (by id, action or script for a step with no name) and if: text; a step that
	// may fail, or whose if: is other than always(), must stay the same YAML node under the same
	// shell and working directory; a step that must run keeps its name, if:, shell and working
	// directory; and no other step does its work under another if:, shell, directory or tolerance.
	// What a step that must run does, its script, action, inputs and environment, is not judged.
	OwnCIPassed OwnCIState = "passed"
	// OwnCIStoppedAtLimit is that run's job ci, of one attempt, failed only because its step Build
	// and test reached its limit, as the run's own records show, with the record of the event that
	// started the run naming this pull request and its base branch. The workflow rules of
	// OwnCIPassed hold, the step that reached its limit and the steps GitHub skipped after it
	// aside.
	OwnCIStoppedAtLimit OwnCIState = "stopped_at_limit"
	// OwnCINotPassed is any other state of that ci: another failure, a cancelled or unfinished run,
	// no run, or a run that breaks those workflow rules (Why required_step, tolerated_step,
	// tolerated_job or workflow_job).
	OwnCINotPassed OwnCIState = "not_passed"
	// OwnCIUnread is a result that could not be read, or a timeout that could not be tied to this
	// pull request. It never passes.
	OwnCIUnread OwnCIState = "unread"
)

// OwnCI is the fact on a pull request's own ci at its head: its State, the run it was read from
// (Run, 0 where none), and Why, a code that says what decided a state other than OwnCIPassed.
type OwnCI struct {
	State OwnCIState
	Run   int64
	Why   string
}

// OwnCIReader reads the fact on pull request number's own ci at head in repo, whose base branch is
// baseRef. A read that fails answers OwnCIUnread, never an error.
type OwnCIReader func(ctx context.Context, repo string, number int, head, baseRef string) OwnCI

// LeftOutFactOwnCI is the fact a LeftOutFactNotRead names where the pull request's own ci was not
// read, or a timeout of it could not be tied to the pull request.
const LeftOutFactOwnCI = "own_ci"

func ownCIReadiness(ci *OwnCI, ciRequired bool) (Readiness, bool) {
	switch {
	case ci == nil, ci.State == OwnCIPassed, ci.State == OwnCIStoppedAtLimit && !ciRequired:
		return Readiness{}, false
	case ci.State == OwnCIUnread:
		return notRead(LeftOutFactOwnCI), true
	}
	return Readiness{Reason: LeftOutCheckNotPassed, Check: CICheck}, true
}
