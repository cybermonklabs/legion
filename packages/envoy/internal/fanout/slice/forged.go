package slice

import (
	"log/slog"
	"maps"
	"sync"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/route"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const forgedLineEvery = time.Minute

type forgedCount struct {
	mu       sync.Mutex
	byReason map[string]int64
}

func (f *forgedCount) add(reason string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.byReason == nil {
		f.byReason = make(map[string]int64)
	}
	f.byReason[reason]++
}

func (f *forgedCount) all() map[string]int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return maps.Clone(f.byReason)
}

type forgedLine struct {
	seq             uint64
	subject, reason string
	came            int
	logged          moment
}

func (c *core) refusedAsForged(m route.Message, reason string) {
	if m.Seq <= c.placed.LogSeq || m.Seq%native.FanoutSlices != uint64(c.cfg.Slice) {
		return
	}
	c.r.count.forged.add(reason)
	c.forged.seq, c.forged.subject, c.forged.reason = m.Seq, m.Subject, reason
	c.forged.came++
	c.tellForged()
}

func (c *core) tellForged() {
	now := c.clock()
	if c.forged.came == 0 || now.since(c.forged.logged) < forgedLineEvery {
		return
	}
	slog.WarnContext(c.ctx, "fanout: a message is refused as forged, so nobody gets it", "slice", c.cfg.Slice,
		"log_seq", c.forged.seq, "subject", c.forged.subject, "reason", c.forged.reason, "since_last_line", c.forged.came)
	c.forged.came, c.forged.logged = 0, now
}
