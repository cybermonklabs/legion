package nativeclient

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

type lostCase struct {
	*coreCase
	seq uint64
}

func lostRights(t *testing.T, first uint64, clock string, projects ...string) *lostCase {
	t.Helper()
	w := &lostCase{coreCase: &coreCase{t: t, now: at(clock), disk: coreDisk{list: coreSaved(90)}}, seq: first}
	w.begins(clock, projects...)
	return w
}

func (w *lostCase) begins(clock string, projects ...string) {
	w.t.Helper()
	w.crashes(clock, projects...)
	w.stores()
}

func (w *lostCase) crashes(clock string, projects ...string) {
	w.t.Helper()
	w.now, w.projects, w.given, w.gone, w.tokens, w.receipts = at(clock), projects, nil, nil, 0, nil
	w.starts()
	if w.save != nil {
		w.persist()
	}
}

func (w *lostCase) stores() {
	w.t.Helper()
	w.seq++
	w.answer(coreList(native.SessionListStatusStored, w.seq))
	w.saves()
}

func (w *lostCase) saves() {
	w.t.Helper()
	for w.save != nil {
		w.persist()
	}
}

func (w *lostCase) signsIn(projects ...string) {
	w.t.Helper()
	if slices.Equal(projects, w.projects) {
		w.signsInAlone()
	} else {
		w.changesRights(true, projects...)
	}
	w.stores()
}

func (w *lostCase) signsInAlone() {
	w.t.Helper()
	w.c.renewed("ours", w.now)
	w.pump()
}

func (w *lostCase) changesRights(isAsked bool, projects ...string) {
	w.t.Helper()
	w.projects = projects
	w.c.disconnect()
	w.list, w.read = nil, nil
	w.c.connect(fmt.Sprint(projects), holding(projects), isAsked, w.now)
	w.pump()
}

func (w *lostCase) reconnectsAs() {
	w.t.Helper()
	w.reconnects(w.c.context)
}

func (w *lostCase) brings(copies ...native.SessionMailCopy) {
	w.t.Helper()
	through := uint64(0)
	if len(copies) > 0 {
		through = copies[len(copies)-1].Seq
	}
	p := pageOf(through)
	p.Copies = copies
	w.page(p)
}

func (w *lostCase) comes(before uint64, c native.SessionMailCopy) {
	w.t.Helper()
	w.c.live(liveCopy{seenCopy: seenCopy{spot{Seq: c.Seq, LogID: c.LogID, LogSeq: c.LogSeq}, c.MessageID}, store: storeOne, before: before, list: w.c.box.first}, c, w.now)
	w.pump()
}

func (w *lostCase) putsOff(seq uint64) {
	w.t.Helper()
	at := slices.IndexFunc(w.given, func(i boxItem) bool { return i.key == nameOf(seq) })
	w.c.said(nameOf(seq), w.given[at].given, boxNotNow, native.SessionRefuseReason{}, w.now)
	w.pump()
}

func (w *lostCase) confirmed() uint64 {
	w.t.Helper()
	for w.c.box.receipt.number != 0 {
		w.confirmReceipt()
	}
	return w.c.box.stands.Seq
}

func (w *lostCase) hasTold(words ...coverageWord) {
	w.t.Helper()
	if !slices.Equal(w.disk.missing, words) {
		w.t.Fatalf("the host has saved %+v, want %+v", w.disk.missing, words)
	}
}

func (w *lostCase) isGoneOf(tokens int, projects ...string) {
	w.t.Helper()
	if !slices.Equal(w.gone, projects) || w.tokens != tokens {
		w.t.Fatalf("the host hears that %q are gone and %d times of wanted rights, want %q and %d", w.gone, w.tokens, projects, tokens)
	}
}

func (w *lostCase) standsAt(want uint64) {
	w.t.Helper()
	if got := w.confirmed(); got != want {
		w.t.Fatalf("the service has the place %d, want %d", got, want)
	}
}

func of(project string, seqs ...uint64) (copies []native.SessionMailCopy) {
	for _, seq := range seqs {
		c := copyOf(seq)
		c.Kind, c.OriginProject = native.SessionMailCopyKindMessage, project
		copies = append(copies, c)
	}
	return copies
}

