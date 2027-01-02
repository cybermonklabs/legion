package main

import (
	"context"
	"fmt"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	searchBurstFlag      = "search-burst"
	searchBurstForm      = "RATE@OFFSET/LENGTH, for example 45@15m/2m"
	mixSearchBurstStream = 0x736275727374
)

// searchBurst is a time inside the warm-up in which the mix's search routes together send PerSecond, and
// everything else goes on. No request of a warm-up is counted in a result, so the record names the burst's
// times for whoever reads the servers' lines of those minutes.
type searchBurst struct {
	PerSecond    float64
	At, Duration time.Duration
}

func parseSearchBurst(text string, warmup time.Duration) (*searchBurst, error) {
	rate, times, _ := strings.Cut(text, "@")
	at, length, _ := strings.Cut(times, "/")
	b := &searchBurst{}
	var errs [3]error
	b.PerSecond, errs[0] = strconv.ParseFloat(rate, 64)
	b.At, errs[1] = time.ParseDuration(at)
	b.Duration, errs[2] = time.ParseDuration(length)
	if slices.ContainsFunc(errs[:], func(err error) bool { return err != nil }) || !finite(b.PerSecond) || b.PerSecond <= 0 || b.At < 0 || b.Duration <= 0 {
		return nil, fmt.Errorf("-%s %q is not %s", searchBurstFlag, text, searchBurstForm)
	}
	if b.At+b.Duration > warmup {
		return nil, fmt.Errorf("-%s %s ends %s after the load's start, and the warm-up can end after %s: a burst inside the window would change what the window measures", searchBurstFlag, text, b.At+b.Duration, warmup)
	}
	return b, nil
}

func (s *mixSetup) searchEntries() (searches []*mixEntry, perSecond float64) {
	for _, e := range s.drawnEntries(false) {
		if slices.Contains(mixSearchRoutes, mixKey{e.Method, e.Route}) {
			searches = append(searches, e)
			perSecond += e.total
		}
	}
	return searches, perSecond
}

func (s *mixSetup) takeSearchBurst(b *searchBurst) error {
	if _, own := s.searchEntries(); own <= 0 || own >= b.PerSecond {
		return fmt.Errorf("-%s %g searches/s: the mix itself sends %.3g/s, and a burst has to be above that and needs searches to draw", searchBurstFlag, b.PerSecond, own)
	}
	s.opt.searchBurst = b
	return nil
}

type mixSearchBurstRecord struct {
	PerSecond    float64   `json:"per_second"`
	MixPerSecond float64   `json:"mix_per_second"`
	From         time.Time `json:"from"`
	To           time.Time `json:"to"`
	Added        int64     `json:"added"`
	Sent         int64     `json:"sent"`
}

// sendSearchBurst adds to the mix's own searches what they lack of the burst's rate. fire gives the number
// of requests that it sent.
func (st *step) sendSearchBurst(ctx context.Context, phrases *searchPhraseUse, fire func(d *mixDrawer, r *rand.Rand, at time.Time, in bool) int) {
	s := st.mix.setup
	b := s.opt.searchBurst
	if b == nil {
		return
	}
	entries, own := s.searchEntries()
	d := newDrawerOf(s, entries, s.sessionIDs(), st.nonce, nil)
	d.phrases = phrases
	rec := &mixSearchBurstRecord{PerSecond: b.PerSecond, MixPerSecond: own, From: st.start.Add(b.At).UTC(), To: st.start.Add(b.At + b.Duration).UTC()}
	st.mix.searchBurst = rec
	st.lg.Printf("mix: the searches send %g/s in all, and not %.3g/s, from %s to %s", b.PerSecond, own, rec.From.Format(time.RFC3339), rec.To.Format(time.RFC3339))
	plan := []rateSegment{{from: rec.From, rate: b.PerSecond - own}, {from: rec.To}}
	openLoop(ctx, st.cfg.rngSeed, mixSearchBurstStream, plan, rec.To, rec.To, func(r *rand.Rand, at time.Time, _ bool) {
		rec.Added++
		rec.Sent += int64(fire(d, r, at, false))
	})
	st.lg.Printf("mix: the searches' burst has ended: %d added, %d of them sent", rec.Added, rec.Sent)
}
