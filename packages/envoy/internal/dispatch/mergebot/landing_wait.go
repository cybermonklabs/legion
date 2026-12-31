package mergebot

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// LandingWaitLimit is how long a landing goes on without a merge, from the first step after its
// staging passed or from its last merge, before what it waits for ends it: a wait for one member
// ends the landing for that member alone, any other wait ends the whole landing. A failed step
// counts as a wait. A landing stays open past the limit only while GitHub answers for no pull request
// at all, or while GitHub still runs a stack merge.
const LandingWaitLimit = 10 * time.Minute

type waitEnd int

const (
	waitEndsAtLimit waitEnd = iota
	waitEndsOnceGitHubAnswers
	waitStaysOpen
)

type landWait struct {
	member *Member
	named  []int
	reason string
	end    waitEnd
	cause  error
}

func (w *landWait) Error() string {
	if w.cause != nil {
		return w.reason + ": " + w.cause.Error()
	}
	return w.reason
}

func (w *landWait) Unwrap() error { return w.cause }

func memberWait(m Member, end waitEnd, reason string, cause error) *landWait {
	return &landWait{member: &m, named: []int{}, reason: reason, end: end, cause: cause}
}

const (
	rulesRefuseLanding = "the rules of the default branch do not let the merge bot land"
	startSweepWaits    = "the merge bot has not taken back every success that an earlier process left on an unmerged head"
)

func windowFactsUnread() *landWait {
	return &landWait{reason: "the merge window has not read every fact of the repository", end: waitEndsOnceGitHubAnswers}
}

func windowInputChanged() *landWait {
	return &landWait{reason: "the facts of the repository changed again after each judgment of the merge window"}
}

func baseNotJudged(sha string) *landWait {
	return &landWait{reason: fmt.Sprintf("the merge window has not judged the default branch at %s", sha), end: waitEndsOnceGitHubAnswers}
}

func (l *landing) readFailed(m Member, err error) error {
	return memberWait(m, waitEndsOnceGitHubAnswers, fmt.Sprintf("GitHub does not answer the merge bot's read of #%d", m.Number), err)
}

func (l *landing) unitChangesWorkflows(ctx context.Context, unit []Member) (bool, error) {
	for _, m := range unit {
		workflows, err := l.b.membersChangeWorkflows(ctx, l.s.Repo, []Member{m})
		if err != nil {
			return false, l.readFailed(m, err)
		}
		if workflows {
			return true, nil
		}
	}
	return false, nil
}

type landingClock struct {
	staging uuid.UUID
	merged  int
	failing bool
	at      time.Time
	warned  time.Time
}

func (l *landing) step(ctx context.Context) error {
	clock := l.b.landingClocks[l.s.Repo]
	if clock == nil || clock.staging != l.s.ID {
		clock = &landingClock{staging: l.s.ID, at: l.b.now()}
		if l.b.landingClocks == nil {
			l.b.landingClocks = map[string]*landingClock{}
		}
		l.b.landingClocks[l.s.Repo] = clock
	}
	l.confirmed = clock.merged
	err := l.advance(ctx)
	if failing := l.failure != ""; l.confirmed != clock.merged || failing != clock.failing {
		clock.merged, clock.failing, clock.at, clock.warned = l.confirmed, failing, l.b.now(), time.Time{}
	}
	if err == nil {
		return nil
	}
	return l.hold(ctx, clock, err)
}

func (l *landing) hold(ctx context.Context, clock *landingClock, err error) error {
	wait, waits := err.(*landWait)
	if waits {
		err = nil
	} else {
		wait = &landWait{reason: "a step of the landing fails each time, with an error that the merge bot's log holds",
			end: waitEndsOnceGitHubAnswers, cause: err}
	}
	now := l.b.now()
	if ctx.Err() != nil || now.Sub(clock.at) < LandingWaitLimit {
		return err
	}
	log := l.b.log().With("repo", l.s.Repo, "staging", l.s.ID, "since", clock.at, "reason", wait.reason)
	if wait.cause != nil {
		log = log.With("error", wait.cause)
	}
	if wait.end == waitStaysOpen || wait.end == waitEndsOnceGitHubAnswers && !l.b.gitHubAnsweredSince(l.s.Repo, clock.at) {
		if now.Sub(clock.warned) >= LandingWaitLimit {
			clock.warned = now
			log.Warn("dispatch: merge bot: a landing waits past its limit and stays open")
		}
		return err
	}
	if l.failure != "" {
		log.Warn("dispatch: merge bot: the end of a failed landing waits past its limit; the staging ends, and the sweep of unmerged checks goes on")
		_, err := l.store.DiscardStaging(ctx, l.s.Repo, l.s.ID, l.failure)
		return err
	}
	log.Warn("dispatch: merge bot: a landing waits past its limit and ends")
	reason := fmt.Sprintf("no merge for %d minutes: %s", int(LandingWaitLimit.Minutes()), wait.reason)
	if m := wait.member; m != nil {
		return l.leave(ctx, *m, l.memberHead(m.Number), reason, wait.named, true)
	}
	if err := l.store.PauseLanding(ctx, l.s.Repo, l.s.ID, reason); err != nil {
		return err
	}
	return l.fail(ctx, reason)
}

func (l *landing) memberHead(number int) string {
	for _, pr := range l.b.latest[l.s.Repo].snapshot.PullRequests {
		if pr.Number == number {
			return pr.Head
		}
	}
	return ""
}

func (b *Bot) gitHubAnsweredSince(repo string, since time.Time) bool {
	return slices.ContainsFunc(b.latest[repo].snapshot.PullRequests, func(pr mergewindow.PullRequest) bool {
		return pr.GitHubReadiness != nil && pr.GitHubReadiness.ReadAt.After(since)
	})
}

type startHold struct {
	reason        string
	since, warned time.Time
}

func (b *Bot) landingStartHeld(repo string) bool {
	reason := ""
	switch {
	case !b.judgedLandingAllowed(repo):
		reason = rulesRefuseLanding
	case !b.swept[repo]:
		reason = startSweepWaits
	default:
		delete(b.startHolds, repo)
		return false
	}
	now := b.now()
	hold := b.startHolds[repo]
	if hold == nil || hold.reason != reason {
		hold = &startHold{reason: reason, since: now, warned: now}
		if b.startHolds == nil {
			b.startHolds = map[string]*startHold{}
		}
		b.startHolds[repo] = hold
	}
	if now.Sub(hold.warned) >= LandingWaitLimit {
		hold.warned = now
		b.log().Warn("dispatch: merge bot: it starts no staging that it could not land", "repo", repo, "since", hold.since, "reason", reason)
	}
	return true
}

func (b *Bot) warnInactiveLandings(ctx context.Context, now time.Time) {
	if b.Stagings == nil || now.Sub(b.inactiveAt) < LandingWaitLimit {
		return
	}
	b.inactiveAt = now
	for _, repo := range slices.Sorted(maps.Keys(b.Modes)) {
		mode := b.Modes.Of(repo)
		if mode != ModeOff && mode != ModePrint {
			continue
		}
		s, _, found, err := b.Stagings.InFlightStaging(ctx, repo)
		if err != nil {
			b.log().Warn("dispatch: merge bot: read staging", "repo", repo, "error", err)
			continue
		}
		if found && (s.Verdict == StagingPassed || s.Verdict == StagingLands) {
			b.log().Warn("dispatch: merge bot: a landing stays open while the mode of its repository lets the bot do nothing", "repo", repo, "staging", s.ID, "mode", mode)
		}
	}
}