func removalOf(seq uint64, clock string) native.SessionMailCopy {
	c := of("Q", seq)[0]
	c.Kind, c.FirstAt = native.SessionMailCopyKindProjectRemoved, uint64(at(clock).UnixMilli())
	return c
}

func inOrder(parts ...[]native.SessionMailCopy) []native.SessionMailCopy {
	all := slices.Concat(parts...)
	slices.SortFunc(all, func(a, b native.SessionMailCopy) int { return bySeq(spot{Seq: a.Seq}, b.Seq) })
	return all
}

func lost(since string) coverageWord { return coverageWord{project: "Q", since: at(since)} }

func back(since, until string) coverageWord { return coverageWord{"Q", at(since), at(until)} }

func fullOfBoth(t *testing.T) *lostCase {
	t.Helper()
	w := lostRights(t, 90, "10:00:00", "P", "Q")
	w.c.box.limits.open = 4
	w.brings(inOrder(of("Q", 1, 2, 5, 6, 7), of("P", 3, 4, 8))...)
	w.hasGiven("copy 1", "copy 2", "copy 3", "copy 4")
	return w
}

func TestLostProjects_RI3_ALiveWordTakesTheProjectAtOnce(t *testing.T) {
	t.Parallel()
	w := fullOfBoth(t)
	w.comes(8, removalOf(9, "09:00:00"))
	w.isGoneOf(0, "Q")
	w.putsOff(2)
	w.handles("copy 1")
	w.hasGiven("copy 1", "copy 2", "copy 3", "copy 4", "copy 8")
	w.handles("copy 3")
	w.handles("copy 4")
	w.handles("copy 8")
	w.passes(6 * time.Second)
	w.hasGiven("copy 1", "copy 2", "copy 3", "copy 4", "copy 8")
	w.standsAt(1)
	w.saves()
	w.hasTold(lost("09:00:00"))
	w.isGoneOf(1, "Q")
	w.signsIn("P")
	w.brings(inOrder(of("P", 8), []native.SessionMailCopy{removalOf(9, "09:00:00")})...)
	w.standsAt(9)
	w.isGoneOf(1, "Q")
	w.hasTold(lost("09:00:00"))
}

func TestLostProjects_RI3_ASignInWithoutTheProjectTakesItToo(t *testing.T) {
	t.Parallel()
	w := fullOfBoth(t)
	w.now = at("11:00:00")
	w.changesRights(false, "P")
	w.isGoneOf(0, "Q")
	w.putsOff(2)
	w.handles("copy 1")
	w.stores()
	w.brings(of("P", 3, 4, 8)...)
	w.passes(6 * time.Second)
	w.hasGiven("copy 1", "copy 2", "copy 3", "copy 4", "copy 8")
	w.handles("copy 3")
	w.handles("copy 4")
	w.handles("copy 8")
	w.standsAt(8)
	w.hasTold(lost("11:00:00"))
	w.isGoneOf(0, "Q")
}

func TestLostProjects_RI3_TheOnlyProjectGoesLikeAnyOther(t *testing.T) {
	t.Parallel()
	none := []string{}
	for name, run := range map[string]struct {
		loses  func(*lostCase)
		tokens int
		since  string
	}{
		"the sign-in alone says so": {func(w *lostCase) { w.changesRights(false, none...) }, 0, "11:00:00"},
		"the word comes first": {func(w *lostCase) {
			w.comes(3, removalOf(4, "09:00:00"))
			w.saves()
			w.changesRights(true, none...)
		}, 1, "09:00:00"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := lostRights(t, 90, "10:00:00", "Q")
			w.c.box.limits.open = 2
			w.brings(of("Q", 1, 2, 3)...)
			w.now = at("11:00:00")
			run.loses(w)
			w.isGoneOf(run.tokens, "Q")
			w.putsOff(2)
			w.handles("copy 1")
			w.stores()
			w.brings()
			w.passes(time.Hour)
			w.changesRights(false, none...)
			w.brings(of("Q", 2, 3)...)
			w.hasGiven("copy 1", "copy 2")
			w.hasTold(lost(run.since))
			w.begins("13:00:00", none...)
			w.brings()
			w.isGoneOf(0)
			w.hasTold(lost(run.since))
			w.begins("14:00:00", "Q")
			w.brings(of("Q", 5)...)
			w.hasGiven("copy 5")
			w.hasTold(lost(run.since), back(run.since, "14:00:00"))
		})
	}
}

