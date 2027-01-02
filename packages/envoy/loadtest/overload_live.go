package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/contracts"
)

const (
	overloadLiveClosesFile = "overload-live-closes.json"

	liveMaxAge          = "max age"
	liveCheckUnanswered = "credential check unanswered"

	// A page waits at most 30 s before it opens its next socket.
	overloadPageReturns = time.Minute

	livePool         = "live"
	poolWaitBuckets  = "envoy_dispatch_db_pool_acquire_seconds"
	poolWaitBeyondMs = int64(time.Hour / time.Millisecond)
)

// liveClose is the end of one socket of a live page. Code is 0 where no close frame came.
type liveClose struct {
	Page   int        `json:"page"`
	At     time.Time  `json:"at"`
	Code   int        `json:"code"`
	Reason string     `json:"reason,omitempty"`
	Asked  bool       `json:"asked,omitempty"`
	OpenMs float64    `json:"open_ms"`
	BackAt *time.Time `json:"back_at,omitempty"`
}

// liveCloses is what a run notes of its live pages: how many it holds, how many of them ever opened,
// the answers to their refused upgrades, and each close.
type liveCloses struct {
	Pages   int            `json:"pages"`
	Opened  int            `json:"opened"`
	Refused map[string]int `json:"refused_upgrades,omitempty"`
	Closes  []liveClose    `json:"closes"`
}

// livePages follows the live pages of a run. A page is the same one over all of its sockets.
type livePages struct {
	mu      sync.Mutex
	opened  map[int]bool
	waiting map[int][]int
	asked   map[*websocket.Conn]bool
	refused map[string]int
	closes  []liveClose
}

func newLivePages() *livePages {
	return &livePages{opened: map[int]bool{}, waiting: map[int][]int{}, asked: map[*websocket.Conn]bool{}, refused: map[string]int{}}
}

func (p *livePages) ask(conn *websocket.Conn) {
	if p != nil {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.asked[conn] = true
	}
}

func (p *livePages) refusedUpgrade(status int) {
	if p != nil {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.refused[strconv.Itoa(status)]++
	}
}

func (p *livePages) back(page int, at time.Time) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.opened[page] = true
	for _, i := range p.waiting[page] {
		p.closes[i].BackAt = &at
	}
	delete(p.waiting, page)
}

