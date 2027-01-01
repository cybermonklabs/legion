//go:build testhooks

package mergewindow_test

import (
	"fmt"
	"reflect"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

// The shared-head table: every combination of the window's inputs at one head that two pull
// requests share. Each combination is evaluated twice, published (Evaluate) and judged
// (EvaluateJudged, which leaves out the base-conflict overlay). The admissions and check
// conclusions agree in both results. A base-settled member judged Not judged is published as a
// conflict with main if it has no confirmed holder. A confirmed holder stays visible.
//
// The head hU is the upper layer of stack 5 (#6 below, #1 at hU) and either the upper layer of
// stack 8 (#7 below, #4 at hU) or #4 alone on main (sib=single). #1 and #6 are at rank 20; #4
// and #7 at rank 40 (a non-top sibling) or 20 (tied). #9, at rank 5, conflicts with nothing;
// every layer asks about it, so its answer carries a member's conflict with main. Peer #3 can
// conflict with #6's change (so with #1's landing), peer #10 with #7's change, or with #4's own
// where #4 is alone. #11 is a queue entry with no recorded head. #20 takes one place of a queue
// cap of three (room) or of one (full).

// This test reads the dimensions of a shared head from shared_head_own_facts_test.go, which names
// each landing, holder, own fact, queue entry with no head and queue cap. ownStrictGreen is the
// one value it adds: a queue place unread under strict head checks while the run's required
// checks pass.
type stLanding = sharedLanding

type stHolder = sharedHolder

type stOwn = sharedOwn

type stNoHead = sharedNoHead

type stCap = sharedCap

const ownStrictGreen = ownStaleRank + 1

// stOwns is every own fact this fixture builds, in the order its combinations take them.
var stOwns = []stOwn{ownNone, ownRank, ownReadiness, ownStale, ownStrict, ownStrictGreen}

var stOwnNames = map[stOwn]string{ownNone: "none", ownRank: "rank", ownReadiness: "readiness",
	ownStale: "stale-stack", ownStrict: "strict-queue", ownStrictGreen: "strict-queue-green"}

type stMember struct {
	landing stLanding
	holder  stHolder
	own     stOwn
}

func (m stMember) String() string {
	return sharedLandingNames[m.landing] + "/" + sharedHolderNames[m.holder] + "/" + stOwnNames[m.own]
}

// stCase is one combination. sibSingle makes #4 a pull request directly on main at hU, with no
// stack and no #7, in place of the upper layer of stack 8.
type stCase struct {
	tie       bool
	queueCap  stCap
	noHead    stNoHead
	sibSingle bool
	top, sib  stMember
}

func (c stCase) key() string {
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

// baseSettled is whether the run of pull request number conflicts with main with no fact of its
// own unread, from the combination's inputs alone: #1 and #4 where their landing conflicts and no
// fact of their own is unread, #6 and #7 where their own change conflicts. No other pull request
// conflicts with main, and the worker answers every question but a stale landing's.
func (c stCase) baseSettled(number int) bool {
	switch number {
	case 1:
		return c.top.landing != landClean && c.top.own == ownNone
	case 4:
		return c.sib.landing != landClean && c.sib.own == ownNone
	case 6:
		return c.top.landing == landLower
	case 7:
		return !c.sibSingle && c.sib.landing == landLower
	}
	return false
}

// member is the combination's member at the shared head with that number, #1 or #4, and its place
// in the realization of stBuild.
func (c stCase) member(number int) (stMember, int, bool) {
	switch number {
	case 1:
		return c.top, 0, true
	case 4:
		return c.sib, 1, true
	}
	return stMember{}, 0, false
}

// stRole is one member's numbers: itself at hU, its lower layer (0 for none), its peer, its
// stack, and the places of its own rank and its peer's ranks.
type stRole struct {
	number, lower, peer, stack int
	place, above, below, none  int
	member                     stMember
}

func stOwed(n int) mergewindow.DeliveryRank {
	return mergewindow.DeliveryRank{Unread: fmt.Sprintf("the Dispatch issue of #%d", n), LinkUnread: true}
}

// stRealized is whether the window asked about each input of a member, so its answer could carry
// it: its conflict with main (base), its stale stack (stale) and its peer's conflict (edge).
type stRealized struct {
	base, stale, edge bool
}

// stSnapshot is the combination's snapshot, its two members' roles and the conflicts between a
// member's lower layer and its peer.
func stSnapshot(c stCase) (mergewindow.Snapshot, [2]stRole, []edge) {
	sibPlace := 40
	if c.tie {
		sibPlace = 20
	}
	roles := [2]stRole{
		{number: 1, lower: 6, peer: 3, stack: 5, place: 20, above: 10, below: 60, none: 70, member: c.top},
		{number: 4, lower: 7, peer: 10, stack: 8, place: sibPlace, above: 12, below: 62, none: 72, member: c.sib},
	}
	if c.sibSingle {
		roles[1].lower, roles[1].stack = 0, 0
	}
	var prs []mergewindow.PullRequest
	var edges []edge
	strict := false
	var green []int
	for _, r := range roles {
		upper := pull(r.number, issueAt("ACME", r.place), atHead("hU"))
		if r.lower != 0 {
			prs = append(prs, pull(r.lower, issueAt("ACME", r.place), layerOf(r.stack, "main")))
			layerOf(r.stack, fmt.Sprintf("b%d", r.lower))(&upper)
		}
		switch r.member.own {
		case ownRank:
			upper.Rank = stOwed(r.number)
		case ownReadiness:
			upper.Unread = []string{mergewindow.UnreadChecks}
		case ownStrict, ownStrictGreen:
			upper.Unread = []string{mergewindow.UnreadQueue}
			strict = true
			if r.member.own == ownStrictGreen {
				green = append(green, r.number)
			}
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
			peerRank = stOwed(r.peer)
		}
		prs = append(prs, pull(r.peer, peerRank))
		if r.member.holder != holdNone && r.lower != 0 {
			edges = append(edges, edge{headOf(r.lower), headOf(r.peer)})
		}
	}
	prs = append(prs, pull(9, issueAt("ACME", 5)))
	switch c.noHead {
	case noHeadQueued:
		prs = append(prs, pull(11, issueAt("ACME", 45), queued, func(p *mergewindow.PullRequest) {
			p.Head, p.FactsHead, p.ChecksHead = "", "", ""
		}))
	case noHeadQueueUnread:
		prs = append(prs, pull(11, issueAt("ACME", 45), func(p *mergewindow.PullRequest) {
			p.Approvals = nil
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
		s.BotHeadChecks = true
		for k := range s.PullRequests {
			p := &s.PullRequests[k]
			if !slices.Contains(p.Unread, mergewindow.UnreadQueue) || slices.Contains(green, p.Number) {
				p.SuccessfulChecks = []string{"ci-ok"}
			}
		}
	}
	return s, roles, edges
}

func stBuild(c stCase) (mergewindow.PassWindow, mergewindow.Snapshot, mergewindow.Answers, [2]stRealized) {
	s, roles, edges := stSnapshot(c)
	w := mergewindow.NewPassWindow(s)
	a := answerOf(s.BaseSHA, w.Needed(), edges...)
	var realized [2]stRealized
	// The heads each role reads, named once: its lower layer's ("" for none) and its peer's.
	var lowers, peers [2]string
	for k, r := range roles {
		if r.lower != 0 {
			lowers[k] = headOf(r.lower)
		}
		peers[k] = headOf(r.peer)
	}
	unrelated := headOf(9)
	for key, given := range a {
		for k, r := range roles {
			below, lower := lowers[k], lowers[k]
			atUpper := key.Below == below && key.Head == "hU"
			if r.member.holder != holdNone && key.Protected == peers[k] {
				switch {
				case r.lower != 0 && key.Head == lower:
					realized[k].edge = true
				case r.lower == 0 && atUpper:
					// One layer at hU: its edge is named by the whole key, since the top's upper
					// layer asks about the same head and protected commit.
					given.Verdict, given.Files = conflicts.VerdictConflict, []string{"s.txt"}
					realized[k].edge = true
				}
			}
			if r.member.own == ownStale && r.lower != 0 && atUpper {
				given.Verdict, given.Files, given.Error = conflicts.VerdictError, []string{}, conflicts.StackNotUpToDatePrefix+" below is not an ancestor of head"
				realized[k].stale = true
			}
			if key.Protected != unrelated {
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

var stKindNames = map[mergewindow.VerdictKind]string{
	mergewindow.Free:              "Free",
	mergewindow.Queued:            "Queued",
	mergewindow.ConflictsWithBase: "ConflictsWithBase",
	mergewindow.MergeGroup:        "MergeGroup",
	mergewindow.Held:              "Held",
	mergewindow.NotJudged:         "NotJudged",
	mergewindow.GivesWay:          "GivesWay",
	mergewindow.WaitsForCap:       "WaitsForCap",
	mergewindow.WaitsForLayer:     "WaitsForLayer",
}

func stKind(k mergewindow.VerdictKind) string {
	if name, ok := stKindNames[k]; ok {
		return name
	}
	return fmt.Sprintf("kind%d", k)
}

func stVerdict(v mergewindow.PullRequestVerdict) string {
	text := stKind(v.Kind)
	if len(v.Holders) > 0 {
		var hs []string
		for _, h := range v.Holders {
			hs = append(hs, fmt.Sprintf("#%d@#%d", h.Number, h.Layer))
		}
		text += "[" + strings.Join(hs, ",") + "]"
	}
	if len(v.Unread) > 0 {
		text += "{" + strings.Join(v.Unread, ";") + "}"
	}
	return text
}

func stAdmissions(as []mergewindow.Admission) string {
	var out []string
	for _, a := range as {
		out = append(out, fmt.Sprintf("#%d@%s:%s", a.Number, a.Head, stKind(a.Kind)))
	}
	return "[" + strings.Join(out, " ") + "]"
}

// stOutcome records violations and which cases the fixture exercised.
type stOutcome struct {
	key        string
	realized   [2]stRealized
	v1, v4     string
	admissions string
	violations []string
	missed     []string
	newlyFree  bool
	// confirmed counts base-settled members whose unread judgment also names a known holder.
	confirmed int
	// published counts members judged Not judged and published as a conflict with main, unsettled
	// those judged Not judged whose run is not base-settled, and strictGreen those of them whose
	// conflict with main the window asked about and whose queue place is unread under strict head
	// checks while its required checks pass: the case a published success would hide.
	published, unsettled, strictGreen int
}

// stCloneAnswers is a copy of a that shares no file list with it.
func stCloneAnswers(a mergewindow.Answers) mergewindow.Answers {
	clone := make(mergewindow.Answers, len(a))
	for key, given := range a {
		given.Files = slices.Clone(given.Files)
		clone[key] = given
	}
	return clone
}

// stCheck evaluates combination c published and judged, each on inputs of its own, so nothing one
// evaluation does to its snapshot or answers reaches the other. The judged inputs are the snapshot
// built again and a copy of the answers taken before either evaluation, not answers asked of
// Needed a second time; the snapshot built again must be the one Needed was asked of.
func stCheck(c stCase) stOutcome {
	w, s, a, realized := stBuild(c)
	js, _, _ := stSnapshot(c)
	ja := stCloneAnswers(a)
	o := stOutcome{key: c.key(), realized: realized, v1: "absent", v4: "absent"}
	if !reflect.DeepEqual(s, js) {
		o.violations = append(o.violations, "the snapshot built again for the judged evaluation is not the one the window asked its questions of")
		return o
	}
	published := w.Evaluate(a)
	judged := mergewindow.EvaluateJudged(js, ja)
	if !reflect.DeepEqual(published.Admissions, judged.Admissions) {
		o.admissions = fmt.Sprintf("published %s, judged %s", stAdmissions(published.Admissions), stAdmissions(judged.Admissions))
		for _, p := range published.Admissions {
			if p.Kind == mergewindow.Free && !slices.ContainsFunc(judged.Admissions, func(j mergewindow.Admission) bool {
				return j.Number == p.Number && j.Kind == mergewindow.Free
			}) {
				o.newlyFree = true
			}
		}
	}
	if len(published.Heads) != len(judged.Heads) {
		o.violations = append(o.violations, fmt.Sprintf("%d heads published, %d judged", len(published.Heads), len(judged.Heads)))
		return o
	}
	for h, ph := range published.Heads {
		jh := judged.Heads[h]
		if ph.Head != jh.Head || ph.Kept != jh.Kept || len(ph.PullRequests) != len(jh.PullRequests) {
			o.violations = append(o.violations, fmt.Sprintf("head %s (kept %t, %d pull requests) published as %s (kept %t, %d)",
				jh.Head, jh.Kept, len(jh.PullRequests), ph.Head, ph.Kept, len(ph.PullRequests)))
			continue
		}
		if ph.Conclusion != jh.Conclusion {
			o.violations = append(o.violations, fmt.Sprintf("head %s published conclusion %q, judged %q", jh.Head, ph.Conclusion, jh.Conclusion))
		}
		for k, p := range ph.PullRequests {
			j := jh.PullRequests[k]
			if jh.Head == "hU" && j.Number == 1 {
				o.v1 = stVerdict(j)
			}
			if jh.Head == "hU" && j.Number == 4 {
				o.v4 = stVerdict(j)
			}
			settled := c.baseSettled(j.Number)
			baseOverlay := j.Kind == mergewindow.NotJudged && settled
			confirmed := mergewindow.ConfirmedHoldersForTest(j)
			if j.Kind == mergewindow.NotJudged && !settled {
				o.unsettled++
				if m, place, ok := c.member(j.Number); ok && jh.Head == "hU" && m.own == ownStrictGreen && realized[place].base {
					o.strictGreen++
				}
			}
			switch {
			case p.Number != j.Number:
				o.violations = append(o.violations, fmt.Sprintf("at %s #%d published in the place of #%d", jh.Head, p.Number, j.Number))
			case baseOverlay && len(confirmed) > 0:
				o.confirmed++
				if !reflect.DeepEqual(p, j) || len(j.Unread) == 0 || ph.Conclusion != "failure" || ph.Title != jh.Title {
					o.violations = append(o.violations, fmt.Sprintf("#%d at %s published %q (%s), want failure with title %q and unchanged judged line %q",
						j.Number, jh.Head, ph.Title, ph.Conclusion, jh.Title, j.Line))
				}
				if strings.TrimSpace(p.Line) == "" || !slices.Contains(strings.Split(ph.Summary, "\n"), p.Line) {
					o.violations = append(o.violations, fmt.Sprintf("#%d at %s has no visible summary line for its confirmed hold", j.Number, jh.Head))
				}
				for _, fact := range j.Unread {
					if !strings.Contains(p.Line, fact) {
						o.violations = append(o.violations, fmt.Sprintf("#%d at %s is missing unread fact %q from its summary line", j.Number, jh.Head, fact))
					}
				}
				titleWords := strings.Fields(strings.ReplaceAll(ph.Title, ",", " "))
				lineWords := strings.Fields(p.Line)
				for _, holder := range confirmed {
					reference := fmt.Sprintf("#%d", holder.Number)
					if !slices.Contains(titleWords, reference) || !slices.Contains(lineWords, reference) {
						o.violations = append(o.violations, fmt.Sprintf("#%d at %s failed to name holder %s in the title and summary line",
							j.Number, jh.Head, reference))
					}
				}
			case baseOverlay && p.Kind == mergewindow.ConflictsWithBase:
				o.published++
			case !reflect.DeepEqual(p, j):
				o.violations = append(o.violations, fmt.Sprintf("#%d at %s published %s, judged %s, base-settled %t",
					j.Number, jh.Head, stVerdict(p), stVerdict(j), settled))
				if p.Kind == mergewindow.Free && j.Kind != mergewindow.Free {
					o.newlyFree = true
				}
			case baseOverlay:
				o.missed = append(o.missed, fmt.Sprintf("#%d at %s", j.Number, jh.Head))
			}
		}
	}
	return o
}

var stNoHeads = []stNoHead{noHeadNone, noHeadQueued, noHeadQueueUnread}

func stRequireRule(t *testing.T, queueCap stCap, ties []bool, noHeads []stNoHead) {
	t.Helper()
	// Each combination's two evaluations leave all they allocate as garbage at once. A collector
	// that lets the heap grow to five times what is live, not twice, spends about a fifth less CPU
	// on the table. The callers run alone, since this setting is the whole process's.
	defer debug.SetGCPercent(debug.SetGCPercent(400))
	members := make([]stMember, 0, 72)
	for landing := landClean; landing <= landLower; landing++ {
		for holder := holdNone; holder <= holdUnread; holder++ {
			for _, own := range stOwns {
				if landing == landUpper && own == ownStale {
					// The worker answers no question of a stale landing, so that landing cannot
					// also be found to conflict with main; a stale member's conflict is its lower layer's.
					continue
				}
				members = append(members, stMember{landing, holder, own})
			}
		}
	}
	var cases []stCase
	for _, tie := range ties {
		for _, noHead := range noHeads {
			for _, top := range members {
				for _, sib := range members {
					cases = append(cases, stCase{tie: tie, queueCap: queueCap, noHead: noHead, top: top, sib: sib})
					if sib.landing != landLower && sib.own != ownStale {
						// A pull request of one layer has no lower layer and no stack to be stale.
						cases = append(cases, stCase{tie: tie, queueCap: queueCap, noHead: noHead, sibSingle: true, top: top, sib: sib})
					}
				}
			}
		}
	}
	outcomes := make([]stOutcome, len(cases))
	// Each worker takes the next combination from a shared counter, so no send hands one over.
	var wg sync.WaitGroup
	var next atomic.Int64
	for range runtime.GOMAXPROCS(0) {
		wg.Go(func() {
			for k := int(next.Add(1) - 1); k < len(cases); k = int(next.Add(1) - 1) {
				outcomes[k] = stCheck(cases[k])
			}
		})
	}
	wg.Wait()

	var blind, admissions, newlyFree, violations, missed []string
	published, confirmed, unsettled, strictGreen := 0, 0, 0, 0
	for k, c := range cases {
		o := outcomes[k]
		for m, member := range []stMember{c.top, c.sib} {
			got := o.realized[m]
			if member.landing != landClean && !got.base || member.own == ownStale && !got.stale ||
				(member.holder == holdAbove || member.holder == holdUnread) && !got.edge {
				blind = append(blind, fmt.Sprintf("%s: member %d realized %+v", o.key, m, got))
			}
		}
		if o.admissions != "" {
			admissions = append(admissions, o.key+": "+o.admissions)
		}
		if o.newlyFree {
			newlyFree = append(newlyFree, o.key)
		}
		for _, v := range o.violations {
			violations = append(violations, o.key+": "+v)
		}
		for _, v := range o.missed {
			missed = append(missed, o.key+": "+v)
		}
		published += o.published
		confirmed += o.confirmed
		unsettled += o.unsettled
		strictGreen += o.strictGreen
	}
	first := func(list []string) string {
		if len(list) == 0 {
			return ""
		}
		return "; first: " + strings.Join(list[:min(3, len(list))], " | ")
	}
	if len(blind) > 0 {
		t.Errorf("%d combinations whose inputs the window never asked about%s", len(blind), first(blind))
	}
	if len(newlyFree) > 0 {
		t.Errorf("%d combinations publish or admit Free a pull request not judged Free%s", len(newlyFree), first(newlyFree))
	}
	if len(admissions) > 0 {
		t.Errorf("%d combinations whose published admissions are not the judged ones%s", len(admissions), first(admissions))
	}
	if len(violations) > 0 {
		t.Errorf("%d verdicts violate publication rules%s", len(violations), first(violations))
	}
	if len(missed) > 0 {
		t.Errorf("%d base-settled pull requests without a confirmed holder were left Not judged%s", len(missed), first(missed))
	}
	// Controls: render published some base-settled run in these combinations, some run judged Not
	// judged is not base-settled, so publishing every Not judged one would break the rule, and the
	// strict head checks case of a conflicting run whose required checks pass and whose queue
	// place is unread is among them, which a run of this fixture without it would not show.
	if published == 0 || unsettled == 0 || strictGreen == 0 {
		t.Errorf("%d members published as a conflict with main, %d judged Not judged and not base-settled, %d of them conflicting runs whose queue place is unread under strict head checks with their required checks green; want some of each",
			published, unsettled, strictGreen)
	}
	if queueCap != capNone && confirmed == 0 {
		t.Errorf("no base-settled member had an unread judgment with a confirmed holder under %s", sharedCapNames[queueCap])
	}
	t.Logf("%d combinations under %s: %d unread members published as a conflict with main, %d base-settled members with a confirmed holder, %d judged Not judged and not base-settled, %d of those strict with green required checks",
		len(cases), sharedCapNames[queueCap], published, confirmed, unsettled, strictGreen)
	if queueCap != capNone {
		return
	}
	byKey := make(map[string]stOutcome, len(outcomes))
	for _, o := range outcomes {
		byKey[o.key] = o
	}
	plain := stMember{}
	for _, check := range []struct {
		name string
		c    stCase
		ok   func(stOutcome) bool
	}{
		{"a decided peer above #1 holds the head, and #4 shows it", stCase{top: stMember{holder: holdAbove}, sib: plain},
			func(o stOutcome) bool {
				return strings.HasPrefix(o.v1, "Held[#3") && strings.HasPrefix(o.v4, "Held[#3")
			}},
		{"a decided peer above #4 alone, below a free top, gives #4 the top's Free", stCase{top: plain, sib: stMember{holder: holdAbove}},
			func(o stOutcome) bool { return o.v1 == "Free" && o.v4 == "Free" }},
		{"tied tops: the head is held only when every tied top is held", stCase{tie: true, top: stMember{holder: holdAbove}, sib: plain},
			func(o stOutcome) bool { return o.v4 == "Free" }},
		{"#1's stale stack is named", stCase{top: stMember{own: ownStale}, sib: plain},
			func(o stOutcome) bool { return strings.Contains(o.v1, "the stack of #1, not up to date") }},
		{"the entry with no head is named", stCase{noHead: noHeadQueued, top: plain, sib: plain},
			func(o stOutcome) bool { return strings.Contains(o.v1, "the state of #11") }},
		{"#1's base conflict with everything read", stCase{top: stMember{landing: landUpper}, sib: stMember{landing: landUpper}},
			func(o stOutcome) bool { return o.v1 == "ConflictsWithBase" && o.v4 == "ConflictsWithBase" }},
	} {
		if !slices.Contains(ties, check.c.tie) || !slices.Contains(noHeads, check.c.noHead) {
			continue
		}
		if o := byKey[check.c.key()]; !check.ok(o) {
			t.Errorf("canonical row %q (%s): judged #1 %s, #4 %s", check.name, check.c.key(), o.v1, o.v4)
		}
	}
	// Each own fact and each peer fact shows in some member's judged verdict: a fixture that never
	// realized one would show none of it.
	for _, marker := range []string{
		"the stack of #1, not up to date", "the stack of #4, not up to date", "the queue of #1", "the queue of #4",
		"the Dispatch issue of #1", "the Dispatch issue of #4", "the checks of #1", "the checks of #4",
		"the Dispatch issue of #3", "the Dispatch issue of #10", "the state of #11", "Held[#3", "Held[#10@#7", "Held[#10@#4",
	} {
		if !slices.ContainsFunc(outcomes, func(o stOutcome) bool { return strings.Contains(o.v1, marker) || strings.Contains(o.v4, marker) }) {
			t.Errorf("no combination shows %q", marker)
		}
	}
}

// GitHub gives one check run to a head shared by several pull requests, so publishing one
// member's base conflict must not change another member's judgement, the head's conclusion or the
// admission list.
//
//nolint:paralleltest // stRequireRule sets the process's garbage collector (debug.SetGCPercent), and its workers use every CPU, so a test beside it only slows both.
func TestPublishingABaseSettledRunChangesNoJudgementWithoutACap(t *testing.T) {
	stRequireRule(t, capNone, []bool{false}, stNoHeads)
}

//nolint:paralleltest // stRequireRule sets the process's garbage collector (debug.SetGCPercent), and its workers use every CPU, so a test beside it only slows both.
func TestPublishingABaseSettledRunChangesNoJudgementWithoutACapAtTiedRanks(t *testing.T) {
	stRequireRule(t, capNone, []bool{true}, stNoHeads)
}

// TestPublishingABaseSettledRunChangesNoJudgementUnderACapWithRoom: the same rule under a queue
// cap with places free, in the combinations whose ranks do not tie, with no pull request that has
// no head. The tests after it take the combinations beside a queued pull request with no head and
// beside one with no head whose queue place is unread, and each of the three at tied ranks, so that
// each table stays well under the time a test may take.
//
//nolint:paralleltest // stRequireRule sets the process's garbage collector (debug.SetGCPercent), and its workers use every CPU, so a test beside it only slows both.
func TestPublishingABaseSettledRunChangesNoJudgementUnderACapWithRoom(t *testing.T) {
	stRequireRule(t, capRoom, []bool{false}, []stNoHead{noHeadNone})
}

//nolint:paralleltest // stRequireRule sets the process's garbage collector (debug.SetGCPercent), and its workers use every CPU, so a test beside it only slows both.
func TestPublishingABaseSettledRunChangesNoJudgementUnderACapWithRoomBesideAQueuedPullRequestWithNoHead(t *testing.T) {
	stRequireRule(t, capRoom, []bool{false}, []stNoHead{noHeadQueued})
}

//nolint:paralleltest // stRequireRule sets the process's garbage collector (debug.SetGCPercent), and its workers use every CPU, so a test beside it only slows both.
func TestPublishingABaseSettledRunChangesNoJudgementUnderACapWithRoomBesideAnUnreadQueuePlaceWithNoHead(t *testing.T) {
	stRequireRule(t, capRoom, []bool{false}, []stNoHead{noHeadQueueUnread})
}

//nolint:paralleltest // stRequireRule sets the process's garbage collector (debug.SetGCPercent), and its workers use every CPU, so a test beside it only slows both.
func TestPublishingABaseSettledRunChangesNoJudgementUnderACapWithRoomAtTiedRanks(t *testing.T) {
	stRequireRule(t, capRoom, []bool{true}, []stNoHead{noHeadNone})
}

//nolint:paralleltest // stRequireRule sets the process's garbage collector (debug.SetGCPercent), and its workers use every CPU, so a test beside it only slows both.
func TestPublishingABaseSettledRunChangesNoJudgementUnderACapWithRoomAtTiedRanksBesideAQueuedPullRequestWithNoHead(t *testing.T) {
	stRequireRule(t, capRoom, []bool{true}, []stNoHead{noHeadQueued})
}

//nolint:paralleltest // stRequireRule sets the process's garbage collector (debug.SetGCPercent), and its workers use every CPU, so a test beside it only slows both.
func TestPublishingABaseSettledRunChangesNoJudgementUnderACapWithRoomAtTiedRanksBesideAnUnreadQueuePlaceWithNoHead(t *testing.T) {
	stRequireRule(t, capRoom, []bool{true}, []stNoHead{noHeadQueueUnread})
}

// TestPublishingABaseSettledRunChangesNoJudgementUnderAFullCap: the same rule under a full queue
// cap, in the combinations whose ranks do not tie, with no pull request that has no head; the tests
// after it take the other combinations, as under a cap with room.
//
//nolint:paralleltest // stRequireRule sets the process's garbage collector (debug.SetGCPercent), and its workers use every CPU, so a test beside it only slows both.
func TestPublishingABaseSettledRunChangesNoJudgementUnderAFullCap(t *testing.T) {
	stRequireRule(t, capFull, []bool{false}, []stNoHead{noHeadNone})
}

//nolint:paralleltest // stRequireRule sets the process's garbage collector (debug.SetGCPercent), and its workers use every CPU, so a test beside it only slows both.
func TestPublishingABaseSettledRunChangesNoJudgementUnderAFullCapBesideAQueuedPullRequestWithNoHead(t *testing.T) {
	stRequireRule(t, capFull, []bool{false}, []stNoHead{noHeadQueued})
}

//nolint:paralleltest // stRequireRule sets the process's garbage collector (debug.SetGCPercent), and its workers use every CPU, so a test beside it only slows both.
func TestPublishingABaseSettledRunChangesNoJudgementUnderAFullCapBesideAnUnreadQueuePlaceWithNoHead(t *testing.T) {
	stRequireRule(t, capFull, []bool{false}, []stNoHead{noHeadQueueUnread})
}

//nolint:paralleltest // stRequireRule sets the process's garbage collector (debug.SetGCPercent), and its workers use every CPU, so a test beside it only slows both.
func TestPublishingABaseSettledRunChangesNoJudgementUnderAFullCapAtTiedRanks(t *testing.T) {
	stRequireRule(t, capFull, []bool{true}, []stNoHead{noHeadNone})
}

//nolint:paralleltest // stRequireRule sets the process's garbage collector (debug.SetGCPercent), and its workers use every CPU, so a test beside it only slows both.
func TestPublishingABaseSettledRunChangesNoJudgementUnderAFullCapAtTiedRanksBesideAQueuedPullRequestWithNoHead(t *testing.T) {
	stRequireRule(t, capFull, []bool{true}, []stNoHead{noHeadQueued})
}

//nolint:paralleltest // stRequireRule sets the process's garbage collector (debug.SetGCPercent), and its workers use every CPU, so a test beside it only slows both.
func TestPublishingABaseSettledRunChangesNoJudgementUnderAFullCapAtTiedRanksBesideAnUnreadQueuePlaceWithNoHead(t *testing.T) {
	stRequireRule(t, capFull, []bool{true}, []stNoHead{noHeadQueueUnread})
}