func TestLostProjects_RightsThatNameNoProjectTakeNoneAlong(t *testing.T) {
	t.Parallel()
	w := lostRights(t, 90, "10:00:00", "P", "Q")
	w.c.box.limits.open = 1
	w.brings(inOrder(of("P", 1), of("Q", 2))...)
	w.changesRights(false)
	w.stores()
	w.brings(inOrder(of("P", 1), of("Q", 2))...)
	w.handles("copy 1")
	w.hasGiven("copy 1", "copy 2")
	w.isGoneOf(0)
	w.comes(2, removalOf(3, "10:30:00"))
	w.saves()
	w.isGoneOf(1, "Q")
	w.signsIn()
	w.hasTold(lost("10:30:00"), back("10:30:00", "10:00:00"))
}

func TestLostProjects_RI4_AClosedWordDoesNothingMore(t *testing.T) {
	t.Parallel()
	w := lostRights(t, 90, "10:00:00", "P", "Q")
	w.brings()
	w.comes(0, removalOf(2, "09:00:00"))
	w.standsAt(0)
	w.saves()
	w.standsAt(2)
	w.signsIn("P", "Q")
	w.hasTold(lost("09:00:00"), back("09:00:00", "10:00:00"))
	again := inOrder(of("P", 1), []native.SessionMailCopy{removalOf(2, "09:00:00")})
	w.reconnectsAs()
	w.brings(again...)
	w.handles("copy 1")
	w.standsAt(2)
	w.isGoneOf(1, "Q")
	w.begins("11:00:00", "P", "Q")
	w.brings(again...)
	w.handles("copy 1")
	w.standsAt(2)
	w.isGoneOf(0)
	w.hasTold(lost("09:00:00"), back("09:00:00", "10:00:00"))
}

func TestLostProjects_RI6_UnderTheSameRightsTheMailComesAgain(t *testing.T) {
	t.Parallel()
	w := lostRights(t, 90, "10:00:00", "P", "Q")
	w.brings(inOrder(of("P", 1), of("Q", 2))...)
	w.comes(2, removalOf(3, "09:00:00"))
	w.handles("copy 1")
	w.putsOff(2)
	w.standsAt(1)
	w.saves()
	w.isGoneOf(1, "Q")
	w.now = at("11:00:00")
	reads := len(w.reads)
	w.signsInAlone()
	if r := w.list; r == nil || r.Start || len(r.Add)+len(r.Remove) != 0 || r.Base == nil || r.Base.ListSeq != 91 {
		t.Fatalf("the list goes out as %+v, want it alone on 91", r)
	}
	w.stores()
	if last := w.reads[len(w.reads)-1]; len(w.reads) == reads || len(last.request.After) != 0 {
		t.Fatalf("the last read goes out as %+v, want it from the confirmed place", last.request)
	}
	w.brings(inOrder(of("Q", 2, 4), []native.SessionMailCopy{removalOf(3, "09:00:00")})...)
	w.hasGiven("copy 1", "copy 2", "copy 2", "copy 4")
	w.hasTold(lost("09:00:00"), back("09:00:00", "11:00:00"))
	w.isGoneOf(1, "Q")
}

func TestLostProjects_RI10_AWordAfterTheRightsTellsNothingAgain(t *testing.T) {
	t.Parallel()
	w := lostRights(t, 90, "10:00:00", "P", "Q")
	w.changesRights(false, "P")
	w.stores()
	w.brings(removalOf(2, "09:30:00"))
	w.saves()
	w.isGoneOf(1, "Q")
	w.signsIn("P")
	w.reconnectsAs()
	w.brings(removalOf(2, "09:30:00"))
	w.passes(time.Hour)
	w.isGoneOf(1, "Q")
	w.hasTold(lost("10:00:00"))
	w.changesRights(false, "P", "Q")
	w.stores()
	w.hasTold(lost("10:00:00"), back("09:30:00", "11:00:00"))
}

