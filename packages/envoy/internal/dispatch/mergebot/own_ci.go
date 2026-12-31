package mergebot

import "context"

// OwnCIState is the answer of the fact on a pull request's own ci at its current head (INFRA-7964's
// R16, dispatch://INFRA-7964/spec#b-r-timeout-ready).
type OwnCIState string

const (
	// OwnCIPassed is a passing ci job in the selected pull_request run's latest attempt at the
	// head. The reader passes over completed runs that skipped every job and have no ci job.
	OwnCIPassed OwnCIState = "passed"
	// OwnCIStoppedAtLimit is that run's job ci, of one attempt, failed only because its step Build
	// and test reached its limit, as the run's own records show, with the record of the event that
	// started the run naming this pull request and its base branch.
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
	Run   int64
	Why   string
}

// OwnCIReader reads the fact on pull request number's own ci at head in repo, whose base branch is
// baseRef. A read that fails answers OwnCIUnread, never an error.
type OwnCIReader func(ctx context.Context, repo string, number int, head, baseRef string) OwnCI

// OwnCIAttempt names a finished attempt of a ci.yaml run, and what the fact read from it rests on
// beside GitHub's records of the attempt: the pull request, its head and its base branch.
type OwnCIAttempt struct {
	Repo, Head, BaseRef string
	Number              int
	Run                 int64
	Attempt             int
	Conclusion          string
}

// OwnCIAttemptFact is the fact read from one attempt. DraftSkipped is an attempt that ran no job,
// which an older run decides in place of.
type OwnCIAttemptFact struct {
	OwnCI
	DraftSkipped bool
}

// OwnCIRecords keeps what an OwnCIReader learned from GitHub past the end of the process.
//
// A fact is held under its attempt and under rule, the version of the reader's rule that made it,
// so a reader with another rule reads the attempt again.
//
// A run list is the body of GitHub's answer that lists the runs at a pull request's head, byte for
// byte. It is no fact: only GitHub's 304 to it lets a reader use it. RunList answers nil where no
// list of that head is held, and an error where the list is damaged. KeepRunList replaces the pull
// request's list, whatever its head was, and a nil body leaves none.
//
// Each write also drops the records of its kind that were read more than 14 days ago, and a run list
// also those of pull requests that are closed.
type OwnCIRecords interface {
	AttemptFact(ctx context.Context, attempt OwnCIAttempt, rule int) (fact OwnCIAttemptFact, held bool, err error)
	KeepAttemptFact(ctx context.Context, attempt OwnCIAttempt, rule int, fact OwnCIAttemptFact) error
	RunList(ctx context.Context, repo string, number int, head string) ([]byte, error)
	KeepRunList(ctx context.Context, repo string, number int, head string, body []byte) error
}

// LeftOutFactOwnCI is the fact a LeftOutFactNotRead names where the pull request's own ci was not
// read, or a timeout of it could not be tied to the pull request.
const LeftOutFactOwnCI = "own_ci"

// OwnCIUnfinished is the reason for an own CI run at the head that has not completed.
const OwnCIUnfinished = "unfinished"

func ownCIWaiting(ci *OwnCI) bool {
	return ci != nil && ci.State == OwnCINotPassed && (ci.Why == OwnCIUnfinished || ci.Run == 0 && ci.Why == "no_run")
}

func ownCIReadiness(ci *OwnCI, ciRequired bool) (Readiness, bool) {
	switch {
	case ci == nil, ci.State == OwnCIPassed, ci.State == OwnCIStoppedAtLimit && !ciRequired:
		return Readiness{}, false
	case ci.State == OwnCIUnread:
		return notRead(LeftOutFactOwnCI), true
	}
	return Readiness{Reason: LeftOutCheckNotPassed, Check: CICheck, Copied: false}, true
}
