package mergebot_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

type passOwnCIStore struct {
	*modeStepStore
	revision    string
	failRecords int
}

func (*passOwnCIStore) InFlightMembers(context.Context, string) ([]mergewindow.HeadRef, error) {
	return nil, nil
}

func (s *passOwnCIStore) IssueRevisions(_ context.Context, _ string, issues []string) (map[string]string, error) {
	revisions := map[string]string{}
	for _, issue := range issues {
		revisions[issue] = s.revision
	}
	return revisions, nil
}

func (s *passOwnCIStore) RecordGroup(ctx context.Context, g mergebot.Group) (bool, error) {
	if s.failRecords > 0 {
		s.failRecords--
		return false, errors.New("the store refuses the record")
	}
	return s.modeStepStore.RecordGroup(ctx, g)
}

var (
	passOwnCIPassed = mergebot.OwnCI{State: mergebot.OwnCIPassed, Run: 31}
	passOwnCIFailed = mergebot.OwnCI{State: mergebot.OwnCINotPassed, Run: 31, Why: "failure"}
	passOwnCIUnread = mergebot.OwnCI{State: mergebot.OwnCIUnread, Why: "read_failed"}
)

type passOwnCIGitHub struct {
	mu      sync.Mutex
	answers []mergebot.OwnCI
	reads   int
	during  func()
}

func (g *passOwnCIGitHub) read(context.Context, string, int, string, string) mergebot.OwnCI {
	g.mu.Lock()
	g.reads++
	answer := g.answers[0]
	if len(g.answers) > 1 {
		g.answers = g.answers[1:]
	}
	during := g.during
	g.during = nil
	g.mu.Unlock()
	if during != nil {
		during()
	}
	return answer
}

func (g *passOwnCIGitHub) now(answer mergebot.OwnCI) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.answers = []mergebot.OwnCI{answer}
}

func (g *passOwnCIGitHub) deliverDuringNextRead(answer mergebot.OwnCI) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.during = func() { g.now(answer) }
}

func (g *passOwnCIGitHub) count() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.reads
}

type passReads struct{ window, step int }

type passOwnCIRig struct {
	t       *testing.T
	github  *passOwnCIGitHub
	store   *passOwnCIStore
	bot     *mergebot.Bot
	view    mergebot.View
	in      mergebot.Input
	judged  int64
	reads   []passReads
	unbegun bool
}

func newPassOwnCIRig(t *testing.T, event bool, answers ...mergebot.OwnCI) *passOwnCIRig {
	return newPassOwnCIRigIn(t, mergebot.ModePrint, event, answers...)
}

func newPassOwnCIRigIn(t *testing.T, mode string, event bool, answers ...mergebot.OwnCI) *passOwnCIRig {
	github := &passOwnCIGitHub{answers: answers}
	store := &passOwnCIStore{modeStepStore: &modeStepStore{}, revision: "revision-1"}
	bot := &mergebot.Bot{Modes: mergebot.Modes{botRepo: mode}, GroupSizes: mergebot.GroupSizes{botRepo: 4}, Store: store,
		OwnCI: github.read, Now: func() time.Time { return botPassAt },
		Results: func(context.Context, string, string, string, string, int) (mergebot.IssueResults, error) {
			return mergebot.IssueResults{Read: true, AcceptanceRequired: true, AcceptancePassed: true, DependsOnCI: event}, nil
		}}
	if mode != mergebot.ModePrint {
		bot.Stagings = store
	}
	in := botInput([]mergewindow.PullRequest{readyPull(1, 1)}, 4)
	in.Snapshot.EventCIEvidence = event
	return &passOwnCIRig{t: t, github: github, store: store, bot: bot, in: in,
		view: mergebot.View{Bot: bot, Store: store, Takes: new(mergebot.TakeCache)}}
}

func (r *passOwnCIRig) snapshot() mergewindow.Snapshot {
	r.t.Helper()
	s := r.in.Snapshot
	if r.unbegun {
		s.Bot = &mergewindow.BotFacts{Revisions: map[int]string{1: r.store.revision}}
		return s
	}
	facts, err := r.view.Facts(r.t.Context(), s)
	if err != nil || facts == nil {
		r.t.Fatalf("the bot's facts: %+v, %v", facts, err)
	}
	s.Bot = facts
	return s
}