func TestLostProjects_RI11_ASavedLossEndsAtALaterStart(t *testing.T) {
	t.Parallel()
	w := lostRights(t, 90, "10:00:00", "P", "Q")
	w.brings()
	w.comes(0, removalOf(1, "10:00:00"))
	w.saves()
	w.signsIn("P")
	w.begins("11:00:00", "P")
	w.brings()
	w.isGoneOf(0)
	w.begins("12:00:00", "P", "Q")
	w.brings(of("Q", 1)...)
	w.hasGiven("copy 1")
	w.hasTold(lost("10:00:00"), back("10:00:00", "12:00:00"))
}

func TestLostProjects_RI12_AWordBelowTheFirstListTakesNothing(t *testing.T) {
	t.Parallel()
	w := lostRights(t, 900, "12:00:00", "P", "Q")
	w.brings(inOrder(of("Q", 1, 3), []native.SessionMailCopy{removalOf(2, "10:00:00")})...)
	w.hasGiven("copy 1", "copy 3")
	w.isGoneOf(0)
	w.saves()
	w.isGoneOf(1)
	w.now = at("12:00:01")
	w.signsIn("P", "Q")
	w.hasTold(back("10:00:00", "12:00:01"))
	w.isGoneOf(1)
}

func TestLostProjects_RI12_AWordAfterTheReturnExtendsWhatWasTold(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name, since string
		rights      []string
		last        coverageWord
	}{
		{"and the project is there", "10:00:00", []string{"P", "Q"}, back("10:00:00", "16:00:00")},
		{"a closed time covers it, and the project is gone", "14:00:00", []string{"P"}, lost("14:00:00")},
	} {
		t.Run(run.name, func(t *testing.T) {
			w := lostRights(t, 900, "09:00:00", "P", "Q")
			w.begins("12:00:00", "P")
			w.begins("15:00:00", "P", "Q")
			w.brings(removalOf(1, run.since))
			w.saves()
			w.now = at("16:00:00")
			w.signsIn(run.rights...)
			w.hasTold(lost("12:00:00"), back("12:00:00", "15:00:00"), run.last)
		})
	}
}

func TestLostProjects_RI13_AFreshTokenWithoutTheProjectReportsTheLossOnce(t *testing.T) {
	t.Parallel()
	w := lostRights(t, 900, "12:00:00", "P", "Q")
	mail := inOrder(of("Q", 1, 3, 4), []native.SessionMailCopy{removalOf(2, "10:00:00")})
	w.c.box.limits.open = 2
	w.brings(mail...)
	w.reconnectsAs()
	w.brings(mail...)
	w.saves()
	w.isGoneOf(1)
	w.signsIn("P")
	w.isGoneOf(1, "Q")
	w.brings(removalOf(2, "10:00:00"))
	w.putsOff(1)
	w.putsOff(3)
	w.passes(time.Hour)
	w.brings(removalOf(2, "10:00:00"))
	w.standsAt(2)
	w.hasGiven("copy 1", "copy 3")
	w.isGoneOf(1, "Q")
	w.hasTold(lost("10:00:00"))
}

func TestLostProjects_RI15_ACrashInASaveHidesNothing(t *testing.T) {
	t.Parallel()
	w := lostRights(t, 900, "09:00:00", "P", "Q")
	isLost := func(run func()) {
		disk := w.disk
		run()
		w.disk = disk
	}
	isLost(func() { w.begins("10:00:00", "P") })
	w.begins("11:00:00", "P")
	isLost(func() { w.begins("12:00:00", "P", "Q") })
	w.begins("13:00:00", "P", "Q")
	w.brings(removalOf(1, "08:00:00"))
	w.saves()
	isLost(func() { w.signsIn("P", "Q") })
	w.begins("14:00:00", "P", "Q")
	w.hasTold(lost("11:00:00"), back("11:00:00", "13:00:00"), back("08:00:00", "14:00:00"))
}

func TestLostProjects_RI16_TwoWordsShareOneSignIn(t *testing.T) {
	t.Parallel()
	w := lostRights(t, 900, "12:00:00", "P", "Q")
	w.brings(removalOf(1, "10:00:00"), removalOf(2, "11:30:00"))
	w.follows(topicB)
	w.stores()
	w.isGoneOf(1)
	w.hasTold()
	w.signsIn("P", "Q")
	w.passes(time.Hour)
	w.isGoneOf(1)
	w.hasTold(back("10:00:00", "12:00:00"))
}

