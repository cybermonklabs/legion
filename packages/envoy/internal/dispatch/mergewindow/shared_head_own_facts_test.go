package mergewindow_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The shared-head combinations: every combination of the window's inputs at one head, hU, that
// two pull requests share. hU is the upper layer of stack 5 (#6 below, #1 at hU) and either the
// upper layer of stack 8 (#7 below, #4 at hU) or #4 alone on main (sharedHeadCase.sibSingle).
// #1 and #6 are at rank 20; #4 and #7 at rank 40, below #1, or 20, tied with it. #9, at rank 5,
// conflicts with nothing; every layer asks about it, so its answer carries a member's conflict
// with main. Peer #3 can conflict with #6's change (so with #1's landing), peer #10 with #7's
// change, or with #4's own where #4 is alone. #11, at rank 15, above both members, is a queue entry
// with no recorded head. #20 takes one place of a queue cap of three (room) or of one (full).

type sharedLanding int

const (
	landClean sharedLanding = iota // the member's landing does not conflict with main
	landUpper                      // the shared commit's change on the member's lower layer conflicts with main
	landLower                      // the member's lower layer's change conflicts with main
)

var sharedLandingNames = []string{"clean", "upper-conflicts", "lower-conflicts"}

type sharedHolder int

const (
	holdNone   sharedHolder = iota // the member's peer conflicts with nothing
	holdAbove                      // the peer, read above the member, conflicts with its lower layer
	holdBelow                      // the peer, read below the member, conflicts with its lower layer
	holdUnread                     // the peer, whose rank is owed, conflicts with its lower layer
)

var sharedHolderNames = []string{"none", "decided-above", "decided-below", "unread-peer"}

type sharedOwn int

const (
	ownNone      sharedOwn = iota
	ownRank                // its own delivery rank owed
	ownReadiness           // its own checks not read
	ownStale               // its stack not up to date at the shared commit
	ownStrict              // its queue place not read, under strict head checks
	ownStaleRank           // its stack not up to date and its own delivery rank owed
)

var sharedOwnNames = []string{"none", "rank", "readiness", "stale-stack", "strict-queue", "stale-stack+rank"}

// stale is whether a member's own facts hold a landing the worker could not judge.
func (o sharedOwn) stale() bool { return o == ownStale || o == ownStaleRank }

// strictQueue is whether a member's own facts hold its queue place at the shared head, unread
// under strict head checks.
func (o sharedOwn) strictQueue() bool { return o == ownStrict }

type sharedNoHead int

const (
	noHeadNone sharedNoHead = iota
	noHeadQueued
	noHeadQueueUnread
)

var sharedNoHeadNames = []string{"none", "queued-no-head", "queue-unread-no-head"}

type sharedCap int

const (
	capNone sharedCap = iota // no queue cap
	capRoom                  // a cap of three, one place taken by #20
	capFull                  // a cap of one, taken by #20
)

var sharedCapNames = []string{"no-cap", "cap-room", "cap-full"}

type sharedMember struct {
	landing sharedLanding
	holder  sharedHolder
	own     sharedOwn
}

func (m sharedMember) String() string {
	return sharedLandingNames[m.landing] + "/" + sharedHolderNames[m.holder] + "/" + sharedOwnNames[m.own]
}

// ownRunUnread is whether m's own run holds a fact that is not read and that keeps m's own
// verdict at the shared head: its stack not up to date, or its queue place unread under strict
// head checks.
func (m sharedMember) ownRunUnread() bool { return m.own.stale() || m.own.strictQueue() }

// TestAFailingSharedHeadTakesNoQueueCapPlace: the queue cap gives no place to a head whose check
// fails for a member that keeps its own unread run, so the places go to the pull requests the cap
// can free. The control is the same window with that member's stack up to date, where the head
// passes and takes the two places its members need, and #4 waits.
func TestAFailingSharedHeadTakesNoQueueCapPlace(t *testing.T) {
	t.Parallel()
	for _, stale := range []bool{false, true} {
		name := "the stack is up to date and the head takes its two places"
		if stale {
			name = "the stack is not up to date and the head takes none"
		}
		t.Run(name, func(t *testing.T) {
			s := window(
				pull(1, issueAt("ACME", 10), atHead("hU")),
				pull(2, issueAt("ACME", 20), layerOf(5, "b3"), atHead("hU")),
				pull(3, issueAt("ACME", 20), layerOf(5, "main")),
				pull(4, issueAt("ACME", 40)),
				pull(5, issueAt("ACME", 5)),
			)
			s.RequiredChecks = append(s.RequiredChecks, checknames.MergeWindowCheck)
			s.QueueCap = 4
			a := answer(s)
			if stale {
				a[mergewindow.ConflictKey{Base: s.BaseSHA, Below: headOf(3), Head: "hU", Protected: headOf(5)}] = staleAnswer()
			}
			e := mergewindow.Evaluate(s, a)
			shared, member := verdictOf(t, e.Heads, 2)
			next, waiting := verdictOf(t, e.Heads, 4)
			k := slices.IndexFunc(e.Admissions, func(adm mergewindow.Admission) bool { return adm.Number == 4 })
			if k < 0 {
				t.Fatalf("admissions %+v hold no entry of #4, which every other rule frees", e.Admissions)
			}
			if !stale {
				if shared.Conclusion != "success" || e.Admissions[k].Kind != mergewindow.WaitsForCap || waiting.Wait.Given != 4 {
					t.Fatalf("with the stack up to date: the check at hU is %s and #4 is admitted %s on %d places given; want a passing check and #4 waiting for the cap after four", shared.Conclusion, sharedKindNames[e.Admissions[k].Kind], waiting.Wait.Given)
				}
				return
			}
			if shared.Conclusion != "action_required" || member.Kind != mergewindow.NotJudged ||
				slices.ContainsFunc(e.Admissions, func(adm mergewindow.Admission) bool { return adm.Number == 2 }) {
				t.Fatalf("#2 = %s at a %s check, admissions %+v; want Not judged on its stack, a failing check and no entry of its own", sharedVerdictText(member), shared.Conclusion, e.Admissions)
			}
			if next.Conclusion != "success" || e.Admissions[k].Kind != mergewindow.Free {
				t.Fatalf("#4 is %s and admitted %s; want Free, since the failing head takes no place of the cap", next.Conclusion, sharedKindNames[e.Admissions[k].Kind])
			}
		})
	}
}