func (r *passOwnCIRig) pass() {
	r.t.Helper()
	s := r.snapshot()
	before := r.github.count()
	r.view.WouldTake(r.t.Context(), s, s.PullRequests[0], botBaseSHA)
	window := r.github.count() - before
	r.judged++
	e := r.in.Evaluation
	e.Judgement = r.judged
	r.bot.OnEvaluation(r.t.Context(), botRepo, s, e)
	before = r.github.count()
	r.bot.Step(r.t.Context())
	r.reads = append(r.reads, passReads{window: window, step: r.github.count() - before})
}

func (r *passOwnCIRig) leaseHeld() {
	r.bot.OnPass(r.t.Context(), botRepo)
	r.step()
}

func (r *passOwnCIRig) step() {
	before := r.github.count()
	r.bot.Step(r.t.Context())
	r.reads = append(r.reads, passReads{step: r.github.count() - before})
}

func (r *passOwnCIRig) members() []int {
	members := make([]int, len(r.store.groups))
	for i, g := range r.store.groups {
		members[i] = len(g.Members)
	}
	return members
}

// In every mode, the step that records a judged pass's evaluation gives the fact on the pull
// request's own ci that the window's WouldTake read from GitHub in the same pass, in both serving
// modes: the pass reads that fact from GitHub once, where main reads it in WouldTake and again in
// the step, and the group holds the pull request as ci passed. The group marks that fact as reused
// (Group.OwnCIReused), also where a delivery came during the window's read, so a staging starts
// from it only after a read of GitHub again gives the same state
// (TestMergeBotStartsAStagingOfReusedOwnCIOnlyWhereGitHubReadsTheSame).
func TestMergeBotStepGivesTheOwnCIItsPassReadFromGitHub(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{mergebot.ModePrint, mergebot.ModeStage, mergebot.ModeLand} {
		for _, event := range []bool{false, true} {
			for _, delivery := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/event serving mode %t/delivery during the read %t", mode, event, delivery), func(t *testing.T) {
					t.Parallel()
					r := newPassOwnCIRigIn(t, mode, event, passOwnCIPassed)
					if delivery {
						r.github.deliverDuringNextRead(passOwnCIFailed)
					}
					r.pass()
					if want := []passReads{{window: 1}}; !slices.Equal(r.reads, want) {
						t.Errorf("a judged pass read the own ci %+v (in WouldTake, in the step), want %+v", r.reads, want)
					}
					if got := r.members(); !slices.Equal(got, []int{1}) {
						t.Fatalf("the step recorded groups of %v members, want one group holding #1", got)
					}
					pr := r.in.Snapshot.PullRequests[0]
					want := []mergebot.ReusedOwnCI{{Number: 1, Head: pr.Head, Base: pr.BaseRef, State: mergebot.OwnCIPassed, Judgement: r.judged}}
					if got := r.store.groups[0].OwnCIReused; !slices.Equal(got, want) {
						t.Errorf("the group marks the own ci it reused as %+v, want %+v", got, want)
					}
				})
			}
		}
	}
}