func TestLostProjects_RI16_AListThatWasOutSettlesNothing(t *testing.T) {
	t.Parallel()
	w := lostRights(t, 900, "12:00:00", "P", "Q")
	w.follows(topicB)
	w.brings(removalOf(1, "10:00:00"))
	w.saves()
	w.stores()
	w.isGoneOf(1)
	w.hasTold()
	w.signsIn("P", "Q")
	w.hasTold(back("10:00:00", "12:00:00"))
}

func TestLostProjects_RI16_AListWhoseAnswerWasLostGoesAgain(t *testing.T) {
	t.Parallel()
	w := lostRights(t, 900, "12:00:00", "P", "Q")
	w.brings(removalOf(1, "10:00:00"))
	w.saves()
	w.signsInAlone()
	w.seq++
	w.answer(coreList(native.SessionListStatusChanged, w.seq))
	w.saves()
	w.hasTold()
	w.passes(time.Minute)
	w.stores()
	w.hasTold(back("10:00:00", "12:01:00"))
}

func (w *lostCase) answersBesideASave(seq uint64) {
	w.t.Helper()
	w.seq = seq
	w.answer(coreList(native.SessionListStatusStored, seq))
	if w.save == nil {
		w.t.Fatal("no save is out")
	}
}

func TestLostProjects_RI16_ALossThatIsOverHoldsNoLaterReturn(t *testing.T) {
	t.Parallel()
	w := lostRights(t, 90, "10:00:00", "P", "Q")
	w.brings(of("P", 1)...)
	w.follows(topicB)
	w.comes(1, removalOf(2, "09:00:00"))
	w.saves()
	w.answersBesideASave(95)
	w.changesRights(true, "P")
	w.answersBesideASave(96)
	w.changesRights(false, "P")
	w.now = at("11:00:00")
	w.changesRights(false, "P", "Q")
	w.answersBesideASave(97)
	w.saves()
	w.hasTold(lost("09:00:00"), back("09:00:00", "11:00:00"))
	w.brings(inOrder(of("P", 1), of("Q", 3))...)
	w.hasGiven("copy 1", "copy 3")
}

func TestLostProjects_RI16_ALaterListDoesNotMoveTheNumberFromWhichAWordActs(t *testing.T) {
	t.Parallel()
	w := lostRights(t, 150, "12:00:00", "P", "Q")
	w.follows(topicB)
	w.brings(removalOf(1, "10:00:00"))
	w.saves()
	w.answersBesideASave(160)
	w.signsInAlone()
	w.answersBesideASave(200)
	w.follows(topicC)
	w.answersBesideASave(400)
	w.comes(1, removalOf(3, "11:00:00"))
	w.isGoneOf(1, "Q")
}

func TestLostProjects_RI16_AWordWaitsForANewerOneOfItsProject(t *testing.T) {
	t.Parallel()
	w := lostRights(t, 900, "12:00:00", "P", "Q")
	w.brings(removalOf(1, "10:00:00"))
	w.saves()
	w.signsInAlone()
	w.comes(1, removalOf(2, "11:30:00"))
	w.stores()
	w.hasTold()
	w.isGoneOf(2)
	w.now = at("12:30:00")
	w.signsIn("P", "Q")
	w.hasTold(back("10:00:00", "12:30:00"))
	w.isGoneOf(2)
}

func TestLostProjects_RI16_AWordWaitsForANewerOneOfADroppedPage(t *testing.T) {
	t.Parallel()
	w := lostRights(t, 150, "12:00:00", "P", "Q")
	w.brings(removalOf(1, "10:00:00"))
	w.saves()
	w.hears(5)
	w.signsInAlone()
	w.answer(native.SessionListResult{Status: native.SessionListStatusNoList})
	w.brings(removalOf(5, "11:30:00"))
	w.isGoneOf(1, "Q")
	w.saves()
	w.stores()
	w.hasTold()
	w.brings(of("Q", 6)...)
	w.hasGiven()
	w.saves()
	w.hasTold(lost("11:30:00"))
	w.isGoneOf(2, "Q")
	w.signsIn("P", "Q")
	w.brings(of("Q", 6)...)
	w.hasGiven("copy 6")
	w.hasTold(lost("11:30:00"), back("10:00:00", "12:00:00"))
}

