package nativeclient

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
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
	record string
	told   []coverageWord
}

func newCoverageCase(t *testing.T, bound string) *coverageCase {
	t.Helper()
	w := &coverageCase{t: t, bound: at(bound)}
	w.restarts()
	return w
}

func (w *coverageCase) restarts() { w.c = newCoverage(w.bound, w.record) }

func (w *coverageCase) saves() {
	record, words := w.c.gives()
	w.record, w.told = record, append(w.told, words...)
	w.c.isSaved()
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
			w.c.isChanged(listAt(100), run.lacks, []string{"P", "Q"}, true, at("10:07:00"))
			w.saves()
			w.hasTold(run.want...)
			w.saves()
			w.restarts()
			w.c.isStored([]string{"P", "Q"}, at("10:09:00"))
			w.saves()
			w.hasTold(run.want...)
		})
	}
}

func TestCoverage_FO26_UnderOtherRightsTheLossLastsToOurOwnList(t *testing.T) {
	for _, run := range []string{"other rights", "no list"} {
		for _, crash := range []bool{false, true} {
			t.Run(run, func(t *testing.T) {
				w := newCoverageCase(t, "10:00:00")
				if run == "other rights" {
					w.c.isChanged(listAt(100), lacking(true, "P"), []string{"P"}, false, at("10:07:00"))
					w.saves()
				} else {
					w.c.hasNoList(lacking(true, "P"))
				}
				w.hasTold()
				if crash && run == "other rights" {
					w.restarts()
				}
				w.c.isStored([]string{"P"}, at("10:09:00"))
				w.saves()
				w.hasTold(coverageWord{"", at("10:00:00"), at("10:09:00")}, coverageWord{"P", at("10:00:00"), at("10:09:00")})
			})
		}
	}
}

func TestCoverage_FO26_AProjectThatWeMayNotSeeStaysOpen(t *testing.T) {
	w := newCoverageCase(t, "10:00:00")
	w.c.isChanged(listAt(100), lacking(false, "P"), []string{"P"}, false, at("10:07:00"))
	w.saves()
	w.c.isStored([]string{"Q"}, at("10:09:00"))
	w.saves()
	w.hasTold()
	w.restarts()
	w.c.isStored([]string{"P", "Q"}, at("11:00:00"))
	w.saves()
	w.hasTold(coverageWord{"P", at("10:00:00"), at("11:00:00")})
}

func TestCoverage_FO26_TheLossBeginsAtTheLastConfirmationBeforeItWasHeard(t *testing.T) {
	w := newCoverageCase(t, "10:00:00")
	w.c.isConfirmed(at("10:03:00"))
	w.c.isChanged(listAt(100), lacking(false, "P"), []string{"P"}, false, at("10:07:00"))
	w.c.isConfirmed(at("10:08:00"))
	w.c.isChanged(listAt(101), lacking(false, "P"), []string{"P"}, false, at("10:08:30"))
	w.c.isStored([]string{"P"}, at("10:09:00"))
	w.saves()
	w.hasTold(coverageWord{"P", at("10:03:00"), at("10:09:00")})
}

func TestCoverage_FO26_AFailedSaveAndARestartKeepTheStart(t *testing.T) {
	w := newCoverageCase(t, "10:00:00")
	w.c.isStored([]string{"P"}, at("10:00:05"))
	w.saves()
	w.c.isChanged(listAt(100), lacking(false, "P"), []string{"P"}, true, at("10:10:00"))
	if _, words := w.c.gives(); len(words) != 1 {
		t.Fatalf("the save brings %+v, want the one loss", words)
	}
	w.c.isPutOff()
	if _, words := w.c.gives(); len(words) != 1 {
		t.Fatalf("after a failed save the next one brings %+v, want the loss again", words)
	}
	w.restarts()
	w.c.isChanged(listAt(100), lacking(false, "P"), []string{"P"}, true, at("10:20:00"))
	w.saves()
	w.hasTold(coverageWord{"P", at("10:00:00"), at("10:20:00")})
}

func TestCoverage_FO26_TheSameListIsHeardOnce(t *testing.T) {
	w := newCoverageCase(t, "10:00:00")
	w.c.isChanged(listAt(100), lacking(false, "P"), []string{"P"}, true, at("10:07:00"))
	w.saves()
	w.c.isChanged(listAt(100), lacking(false, "P"), []string{"P"}, true, at("10:08:00"))
	w.saves()
	w.hasTold(coverageWord{"P", at("10:00:00"), at("10:07:00")})
	w.c.isChanged(listAt(103), lacking(false, "P"), []string{"P"}, true, at("10:30:00"))
	w.saves()
	w.hasTold(coverageWord{"P", at("10:00:00"), at("10:07:00")}, coverageWord{"P", at("10:00:00"), at("10:30:00")})
}

func TestCoverage_ALossDuringASaveComesWithTheNext(t *testing.T) {
	w := newCoverageCase(t, "10:00:00")
	w.c.isChanged(listAt(100), lacking(false, "P"), []string{"P", "Q"}, true, at("10:07:00"))
	record, words := w.c.gives()
	w.c.isChanged(listAt(101), lacking(false, "P", "Q"), []string{"P", "Q"}, true, at("10:08:00"))
	w.c.isSaved()
	w.record, w.told = record, words
	w.saves()
	w.hasTold(coverageWord{"P", at("10:00:00"), at("10:07:00")}, coverageWord{"P", at("10:00:00"), at("10:08:00")}, coverageWord{"Q", at("10:00:00"), at("10:08:00")})
}

func TestCoverage_TwoLossesOfAProjectBeforeTheSaveAreOne(t *testing.T) {
	w := newCoverageCase(t, "10:00:00")
	w.c.isChanged(listAt(100), lacking(false, "P"), []string{"P"}, true, at("10:07:00"))
	w.c.isChanged(listAt(101), lacking(false, "P"), []string{"P"}, true, at("10:08:00"))
	w.saves()
	w.hasTold(coverageWord{"P", at("10:00:00"), at("10:08:00")})
}

func TestCoverage_ALossAfterAFailedSaveJoinsTheOneThatWaits(t *testing.T) {
	w := newCoverageCase(t, "10:00:00")
	for minute, seq := range []uint64{100, 101, 102} {
		w.c.isChanged(listAt(seq), lacking(false, "P"), []string{"P"}, true, at("10:07:00").Add(time.Duration(minute)*time.Minute))
		w.c.gives()
		w.c.isPutOff()
	}
	w.saves()
	w.hasTold(coverageWord{"P", at("10:00:00"), at("10:09:00")})
}

func TestCoverage_ARecordThatCannotBeReadIsToldWithoutTimes(t *testing.T) {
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
	w := newCoverageCase(t, "10:00:00")
	w.record = "{"
	w.restarts()
	w.c.isChanged(listAt(100), lacking(true), nil, true, at("10:07:00"))
	w.saves()
	w.hasTold(coverageWord{}, coverageWord{"", at("10:00:00"), at("10:07:00")})
}