// TestAMemberWithAnotherUnreadFactIsLeftOutToo: a member whose own run holds an unread fact is in
// no admission list whatever else of it is unread, here its delivery rank beside a stale landing,
// with the merge bot's facts read and not read.
func TestAMemberWithAnotherUnreadFactIsLeftOutToo(t *testing.T) {
	t.Parallel()
	for _, bot := range []*mergewindow.BotFacts{nil, {Takes: map[int]mergewindow.BotTake{2: {Take: true}, 9: {Take: true}}}} {
		s := window(
			pull(1, issueAt("ACME", 20), layerOf(5, "main")),
			pull(2, issueAt("ACME", 20), layerOf(5, "b1"), atHead("hU"), queued),
			pull(4, issueAt("ACME", 40), layerOf(8, "main")),
			pull(5, mergewindow.DeliveryRank{Unread: "the delivery rank of #5"}, layerOf(8, "b4"), atHead("hU")),
			pull(9, issueAt("ACME", 5)),
		)
		s.Bot = bot
		a := answer(s)
		a[mergewindow.ConflictKey{Base: s.BaseSHA, Below: headOf(4), Head: "hU", Protected: headOf(9)}] = staleAnswer()
		e := mergewindow.Evaluate(s, a)
		_, v := verdictOf(t, e.Heads, 5)
		if v.Kind != mergewindow.NotJudged || !slices.Contains(v.Unread, "the stack of #5, not up to date") || !slices.Contains(v.Unread, "the delivery rank of #5") {
			t.Fatalf("bot facts %v: #5 = %s; want Not judged on its stack and on its delivery rank", bot != nil, sharedVerdictText(v))
		}
		if i := slices.IndexFunc(e.Admissions, func(adm mergewindow.Admission) bool { return adm.Number == 5 }); i >= 0 {
			t.Fatalf("bot facts %v: #5 is admitted %s, though its own run holds facts that were not read: %+v", bot != nil, sharedKindNames[e.Admissions[i].Kind], e.Admissions[i])
		}
	}
}

// TestACappedQueueStayKeepsEveryOtherMembersPlace: a head whose check succeeds takes its places
// of the queue cap as any other head, a confirmed queue stay among them, so a pull request at it
// whose own run is read keeps the entry the cap gives it although a member beside it keeps its
// own unread run.
func TestACappedQueueStayKeepsEveryOtherMembersPlace(t *testing.T) {
	t.Parallel()
	for _, bot := range []*mergewindow.BotFacts{nil, {Takes: map[int]mergewindow.BotTake{2: {Take: true}, 6: {Take: true}, 9: {Take: true}}}} {
		s := window(
			pull(1, issueAt("ACME", 20), layerOf(5, "main")),
			pull(2, issueAt("ACME", 20), layerOf(5, "b1"), atHead("hU"), queued),
			pull(4, issueAt("ACME", 40), layerOf(8, "main")),
			pull(5, issueAt("ACME", 40), layerOf(8, "b4"), atHead("hU")),
			pull(6, issueAt("ACME", 30), atHead("hU")),
			pull(9, issueAt("ACME", 5)),
		)
		s.Bot = bot
		s.RequiredChecks = append(s.RequiredChecks, checknames.MergeWindowCheck)
		s.QueueCap, s.Queue = 4, inQueue(2)
		a := answer(s)
		a[mergewindow.ConflictKey{Base: s.BaseSHA, Below: headOf(4), Head: "hU", Protected: headOf(9)}] = staleAnswer()
		e := mergewindow.Evaluate(s, a)
		head, v := verdictOf(t, e.Heads, 5)
		if head.Conclusion != "success" || v.Kind != mergewindow.NotJudged {
			t.Fatalf("bot facts %v: the check at hU is %s and #5 is %s; want a successful check for #2's stay and #5 Not judged on its stack", bot != nil, head.Conclusion, sharedVerdictText(v))
		}
		k := slices.IndexFunc(e.Admissions, func(adm mergewindow.Admission) bool { return adm.Number == 6 })
		if k < 0 || e.Admissions[k].Kind != mergewindow.Free {
			t.Fatalf("bot facts %v: admissions %+v; want #6, whose own run is read, admitted Free at the successful stay", bot != nil, e.Admissions)
		}
		if i := slices.IndexFunc(e.Admissions, func(adm mergewindow.Admission) bool { return adm.Number == 5 }); i >= 0 {
			t.Fatalf("bot facts %v: #5 is admitted %s, though its stack is not up to date", bot != nil, sharedKindNames[e.Admissions[i].Kind])
		}
	}
}

// TestAMemberKeepsItsOwnUnreadRunBesideAnUnansweredConflict: a member whose own run holds a fact
// that was not read is in no admission list where a conflict question of the pass is unanswered
// too, with the merge bot's facts read and not read.
func TestAMemberKeepsItsOwnUnreadRunBesideAnUnansweredConflict(t *testing.T) {
	t.Parallel()
	for _, bot := range []*mergewindow.BotFacts{nil, {Takes: map[int]mergewindow.BotTake{1: {Take: true}, 5: {Take: true}}}} {
		s := window(
			pull(1, issueAt("ACME", 20), atHead("hU")),
			pull(4, issueAt("ACME", 40), layerOf(8, "main")),
			pull(5, issueAt("ACME", 40), layerOf(8, "b4"), atHead("hU")),
			pull(9, issueAt("ACME", 5)),
		)
		s.Bot = bot
		a := answer(s)
		a[mergewindow.ConflictKey{Base: s.BaseSHA, Below: headOf(4), Head: "hU", Protected: headOf(9)}] = staleAnswer()
		for key := range a {
			if key.Below == "" && key.Head == headOf(4) && key.Protected == headOf(9) {
				delete(a, key)
			}
		}
		e := mergewindow.Evaluate(s, a)
		_, v := verdictOf(t, e.Heads, 5)
		if v.Kind != mergewindow.NotJudged || !slices.Contains(v.Unread, "the stack of #5, not up to date") {
			t.Fatalf("bot facts %v: #5 = %s; want Not judged on its stack beside the unanswered conflict", bot != nil, sharedVerdictText(v))
		}
		if i := slices.IndexFunc(e.Admissions, func(adm mergewindow.Admission) bool { return adm.Number == 5 }); i >= 0 {
			t.Fatalf("bot facts %v: #5 is admitted %s, though its stack is not up to date: %+v", bot != nil, sharedKindNames[e.Admissions[i].Kind], e.Admissions[i])
		}
	}
}