// Each fact on a pull request's own ci that no read of GitHub in the same pass answered is read
// from GitHub: at a later pass with nothing moved, after a rerun at the same head that moved
// nothing the window reads, after a read that answered unread (in its own pass and in a later
// one), after a delivery that came during the pass's read, at a lease-held pass, at the retry of
// a record that failed, after a pass that stopped before it handed its evaluation to the bot,
// where no Facts began the pass (also after a pass that Facts began), and where the window took
// the fact from its take cache in the event serving mode. So a fact serves its own pass's step
// alone, and each row's group follows the answer its pass read: after a delivery during the read,
// the first pass's group holds the pull request as the window read it, and the next pass reads the
// new attempt.
func TestMergeBotReadsOwnCIFromGitHubWhereItsPassReadNone(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		event   bool
		answers []mergebot.OwnCI
		run     func(r *passOwnCIRig)
		reads   []passReads
		members []int
	}{
		{name: "a later pass with nothing moved", answers: []mergebot.OwnCI{passOwnCIPassed},
			run:   func(r *passOwnCIRig) { r.pass(); r.pass() },
			reads: []passReads{{window: 1}, {step: 1}}, members: []int{1, 1}},
		{name: "a silent rerun at the same head", answers: []mergebot.OwnCI{passOwnCIPassed},
			run:   func(r *passOwnCIRig) { r.pass(); r.github.now(passOwnCIFailed); r.pass() },
			reads: []passReads{{window: 1}, {step: 1}}, members: []int{1, 0}},
		{name: "a silent rerun at the same head, the issue's revision moved", answers: []mergebot.OwnCI{passOwnCIPassed},
			run: func(r *passOwnCIRig) {
				r.pass()
				r.github.now(passOwnCIFailed)
				r.store.revision = "revision-2"
				r.pass()
			},
			reads: []passReads{{window: 1}, {window: 1}}, members: []int{1, 0}},
		{name: "an unread answer", answers: []mergebot.OwnCI{passOwnCIUnread, passOwnCIPassed},
			run:   func(r *passOwnCIRig) { r.pass(); r.pass() },
			reads: []passReads{{window: 1, step: 1}, {window: 1}}, members: []int{1, 1}},
		{name: "an unread answer at a later pass", answers: []mergebot.OwnCI{passOwnCIPassed, passOwnCIUnread, passOwnCIPassed},
			run: func(r *passOwnCIRig) {
				r.pass()
				r.store.revision = "revision-2"
				r.pass()
			},
			reads: []passReads{{window: 1}, {window: 1, step: 1}}, members: []int{1, 1}},
		{name: "a delivery during the read", answers: []mergebot.OwnCI{passOwnCIPassed},
			run: func(r *passOwnCIRig) {
				r.github.deliverDuringNextRead(passOwnCIFailed)
				r.pass()
				r.pass()
			},
			reads: []passReads{{window: 1}, {step: 1}}, members: []int{1, 0}},
		{name: "a delivery during the read, the issue's revision moved", answers: []mergebot.OwnCI{passOwnCIPassed},
			run: func(r *passOwnCIRig) {
				r.github.deliverDuringNextRead(passOwnCIFailed)
				r.pass()
				r.store.revision = "revision-2"
				r.pass()
			},
			reads: []passReads{{window: 1}, {window: 1}}, members: []int{1, 0}},
		{name: "a lease-held pass", answers: []mergebot.OwnCI{passOwnCIPassed},
			run:   func(r *passOwnCIRig) { r.pass(); r.github.now(passOwnCIFailed); r.leaseHeld() },
			reads: []passReads{{window: 1}, {step: 1}}, members: []int{1, 0}},
		{name: "the retry of a record that failed", answers: []mergebot.OwnCI{passOwnCIPassed},
			run: func(r *passOwnCIRig) {
				r.store.failRecords = 1
				r.pass()
				r.github.now(passOwnCIFailed)
				r.step()
			},
			reads: []passReads{{window: 1}, {step: 1}}, members: []int{0}},
		{name: "a pass that stopped before OnEvaluation", answers: []mergebot.OwnCI{passOwnCIPassed},
			run: func(r *passOwnCIRig) {
				s := r.snapshot()
				r.view.WouldTake(r.t.Context(), s, s.PullRequests[0], botBaseSHA)
				r.github.now(passOwnCIFailed)
				r.pass()
			},
			reads: []passReads{{step: 1}}, members: []int{0}},
		{name: "a pass no Facts began", answers: []mergebot.OwnCI{passOwnCIPassed},
			run: func(r *passOwnCIRig) {
				r.unbegun = true
				r.pass()
				r.unbegun = false
				r.store.revision = "revision-2"
				r.pass()
				r.github.now(passOwnCIFailed)
				r.store.revision = "revision-3"
				r.unbegun = true
				r.pass()
			},
			reads: []passReads{{window: 1, step: 1}, {window: 1}, {window: 1, step: 1}}, members: []int{1, 1, 0}},
		{name: "the take cache's fact in the event serving mode", event: true, answers: []mergebot.OwnCI{passOwnCIPassed},
			run:   func(r *passOwnCIRig) { r.pass(); r.github.now(passOwnCIFailed); r.pass() },
			reads: []passReads{{window: 1}, {step: 1}}, members: []int{1, 0}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newPassOwnCIRig(t, row.event, row.answers...)
			row.run(r)
			if !slices.Equal(r.reads, row.reads) {
				t.Errorf("the passes read the own ci %+v (in WouldTake, in the step), want %+v", r.reads, row.reads)
			}
			if got := r.members(); !slices.Equal(got, row.members) {
				t.Errorf("the steps recorded groups of %v members, want %v", got, row.members)
			}
		})
	}
}
