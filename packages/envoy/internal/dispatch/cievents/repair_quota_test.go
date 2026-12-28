package cievents

import (
	"errors"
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