// TestAFailingSharedHeadIsNotKeptAsPublished: a head whose check fails for a member that keeps
// its own unread run is not one the queue cap keeps as published, so the pass writes the failure
// it computed rather than leaving the published run as it is, and the head charges no place.
func TestAFailingSharedHeadIsNotKeptAsPublished(t *testing.T) {
	t.Parallel()
	queueUnread := func(p *mergewindow.PullRequest) { p.Unread = []string{mergewindow.UnreadQueue} }
	s := window(
		pull(1, issueAt("ACME", 10), atHead("hU"), queueUnread),
		pull(2, issueAt("ACME", 20), layerOf(5, "b3"), atHead("hU")),
		pull(3, issueAt("ACME", 20), layerOf(5, "main")),
		pull(4, issueAt("ACME", 40)),
		pull(5, issueAt("ACME", 5)),
	)
	s.RequiredChecks = append(s.RequiredChecks, checknames.MergeWindowCheck)
	s.QueueCap, s.Queue, s.Published = 4, inQueue(1), []string{"hU"}
	a := answer(s)
	a[mergewindow.ConflictKey{Base: s.BaseSHA, Below: headOf(3), Head: "hU", Protected: headOf(5)}] = staleAnswer()
	e := mergewindow.Evaluate(s, a)
	head, member := verdictOf(t, e.Heads, 2)
	if head.Conclusion != "action_required" || member.Kind != mergewindow.NotJudged || head.Kept {
		t.Fatalf("#2 = %s at a %s check, kept %t; want Not judged on its stack, a failing check and no keep of the published run", sharedVerdictText(member), head.Conclusion, head.Kept)
	}
	k := slices.IndexFunc(e.Admissions, func(adm mergewindow.Admission) bool { return adm.Number == 4 })
	if k < 0 || e.Admissions[k].Kind != mergewindow.Free {
		t.Fatalf("admissions %+v; want #4 Free, since the failing head charges the cap no place", e.Admissions)
	}
}

// sharedHeadCase is one combination. sibSingle makes #4 a pull request directly on main at hU,
// with no stack and no #7, in place of the upper layer of stack 8.
type sharedHeadCase struct {
	tie       bool
	queueCap  sharedCap
	noHead    sharedNoHead
	sibSingle bool
	top, sib  sharedMember
}

func (c sharedHeadCase) String() string {
	order := "sib-below"
	if c.tie {
		order = "tied"
	}
	shape := "sib=stacked"
	if c.sibSingle {
		shape = "sib=single"
	}
	return strings.Join([]string{order, sharedCapNames[c.queueCap], "nohead=" + sharedNoHeadNames[c.noHead], shape, "#1=" + c.top.String(), "#4=" + c.sib.String()}, " ")
}

// sharedRole is one member's numbers: itself at hU, its lower layer (0 for none), its peer, its
// stack, and the places of its own rank and of its peer's ranks.
type sharedRole struct {
	number, lower, peer, stack int
	place, above, below, none  int
	member                     sharedMember
}

func (c sharedHeadCase) roles() [2]sharedRole {
	sibPlace := 40
	if c.tie {
		sibPlace = 20
	}
	roles := [2]sharedRole{
		{number: 1, lower: 6, peer: 3, stack: 5, place: 20, above: 10, below: 60, none: 70, member: c.top},
		{number: 4, lower: 7, peer: 10, stack: 8, place: sibPlace, above: 12, below: 62, none: 72, member: c.sib},
	}
	if c.sibSingle {
		roles[1].lower, roles[1].stack = 0, 0
	}
	return roles
}

func rankOwed(n int) mergewindow.DeliveryRank {
	return mergewindow.DeliveryRank{Unread: fmt.Sprintf("the Dispatch issue of #%d", n), LinkUnread: true}
}

// sharedRealized is which of a member's inputs the window's questions carried: its conflict with
// main, its stack not up to date, and its peer's conflict.
type sharedRealized struct {
	base, stale, edge bool
}

// build is c's snapshot and the conflict worker's answers. With apart, each member whose own run
// holds a fact not read (sharedMember.ownRunUnread) is at a head of its own, h<n>, with every
// fact it has at hU, so the head it shares with no other pull request keeps the rule of a shared
// head from it.
func (c sharedHeadCase) build(apart bool) (mergewindow.PassWindow, mergewindow.Snapshot, mergewindow.Answers, [2]sharedRealized) {
	roles := c.roles()
	heads := [2]string{"hU", "hU"}
	var prs []mergewindow.PullRequest
	var edges []edge
	strict := false
	for k, r := range roles {
		if apart && r.member.ownRunUnread() {
			heads[k] = headOf(r.number)
		}
		upper := pull(r.number, issueAt("ACME", r.place), atHead(heads[k]))
		if r.lower != 0 {
			prs = append(prs, pull(r.lower, issueAt("ACME", r.place), layerOf(r.stack, "main")))
			layerOf(r.stack, fmt.Sprintf("b%d", r.lower))(&upper)
		}
		switch r.member.own {
		case ownRank:
			upper.Rank = rankOwed(r.number)
		case ownReadiness:
			unreadChecks(&upper)
		case ownStrict:
			strict = true
			upper.Unread = []string{mergewindow.UnreadQueue}
		case ownStaleRank:
			upper.Rank = rankOwed(r.number)
		}
		prs = append(prs, upper)
		var peerRank mergewindow.DeliveryRank
		switch r.member.holder {
		case holdNone:
			peerRank = issueAt("ACME", r.none)
		case holdAbove:
			peerRank = issueAt("ACME", r.above)
		case holdBelow:
			peerRank = issueAt("ACME", r.below)
		case holdUnread:
			peerRank = rankOwed(r.peer)
		}
		prs = append(prs, pull(r.peer, peerRank))
		if r.member.holder != holdNone && r.lower != 0 {
			edges = append(edges, edge{headOf(r.lower), headOf(r.peer)})
		}
	}
	prs = append(prs, pull(9, issueAt("ACME", 5)))
	switch c.noHead {
	case noHeadQueued:
		prs = append(prs, pull(11, issueAt("ACME", 15), queued, func(p *mergewindow.PullRequest) {
			p.Head, p.FactsHead, p.ChecksHead = "", "", ""
		}))
	case noHeadQueueUnread:
		prs = append(prs, pull(11, issueAt("ACME", 15), func(p *mergewindow.PullRequest) {
			if p.GitHubReadiness != nil {
				p.GitHubReadiness.Review = "REVIEW_REQUIRED"
			}
			p.Unread = []string{mergewindow.UnreadQueue}
			p.Head, p.FactsHead, p.ChecksHead = "", "", ""
		}))
	}
	s := window(prs...)
	if c.queueCap != capNone {
		s.PullRequests = append(s.PullRequests, queuedPulls(20)...)
		s.RequiredChecks = append(s.RequiredChecks, checknames.MergeWindowCheck)
		s.QueueCap, s.Queue = 1, inQueue(20)
		if c.queueCap == capRoom {
			s.QueueCap = 3
		}
		if c.noHead == noHeadQueued {
			s.Queue = append(s.Queue, mergewindow.QueueEntry{Number: 11, Position: 2})
		}
	}
	if strict {
		strictBot(&s)
		for k := range s.PullRequests {
			p := &s.PullRequests[k]
			if slices.Contains(p.Unread, mergewindow.UnreadQueue) && p.GitHubReadiness.HeadChecks != nil {
				headCIOKPending(p)
			}
		}
	}
	w := mergewindow.NewPassWindow(s)
	a := answerOf(s.BaseSHA, w.Needed(), edges...)
	var lowers, peers [2]string
	for k, r := range roles {
		if r.lower != 0 {
			lowers[k] = headOf(r.lower)
		}
		peers[k] = headOf(r.peer)
	}
	base := headOf(9)
	var realized [2]sharedRealized
	for key, given := range a {
		for k, r := range roles {
			below, lower := lowers[k], lowers[k]
			atUpper := key.Below == below && key.Head == heads[k]
			if r.member.holder != holdNone && key.Protected == peers[k] {
				switch {
				case r.lower != 0 && key.Head == lower:
					realized[k].edge = true
				case r.lower == 0 && atUpper:
					// One layer at its head: the whole key names its edge, since the top's upper
					// layer asks about the same head and protected commit.
					given.Verdict, given.Files = conflicts.VerdictConflict, []string{"s.txt"}
					realized[k].edge = true
				}
			}
			if r.member.own.stale() && r.lower != 0 && atUpper {
				given.Verdict, given.Files, given.Error = conflicts.VerdictError, []string{}, conflicts.StackNotUpToDatePrefix+" below is not an ancestor of head"
				realized[k].stale = true
			}
			if key.Protected != base {
				continue
			}
			if r.member.landing == landUpper && atUpper || r.member.landing == landLower && r.lower != 0 && key.Below == "" && key.Head == lower {
				given.Verdict, given.Files = conflicts.VerdictChangeConflictsBase, []string{"m.txt"}
				realized[k].base = true
			}
		}
		a[key] = given
	}
	return w, s, a, realized
}

