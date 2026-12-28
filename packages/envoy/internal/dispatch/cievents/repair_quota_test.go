package cievents

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
)

// quotaGroup is one owner group's installationReads for installation 101, with the window the
// process's Counter names and the reading GitHub's GET /rate_limit answers given by the test.
func quotaGroup(account string, now time.Time, ledger *unsettledRequests, window func() (githubrate.Window, bool),
	reading func() (quotaReading, error)) *installationReads {
	r := &installationReads{account: account, allowance: CIRepairReadsPerPass, deadline: now.Add(time.Minute),
		pace: time.Millisecond, unsettled: ledger, seen: map[lanerepair.Object]bool{}, repos: map[string]repoState{},
		rateWindow: func(id int64, resource string) (githubrate.Window, bool) {
			if id != 101 || resource != githubrate.Core {
				return githubrate.Window{}, false
			}
			return window()
		}}
	if reading != nil {
		r.readQuota = func(int64) (quotaReading, error) { return reading() }
	}
	return r
}

func coreWindow(used int, reset time.Time) githubrate.Window {
	return githubrate.Window{Resource: githubrate.Core, Limit: gitHubLimit, Used: used, Remaining: gitHubLimit - used, Reset: reset}
}

// counterGroup is one owner group's installationReads for installation 101 over counter, a real
// githubrate.Counter, read as the process's client reads it (githubapp.Client.RateWindow and
// RateWindowNamed). between, where set, runs once, right after the permit's first read of the
// Counter returns; reading is GitHub's GET /rate_limit answer.
func counterGroup(account string, now time.Time, counter *githubrate.Counter, between func(),
	reading func() (quotaReading, error)) *installationReads {
	var once sync.Once
	r := &installationReads{account: account, allowance: CIRepairReadsPerPass, deadline: now.Add(time.Minute),
		pace: time.Millisecond, unsettled: &unsettledRequests{}, seen: map[lanerepair.Object]bool{}, repos: map[string]repoState{},
		rateWindow: func(id int64, resource string) (githubrate.Window, bool) {
			defer func() {
				if between != nil {
					once.Do(between)
				}
			}()
			for _, w := range counter.Windows(strconv.FormatInt(id, 10)) {
				if w.Resource == resource {
					return w, true
				}
			}
			return githubrate.Window{}, false
		},
		windowNamed: func(id int64, resource string) (time.Time, bool) {
			return counter.Named(strconv.FormatInt(id, 10), resource)
		}}
	if reading != nil {
		r.readQuota = func(int64) (quotaReading, error) { return reading() }
	}
	return r
}

// permitOnce asks r's permit for one attempt on installation 101's REST core counter, with no
// recorded hold, and ends an admitted attempt as one never sent.
func permitOnce(ctx context.Context, r *installationReads) error {
	done, err := r.permit(ctx, githubapp.RequestAttempt{Installation: 101, Resource: githubrate.Core}, func() error { return nil })
	if err == nil {
		done(false, githubrate.WindowSample{})
	}
	return err
}

// An answer that comes in between the permit's read of a count and its read of how fresh that count
// is does not vouch for the older count. Installation 101's REST core counter was named at 8,999 of
// 15,000 two minutes ago. Right after the permit reads that count, another caller's answer, not the
// repair's, names 9,000 at the same reset; GitHub's GET /rate_limit, from a lagging replica, answers
// 8,999. The read is refused at the ceiling. The control: a permit that takes the newer answer's
// time as the 8,999's skips GET /rate_limit and admits the read into 9,000.
func TestAnAnswerBetweenTheCountAndItsTimeDoesNotVouchForTheOlderCount(t *testing.T) {
	t.Parallel()
	t0 := time.Now()
	clock := t0.Add(-2 * time.Minute)
	counter := githubrate.NewCounterWithClock(func() time.Time { return clock })
	ceiling, reset := usedCeiling(gitHubLimit), t0.Add(30*time.Minute).Truncate(time.Second)
	if _, err := counter.Observe("101", githubrate.Core, githubrate.Bucket{Used: ceiling - 1, Limit: gitHubLimit, Reset: reset}); err != nil {
		t.Fatal(err)
	}
	clock = t0
	readings := 0
	r := counterGroup("acme", t0, counter, func() {
		if _, err := counter.Observe("101", githubrate.Core, githubrate.Bucket{Used: ceiling, Limit: gitHubLimit, Reset: reset}); err != nil {
			t.Errorf("another caller's answer of %d: %v", ceiling, err)
		}
	}, func() (quotaReading, error) {
		readings++
		lagging := githubrate.Bucket{Used: ceiling - 1, Limit: gitHubLimit, Reset: reset}
		_, _ = counter.Observe("101", githubrate.Core, lagging)
		return quotaReading{core: lagging}, nil
	})
	if err := permitOnce(t.Context(), r); !errors.Is(err, errAtCeiling) {
		t.Errorf("with 8,999 read 2 minutes ago and another caller's 9,000 arriving between the count and its time, the"+
			" permit answered %v after %d readings, want the ceiling", err, readings)
	}
}

