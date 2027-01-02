package mergebot

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/google/uuid"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// LandingWaitLimit is the interval between warnings when a landing makes no progress, and how long
// a member waits before it can leave. A member that waits for a fact that the landing reads from
// GitHub itself, such as the pull request or its changed files, leaves at the limit where GitHub
// answers that fact for another member, and later groups leave its head out until GitHub answers it
// (SilentHead). A member whose conflict with another pull request the merge window still reads also
// leaves at the limit where another member is answered (spec R6): the window waits for a conflict
// answer with no bound of its own, and no later group takes that member before the window judges
// it again. A member that waits for anything else leaves only where the next group goes on without
// it; for a GitHub fact that Dispatch stores, GitHub must also answer for another member.
// A member's time is for the one kind of fact that it waits for: it starts again where the member
// waits for another kind, and ends where the landing finds the member ready. Another member's waits
// change it in no other way, and it lasts across the departure of another member.
const LandingWaitLimit = 10 * time.Minute

// MergeCallWait is how long a landing waits after GitHub refuses a merge call before it calls once
// more; the unit leaves after the second refusal, once GitHub shows that it did not merge in another
// way. It is also the first of the growing waits after a merge call that GitHub does not answer, and
// how long the landing waits before the staging shows what it waits for. The landing never waits for
// GitHub's own conflict result: the git worker's answer for the tested head decides.
const MergeCallWait = time.Minute

// GitHubAskLimit is how long GitHub has to give a fact for each other member of a landing, all asked
// side by side, while the landing waits for that fact of one member. A member for which no answer came
// by then lacks the fact. It also bounds the one read of each silent head before a group (SilentHead).
const GitHubAskLimit = 5 * time.Second

const storedFactsAtOnce = 8

const landingStandsStill = "dispatch: merge bot: landing stands still"

type landWait struct {
	member   *Member
	named    []int
	reason   string
	cause    error
	atGitHub bool
	stays    bool

	fact gitHubFact
}

type gitHubFact string

const (
	factPullRequest  gitHubFact = "pull request"
	factLayerBase    gitHubFact = "base of a layer"
	factChangedFiles gitHubFact = "changed files"
	factStored       gitHubFact = "stored facts"
	factConflictRead gitHubFact = "conflict read"
)

type gitHubGives int

const (
	givesOther gitHubGives = iota
	givesFact
	givesNoFact
)

func (w *landWait) Error() string {
	if w.cause != nil {
		return w.reason + ": " + w.cause.Error()
	}
	return w.reason
}

func (w *landWait) Unwrap() error { return w.cause }

func memberWait(m Member, reason string, cause error) *landWait {
	return &landWait{member: &m, named: []int{}, reason: reason, cause: cause}
}

func gitHubWait(m Member, fact gitHubFact, reason string, cause error) *landWait {
	wait := memberWait(m, reason, cause)
	wait.fact = fact
	return wait
}

const (
	rulesRefuseLanding = "the rules of the default branch do not let the merge bot land"
	startSweepWaits    = "the merge bot has not taken back every success that an earlier process left on an unmerged head"
)

func windowFactsUnread() *landWait {
	return &landWait{reason: "the merge window has not read every fact of the repository"}
}

func windowInputChanged() *landWait {
	return &landWait{reason: "the facts of the repository changed again after each judgment of the merge window"}
}

func baseNotJudged(sha string) *landWait {
	return &landWait{reason: fmt.Sprintf("the merge window has not judged the default branch at %s", sha)}
}

func (l *landing) readFailed(m Member, fact gitHubFact, err error) error {
	return gitHubWait(m, fact, fmt.Sprintf("GitHub does not answer the merge bot's read of #%d", m.Number), err)
}

func (l *landing) unitChangesWorkflows(ctx context.Context, unit []Member) (bool, error) {
	type result struct {
		workflows bool
		err       error
	}
	changes := make([]result, len(unit))
	var reads errgroup.Group
	reads.SetLimit(storedFactsAtOnce)
	for i := range unit {
		reads.Go(func() error {
			changes[i].workflows, changes[i].err = l.b.membersChangeWorkflows(ctx, l.s.Repo, unit[i:i+1])
			return nil
		})
	}
	_ = reads.Wait()
	for i, change := range changes {
		if change.err != nil {
			return false, l.readFailed(unit[i], factChangedFiles, change.err)
		}
		if change.workflows {
			return true, nil
		}
	}
	return false, nil
}