func sharedHeadCases(queueCap sharedCap, ties []bool) []sharedHeadCase {
	var members []sharedMember
	for landing := landClean; landing <= landLower; landing++ {
		for holder := holdNone; holder <= holdUnread; holder++ {
			for own := ownNone; own <= ownStaleRank; own++ {
				if landing == landUpper && own.stale() {
					// The worker answers no question of a stale landing, so that landing cannot
					// also be found to conflict with main; a stale member's conflict is its lower layer's.
					continue
				}
				members = append(members, sharedMember{landing, holder, own})
			}
		}
	}
	var cases []sharedHeadCase
	for _, tie := range ties {
		for noHead := noHeadNone; noHead <= noHeadQueueUnread; noHead++ {
			for _, top := range members {
				for _, sib := range members {
					cases = append(cases, sharedHeadCase{tie: tie, queueCap: queueCap, noHead: noHead, top: top, sib: sib})
					if sib.landing != landLower && !sib.own.stale() {
						// A pull request of one layer has no lower layer and no stack to be stale.
						cases = append(cases, sharedHeadCase{tie: tie, queueCap: queueCap, noHead: noHead, sibSingle: true, top: top, sib: sib})
					}
				}
			}
		}
	}
	return cases
}

var sharedKindNames = map[mergewindow.VerdictKind]string{
	mergewindow.Free: "Free", mergewindow.Queued: "Queued", mergewindow.ConflictsWithBase: "ConflictsWithBase",
	mergewindow.MergeGroup: "MergeGroup", mergewindow.Held: "Held", mergewindow.NotJudged: "NotJudged",
	mergewindow.GivesWay: "GivesWay", mergewindow.WaitsForCap: "WaitsForCap", mergewindow.WaitsForLayer: "WaitsForLayer",
}

func sharedVerdictText(v mergewindow.PullRequestVerdict) string {
	text := sharedKindNames[v.Kind]
	for _, h := range v.Holders {
		text += fmt.Sprintf(" held by #%d at #%d", h.Number, h.Layer)
	}
	if len(v.Unread) > 0 {
		text += " {" + strings.Join(v.Unread, "; ") + "}"
	}
	return text
}

// besideMembers is every verdict and conclusion of e at a head neither #1 nor #4 is at (hU, or
// h1 and h4 where build put them apart), and every admission at one, as lines.
func besideMembers(e mergewindow.Evaluation) []string {
	members := []string{"hU", headOf(1), headOf(4)}
	var lines []string
	for _, h := range e.Heads {
		if slices.Contains(members, h.Head) {
			continue
		}
		lines = append(lines, fmt.Sprintf("%s: %s", h.Head, h.Conclusion))
		for _, p := range h.PullRequests {
			lines = append(lines, fmt.Sprintf("%s: #%d %s", h.Head, p.Number, sharedVerdictText(p)))
		}
	}
	for _, a := range e.Admissions {
		if !slices.Contains(members, a.Head) {
			lines = append(lines, fmt.Sprintf("%s: admits #%d %s", a.Head, a.Number, sharedKindNames[a.Kind]))
		}
	}
	slices.Sort(lines)
	return lines
}