// A fresh answer of a weaker count does not vouch for a stronger count another answer named earlier.
// Two minutes ago installation 101's REST core counter was named at 100 with a reset 20 minutes off,
// the window the Counter holds, and at 8,999 with a reset 50 minutes off, which conflicts with it;
// an answer now names 100 at the first reset again. GitHub's GET /rate_limit answers 9,000 at the
// second reset. The permit asks GitHub once and refuses the read at the ceiling. The control: a
// permit that takes the 100's time as the 8,999's asks GitHub nothing and admits the read.
func TestAFreshAnswerOfAWeakerCountDoesNotVouchForTheStrongerOne(t *testing.T) {
	t.Parallel()
	t0 := time.Now()
	clock := t0.Add(-2 * time.Minute)
	counter := githubrate.NewCounterWithClock(func() time.Time { return clock })
	ceiling := usedCeiling(gitHubLimit)
	r1, r2 := t0.Add(20*time.Minute).Truncate(time.Second), t0.Add(50*time.Minute).Truncate(time.Second)
	if _, err := counter.Observe("101", githubrate.Core, githubrate.Bucket{Used: 100, Limit: gitHubLimit, Reset: r1}); err != nil {
		t.Fatal(err)
	}
	_, _ = counter.Observe("101", githubrate.Core, githubrate.Bucket{Used: ceiling - 1, Limit: gitHubLimit, Reset: r2})
	clock = t0
	if _, err := counter.Observe("101", githubrate.Core, githubrate.Bucket{Used: 100, Limit: gitHubLimit, Reset: r1}); err != nil {
		t.Fatal(err)
	}
	readings := 0
	r := counterGroup("acme", t0, counter, nil, func() (quotaReading, error) {
		readings++
		read := githubrate.Bucket{Used: ceiling, Limit: gitHubLimit, Reset: r2}
		_, _ = counter.Observe("101", githubrate.Core, read)
		return quotaReading{core: read}, nil
	})
	if err := permitOnce(t.Context(), r); readings != 1 || !errors.Is(err, errAtCeiling) {
		t.Errorf("with 8,999 named 2 minutes ago at one reset and 100 named now at another, the permit asked GitHub %d"+
			" times and answered %v, want one reading and the ceiling", readings, err)
	}
}

// GitHub's count read for the pass outranks a lower count the process's Counter holds. The Counter
// names installation 101's REST window at 8,900 of 15,000, from answers that came in before the
// pass; GitHub's GET /rate_limit answers 9,000, the count the repair stops at, with a reset the
// Counter does not take, more than five minutes from the one it holds. The read is refused at the
// ceiling. The control: a permit that keeps the Counter's window over GitHub's reading admits the
// read at 9,000.
func TestAReadingAboveTheCountersWindowRefusesTheRead(t *testing.T) {
	t.Parallel()
	now := time.Now()
	held := coreWindow(usedCeiling(gitHubLimit)-100, now.Add(20*time.Minute))
	read := githubrate.Bucket{Used: usedCeiling(gitHubLimit), Limit: gitHubLimit, Reset: now.Add(40 * time.Minute)}
	r := quotaGroup("acme", now, &unsettledRequests{}, func() (githubrate.Window, bool) { return held, true },
		func() (quotaReading, error) { return quotaReading{core: read}, nil })
	attempt := githubapp.RequestAttempt{Installation: 101, Resource: githubrate.Core}
	done, err := r.permit(t.Context(), attempt, func() error { return nil })
	if err == nil {
		done(false, githubrate.WindowSample{})
	}
	if !errors.Is(err, errAtCeiling) {
		t.Errorf("with the Counter at %d and GitHub's reading at %d of %d, the permit answered %v, want the ceiling",
			held.Used, read.Used, gitHubLimit, err)
	}
}

