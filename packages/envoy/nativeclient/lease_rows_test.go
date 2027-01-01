package nativeclient

import (
	"cmp"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

type leaseRow struct {
	name string
	fits func(l *lease, t *leaseTry, now time.Time) bool
	goes string
}

func isOwnRefusal(l *lease, t *leaseTry) bool {
	return t.answer.isRefusal() && l.isMe(t.answer.holder)
}

func hasNoEpochYet(l *lease, t *leaseTry) bool {
	f := l.found()
	return l.isForcing() && (f.order == 0 || f.epoch == 0 && !l.isFoundFree() && (t == nil || t.order < f.order))
}

var leaseClaimRows = []leaseRow{
	{"N1", func(l *lease, t *leaseTry, now time.Time) bool {
		return !l.isWanted() || l.ending.order != 0 || l.isBarred()
	}, ""},
	{"N2", func(l *lease, t *leaseTry, now time.Time) bool { return l.isGivingUp(now) }, ""},
	{"C1 beside N3", func(l *lease, t *leaseTry, now time.Time) bool { return hasNoEpochYet(l, t) && l.holds() }, "soft or not"},
	{"N3", func(l *lease, t *leaseTry, now time.Time) bool { return hasNoEpochYet(l, t) }, ""},
	{"W4", func(l *lease, t *leaseTry, now time.Time) bool {
		return l.isForcing() && l.found().epoch == 0 && t != nil && t.order > l.found().order
	}, "soft or not"},
	{"W2", func(l *lease, t *leaseTry, now time.Time) bool {
		return l.isForcing() && l.found().epoch != 0 && (t == nil || t.order < l.found().order)
	}, "hard"},
	{"W3", func(l *lease, t *leaseTry, now time.Time) bool { return l.isForcing() && l.found().epoch == 0 }, "hard"},
	{"W1", func(l *lease, t *leaseTry, now time.Time) bool { return l.isWishOpen() && t == nil }, "soft"},
	{"W5", func(l *lease, t *leaseTry, now time.Time) bool { return l.isWishOpen() && !t.answer.isDefinite() }, "any"},
	{"N5", func(l *lease, t *leaseTry, now time.Time) bool {
		return l.known.who == leaseUnknown && l.isAsking() && !l.isDenied() && now.Before(l.known.at.Add(l.times.LossWithin)) && (t == nil || !isOwnRefusal(l, t) && (!t.answer.isRefusal() || l.word.served.order != 0))
	}, "later"},
	{"W6", func(l *lease, t *leaseTry, now time.Time) bool {
		return l.isWishOpen() && l.isPendingFor(t)
	}, "any"},
	{"W7", func(l *lease, t *leaseTry, now time.Time) bool { return l.isWishOpen() }, "any"},
	{"C1 with a cause", func(l *lease, t *leaseTry, now time.Time) bool {
		isNew := max(l.link.order, l.adopted.order) > l.renewed.order
		return l.holds() && (isNew || l.isDoubted())
	}, "soft"},
	{"C1 at a heartbeat", func(l *lease, t *leaseTry, now time.Time) bool {
		return l.holds() && l.isRenewing() && l.beat.order > l.renewed.order
	}, "soft or not"},
	{"C1 without a cause", func(l *lease, t *leaseTry, now time.Time) bool { return l.holds() }, ""},
	{"C2", func(l *lease, t *leaseTry, now time.Time) bool {
		return l.isPendingFor(t) || l.isToldPending()
	}, "soft"},
	{"C4", func(l *lease, t *leaseTry, now time.Time) bool { return true }, "soft"},
}

func init() { leaseMoreChecks = append(leaseMoreChecks, (*leaseChecked).checksRow) }

var leaseRowsUsed struct {
	sync.Mutex
	by map[string]map[string]bool
}

func (c *leaseChecked) checksRow(now time.Time) string {
	l := c.lease.clone()
	t := l.claimOfWord()
	i := slices.IndexFunc(leaseClaimRows, func(r leaseRow) bool { return r.fits(&l, t, now) })
	row, turn := leaseClaimRows[i], l.claimTurn(now)
	leaseRowsUsed.Lock()
	if leaseRowsUsed.by == nil {
		leaseRowsUsed.by = map[string]map[string]bool{}
	}
	if leaseRowsUsed.by[row.name] == nil {
		leaseRowsUsed.by[row.name] = map[string]bool{}
	}
	leaseRowsUsed.by[row.name][c.seen.play] = true
	leaseRowsUsed.Unlock()
	goes := ""
	if turn.is {
		goes = cmp.Or(turn.call.mode, native.RoleClaimModeSoft)
	}
	isRight := goes == row.goes
	switch row.goes {
	case "any":
		isRight = goes != ""
	case "soft or not":
		isRight = goes != native.RoleClaimModeHard
	case "later":
		isRight = goes == "" || !l.goesAt(turn).Before(l.known.at.Add(l.times.LossWithin))
	}
	if !isRight {
		return fmt.Sprintf("the row %s of the table wants %q, and the claim is %q", row.name, row.goes, goes)
	}
	if most, is := leaseRowMost[row.name]; is && turn.is {
		if at, by := l.goesAt(turn), later(most(&l, t), l.holdUntil(native.RoleCallVerbClaim)).Add(2*l.times.Repeat); at.After(by) {
			return fmt.Sprintf("the row %s of the table lets the claim wait until %.1f, and it goes at %.1f", row.name, by.Sub(leaseStart).Seconds(), at.Sub(leaseStart).Seconds())
		}
	}
	return ""
}

func TestLeaseZEachRowOfTheTableIsUsed(t *testing.T) {
	leaseRowsUsed.Lock()
	defer leaseRowsUsed.Unlock()
	for _, r := range leaseClaimRows {
		plays := slices.Sorted(maps.Keys(leaseRowsUsed.by[r.name]))
		if len(plays) == 0 && os.Getenv("ROWS") != "" {
			t.Errorf("no play uses the row %s", r.name)
		}
		if os.Getenv("ROWS") != "" {
			t.Logf("ROW %s: %d plays: %s", r.name, len(plays), strings.Join(plays, "; "))
		}
	}
}

func quarterMore(d time.Duration) time.Duration { return d + d/4 }

func rule10At(l *lease, t *leaseTry) (at time.Time) {
	at = later(l.gone.at, l.lowered.at)
	if t != nil {
		at = later(at, t.answered.at)
	}
	return later(standInAt(l), later(at, l.link.at).Add(quarterMore(l.times.ClaimMost)))
}

func standInAt(l *lease) (at time.Time) {
	if l.word.kind == leaseForces {
		at = l.word.served.at
	}
	return at
}

var leaseRowMost = map[string]func(l *lease, t *leaseTry) time.Time{
	"W5": func(l *lease, t *leaseTry) time.Time {
		at := later(later(t.at.Add(l.times.RepeatMost), l.waitUntil(native.RoleCallVerbClaim)), standInAt(l))
		if l.isGoneSince(t) {
			at = later(at, rule10At(l, t))
		}
		if l.isPendingFor(t) || l.isToldPending() {
			at = later(at, l.lastPended().at.Add(quarterMore(l.times.ClaimMost)))
		}
		return later(at, l.link.at)
	},
	"W6": func(l *lease, t *leaseTry) time.Time {
		return later(l.lastPended().at.Add(quarterMore(l.times.ClaimMost)), rule10At(l, t))
	},
	"W7": rule10At,
}