// sharedHeadFailures is what c's evaluation breaks of the rule: a member whose own run holds a
// fact not read (sharedMember.ownRunUnread) keeps its own verdict at hU, Not judged or held by a
// holder of its own run, whatever its top's verdict, and is absent from the admission list; the
// check at hU cannot pass. Without a queue cap, every other head gets what it gets with that
// member at a head of its own, where it shares its head with no one (build with apart): its facts
// not read still reach the heads its run reaches, as a lower layer it may lend its rank to. Under
// a cap, a nonpassing head takes no place, so the heads beside it may differ.
func sharedHeadFailures(c sharedHeadCase) []sharedHeadFailure {
	w, _, a, realized := c.build(false)
	var failures []sharedHeadFailure
	fail := func(class, format string, args ...any) {
		failures = append(failures, sharedHeadFailure{class, c.String() + ": " + fmt.Sprintf(format, args...)})
	}
	kept := false
	for k, r := range c.roles() {
		m := r.member
		if m.landing != landClean && !realized[k].base || m.own.stale() && !realized[k].stale ||
			(m.holder == holdAbove || m.holder == holdUnread) && !realized[k].edge {
			fail("blind fixture", "the window never asked about #%d's inputs: realized %+v", r.number, realized[k])
		}
		kept = kept || m.ownRunUnread()
	}
	if !kept {
		// Every rule below is a rule of a member that keeps its own unread run; the combinations
		// with none are the fixture's own control, which the realization above makes.
		return failures
	}
	e := w.Evaluate(a)
	conclusions := map[string]string{}
	verdicts := map[int]mergewindow.PullRequestVerdict{}
	for _, h := range e.Heads {
		conclusions[h.Head] = h.Conclusion
		if h.Head == "hU" {
			for _, p := range h.PullRequests {
				verdicts[p.Number] = p
			}
		}
	}
	for _, r := range c.roles() {
		m := r.member
		if !m.ownRunUnread() {
			continue
		}
		kept = true
		v, ok := verdicts[r.number]
		own := func(h mergewindow.Holder) bool { return h.Layer == r.number || h.Layer == r.lower }
		queue := fmt.Sprintf("the queue of #%d", r.number)
		switch {
		case !ok:
			fail("no verdict", "#%d has no verdict at hU", r.number)
		case m.own.strictQueue() && (v.Kind != mergewindow.NotJudged || !slices.Contains(v.Unread, queue)):
			fail("strict member's verdict", "#%d, its queue place unread under strict head checks, is %s; want Not judged on %s", r.number, sharedVerdictText(v), queue)
		case m.own.stale() && !(v.Kind == mergewindow.NotJudged || v.Kind == mergewindow.Held && len(v.Holders) > 0 && !slices.ContainsFunc(v.Holders, func(h mergewindow.Holder) bool { return !own(h) })):
			fail("stale member's verdict", "#%d, its stack not up to date, is %s; want Not judged, or held by a holder of its own run", r.number, sharedVerdictText(v))
		}
		if i := slices.IndexFunc(e.Admissions, func(a mergewindow.Admission) bool { return a.Number == r.number }); i >= 0 {
			fail("member admitted "+sharedKindNames[e.Admissions[i].Kind], "#%d is admitted %s: %s", r.number, sharedKindNames[e.Admissions[i].Kind], e.Admissions[i].Reason)
		}
	}
	if conclusion := conclusions["hU"]; kept && conclusion != "failure" && conclusion != "action_required" {
		fail("shared check passes", "the check at hU is %q; want a confirmed hold or unread conclusion", conclusion)
	}
	if kept && c.queueCap == capNone {
		rw, _, ra, _ := c.build(true)
		apart := rw.Evaluate(ra)
		got, want := besideMembers(e), besideMembers(apart)
		if !slices.Equal(got, want) {
			fail("beside the members' heads", "beside the members' heads:\n  %s\nwith each such member at a head of its own:\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
		}
	}
	return failures
}

// sharedHeadFailure is one break of the shared-head rule: its class and what broke it, in which
// combination.
type sharedHeadFailure struct{ class, detail string }

func requireSharedHeadRule(t *testing.T, queueCap sharedCap, ties []bool) {
	t.Helper()
	if len(ties) == 0 {
		t.Fatal("the shared-head rule needs at least one rank order")
	}
	cases := sharedHeadCases(queueCap, ties)
	failures := make([][]sharedHeadFailure, len(cases))
	inParallel(len(cases), func() func(int) {
		return func(k int) { failures[k] = sharedHeadFailures(cases[k]) }
	})
	failing, counts, first := 0, map[string]int{}, map[string]string{}
	var classes []string
	for _, f := range failures {
		if len(f) > 0 {
			failing++
		}
		for _, one := range f {
			if counts[one.class] == 0 {
				classes = append(classes, one.class)
				first[one.class] = one.detail
			}
			counts[one.class]++
		}
	}
	if failing == 0 {
		return
	}
	var report strings.Builder
	for _, class := range classes {
		fmt.Fprintf(&report, "\n%s: %d, the first:\n  %s", class, counts[class], first[class])
	}
	t.Errorf("%d of %d combinations break the shared-head rule:%s", failing, len(cases), report.String())
}

// TestASharedHeadKeepsAMembersOwnUnreadRunWithNoQueueCap: at a head two pull requests share, a
// member whose stack is not up to date, or whose queue place is unread under strict head checks,
// keeps its own verdict whatever its top's, and the shared check cannot pass, in every combination of
// the window's inputs with no queue cap whose ranks do not tie (sharedHeadFailures).
func TestASharedHeadKeepsAMembersOwnUnreadRunWithNoQueueCap(t *testing.T) {
	t.Parallel()
	requireSharedHeadRule(t, capNone, []bool{false})
}

func TestASharedHeadKeepsAMembersOwnUnreadRunWithNoQueueCapAtTiedRanks(t *testing.T) {
	t.Parallel()
	requireSharedHeadRule(t, capNone, []bool{true})
}

// TestASharedHeadKeepsAMembersOwnUnreadRunWithRoomUnderTheQueueCap is
// TestASharedHeadKeepsAMembersOwnUnreadRunWithNoQueueCap under a queue cap of three, one place
// taken, at tied ranks too.
func TestASharedHeadKeepsAMembersOwnUnreadRunWithRoomUnderTheQueueCap(t *testing.T) {
	t.Parallel()
	requireSharedHeadRule(t, capRoom, []bool{false, true})
}

// TestASharedHeadKeepsAMembersOwnUnreadRunWithTheQueueCapFull is
// TestASharedHeadKeepsAMembersOwnUnreadRunWithNoQueueCap under a queue cap of one, taken, at
// tied ranks too.
func TestASharedHeadKeepsAMembersOwnUnreadRunWithTheQueueCapFull(t *testing.T) {
	t.Parallel()
	requireSharedHeadRule(t, capFull, []bool{false, true})
}

// TestAMembersOwnUnreadRunLeavesEveryOtherMembersAdmission: the keep of a member's own unread run
// takes nothing from another member at that head. In both combinations the shared check already
// fails for that member's own facts, with no queue cap: the member itself has no admission, and
// the other member, whose own run is read, keeps the entry the cap gives it, Free where its own
// verdict passes. In the second the unread facts of #4's holder reach it too, and their replay, at
// up to 64 outcomes, frees it in every outcome, so it is Free there as well.
func TestAMembersOwnUnreadRunLeavesEveryOtherMembersAdmission(t *testing.T) {
	t.Parallel()
	for _, sib := range []sharedMember{
		{landing: landUpper, own: ownStrict},
		{holder: holdUnread, own: ownStrict},
	} {
		c := sharedHeadCase{top: sharedMember{}, sib: sib}
		t.Run(c.String(), func(t *testing.T) {
			w, _, a, _ := c.build(false)
			e := w.Evaluate(a)
			head, top := verdictOf(t, e.Heads, 1)
			if head.Conclusion != "action_required" {
				t.Fatalf("the check at hU is %s; want action_required on #4's queue place", head.Conclusion)
			}
			if top.Kind != mergewindow.Free {
				t.Fatalf("#1 = %s; want Free", sharedVerdictText(top))
			}
			k := slices.IndexFunc(e.Admissions, func(adm mergewindow.Admission) bool { return adm.Number == 1 })
			if k < 0 || e.Admissions[k].Kind != mergewindow.Free {
				t.Fatalf("admissions %+v: #1, its own run read, wants one Free entry", e.Admissions)
			}
			if slices.ContainsFunc(e.Admissions, func(adm mergewindow.Admission) bool { return adm.Number == 4 }) {
				t.Fatalf("admissions %+v hold #4, whose queue place at hU is unread", e.Admissions)
			}
		})
	}
}

// TestAQueueStayLeavesOutAMemberWhoseOwnRunIsUnread: while a pull request at a head is confirmed
// in the merge queue, that head's check stays successful, and a member whose own stack is not up
// to date keeps its own verdict there and is in no admission list: the stay is the queued pull
// request's, and nothing offers the other member to the merge bot.
func TestAQueueStayLeavesOutAMemberWhoseOwnRunIsUnread(t *testing.T) {
	t.Parallel()
	for _, bot := range []*mergewindow.BotFacts{nil, {Takes: map[int]mergewindow.BotTake{2: {Take: true}, 5: {Take: true}}}} {
		s := window(
			pull(1, issueAt("ACME", 20), layerOf(5, "main")),
			pull(2, issueAt("ACME", 20), layerOf(5, "b1"), atHead("hU"), queued),
			pull(4, issueAt("ACME", 40), layerOf(8, "main")),
			pull(5, issueAt("ACME", 40), layerOf(8, "b4"), atHead("hU")),
			pull(9, issueAt("ACME", 5)),
		)
		s.Bot = bot
		a := answer(s)
		a[mergewindow.ConflictKey{Base: s.BaseSHA, Below: headOf(4), Head: "hU", Protected: headOf(9)}] = staleAnswer()
		e := mergewindow.Evaluate(s, a)
		head, v := verdictOf(t, e.Heads, 5)
		if head.Conclusion != "success" || v.Kind != mergewindow.NotJudged || !slices.Contains(v.Unread, "the stack of #5, not up to date") {
			t.Fatalf("bot facts %v: the check at hU is %s and #5 is %s; want a successful check for #2's stay and #5 Not judged on its stack", bot != nil, head.Conclusion, sharedVerdictText(v))
		}
		if slices.ContainsFunc(e.Admissions, func(adm mergewindow.Admission) bool { return adm.Number == 5 }) {
			t.Fatalf("bot facts %v: admissions %+v hold #5, whose stack is not up to date", bot != nil, e.Admissions)
		}
	}
}

// TestAStaleStackGitAnswerMovesNoOtherMembersAdmission: #2 and #5 share the head hU, on stacks 5
// and 8. #5's stack is not up to date at hU, so the git worker gives no answer whether hU, landed on
// #4's head, merges with main, and #5 waits for that answer. The missing answer is the stale landing
// of #5's own run, so #5 keeps its own verdict, Not judged on its stack, and is in no admission list,
// while #2, whose stack is up to date and whose answer is clean, keeps its Free admission. #5 ranks
// below #2 in one row and above it in the other: where #5 ranks above, a completion world in which
// the missing answer reads ready makes #5 the head's top member, so #2's admission then rests on
// the completion leaving that answer out too.
// Fails where the missing answer counts as a fact of #5 itself, in the window's judgement or in a
// completion: the head then offers no member, or #2's admission falls to the disagreeing worlds.
func TestAStaleStackGitAnswerMovesNoOtherMembersAdmission(t *testing.T) {
	t.Parallel()
	for _, board5 := range []int{50, 10} {
		for _, bot := range []*mergewindow.BotFacts{nil, {Takes: map[int]mergewindow.BotTake{2: {Take: true}, 5: {Take: true}}}} {
			s := window(
				pull(1, issueAt("ACME", 20), layerOf(5, "main")),
				pull(2, issueAt("ACME", 30), layerOf(5, "b1"), atHead("hU")),
				pull(4, issueAt("ACME", 40), layerOf(8, "main")),
				pull(5, issueAt("ACME", board5), layerOf(8, "b4"), atHead("hU")),
			)
			s.Bot = bot
			k := slices.IndexFunc(s.PullRequests, func(p mergewindow.PullRequest) bool { return p.Number == 5 })
			s.PullRequests[k].GitConflict = &mergewindow.GitConflict{Head: "hU", Below: headOf(4), Base: s.BaseSHA, Branch: "main", Cause: mergewindow.GitCauseStaleStack}
			a := answer(s)
			a[mergewindow.ConflictKey{Base: s.BaseSHA, Below: headOf(4), Head: "hU", Protected: s.BaseSHA}] = staleAnswer()
			e := mergewindow.Evaluate(s, a)
			_, v := verdictOf(t, e.Heads, 5)
			if v.Kind != mergewindow.NotJudged || !slices.Contains(v.Unread, "the stack of #5, not up to date") {
				t.Fatalf("#5 at board %d, bot facts %v: #5 is %s; want Not judged on its stack", board5, bot != nil, sharedVerdictText(v))
			}
			if slices.ContainsFunc(e.Admissions, func(adm mergewindow.Admission) bool { return adm.Number == 5 }) {
				t.Fatalf("#5 at board %d, bot facts %v: admissions %+v hold #5, whose stack is not up to date", board5, bot != nil, e.Admissions)
			}
			if !slices.ContainsFunc(e.Admissions, func(adm mergewindow.Admission) bool { return adm.Number == 2 && adm.Kind == mergewindow.Free }) {
				t.Fatalf("#5 at board %d, bot facts %v: admissions %+v drop #2, whose stack is up to date and whose git answer is clean", board5, bot != nil, e.Admissions)
			}
		}
	}
}

// staleAnswer is the conflict worker's answer that it could not judge a landing because the
// layer's own stack is not up to date.
func staleAnswer() conflicts.Answer {
	return conflicts.Answer{Verdict: conflicts.VerdictError, Files: []string{},
		Error: conflicts.StackNotUpToDatePrefix + " below is not an ancestor of head", Method: conflicts.MethodVersion}
}

// staleUpperLayer sets the git worker's answer for the upper layer n on the layer below: the stack
// is not up to date at n's head, in the pull request's answer and in the worker's answers a.
func staleUpperLayer(s *mergewindow.Snapshot, a mergewindow.Answers, n, below int) {
	k := slices.IndexFunc(s.PullRequests, func(p mergewindow.PullRequest) bool { return p.Number == n })
	head := s.PullRequests[k].Head
	s.PullRequests[k].GitConflict = &mergewindow.GitConflict{Head: head, Below: headOf(below), Base: s.BaseSHA, Branch: "main", Cause: mergewindow.GitCauseStaleStack}
	a[mergewindow.ConflictKey{Base: s.BaseSHA, Below: headOf(below), Head: head, Protected: s.BaseSHA}] = staleAnswer()
}

// TestAStaleStackMemberHoldsNoPullRequestAtAnotherHead: #5, an upper layer of stack 8 on #4, ranks
// first, and its stack is not up to date at its head, so the git worker gives no answer whether #5
// merges with main, and no read at that head and that stack gives one: #5 cannot land until one of
// them moves. #3, ready at a head of its own, conflicts with #5's head. #3 is Free: #5 holds
// nothing, so the window asks #3 nothing of #5 and names no read of #5.
// Fails where #5's missing answer counts as a fact a read may yet give: #5 is then a possible
// holder, and #3 is Not judged on #5's conflict result.
func TestAStaleStackMemberHoldsNoPullRequestAtAnotherHead(t *testing.T) {
	t.Parallel()
	for _, bot := range []*mergewindow.BotFacts{nil, {Takes: map[int]mergewindow.BotTake{3: {Take: true}, 4: {Take: true}, 5: {Take: true}}}} {
		s := window(
			pull(3, issueAt("ACME", 30)),
			pull(4, issueAt("ACME", 40), layerOf(8, "main")),
			pull(5, issueAt("ACME", 10), layerOf(8, "b4")),
		)
		s.Bot = bot
		staleUpperLayer(&s, mergewindow.Answers{}, 5, 4)
		a := answer(s, edge{headOf(3), headOf(5)})
		staleUpperLayer(&s, a, 5, 4)
		e := mergewindow.Evaluate(s, a)
		if _, v := verdictOf(t, e.Heads, 5); v.Kind != mergewindow.NotJudged || !slices.Contains(v.Unread, "the stack of #5, not up to date") {
			t.Fatalf("control: bot facts %v: #5 is %s; want Not judged on its stack", bot != nil, sharedVerdictText(v))
		}
		if _, v := verdictOf(t, e.Heads, 3); v.Kind != mergewindow.Free {
			t.Fatalf("bot facts %v: #3 is %s; want Free, as #5, whose stack is not up to date, holds nothing", bot != nil, sharedVerdictText(v))
		}
		if !slices.ContainsFunc(e.Admissions, func(adm mergewindow.Admission) bool { return adm.Number == 3 && adm.Kind == mergewindow.Free }) {
			t.Fatalf("bot facts %v: admissions %+v drop #3", bot != nil, e.Admissions)
		}
	}
}

// TestStaleStackMembersAskTheMergeBotNothingAtASharedHead: five upper layers, each on a stack of
// its own, share the head hU with #2, and each stack is not up to date at hU. The merge bot has not
// said whether it takes the five. #2, whose stack is up to date and whose answer is clean, keeps its
// Free admission: a stale member cannot land at hU, so whether the bot takes it is no fact that a
// completion of the head tries.
// Fails where each stale member adds the merge bot's answer as a fact of the head: each stale member
// is then Not judged on the merge bot's questions, not on its stack, and five such facts are more
// than a completion tries, so #2's admission falls to Not judged.
func TestStaleStackMembersAskTheMergeBotNothingAtASharedHead(t *testing.T) {
	t.Parallel()
	pulls := []mergewindow.PullRequest{
		pull(1, issueAt("ACME", 20), layerOf(5, "main")),
		pull(2, issueAt("ACME", 30), layerOf(5, "b1"), atHead("hU")),
	}
	takes := map[int]mergewindow.BotTake{1: {Take: true}, 2: {Take: true}}
	var stale [][2]int
	for k := range 5 {
		lower, upper := 10+2*k, 11+2*k
		pulls = append(pulls,
			pull(lower, issueAt("ACME", 40+2*k), layerOf(20+k, "main")),
			pull(upper, issueAt("ACME", 41+2*k), layerOf(20+k, fmt.Sprintf("b%d", lower)), atHead("hU")))
		takes[lower] = mergewindow.BotTake{Take: true}
		stale = append(stale, [2]int{upper, lower})
	}
	s := window(pulls...)
	s.Bot = &mergewindow.BotFacts{Takes: takes}
	for _, p := range stale {
		staleUpperLayer(&s, mergewindow.Answers{}, p[0], p[1])
	}
	a := answer(s)
	for _, p := range stale {
		staleUpperLayer(&s, a, p[0], p[1])
	}
	e := mergewindow.Evaluate(s, a)
	for _, p := range stale {
		if _, v := verdictOf(t, e.Heads, p[0]); v.Kind != mergewindow.NotJudged || !slices.Contains(v.Unread, fmt.Sprintf("the stack of #%d, not up to date", p[0])) {
			t.Errorf("#%d is %s; want Not judged on its stack", p[0], sharedVerdictText(v))
		}
	}
	if !slices.ContainsFunc(e.Admissions, func(adm mergewindow.Admission) bool { return adm.Number == 2 && adm.Kind == mergewindow.Free }) {
		t.Fatalf("admissions %+v drop #2, whose stack is up to date and whose git answer is clean", e.Admissions)
	}
}

// TestAStaleStackFactKeepsTheBotsTakeOfALayerWhoseStackIsUnreadOutOfTheReplay: under a queue cap,
// #2, the upper layer of stack 7 on #1, has a stack that is unread, and the merge bot has not said
// whether it takes #2. Where the git worker answers #2's head clean on #1's head, the replay tries
// whether the bot takes #2 once its stack is read. Where the worker answers that #2's stack is not
// up to date at its head, #1's head is outside #2's history, so #2 cannot land until one of the two
// heads moves, whatever its stack reads, and the replay does not try the bot's take of #2.
// Fails where the stale fact keeps out of the replay only the take of a layer that may lend its
// unread rank, and not the take that the read of the stack may make matter (mayTakeOnceStacked).
func TestAStaleStackFactKeepsTheBotsTakeOfALayerWhoseStackIsUnreadOutOfTheReplay(t *testing.T) {
	t.Parallel()
	const take = "whether the merge bot takes #2"
	for _, row := range []struct {
		name  string
		stale bool
	}{
		{"control: the stack is up to date at the head", false},
		{"the stack is not up to date at the head", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := stackOverLayerOne()
			if row.stale {
				staleUpperLayer(&s, mergewindow.Answers{}, 2, 1)
			}
			a := answer(s, edge{"h3", "h1"})
			if row.stale {
				staleUpperLayer(&s, a, 2, 1)
			}
			if tried := mergewindow.ReplayedFacts(s, a, 3); slices.Contains(tried, take) == row.stale {
				t.Fatalf("the replay for #3 tries %q; want %q among them: %t", tried, take, !row.stale)
			}
		})
	}
}