// A check compares with the highest count any owner group of the installation has read. Owner group
// B reads installation 101's REST count at 9,000 and is refused; owner group A, whose check reads an
// older answer at 8,999 after that, is refused too. The control: a check that compares only with
// the count its own group read admits A's read at 9,000.
func TestACheckComparesWithTheHighestCountTheLedgerRead(t *testing.T) {
	t.Parallel()
	now := time.Now()
	reset := now.Add(30 * time.Minute)
	ledger := &unsettledRequests{}
	attempt := githubapp.RequestAttempt{Installation: 101, Resource: githubrate.Core}
	held := func() error { return nil }
	b := quotaGroup("ACME", now, ledger, func() (githubrate.Window, bool) {
		return coreWindow(usedCeiling(gitHubLimit), reset), true
	}, nil)
	if _, err := b.permit(t.Context(), attempt, held); !errors.Is(err, errAtCeiling) {
		t.Fatalf("ACME's permit at %d of %d answered %v, want the ceiling", usedCeiling(gitHubLimit), gitHubLimit, err)
	}
	a := quotaGroup("acme", now, ledger, func() (githubrate.Window, bool) {
		return coreWindow(usedCeiling(gitHubLimit)-1, reset), true
	}, nil)
	done, err := a.permit(t.Context(), attempt, held)
	if err == nil {
		done(false, githubrate.WindowSample{})
	}
	if !errors.Is(err, errAtCeiling) {
		t.Errorf("after ACME read %d, acme's permit reading %d answered %v, want the ceiling",
			usedCeiling(gitHubLimit), usedCeiling(gitHubLimit)-1, err)
	}
}

// A hold recorded while the pass reads GitHub's count refuses the read the reading was for. The
// permit checks the recorded holds, then reads installation 101's count (GET /rate_limit); while
// that reading is out, another request records a secondary-limit hold, and the reading answers a
// low count. The read is refused with the hold. The control: a permit that checks the holds only
// before the reading admits the read under the hold.
func TestAHoldRecordedWhileThePassReadsTheCountRefusesTheRead(t *testing.T) {
	t.Parallel()
	now := time.Now()
	errHold := errors.New("a secondary limit holds installation 101")
	holding := false
	r := quotaGroup("acme", now, &unsettledRequests{}, func() (githubrate.Window, bool) { return githubrate.Window{}, false },
		func() (quotaReading, error) {
			holding = true
			return quotaReading{core: githubrate.Bucket{Used: 1, Limit: gitHubLimit, Reset: now.Add(30 * time.Minute)}}, nil
		})
	attempt := githubapp.RequestAttempt{Installation: 101, Resource: githubrate.Core}
	done, err := r.permit(t.Context(), attempt, func() error {
		if holding {
			return errHold
		}
		return nil
	})
	if err == nil {
		done(false, githubrate.WindowSample{})
	}
	if !holding || !errors.Is(err, errHold) {
		t.Errorf("with a hold recorded while the reading was out (reading taken: %t), the permit answered %v, want the hold",
			holding, err)
	}
}

// A pass asks GitHub for no installation's count while the process's Counter holds a window an
// answer named within CIRepairQuotaFresh. acme's window is seen just before the pass, which then
// reads acme's object: it asks GET /rate_limit 0 times. The control: a pass that reads GitHub's
// count before every installation's first read asks it once.
func TestAPassAsksNoCountOfAnInstallationWhoseWindowIsFresh(t *testing.T) {
	t.Parallel()
	acme := &budgetAccount{name: "acme", id: 101, objects: 1, used: 1, reset: time.Now().Add(30 * time.Minute).Truncate(time.Second)}
	rig := newBudgetRig(t, budgetSetup{}, acme)
	rig.seen(acme)
	rig.step.ReadPace = time.Millisecond
	rig.step.Run(t.Context(), time.Now().Add(reconcileInterval))
	if reads, probes := rig.github.reads()["70000"], rig.github.taken()[acme.name].rateLimits; reads != 1 || probes != 0 {
		t.Errorf("with acme's window seen just before the pass, the pass read the object %d times and asked GET /rate_limit"+
			" %d times, want one read and no reading", reads, probes)
	}
}
