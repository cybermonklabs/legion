package nativeclient

import (
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func at(clock string) time.Time {
	t, err := time.Parse("15:04:05", clock)
	if err != nil {
		panic(err)
	}
	return t.AddDate(2026, 0, 0)
}

type coverageCase struct {
	t      *testing.T
	c      *coverage
	bound  time.Time
	answer uint64
	record string
	told   []coverageWord
}

func newCoverageCase(t *testing.T, bound string) *coverageCase {
	t.Helper()
	w := &coverageCase{t: t, bound: at(bound)}
	w.restarts()
	return w
}

func (w *coverageCase) restarts() { w.c, w.answer = newCoverage(w.bound, w.record), 0 }

func holding(projects []string) heldProjects { return heldProjects{projects != nil, projects} }

func (w *coverageCase) changed(seq uint64, lacks *native.SessionListLacks, projects []string, ownRights bool, clock string) uint64 {
	w.answer++
	w.c.isChanged(w.answer, listAt(seq), lacks, holding(projects), ownRights, at(clock))
	return w.answer
}

func (w *coverageCase) stored(seq uint64, projects []string, clock string) uint64 {
	w.answer++
	w.c.isStored(w.answer, w.answer, listAt(seq), holding(projects), at(clock))
	return w.answer
}

func (w *coverageCase) saves() { w.savesList(w.answer) }

func (w *coverageCase) savesList(answer uint64) {
	record, words := w.c.gives(answer, w.bound)
	w.record, w.told = record, append(w.told, words...)
}

func (w *coverageCase) hasTold(want ...coverageWord) {
	w.t.Helper()
	if !slices.Equal(w.told, want) {
		w.t.Fatalf("the agent hears %+v, want %+v", w.told, want)
	}
}

func listAt(seq uint64) native.SessionListBase {
	return native.SessionListBase{LogID: logOne, ListSeq: seq, Write: callID(seq)}
}

func lacking(others bool, projects ...string) *native.SessionListLacks {
	return &native.SessionListLacks{Projects: projects, Others: others}
}

func TestCoverage_FO26_AListUnderOurRightsEndsTheLossWithItsAnswer(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name  string
		lacks *native.SessionListLacks
		want  []coverageWord
	}{
		{"a project", lacking(false, "P"), []coverageWord{{"P", at("10:00:00"), at("10:07:00")}}},
		{"two projects", lacking(false, "Q", "P"), []coverageWord{{"P", at("10:00:00"), at("10:07:00")}, {"Q", at("10:00:00"), at("10:07:00")}}},
		{"more than has a name", lacking(true, "P"), []coverageWord{{"", at("10:00:00"), at("10:07:00")}, {"P", at("10:00:00"), at("10:07:00")}}},
		{"nothing that has a name", lacking(true), []coverageWord{{"", at("10:00:00"), at("10:07:00")}}},
		{"nothing", nil, nil},
	} {
		t.Run(run.name, func(t *testing.T) {
			w := newCoverageCase(t, "10:00:00")
			w.changed(100, run.lacks, []string{"P", "Q"}, true, "10:07:00")
			w.saves()
			w.hasTold(run.want...)
			w.saves()
			w.restarts()
			w.stored(101, []string{"P", "Q"}, "10:09:00")
			w.saves()
			w.hasTold(run.want...)
		})
	}
}

func TestCoverage_FO26_UnderOtherRightsTheLossLastsToOurOwnList(t *testing.T) {
	t.Parallel()
	for _, run := range []string{"other rights", "no list"} {
		for _, crash := range []bool{false, true} {
			t.Run(run, func(t *testing.T) {
				w := newCoverageCase(t, "10:00:00")
				if run == "other rights" {
					w.changed(100, lacking(true, "P"), []string{"P"}, false, "10:07:00")
					w.saves()
				} else {
					w.answer++
					w.c.hasNoList(w.answer, lacking(true, "P"))
				}
				w.hasTold()
				if crash && run == "other rights" {
					w.restarts()
				}
				w.stored(101, []string{"P"}, "10:09:00")
				w.saves()
				w.hasTold(coverageWord{"", at("10:00:00"), at("10:09:00")}, coverageWord{"P", at("10:00:00"), at("10:09:00")})
			})
		}
	}
}