type landingClock struct {
	staging      uuid.UUID
	settled      int
	failing      bool
	at           time.Time
	warned       time.Time
	pausedAt     time.Time
	paused       *landWait
	memberWaits  map[int]landingMemberWait
	waitsSettled int
	answers      gitHubAnswers
	shown        LandingHold
	written      bool
}

type landingMemberWait struct {
	since     time.Time
	readiness bool
}

type gitHubAnswers struct {
	asked  time.Time
	silent map[gitHubFact]map[int]time.Time
	gives  map[gitHubFact]bool
}

func (a gitHubAnswers) silentSince(fact gitHubFact, number int) (time.Time, bool) {
	since, silent := a.silent[fact][number]
	return since, silent && a.gives[fact]
}

func (a gitHubAnswers) askDue(now time.Time) bool {
	return now.Sub(a.asked) >= MergeCallWait
}

func (a gitHubAnswers) keep(kept func(fact gitHubFact, number int) bool) gitHubAnswers {
	out := gitHubAnswers{asked: a.asked, silent: make(map[gitHubFact]map[int]time.Time, len(a.silent)), gives: map[gitHubFact]bool{}}
	maps.Copy(out.gives, a.gives)
	for fact, times := range a.silent {
		out.silent[fact] = maps.Clone(times)
		maps.DeleteFunc(out.silent[fact], func(number int, _ time.Time) bool { return !kept(fact, number) })
	}
	return out
}

func (a gitHubAnswers) given(fact gitHubFact, members []Member) gitHubAnswers {
	return a.keep(func(f gitHubFact, n int) bool {
		return f != fact || !slices.ContainsFunc(members, func(m Member) bool { return m.Number == n })
	})
}

func (a gitHubAnswers) forget(number int) gitHubAnswers {
	return a.keep(func(_ gitHubFact, n int) bool { return n != number })
}

