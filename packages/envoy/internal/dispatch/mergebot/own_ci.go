package mergebot

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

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

type passOwnCIKey struct {
	number     int
	head, base string
}

func passOwnCIKeyOf(pr mergewindow.PullRequest) passOwnCIKey {
	return passOwnCIKey{number: pr.Number, head: pr.Head, base: pr.BaseRef}
}

func (b *Bot) beginPassOwnCI(repo string) {
	b.init()
	b.mu.Lock()
	defer b.mu.Unlock()
	b.passOwnCI[repo] = map[passOwnCIKey]OwnCI{}
}

func (b *Bot) notePassOwnCI(repo string, pr mergewindow.PullRequest, fact *OwnCI) {
	if fact == nil || fact.State == OwnCIUnread {
		return
	}
	b.init()
	b.mu.Lock()
	defer b.mu.Unlock()
	if read, begun := b.passOwnCI[repo]; begun {
		read[passOwnCIKeyOf(pr)] = *fact
	}
}

func (e evaluated) passOwnCI(pr mergewindow.PullRequest) *OwnCI {
	if fact, read := e.ownCI[passOwnCIKeyOf(pr)]; read {
		return &fact
	}
	return nil
}