func TestCoverage_FO26_AProjectThatWeMayNotSeeStaysOpen(t *testing.T) {
	t.Parallel()
	w := newCoverageCase(t, "10:00:00")
	w.changed(100, lacking(false, "P"), []string{"P"}, false, "10:07:00")
	w.saves()
	w.stored(101, []string{"Q"}, "10:09:00")
	w.saves()
	w.hasTold()
	w.restarts()
	w.stored(102, []string{"P", "Q"}, "11:00:00")
	w.saves()
	w.hasTold(coverageWord{"P", at("10:00:00"), at("11:00:00")})
}

func TestCoverage_FO26_RightsThatNameNoProjectCloseEachNamedLoss(t *testing.T) {
	t.Parallel()
	for name, closes := range map[string]func(*coverageCase){
		"with a list of this program":                    func(w *coverageCase) { w.stored(101, nil, "10:09:00") },
		"with another program's list under these rights": func(w *coverageCase) { w.changed(101, nil, nil, true, "10:09:00") },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newCoverageCase(t, "10:00:00")
			w.changed(100, lacking(false, "P", "Q"), nil, false, "10:07:00")
			w.saves()
			w.hasTold()
			closes(w)
			w.saves()
			w.hasTold(coverageWord{"P", at("10:00:00"), at("10:09:00")}, coverageWord{"Q", at("10:00:00"), at("10:09:00")})
		})
	}
}

func TestCoverage_FO26_ALossStaysOpenWhereNoNamedProjectIsLeft(t *testing.T) {
	t.Parallel()
	w := newCoverageCase(t, "10:00:00")
	w.changed(100, lacking(true, "P"), []string{"P"}, false, "10:07:00")
	w.stored(101, []string{}, "10:09:00")
	w.saves()
	w.hasTold(coverageWord{"", at("10:00:00"), at("10:09:00")})
	w.restarts()
	w.stored(102, []string{"P"}, "11:00:00")
	w.saves()
	w.hasTold(coverageWord{"", at("10:00:00"), at("10:09:00")}, coverageWord{"P", at("10:00:00"), at("11:00:00")})
}

func TestCoverage_FO26_TheLossBeginsAtTheLastConfirmationBeforeItWasHeard(t *testing.T) {
	t.Parallel()
	w := newCoverageCase(t, "10:00:00")
	w.c.isConfirmed(at("10:03:00"))
	w.changed(100, lacking(false, "P"), []string{"P"}, false, "10:07:00")
	w.c.isConfirmed(at("10:08:00"))
	w.changed(101, lacking(false, "P"), []string{"P"}, false, "10:08:30")
	w.stored(102, []string{"P"}, "10:09:00")
	w.saves()
	w.hasTold(coverageWord{"P", at("10:03:00"), at("10:09:00")})
}

func TestCoverage_FO26_AFailedSaveAndARestartKeepTheStart(t *testing.T) {
	t.Parallel()
	w := newCoverageCase(t, "10:00:00")
	w.stored(99, []string{"P"}, "10:00:05")
	w.saves()
	if _, words := w.c.gives(w.changed(100, lacking(false, "P"), []string{"P"}, true, "10:10:00"), w.bound); len(words) != 1 {
		t.Fatalf("the save brings %+v, want the one loss", words)
	}
	w.restarts()
	w.changed(100, lacking(false, "P"), []string{"P"}, true, "10:20:00")
	w.saves()
	w.hasTold(coverageWord{"P", at("10:00:00"), at("10:20:00")})
}

func TestCoverage_FO26_TheSameListIsHeardOnce(t *testing.T) {
	t.Parallel()
	w := newCoverageCase(t, "10:00:00")
	w.changed(100, lacking(false, "P"), []string{"P"}, true, "10:07:00")
	w.saves()
	w.changed(100, lacking(false, "P"), []string{"P"}, true, "10:08:00")
	w.saves()
	w.hasTold(coverageWord{"P", at("10:00:00"), at("10:07:00")})
	w.changed(103, lacking(false, "P"), []string{"P"}, true, "10:30:00")
	w.saves()
	w.hasTold(coverageWord{"P", at("10:00:00"), at("10:07:00")}, coverageWord{"P", at("10:00:00"), at("10:30:00")})
}