func (l *landing) step(ctx context.Context) error {
	for range l.s.Members {
		if err := l.stepOnce(ctx); !errors.Is(err, errMembersLeft) {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	return l.stepOnce(ctx)
}

func (l *landing) stepOnce(ctx context.Context) error {
	clock := l.b.landingClocks[l.s.Repo]
	if clock == nil || clock.staging != l.s.ID {
		clock = l.newClock(ctx)
		if l.b.landingClocks == nil {
			l.b.landingClocks = map[string]*landingClock{}
		}
		l.b.landingClocks[l.s.Repo] = clock
	}
	l.clock, l.settled = clock, clock.settled
	err := l.advance(ctx)
	if errors.Is(err, errMembersLeft) || l.settled != clock.settled || (l.failure != "") != clock.failing {
		l.restart(clock)
	}
	if err == nil {
		clock.answers = gitHubAnswers{}
		l.show(ctx, clock, nil)
		return nil
	}
	if errors.Is(err, errMembersLeft) {
		if settled, countErr := l.countSettled(ctx); countErr == nil {
			clock.settled, clock.waitsSettled = settled, settled
		}
		return err
	}
	err = l.hold(ctx, clock, err)
	if errors.Is(err, errMembersLeft) {
		since, answers := clock.at, clock.answers
		l.restart(clock)
		clock.answers = answers
		if settled, countErr := l.countSettled(ctx); countErr == nil {
			clock.at, clock.settled, clock.waitsSettled = since, settled, settled
		}
	}
	return err
}

func (l *landing) newClock(ctx context.Context) *landingClock {
	clock := &landingClock{staging: l.s.ID, at: l.b.now()}
	stored := l.s.LandingWait
	if stored == nil || !stored.Since.Before(clock.at) {
		return clock
	}
	settled, err := l.countSettled(ctx)
	if err != nil {
		return clock
	}
	clock.at, clock.settled, clock.failing = stored.Since, settled, l.failure != ""
	return clock
}

func (l *landing) countSettled(ctx context.Context) (int, error) {
	ctx, cancel := unitContext(ctx)
	defer cancel()
	merges, err := l.store.Merges(ctx, l.s.Repo, l.s.ID)
	if err != nil {
		return 0, err
	}
	members, err := l.landingMembers(ctx)
	if err != nil {
		return 0, err
	}
	return l.settledUnits(members, merges), nil
}

func (l *landing) settledUnits(members []Member, merges []MergeAction) int {
	settled := len(l.s.Members) - len(members)
	for _, unit := range StagingUnits(members) {
		if _, confirmed := confirmedIn(merges, unit); confirmed {
			settled++
		}
	}
	return settled
}

func (l *landing) restart(clock *landingClock) {
	failing := l.failure != ""
	waits := clock.memberWaits
	if clock.waitsSettled != l.settled || failing != clock.failing {
		waits = nil
	}
	*clock = landingClock{staging: l.s.ID, settled: l.settled, failing: failing, at: l.b.now(), memberWaits: waits, waitsSettled: l.settled}
}

func (l *landing) noteMemberWait(number int, now time.Time, readiness bool) time.Time {
	clock := l.clock
	if clock.waitsSettled != l.settled {
		clear(clock.memberWaits)
		clock.waitsSettled = l.settled
	}
	if clock.memberWaits == nil {
		clock.memberWaits = map[int]landingMemberWait{}
	}
	wait, found := clock.memberWaits[number]
	if !found {
		wait.since = now
	}
	wait.readiness = wait.readiness || readiness
	clock.memberWaits[number] = wait
	return wait.since
}

func (l *landing) hold(ctx context.Context, clock *landingClock, err error) error {
	wait, waits := errors.AsType[*landWait](err)
	switch {
	case !waits:
		wait = &landWait{reason: "a step of the landing fails each time, with an error that the merge bot's log holds", cause: err}
	case err == wait:
		err = wait.cause
	}
	ctx, cancel := unitContext(ctx)
	defer cancel()
	l.show(ctx, clock, wait)
	now := l.b.now()
	var memberSince time.Time
	member := 0
	if wait.member != nil {
		member = wait.member.Number
		memberSince = l.noteMemberWait(member, now, false)
		if wait.fact == "" {
			clock.answers = clock.answers.forget(member)
		} else if clock.answers = l.awaiting(clock.answers, *wait.member, wait.fact, now); clock.answers.askDue(now) {
			var askErr error
			if clock.answers, askErr = l.askGitHub(ctx, clock.answers, *wait.member, wait.fact, now); askErr != nil {
				return errors.Join(err, askErr)
			}
		}
	}
	longWait := now.Sub(clock.at) >= LandingWaitLimit
	fields := func(reason string, since time.Time) []any {
		named := waitFields(now, since, member, "repo", l.s.Repo, "staging", l.s.ID, "group", l.s.Group, "reason", reason)
		if wait.cause != nil {
			named = append(named, "error", wait.cause)
		}
		return named
	}
	log := l.b.log().With(fields(wait.reason, clock.at)...)
	if longWait && l.failure != "" && !wait.atGitHub {
		log.Warn("dispatch: merge bot: the end of a failed landing waits past its limit; the staging ends, and the sweep of unmerged checks goes on")
		_, err := l.store.DiscardStaging(ctx, l.s.Repo, l.s.ID, l.failure)
		return err
	}
	if m := wait.member; m != nil && !wait.stays && l.failure == "" {
		leave, since, leaveErr := l.leaves(ctx, clock, wait, memberSince, now)
		if leaveErr != nil {
			return errors.Join(err, leaveErr)
		}
		if leave {
			reason := fmt.Sprintf("no merge for %d minutes: %s", int(LandingWaitLimit.Minutes()), wait.reason)
			head := l.memberHead(m.Number)
			l.b.log().Warn(landingStandsStill, fields(fmt.Sprintf("#%d leaves: %s", m.Number, reason), since)...)
			if wait.fact.code() != "" {
				silent := SilentHead{Number: m.Number, Head: cmp.Or(head, m.Head), Fact: wait.fact.code(), Reason: wait.reason}
				if recordErr := l.b.Stagings.RecordSilentHead(ctx, l.s.Repo, silent); recordErr != nil {
					return errors.Join(err, recordErr)
				}
			}
			return l.leaveNotReady(ctx, *m, head, reason, wait.named)
		}
	}
	if longWait && now.Sub(clock.warned) >= LandingWaitLimit {
		clock.warned = now
		log.Warn(landingStandsStill)
	}
	return err
}

func (l *landing) leaves(ctx context.Context, clock *landingClock, wait *landWait, memberSince, now time.Time) (bool, time.Time, error) {
	m := *wait.member
	since, eligible := memberSince, true
	if wait.fact != "" {
		since, eligible = clock.answers.silentSince(wait.fact, m.Number)
	}
	if !eligible || now.Sub(since) < LandingWaitLimit {
		return false, since, nil
	}
	switch {
	case wait.fact.code() != "":
	case wait.fact == factConflictRead:
		open, _, err := l.askedMembers(ctx, m)
		if err == nil {
			err = l.windowDecidesAsSeen(ctx, l.b.latest[l.s.Repo], append(open, m))
		}
		if _, waits := errors.AsType[*landWait](err); waits {
			return false, since, nil
		}
		if err != nil {
			return false, since, err
		}
	default:
		goes, err := l.nextGroupGoesWithout(ctx, m)
		if err != nil || !goes {
			return false, since, err
		}
	}
	merges, err := l.store.Merges(ctx, l.s.Repo, l.s.ID)
	if err != nil {
		return false, since, err
	}
	if _, held := recordedMerge(merges, m); held {
		return false, since, nil
	}
	if wait.fact == "" || wait.fact.code() != "" || !clock.answers.asked.Before(now) {
		return true, since, nil
	}
	if clock.answers, err = l.askGitHub(ctx, clock.answers, m, wait.fact, now); err != nil {
		return false, since, err
	}
	_, eligible = clock.answers.silentSince(wait.fact, m.Number)
	return eligible, since, nil
}

func (l *landing) awaiting(a gitHubAnswers, awaited Member, fact gitHubFact, now time.Time) gitHubAnswers {
	before := map[int]bool{}
	if fact.code() != "" {
		for _, m := range l.s.Members {
			if m.Number == awaited.Number {
				break
			}
			before[m.Number] = true
		}
	}
	a = a.keep(func(f gitHubFact, number int) bool {
		switch {
		case number == awaited.Number:
			return f == fact
		case f != fact:
			return true
		case fact.code() != "":
			return !before[number]
		}
		return l.clock.memberWaits[number].readiness
	})
	if a.silent[fact] == nil {
		a.silent[fact] = map[int]time.Time{}
	}
	if _, silent := a.silent[fact][awaited.Number]; !silent {
		a.silent[fact][awaited.Number] = now
	}
	return a
}

func (l *landing) askGitHub(ctx context.Context, a gitHubAnswers, awaited Member, fact gitHubFact, now time.Time) (gitHubAnswers, error) {
	members, merged, err := l.askedMembers(ctx, awaited)
	if err != nil {
		return a, err
	}
	probe := fact
	switch {
	case fact.code() != "":
		members = append(members, merged...)
	case len(members) == 0:
		members, probe = merged, factPullRequest
	}
	gives := l.askEach(ctx, probe, members)
	if ctx.Err() != nil {
		return a, nil
	}
	times, given := map[int]time.Time{awaited.Number: a.silent[fact][awaited.Number]}, false
	for i, m := range members {
		switch gives[i] {
		case givesFact:
			given = true
		case givesNoFact:
			since, silent := a.silent[fact][m.Number]
			if !silent {
				since = now
			}
			times[m.Number] = since
		}
	}
	found := a.keep(func(f gitHubFact, _ int) bool { return f != fact })
	found.asked, found.silent[fact], found.gives[fact] = now, times, given
	return found, nil
}

func (l *landing) askEach(ctx context.Context, fact gitHubFact, members []Member) []gitHubGives {
	gives := make([]gitHubGives, len(members))
	var asks errgroup.Group
	if fact.code() == "" {
		asks.SetLimit(storedFactsAtOnce)
	}
	for i, m := range members {
		asks.Go(func() error {
			ctx, cancel := context.WithTimeout(ctx, GitHubAskLimit)
			defer cancel()
			gives[i] = l.askFact(ctx, fact, m)
			return nil
		})
	}
	_ = asks.Wait()
	return gives
}

func (l *landing) askedMembers(ctx context.Context, awaited Member) (open, merged []Member, err error) {
	merges, err := l.store.Merges(ctx, l.s.Repo, l.s.ID)
	if err != nil {
		return nil, nil, err
	}
	members, err := l.landingMembers(ctx)
	if err != nil {
		return nil, nil, err
	}
	for _, unit := range StagingUnits(members) {
		_, confirmed := confirmedIn(merges, unit)
		for _, m := range unit {
			switch {
			case m.Number == awaited.Number:
			case confirmed:
				merged = append(merged, m)
			case m.Head == l.memberHead(m.Number):
				open = append(open, m)
			}
		}
	}
	return open, merged, nil
}

func (l *landing) askFact(ctx context.Context, fact gitHubFact, m Member) gitHubGives {
	if code := fact.code(); code != "" {
		if l.b.answersLiveFact(ctx, l.s.Repo, code, m) {
			return givesFact
		}
		return givesNoFact
	}
	seen := l.b.latest[l.s.Repo]
	i := slices.IndexFunc(seen.snapshot.PullRequests, func(pr mergewindow.PullRequest) bool { return pr.Number == m.Number })
	if i < 0 {
		return givesOther
	}
	pr := seen.snapshot.PullRequests[i]
	if pr.GitHubReadiness == nil {
		return givesNoFact
	}
	_, _, err := l.b.landingMemberReady(ctx, l.s, seen, m, pr, mergewindow.BaseHeads(seen.snapshot)[pr.BaseRef])
	if err == nil {
		return givesFact
	}
	if wait, waits := errors.AsType[*landWait](err); waits && wait.fact == fact {
		return givesNoFact
	}
	return givesOther
}

func (f gitHubFact) code() string {
	switch f {
	case factPullRequest:
		return LeftOutFactPullRequest
	case factLayerBase:
		return LeftOutFactLayerBase
	case factChangedFiles:
		return LeftOutFactChangedFiles
	}
	return ""
}

func (b *Bot) answersLiveFact(ctx context.Context, repo, fact string, m Member) bool {
	switch fact {
	case LeftOutFactChangedFiles:
		_, err := b.membersChangeWorkflows(ctx, repo, []Member{m})
		return err == nil
	case LeftOutFactPullRequest, LeftOutFactLayerBase:
		if b.StagingGitHub == nil {
			return false
		}
		pull, err := b.StagingGitHub.PullRequest(ctx, repo, m.Number)
		return err == nil && (fact != LeftOutFactLayerBase || pull.BaseSHA != "")
	}
	return true
}

func (b *Bot) silentHeads(ctx context.Context, repo string, open []Member) (map[int]SilentHead, error) {
	stored, err := b.Stagings.SilentHeads(ctx, repo, open)
	if err != nil {
		return nil, err
	}
	answers := make([]bool, len(stored))
	var asks errgroup.Group
	for i, h := range stored {
		asks.Go(func() error {
			ctx, cancel := context.WithTimeout(ctx, GitHubAskLimit)
			defer cancel()
			answers[i] = b.answersLiveFact(ctx, repo, h.Fact, Member{Number: h.Number, Head: h.Head})
			return nil
		})
	}
	_ = asks.Wait()
	silent := map[int]SilentHead{}
	var answered []Member
	for i, h := range stored {
		if answers[i] {
			answered = append(answered, Member{Number: h.Number, Head: h.Head})
		} else {
			silent[h.Number] = h
		}
	}
	if err := b.Stagings.ForgetSilentHeads(ctx, repo, open, answered); err != nil {
		return nil, err
	}
	return silent, nil
}

func waitFields(now, since time.Time, member int, named ...any) []any {
	return append(named, "member", member, "since", since, "waited", now.Sub(since).Round(time.Second).String())
}

func (l *landing) show(ctx context.Context, clock *landingClock, wait *landWait) {
	var shown LandingHold
	var stored *LandingHold
	if wait != nil && l.b.now().Sub(clock.at) >= MergeCallWait {
		shown = LandingHold{Reason: wait.reason, Since: clock.at.UTC()}
		if wait.member != nil {
			shown.Member = wait.member.Number
		}
		stored = &shown
	}
	if clock.written && clock.shown == shown {
		return
	}
	if err := l.store.SetLandingWait(ctx, l.s.Repo, l.s.ID, stored); err != nil {
		l.b.log().Warn("dispatch: merge bot: write what a landing waits for", "repo", l.s.Repo, "staging", l.s.ID, "error", err)
		return
	}
	clock.shown, clock.written = shown, true
}

func (l *landing) nextGroupGoesWithout(ctx context.Context, m Member) (bool, error) {
	seen := l.b.latest[l.s.Repo]
	if !seen.readinessCurrent() {
		return false, nil
	}
	group, found, err := l.b.Store.LastGroup(ctx, l.s.Repo)
	if err != nil || !found || len(group.Members) == 0 || group.Mode != l.b.Modes.Of(l.s.Repo) || group.BaseSHA != seen.snapshot.BaseSHA {
		return false, err
	}
	_, takes := memberNumber(group.Members, m.Number)
	return !takes, nil
}

func (l *landing) awaitMergeCall(ctx context.Context, unit []Member) error {
	merges, err := l.store.Merges(ctx, l.s.Repo, l.s.ID)
	if err != nil {
		return err
	}
	refusals, last := refusalsOf(merges, unit)
	if refusals > 1 {
		return l.leaveNotReady(ctx, unit[0], unit[0].Head, last.refusal(), nil)
	}
	top := unit[len(unit)-1]
	if calls, sent := unansweredCalls(merges, unit); calls > 0 && l.dbNow.Sub(sent) < MergeCallWait<<min(calls-1, 3) {
		return mergeNotAnswered(top, calls, nil)
	}
	if refusals > 0 && l.dbNow.Sub(last.RefusedAt) < MergeCallWait {
		return mergeRefused(top, last)
	}
	if l.clock.paused != nil && l.b.now().Sub(l.clock.pausedAt) < MergeCallWait {
		return l.clock.paused
	}
	return nil
}

func mergeRefused(top Member, last MergeAction) *landWait {
	wait := memberWait(top, last.refusal(), nil)
	wait.named, wait.stays = nil, true
	return wait
}

func refusalsOf(merges []MergeAction, unit []Member) (int, MergeAction) {
	var last MergeAction
	refusals := 0
	for _, a := range merges {
		if a.of(unit) && a.refusedByGitHub() {
			last = a
			refusals++
		}
	}
	return refusals, last
}

func unansweredCalls(merges []MergeAction, unit []Member) (int, time.Time) {
	calls, sent := 0, time.Time{}
	for _, a := range merges {
		if a.of(unit) && a.directPending() && a.Action == MergeFailurePosted && a.Refused == "" {
			calls, sent = calls+1, a.IntendedAt
		}
	}
	return calls, sent
}

func mergeNotAnswered(top Member, calls int, cause error) *landWait {
	wait := memberWait(top, fmt.Sprintf("GitHub gave no answer to the merge call of #%d, and did not merge it", top.Number), cause)
	wait.stays = calls < 2
	return wait
}

func mergeCallNotSent(top Member, cause error) *landWait {
	wait := memberWait(top, fmt.Sprintf("the merge call of #%d did not reach GitHub", top.Number), cause)
	wait.stays = true
	return wait
}

func (l *landing) memberHead(number int) string {
	for _, pr := range l.b.latest[l.s.Repo].snapshot.PullRequests {
		if pr.Number == number {
			return pr.Head
		}
	}
	return ""
}

type startHold struct {
	reason        string
	since, warned time.Time
}

func (b *Bot) landingStartHeld(repo string) bool {
	reason := ""
	switch {
	case !rulesetCutOver(b.latest[repo].snapshot.Rules):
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
		b.log().Warn(landingStandsStill, waitFields(now, hold.since, 0, "repo", repo, "reason", "no staging starts: "+reason)...)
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
			b.log().Warn(landingStandsStill, waitFields(now, s.TestedAt, 0, "repo", repo, "staging", s.ID, "group", s.Group,
				"reason", fmt.Sprintf("a passed staging is open, and the bot does nothing for it in mode %s", mode))...)
		}
	}
}