// recordingBot is a merge bot view that takes each pull request it is asked about and records the
// numbers it was asked about.
type recordingBot struct {
	mu    sync.Mutex
	asked []int
}

func (b *recordingBot) Facts(context.Context, mergewindow.Snapshot) (*mergewindow.BotFacts, error) {
	return &mergewindow.BotFacts{}, nil
}

func (b *recordingBot) WouldTake(_ context.Context, _ mergewindow.Snapshot, pr mergewindow.PullRequest, _ string) mergewindow.BotTake {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.asked = append(b.asked, pr.Number)
	return mergewindow.BotTake{Take: true}
}

// TestAPassAsksTheMergeBotNothingOfAStaleStackMember: #5, the upper layer of stack 8 on #4, has a
// stack that is not up to date at its head, and #7, the upper layer of stack 9 on #6, has no answer
// from the git worker for a reason a later read may change. A pass asks the merge bot whether it
// takes #7, whose answer may yet come, and asks nothing of #5, which cannot land until its stack or
// its head moves.
// Fails where the pass asks the bot of every member whose git answer is unread: #5 is then asked,
// and the bot reads the issue of a member that cannot land.
func TestAPassAsksTheMergeBotNothingOfAStaleStackMember(t *testing.T) {
	t.Parallel()
	s := window(
		pull(4, issueAt("ACME", 40), layerOf(8, "main")),
		pull(5, issueAt("ACME", 10), layerOf(8, "b4")),
		pull(6, issueAt("ACME", 60), layerOf(9, "main")),
		pull(7, issueAt("ACME", 20), layerOf(9, "b6")),
	)
	s.Bot = &mergewindow.BotFacts{}
	staleUpperLayer(&s, mergewindow.Answers{}, 5, 4)
	k := slices.IndexFunc(s.PullRequests, func(p mergewindow.PullRequest) bool { return p.Number == 7 })
	upper := &s.PullRequests[k]
	upper.GitConflict = &mergewindow.GitConflict{Head: upper.Head, Below: headOf(6), Base: s.BaseSHA, Branch: "main", Cause: "the conflict worker did not answer"}
	bot := &recordingBot{}
	takes := (&mergewindow.Evaluator{Bot: bot}).BotTakesOf(t.Context(), s)
	slices.Sort(bot.asked)
	if !slices.Contains(bot.asked, 7) {
		t.Fatalf("control: the pass asked the merge bot of %v and not of #7, whose git answer may yet come; takes %+v", bot.asked, takes)
	}
	if slices.Contains(bot.asked, 5) {
		t.Fatalf("the pass asked the merge bot of %v, #5 among them, whose stack is not up to date at its head", bot.asked)
	}
}