func TestLostProjects_RI16_TheNextStartSettlesAnOpenWord(t *testing.T) {
	t.Parallel()
	w := lostRights(t, 900, "12:00:00", "P", "Q")
	w.brings(removalOf(1, "13:00:00"))
	w.saves()
	w.begins("12:00:05", "P", "Q")
	w.brings(removalOf(1, "13:00:00"))
	w.saves()
	w.isGoneOf(0)
	w.hasTold(back("13:00:00", "12:00:05"))
}

func TestLostProjects_RI16_AFreshListMovesTheNumberFromWhichAWordActs(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		first, fresh uint64
		gone         []string
	}{{150, 400, nil}, {150, 200, []string{"Q"}}, {350, 200, nil}} {
		t.Run(fmt.Sprintf("from %d to %d", run.first, run.fresh), func(t *testing.T) {
			w := lostRights(t, run.first, "12:00:00", "P", "Q")
			w.brings(removalOf(1, "10:00:00"))
			w.saves()
			w.seq = run.fresh
			w.signsIn("P", "Q")
			w.reconnectsAs()
			w.brings(removalOf(3, "11:00:00"))
			w.isGoneOf(1, run.gone...)
		})
	}
}

func TestLostProjects_RI16_ARestoreTakesTheNumberFromWhichAWordActsBack(t *testing.T) {
	t.Parallel()
	w := lostRights(t, 150, "12:00:00", "P", "Q")
	w.brings(removalOf(1, "10:00:00"))
	w.saves()
	w.seq = 400
	w.signsIn("P", "Q")
	w.seq = 200
	w.signsIn("P", "Q")
	w.reconnectsAs()
	w.brings(removalOf(3, "11:00:00"))
	w.isGoneOf(1, "Q")
}

func TestLostProjects_RI16_AnOpenWholeListGoesUnderTheFreshToken(t *testing.T) {
	t.Parallel()
	w := lostRights(t, 900, "12:00:00", "P", "Q")
	w.brings(removalOf(1, "10:00:00"))
	w.saves()
	w.follows(topicB)
	w.signsInAlone()
	w.answer(native.SessionListResult{Status: native.SessionListStatusNoList})
	w.saves()
	whole := w.list
	if whole == nil || !whole.Whole || !whole.Start {
		t.Fatalf("the list goes out as %+v, want it whole", whole)
	}
	w.stores()
	w.hasTold(back("10:00:00", "12:00:00"))
	w.isGoneOf(1)
}

func TestLostProjects_RI18_AWordInADroppedPageActsAtOnce(t *testing.T) {
	t.Parallel()
	for _, isBroughtAgain := range []bool{true, false} {
		t.Run(fmt.Sprintf("the first page brings it again %t", isBroughtAgain), func(t *testing.T) {
			w := lostRights(t, 90, "10:00:00", "P", "Q")
			p := pageOf(2)
			p.Copies, p.More = inOrder(of("P", 1), of("Q", 2)), true
			w.page(p)
			w.handles("copy 1")
			w.follows(topicB)
			w.answer(native.SessionListResult{Status: native.SessionListStatusNoList})
			record := w.disk.record
			w.brings(removalOf(5, "09:00:00"))
			w.isGoneOf(0, "Q")
			w.hasGiven("copy 1", "copy 2")
			w.putsOff(2)
			w.saves()
			if w.disk.record != record || w.confirmed() != 1 {
				t.Fatalf("the host has saved %s and the place is %d, want %s and 1", w.disk.record, w.c.box.stands.Seq, record)
			}
			w.stores()
			first := pageOf(5)
			first.Copies = inOrder(of("P", 4), of("Q", 2, 3))
			if isBroughtAgain {
				first.Copies = append(first.Copies, removalOf(5, "09:00:00"))
			}
			w.page(first)
			w.saves()
			w.hasGiven("copy 1", "copy 2", "copy 4")
			w.handles("copy 4")
			w.hasTold(lost("09:00:00"))
			w.isGoneOf(1, "Q")
			w.signsIn("P")
			w.brings(removalOf(5, "09:00:00"))
			w.standsAt(5)
			w.isGoneOf(1, "Q")
			w.hasTold(lost("09:00:00"))
		})
	}
}