func TestCoverage_FO26_ARepeatBeforeTheSaveBringsTheLossOnce(t *testing.T) {
	t.Parallel()
	w := newCoverageCase(t, "10:00:00")
	w.changed(100, lacking(false, "P"), []string{"P"}, true, "10:07:00")
	w.changed(100, lacking(false, "P"), []string{"P"}, true, "10:08:00")
	w.saves()
	w.hasTold(coverageWord{"P", at("10:00:00"), at("10:07:00")})
	if w.c.waits() {
		t.Fatal("an answer waits after the save of the last list")
	}
}

func TestCoverage_ALossDuringASaveComesWithTheNext(t *testing.T) {
	t.Parallel()
	w := newCoverageCase(t, "10:00:00")
	first := w.changed(100, lacking(false, "P"), []string{"P", "Q"}, true, "10:07:00")
	second := w.changed(101, lacking(false, "P", "Q"), []string{"P", "Q"}, true, "10:08:00")
	w.savesList(first)
	w.hasTold(coverageWord{"P", at("10:00:00"), at("10:07:00")})
	w.savesList(second)
	w.hasTold(coverageWord{"P", at("10:00:00"), at("10:07:00")}, coverageWord{"P", at("10:00:00"), at("10:08:00")}, coverageWord{"Q", at("10:00:00"), at("10:08:00")})
}

func TestCoverage_AListThatStandsAgainTakesAllThatCameBefore(t *testing.T) {
	t.Parallel()
	w := newCoverageCase(t, "10:00:00")
	w.stored(100, []string{"P", "Q"}, "10:01:00")
	w.changed(101, lacking(false, "P"), []string{"P", "Q"}, true, "10:07:00")
	w.changed(100, lacking(false, "Q"), []string{"P", "Q"}, true, "10:08:00")
	w.saves()
	w.hasTold(coverageWord{"P", at("10:00:00"), at("10:07:00")}, coverageWord{"Q", at("10:00:00"), at("10:08:00")})
	if w.c.waits() {
		t.Fatal("an answer waits after the save of the last list")
	}
}

func TestCoverage_TwoLossesOfAProjectBeforeTheSaveAreOne(t *testing.T) {
	t.Parallel()
	w := newCoverageCase(t, "10:00:00")
	w.changed(100, lacking(false, "P"), []string{"P"}, true, "10:07:00")
	w.changed(101, lacking(false, "P"), []string{"P"}, true, "10:08:00")
	w.saves()
	w.hasTold(coverageWord{"P", at("10:00:00"), at("10:08:00")})
}

func TestCoverage_FO26_ASaveWithoutAListTakesNoLoss(t *testing.T) {
	t.Parallel()
	w := newCoverageCase(t, "10:00:00")
	w.answer++
	w.c.hasNoList(w.answer, lacking(true, "P"))
	w.savesList(0)
	w.hasTold()
	if w.record != `{"open":{}}` || !w.c.waits() {
		t.Fatalf("the save of the mark takes the loss into the record %s", w.record)
	}
	w.c.isConfirmed(at("10:05:00"))
	w.stored(100, []string{"P"}, "10:07:00")
	w.saves()
	w.hasTold(coverageWord{"", at("10:00:00"), at("10:07:00")}, coverageWord{"P", at("10:00:00"), at("10:07:00")})
}

func TestCoverage_ARecordThatCannotBeReadIsToldWithoutTimes(t *testing.T) {
	t.Parallel()
	w := newCoverageCase(t, "10:00:00")
	w.record = `{"open":7}`
	w.restarts()
	w.saves()
	w.hasTold(coverageWord{})
	w.restarts()
	w.saves()
	w.hasTold(coverageWord{})
}

func TestCoverage_ALossWithoutANameStandsBesideALostRecord(t *testing.T) {
	t.Parallel()
	w := newCoverageCase(t, "10:00:00")
	w.record = "{"
	w.restarts()
	w.changed(100, lacking(true), nil, true, "10:07:00")
	w.saves()
	w.hasTold(coverageWord{}, coverageWord{"", at("10:00:00"), at("10:07:00")})
}