// TestAStaleLandingIsReadWhateverQuestionCarriesIt: the worker's answer that a member's landing is
// not up to date is a fact of that member's own run, so the member keeps its own verdict at the
// head it shares on an answer the window holds for that landing, whatever question carried it.
// Here no pull request of this pass asks about it: #3, the peer the earlier question protected,
// is settled not ready by a read fact, so it holds nothing and the window asks nothing of it.
func TestAStaleLandingIsReadWhateverQuestionCarriesIt(t *testing.T) {
	t.Parallel()
	s := window(
		pull(1, issueAt("ACME", 20), layerOf(5, "main")),
		pull(2, issueAt("ACME", 20), layerOf(5, "b1"), atHead("hU")),
		pull(3, issueAt("ACME", 10), changesRequested),
		pull(4, issueAt("ACME", 40), atHead("hU")),
	)
	landing := mergewindow.ConflictKey{Base: s.BaseSHA, Below: headOf(1), Head: "hU", Protected: headOf(3)}
	if slices.ContainsFunc(mergewindow.QuestionsOf(s, 2), func(q conflicts.Question) bool {
		return q.Below == landing.Below && q.Head == landing.Head
	}) {
		t.Fatalf("this pass asks about #2's landing on %s, so the answer it holds is not the only reading of it: %+v", headOf(1), mergewindow.QuestionsOf(s, 2))
	}
	a := answer(s)
	a[landing] = staleAnswer()
	e := mergewindow.Evaluate(s, a)
	head, v := verdictOf(t, e.Heads, 2)
	if v.Kind != mergewindow.NotJudged || !slices.Contains(v.Unread, "the stack of #2, not up to date") || head.Conclusion != "action_required" {
		t.Fatalf("#2 = %s at a %s check; want Not judged on its stack and a failing check", sharedVerdictText(v), head.Conclusion)
	}
	if slices.ContainsFunc(e.Admissions, func(adm mergewindow.Admission) bool { return adm.Number == 2 }) {
		t.Fatalf("admissions %+v hold #2, whose stack is not up to date", e.Admissions)
	}
}