func TestLostProjects_RI18_NewRightsEndAWordThatNoPageHasBrought(t *testing.T) {
	t.Parallel()
	w := lostRights(t, 90, "10:00:00", "P", "Q")
	w.follows(topicB)
	w.answer(native.SessionListResult{Status: native.SessionListStatusNoList})
	w.brings(removalOf(5, "09:00:00"))
	w.isGoneOf(0, "Q")
	w.saves()
	w.changesRights(false, "P", "Q", "R")
	w.stores()
	w.brings(of("Q", 6)...)
	w.saves()
	w.hasGiven("copy 6")
	w.isGoneOf(0, "Q")
	w.hasTold()
}

func TestLostProjects_RI18_AWordThatAnotherProgramConfirmedHoldsNoPlace(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]struct {
		first  uint64
		rights []string
	}{"new rights came meanwhile": {90, []string{"P", "Q", "R"}}, "it is below the first list": {900, []string{"P", "Q"}}} {
		t.Run(name, func(t *testing.T) {
			w := lostRights(t, run.first, "10:00:00", "P", "Q")
			w.follows(topicB)
			w.answer(native.SessionListResult{Status: native.SessionListStatusNoList})
			w.brings(removalOf(5, "09:00:00"))
			w.saves()
			w.changesRights(false, run.rights...)
			w.stores()
			w.brings(of("P", 6)...)
			w.saves()
			w.handles("copy 6")
			w.standsAt(6)
		})
	}
}

func TestLostProjects_RI15_ALossThatTheHostCouldNotStoreComesAgain(t *testing.T) {
	t.Parallel()
	w := lostRights(t, 90, "10:00:00", "P", "Q")
	w.follows(topicB)
	w.answer(native.SessionListResult{Status: native.SessionListStatusNoList})
	w.saves()
	w.stores()
	w.brings(inOrder(of("P", 6), []native.SessionMailCopy{removalOf(5, "09:00:00")})...)
	if w.save == nil || !w.save.listAskIsOver || len(w.save.missing) != 1 {
		t.Fatalf("the host is to save %+v, want the end of the recovery with the loss", w.save)
	}
	w.cannotSave()
	w.reconnectsAs()
	w.stores()
	w.passes(time.Minute)
	w.saves()
	w.hasTold(lost("09:00:00"))
}

func TestLostProjects_RI18_APageOfAnEarlierConnectionTakesNothing(t *testing.T) {
	t.Parallel()
	w := lostRights(t, 90, "10:00:00", "P", "Q")
	old := w.read.number
	w.reconnectsAs()
	p := pageOf(1)
	p.Copies = []native.SessionMailCopy{removalOf(1, "09:00:00")}
	w.pageOf(old, p)
	w.saves()
	w.isGoneOf(0)
}

func TestLostProjects_MailGivenAgainWaitsForTheReturn(t *testing.T) {
	t.Parallel()
	w := lostRights(t, 90, "10:00:00", "P", "Q")
	p := pageOf(2)
	p.GivenAgain = []native.SessionGivenCopy{{SessionMailCopy: of("Q", 1)[0], GivenAt: timeG}, {SessionMailCopy: of("P", 2)[0], GivenAt: timeG}}
	w.page(p)
	first, second := givenKey(p.GivenAgain[0]), givenKey(p.GivenAgain[1])
	w.hasGiven(first, second)
	w.c.said(first, w.given[0].given, boxNotNow, native.SessionRefuseReason{}, w.now)
	w.handles(second)
	w.comes(2, removalOf(3, "09:00:00"))
	w.passes(10 * time.Second)
	w.saves()
	w.hasGiven(first, second)
	w.signsIn("P", "Q")
	p.Through[me] = spotOf(3)
	w.page(p)
	w.hasGiven(first, second, first)
	w.hasTold(lost("09:00:00"), back("09:00:00", "10:00:10"))
}

func TestLostProjects_RI3_WhatIsLeftOutAsksForNoRead(t *testing.T) {
	t.Parallel()
	w := fullOfBoth(t)
	w.comes(8, removalOf(9, "09:00:00"))
	before := len(w.reads)
	w.comes(9, of("P", 10)[0])
	w.passes(time.Minute)
	if len(w.reads) != before {
		t.Fatalf("%d reads go out while the messages of a lost project are left out, want none", len(w.reads)-before)
	}
}

