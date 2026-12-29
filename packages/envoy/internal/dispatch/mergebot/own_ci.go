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
	// copy holds job ci as that copy does but for the work of its steps. The reader cannot tell
	// whether a step's work (its run:, uses:, with: and env:, and job ci's env:) does what it says,
	// and that work is the one thing a head may change without refusal: the workflow's keys but
	// jobs:, env: and concurrency:, job ci's id and every other key of it, and every other key of
	// each of its steps, in the same order and parallel: groups, stand as in that copy, also a key
	// GitHub adds later. A head step that does
	// the work of a step that must run runs as one such step runs. Where that copy holds a step
	// that runs the build, the build ran: the job lists Build and test as a success, or, on the
	// build service's path, the service's receipt passes the run, which no receipt the reader can
	// check does yet.
	OwnCIPassed OwnCIState = "passed"
	// OwnCIStoppedAtLimit is that run's job ci, of one attempt, failed only because its step Build
	// and test reached its limit, as the run's own records show, with the record of the event that
	// started the run naming this pull request and its base branch. The workflow rules of
	// OwnCIPassed hold, the step that reached its limit and the steps GitHub skipped after it
	// aside.
	OwnCIStoppedAtLimit OwnCIState = "stopped_at_limit"
	// OwnCINotPassed is any other state of that ci: another failure, a cancelled or unfinished run,
	// no run, a run that breaks those workflow rules (Why required_step, tolerated_step,
	// tolerated_job or workflow_job), a passed job that ran no build where that copy holds a step
	// that runs it, as Build and test and the build service's path both skipped (no_build), or a run
	// the service's checked receipt says it stopped
	// before its command started (service_not_run) or cut off while it ran (service_timed_out),
	// which never reads as OwnCIStoppedAtLimit.
	OwnCINotPassed OwnCIState = "not_passed"
	// OwnCIUnread is a result that could not be read, or a timeout that could not be tied to this
	// pull request, or a run on the build service's path whose receipt the reader cannot check
	// (Why service_<fault>). It never passes.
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