// TestAStaleMemberAtASharedHeadWhoseTopPassesIsNotJudged: with the real conflict worker, a pull
// request whose stack is not up to date keeps its own verdict at a head whose top passes, so the
// shared check fails and neither pull request at that head is admitted Free. Peer #3, above every
// other pull request and conflicting with none, is what each layer asks about.
func TestAStaleMemberAtASharedHeadWhoseTopPassesIsNotJudged(t *testing.T) {
	t.Parallel()
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	h.Evaluator.FactWait = -1
	root := h.Origin.SHA("main")
	first := h.Commit(root, "first stack adds f", map[string]string{"f.txt": "first\n"})
	shared := h.Commit(first, "upper adds upper", map[string]string{"upper.txt": "upper\n"})
	second := h.Commit(root, "second stack adds s", map[string]string{"s.txt": "second\n"})
	peer := h.Commit(root, "peer adds peer", map[string]string{"peer.txt": "peer\n"})
	for _, row := range []struct {
		number, stack            int
		head, branch, onto, rank string
	}{
		{1, 5, first, "b1", "main", "0020"},
		{2, 5, shared, "b2", "b1", "0030"},
		{3, 0, peer, "b3", "main", "0010"},
		{4, 8, second, "b4", "main", "0040"},
		{5, 8, shared, "b5", "b4", "0050"},
	} {
		issue := fmt.Sprintf("ACME-%d", row.number)
		h.Issue(issue, "ACME", 2, row.rank)
		h.Open(row.number, issue, row.head, row.branch, row.onto)
		if row.stack != 0 {
			h.Stack(row.number, row.stack, "main")
		}
		h.Approve(row.number, row.head)
		h.Settle(row.number, row.head)
	}
	var s mergewindow.Snapshot
	var e mergewindow.Evaluation
	h.Evaluator.OnEvaluation = func(_ context.Context, _ string, snapshot mergewindow.Snapshot, got mergewindow.Evaluation) {
		s, e = snapshot, got
	}
	h.Pass()
	if !slices.ContainsFunc(mergewindow.QuestionsOf(s, 5), func(q conflicts.Question) bool { return q.Below == second && q.Head == shared }) {
		t.Fatalf("#5's verdict reads no question of its landing on %s, which is not an ancestor of its head: %+v", second, mergewindow.QuestionsOf(s, 5))
	}
	requireHeadKind(t, e.Heads, 2, "action_required", mergewindow.Free, "")
	head, v := verdictOf(t, e.Heads, 5)
	if v.Kind != mergewindow.NotJudged || !slices.Contains(v.Unread, "the stack of #5, not up to date") || head.Conclusion != "action_required" {
		t.Fatalf("#5 = %s at a %s check; want Not judged on its stack and a failing check", sharedVerdictText(v), head.Conclusion)
	}
	if slices.ContainsFunc(e.Admissions, func(a mergewindow.Admission) bool { return a.Number == 5 }) {
		t.Fatalf("admissions %+v hold #5, whose stack is not up to date", e.Admissions)
	}
	if !slices.ContainsFunc(e.Admissions, func(a mergewindow.Admission) bool {
		return a.Number == 2 && a.Kind == mergewindow.Free
	}) {
		t.Fatalf("admissions %+v drop #2, whose own run is read and passes at the head it shares with #5", e.Admissions)
	}
	var writes []mergewindowtest.PostedCheckRun
	for _, p := range h.Posted() {
		if p.Head == shared {
			writes = append(writes, p)
		}
	}
	if len(writes) != 1 || writes[0].Method != http.MethodPost || writes[0].Conclusion != "action_required" {
		t.Fatalf("the shared head's writes: %+v; want one action_required create", writes)
	}
}