// closed notes the end of a page's socket and says whether the page opens its next one at once, as it
// does on the code of an expired login.
func (p *livePages) closed(page int, conn *websocket.Conn, opened, at time.Time, err error) bool {
	if p == nil {
		return false
	}
	c := liveClose{Page: page, At: at.UTC(), OpenMs: float64(at.Sub(opened)) / 1e6}
	if frame := (*websocket.CloseError)(nil); errors.As(err, &frame) && frame.Code != websocket.CloseAbnormalClosure {
		c.Code, c.Reason = frame.Code, frame.Text
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	c.Asked = p.asked[conn]
	delete(p.asked, conn)
	p.waiting[page] = append(p.waiting[page], len(p.closes))
	p.closes = append(p.closes, c)
	return !c.Asked && c.Code == contracts.LiveSocketMaxAgeClose
}

func (p *livePages) record(pages int) liveCloses {
	p.mu.Lock()
	defer p.mu.Unlock()
	return liveCloses{Pages: pages, Opened: len(p.opened), Refused: maps.Clone(p.refused), Closes: slices.Clone(p.closes)}
}

func (st *step) closeLivePages(ctx context.Context, d *dashboard) {
	o := st.cfg.overload
	if o == nil || o.closeLiveAt == 0 || !sleepUntil(ctx, st.winStart.Add(o.closeLiveAt)) {
		return
	}
	closed := overloadReconnect{At: time.Now().UTC(), Sockets: d.sockets.closeAll(), Wanted: max(0, o.livePages)}
	st.lg.Printf("live: closed %d sockets at once", closed.Sockets)
	writeJSONFile(filepath.Join(st.cfg.out, overloadReconnectFile), closed, 0o644, st.lg)
}

func (st *step) writeLivePages(d *dashboard) {
	if d.sockets.pages != nil {
		writeJSONFile(filepath.Join(st.cfg.out, overloadLiveClosesFile), d.sockets.pages.record(d.sockets.standing), 0o644, st.lg)
	}
}

// livePoolWait reads the longest wait for a connection of the live pages' pool since the reading
// before: the upper edge of the highest bucket that grew.
func livePoolWait(series map[string]float64, before map[float64]float64) (longestMs int64, counts map[float64]float64) {
	counts = map[float64]float64{}
	for key, count := range series {
		name, labels := splitMetricKey(key)
		if name != poolWaitBuckets+"_bucket" || labels["pool"] != livePool {
			continue
		}
		if edge, err := strconv.ParseFloat(labels["le"], 64); err == nil {
			counts[edge] = count
		}
	}
	if before == nil {
		return 0, counts
	}
	below := 0.0
	for _, edge := range slices.Sorted(maps.Keys(counts)) {
		if grew := counts[edge] - before[edge]; grew > below {
			below = grew
			if longestMs = poolWaitBeyondMs; !math.IsInf(edge, 1) {
				longestMs = int64(math.Round(edge * 1000))
			}
		}
	}
	return longestMs, counts
}

type liveSpan struct {
	name     string
	from, to time.Time
}

func (d *overloadData) liveSpans() []liveSpan {
	from, end := d.steps[0].From, d.steps[len(d.steps)-1].To
	for _, s := range d.stalls {
		if s.Kind == stallDatabase {
			well := s.To.Add(overloadRecoversAfter)
			return []liveSpan{{"before the freeze", from, s.From}, {"the freeze and the minute after it", s.From, well}, {"from one minute after the freeze", well, end}}
		}
	}
	return []liveSpan{{"the whole run", from, end}}
}

func (d *overloadData) recoversAt(at time.Time) bool {
	return slices.ContainsFunc(d.stalls, func(s overloadStall) bool {
		return s.Kind == stallDatabase && !at.Before(s.From) && at.Before(s.To.Add(overloadRecoversAfter))
	})
}

// judgeLivePages reads the closes of the live pages' sockets: every page comes back, none is told that
// its login expired, since a login of this rig does not, and a check goes without an answer only from
// the freeze of the database to a minute after it.
func (d *overloadData) judgeLivePages() []overloadLine {
	if d.live == nil {
		return nil
	}
	end := d.steps[len(d.steps)-1].To
	gone := map[int]bool{}
	expired, unanswered := 0, 0
	for _, c := range d.live.Closes {
		if c.At.After(end) {
			continue
		}
		if c.BackAt == nil && c.At.Before(end.Add(-overloadPageReturns)) {
			gone[c.Page] = true
		}
		if c.Asked {
			continue
		}
		if c.Code == contracts.LiveSocketMaxAgeClose && c.Reason != liveMaxAge {
			expired++
		}
		if c.Reason == liveCheckUnanswered && !d.recoversAt(c.At) {
			unanswered++
		}
	}
	return []overloadLine{
		{Line: "live", Step: "every page comes back", Pass: d.live.Opened >= d.live.Pages && len(gone) == 0,
			Says: fmt.Sprintf("%d of %d pages opened, and %d lost their socket for good", d.live.Opened, d.live.Pages, len(gone))},
		{Line: "live", Step: "no login is called expired", Pass: expired == 0,
			Says: fmt.Sprintf("%d sockets closed with %d for a login that had not expired", expired, contracts.LiveSocketMaxAgeClose)},
		{Line: "live", Step: "each check has its answer", Pass: unanswered == 0,
			Says: fmt.Sprintf("%d sockets closed for want of an answer, the freeze and the minute after it left out", unanswered)},
	}
}

// overloadLiveSpan is one span of a run as its live pages saw it. SlowestBackMs counts from the close, or
// from the thaw for a page that lost its socket before it.
type overloadLiveSpan struct {
	Name          string         `json:"name"`
	Closes        map[string]int `json:"closes"`
	SlowestBackMs float64        `json:"slowest_back_ms"`
	WaitMs        int64          `json:"longest_wait_at_most_ms"`
}

type overloadLive struct {
	Pages   int                `json:"pages"`
	Pool    bool               `json:"pool_of_its_own"`
	Refused map[string]int     `json:"refused_upgrades,omitempty"`
	Spans   []overloadLiveSpan `json:"spans"`
}

func (c liveClose) kind() string {
	switch {
	case c.Asked:
		return "closed by the run"
	case c.Code == 0:
		return "no close frame"
	case c.Reason == "":
		return strconv.Itoa(c.Code)
	}
	return fmt.Sprintf("%d %s", c.Code, c.Reason)
}

func (d *overloadData) liveReport() *overloadLive {
	if d.live == nil {
		return nil
	}
	out := &overloadLive{Pages: d.live.Pages, Refused: d.live.Refused}
	out.Pool = slices.ContainsFunc(d.pools, func(r poolReading) bool { return slices.Contains(r.Pools, livePool) })
	for _, span := range d.liveSpans() {
		s := overloadLiveSpan{Name: span.name, Closes: map[string]int{}}
		for _, c := range d.live.Closes {
			if c.At.Before(span.from) || !c.At.Before(span.to) {
				continue
			}
			s.Closes[c.kind()]++
			if c.BackAt == nil {
				continue
			}
			since := c.At
			for _, stall := range d.stalls {
				if stall.Kind == stallDatabase && !since.Before(stall.From) && since.Before(stall.To) && c.BackAt.After(stall.To) {
					since = stall.To
				}
			}
			s.SlowestBackMs = max(s.SlowestBackMs, float64(c.BackAt.Sub(since))/1e6)
		}
		for _, r := range d.pools {
			if !r.At.Before(span.from) && r.At.Before(span.to) {
				s.WaitMs = max(s.WaitMs, r.LiveWaitMs)
			}
		}
		out.Spans = append(out.Spans, s)
	}
	return out
}

func (l *overloadLive) markdown() string {
	if l == nil {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "\n## The %d live pages\n\n| Span | Sockets closed | The slowest page to come back | The longest wait for a connection of the pages' pool, at most |\n| --- | --- | --- | --- |\n", l.Pages)
	for _, s := range l.Spans {
		var closes []string
		for _, kind := range slices.Sorted(maps.Keys(s.Closes)) {
			closes = append(closes, fmt.Sprintf("%d: %s", s.Closes[kind], kind))
		}
		if len(closes) == 0 {
			closes = []string{"none"}
		}
		wait := fmt.Sprintf("%d ms", s.WaitMs)
		switch {
		case !l.Pool:
			wait = "the build has no such pool"
		case s.WaitMs == poolWaitBeyondMs:
			wait = "longer than the last bucket"
		}
		fmt.Fprintf(&b, "| %s | %s | %.1f s | %s |\n", s.Name, mdCell(strings.Join(closes, "; ")), s.SlowestBackMs/1000, wait)
	}
	var refused []string
	for _, status := range slices.Sorted(maps.Keys(l.Refused)) {
		refused = append(refused, fmt.Sprintf("%d with %s", l.Refused[status], status))
	}
	if len(refused) > 0 {
		fmt.Fprintf(&b, "\nUpgrades without a socket, by status, 0 for no answer: %s.\n", strings.Join(refused, ", "))
	}
	return b.String()
}