func TestLostProjects_RI16_ALossWhileTheReturnWaitsForItsSaveStands(t *testing.T) {
	t.Parallel()
	w := lostRights(t, 90, "10:00:00", "P", "Q")
	w.brings()
	w.comes(0, removalOf(1, "09:00:00"))
	w.saves()
	w.signsInAlone()
	other := removalOf(2, "09:30:00")
	other.OriginProject = "P"
	w.comes(1, other)
	if w.save == nil {
		t.Fatal("the loss of P has nothing to save")
	}
	w.seq++
	w.answer(coreList(native.SessionListStatusStored, w.seq))
	w.changesRights(false, "P")
	w.saves()
	w.stores()
	w.comes(2, removalOf(3, "10:00:00"))
	w.saves()
	if want := []string{"Q", "P"}; !slices.Equal(w.gone, want) {
		t.Fatalf("the host hears that %q are gone, want %q once each", w.gone, want)
	}
}

func TestLostProjects_RI3_MailThatIsLeftOutIsMissing(t *testing.T) {
	t.Parallel()
	for _, isLost := range []bool{false, true} {
		w := lostRights(t, 90, "10:00:00", "P", "Q")
		w.c.box.limits.open = 2
		mail := of("P", 1, 2)
		if isLost {
			mail = inOrder(mail, of("Q", 3), []native.SessionMailCopy{removalOf(4, "09:00:00")})
		}
		w.brings(mail...)
		w.handles("copy 1")
		w.handles("copy 2")
		w.confirmed()
		w.passes(time.Minute)
		w.beat(listAt(w.seq), w.now, true, false)
		if isMissing := !w.c.box.nothingMissing.Equal(w.now); isMissing != isLost {
			t.Fatalf("a message of a lost project is left out %t, and mail is missing %t", isLost, isMissing)
		}
	}
}

func TestLostProjects_RI11_ALossIsToldOnceAlsoAfterAStart(t *testing.T) {
	t.Parallel()
	w := lostRights(t, 90, "10:00:00", "P", "Q")
	w.changesRights(false, "P")
	w.stores()
	w.hasTold(lost("10:00:00"))
	w.begins("11:00:00", "P")
	w.brings(removalOf(2, "10:30:00"))
	w.saves()
	w.isGoneOf(1)
	w.hasTold(lost("10:00:00"))
}

func TestLostProjects_RI4_AClosedWordIsForgottenAfterThreeDays(t *testing.T) {
	t.Parallel()
	w := lostRights(t, 90, "10:00:00", "P", "Q")
	w.brings()
	w.comes(0, removalOf(1, "09:00:00"))
	w.saves()
	w.signsIn("P", "Q")
	for _, run := range []struct {
		after time.Duration
		keeps bool
	}{{71 * time.Hour, true}, {2 * time.Hour, false}} {
		w.now = w.now.Add(run.after)
		w.changesRights(true, "P")
		w.stores()
		w.changesRights(true, "P", "Q")
		w.stores()
		if keeps := strings.Contains(w.disk.record, nameOf(1)); keeps != run.keeps {
			t.Fatalf("%v later the record is %s, want the closed word in it %t", run.after, w.disk.record, run.keeps)
		}
	}
}

func TestLostProjects_RI3_AMessageThatIsKeptGoesWithItsProject(t *testing.T) {
	t.Parallel()
	w := lostRights(t, 90, "10:00:00", "P", "Q")
	w.brings(inOrder(of("Q", 1), of("P", 2))...)
	w.c.box.readsAgain(w.now)
	w.pump()
	w.putsOff(1)
	if len(w.c.box.kept) != 1 {
		t.Fatalf("%d messages are kept, want the one that was put off", len(w.c.box.kept))
	}
	w.comes(2, removalOf(3, "09:00:00"))
	w.isGoneOf(0, "Q")
	w.passes(6 * time.Second)
	w.brings(of("P", 2)...)
	w.passes(time.Minute)
	w.hasGiven("copy 1", "copy 2")
	if len(w.c.box.kept) != 0 {
		t.Errorf("%d messages are still kept", len(w.c.box.kept))
	}
}
