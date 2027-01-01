package cievents

import (
	_ "embed"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"time"
)

//go:embed testdata/repair_counts.txt
var recordedCounts string

const (
	knownCountLife   = 5 * time.Minute
	countStopsAt     = 55
	noCountWasBefore = time.Duration(-1)
)

type countOf struct {
	pass, account int
	limit         limitKind
}

type lowerReading struct {
	sinceRight time.Duration
	aMinute    float64
}

var lowerReadings = sync.OnceValue(func() map[countOf]lowerReading {
	readings := map[countOf]lowerReading{}
	for line := range strings.Lines(recordedCounts) {
		var of countOf
		var account, limit string
		var since, aMinute float64
		if _, err := fmt.Sscan(line, &of.pass, &account, &limit, &since, &aMinute); err != nil {
			panic(fmt.Sprintf("testdata/repair_counts.txt: %v", err))
		}
		of.account, of.limit = strings.Index("AB", account), limitKind(slices.Index([]string{"rest", "graphql"}, limit))
		reading := lowerReading{sinceRight: noCountWasBefore, aMinute: aMinute}
		if since >= 0 {
			reading.sinceRight = time.Duration(since * float64(time.Second))
		}
		readings[of] = reading
	}
	return readings
})

type heldCount struct {
	known, ownAnswersName bool
	named                 []time.Duration
}

type countRule struct {
	life            time.Duration
	stopsAt         int
	stopsBothLimits bool
}

func (h *recoveryHistory) recordedPass(at time.Duration) int {
	pass, exact := slices.BinarySearchFunc(h.recorded, (at+h.clock)%recordedPassesLast+time.Second, func(p leasedPass, at time.Duration) int { return int(p.at - at) })
	if !exact {
		pass = max(pass-1, 0)
	}
	return pass
}

func (h *recoveryHistory) heldFrom(at, until time.Duration, account int, limit limitKind) heldCount {
	if h.recorded == nil {
		return heldCount{known: true}
	}
	of := countOf{pass: h.recordedPass(at), account: account, limit: limit}
	reading, lower := lowerReadings()[of]
	if !lower {
		return heldCount{known: true}
	}
	held := heldCount{}
	before := never
	if reading.sinceRight != noCountWasBefore {
		before = reading.sinceRight
	}
	if h.noOrdinaryAnswer || reading.aMinute == 0 {
		if before != never {
			held.named = []time.Duration{at - before}
		}
		return held
	}
	rng := rand.New(rand.NewPCG(h.drawn, uint64(of.pass)<<8|uint64(account)<<4|uint64(limit)))
	next := func() time.Duration { return time.Duration(rng.ExpFloat64() / reading.aMinute * float64(time.Minute)) }
	held.named = []time.Duration{at - min(before, next())}
	for named := at + next(); named < until; named += next() {
		held.named = append(held.named, named)
	}
	return held
}

func (r *recoveryRun) lastNamed(p *modelPass, account int, limit limitKind, at time.Duration) (named time.Duration, ok bool) {
	held := p.held[account][limit]
	i, exact := slices.BinarySearch(held.named, at)
	if exact {
		i++
	}
	if i > 0 {
		named, ok = held.named[i-1], true
	}
	if charged := r.charged[account][limit]; held.ownAnswersName && len(charged) > 0 && charged[len(charged)-1] >= p.at {
		named, ok = charged[len(charged)-1], true
	}
	return named, ok
}

func (r *recoveryRun) chargedSince(account int, limit limitKind, from time.Duration) (places int) {
	charged := r.charged[account][limit]
	for i := len(charged) - 1; i >= 0 && charged[i] > from; i-- {
		places++
	}
	return places
}

func (r *recoveryRun) usedAt(account int, limit limitKind, window int, at time.Duration) int {
	use := &r.history.use[account][limit]
	return min(use.used(at, window)+r.own[account][limit][window]-r.chargedSince(account, limit, at), use.limit)
}

func (r *recoveryRun) namedBy(p *modelPass, account int, limit limitKind, at time.Duration) (named time.Duration, ok bool) {
	if p.held[account][limit].known {
		return at, true
	}
	use := &r.history.use[account][limit]
	named, ok = r.lastNamed(p, account, limit, at)
	return named, ok && use.window(named) == use.window(at)
}

func (r *recoveryRun) known(p *modelPass, account int, limit limitKind, at time.Duration) (used int, counted bool) {
	use := &r.history.use[account][limit]
	window := use.window(at)
	if r.rule.isMain {
		return r.usedAt(account, limit, window, at), true
	}
	named, ok := r.namedBy(p, account, limit, at)
	if !ok || at-named >= r.rule.life {
		return 0, false
	}
	return min(r.usedAt(account, limit, window, named)+r.chargedSince(account, limit, max(named, p.at-1)), use.limit), true
}

func (r *recoveryRun) judge(p *modelPass, account int, limit limitKind, at time.Duration) {
	use := &r.history.use[account][limit]
	window := use.window(at)
	used := use.used(at, window) + r.own[account][limit][window]
	r.counts.mostUsed[account][limit] = max(r.counts.mostUsed[account][limit], used)
	named, ok := r.namedBy(p, account, limit, at)
	if !ok || at-named >= knownCountLife {
		r.counts.uncountedSend = true
		return
	}
	known, _ := r.known(p, account, limit, at)
	ofEarlierPasses := r.chargedSince(account, limit, named) - r.chargedSince(account, limit, max(named, p.at-1))
	ofOthers := use.used(at, window) - use.used(named, window)
	r.counts.sinceNamed.add(sentSinceNamed{Requests: 1, MostByOthers: ofOthers, AfterOthers: min(ofOthers, 1), MostByEarlierPass: ofEarlierPasses, AfterEarlierPasses: min(ofEarlierPasses, 1)})
	stop := use.limit * countStopsAt / 100
	r.counts.atTheStop = r.counts.atTheStop || known >= stop || used >= stop+ofOthers+ofEarlierPasses
}
